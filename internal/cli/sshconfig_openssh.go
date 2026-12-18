package cli

// The real-OpenSSH integration layer behind `bunker ssh-config`.
//
// Everything here shells out to the OPERATOR'S OpenSSH binaries (ssh,
// ssh-keygen, ssh-add) rather than reimplementing config resolution or key
// handling in Go — the binary is the specification, and its answers are what
// this CLI reports. Every invocation is bounded by a context timeout so a
// wedged binary cannot hang the CLI.
//
// What verification means — and what it does not (the help repeats this):
// `ssh -F <config> -G -- <alias>` resolves the EFFECTIVE configuration,
// including shadowing from earlier unmanaged blocks, wildcard blocks, and
// /etc/ssh/ssh_config defaults. A pass proves the file resolves the way the
// managed entry intends. It does NOT prove reachability, authorization, or
// host integrity: StrictHostKeyChecking accept-new pins a host key on first
// use (TOFU) and is not protection against a compromised first connection.
//
// Agent handling is deliberately conservative: when SSH_AUTH_SOCK is unset
// the CLI refuses with the remedy named instead of spawning its own
// long-lived agent (an agent the operator did not start is an agent they
// forgot about). Identities are added with a bounded lifetime by default,
// and every add/remove is confirmed by re-reading `ssh-add -l`.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// execTimeout is the wall budget for any single OpenSSH binary invocation.
const execTimeout = 10 * time.Second

// agentLifetimeCap bounds --lifetime: a week is the largest defensible
// unattended window for a key sitting in a running agent.
const agentLifetimeCap = 168 * time.Hour

// sshGSeam is the seam the verify path uses to run `ssh -G`. Tests stub it;
// production leaves it on the real binary.
var sshGSeam = func(configPath, alias string, timeout time.Duration) (string, error) {
	return runSSHGBinary(configPath, alias, timeout)
}

// effectiveSSH is the subset of `ssh -G` output the CLI verifies.
type effectiveSSH struct {
	HostName              string
	User                  string
	Port                  string
	IdentityFiles         []string
	ForwardAgent          string
	StrictHostKeyChecking string
}

// parseSSHGOutput reads `ssh -G` output: lowercase `key value` lines, one
// value per line, identityfile repeated per candidate identity. Unrecognized
// keys are ignored (the full -G output is long and version-dependent).
func parseSSHGOutput(out string) effectiveSSH {
	var e effectiveSSH
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		switch key {
		case "hostname":
			e.HostName = value
		case "user":
			e.User = value
		case "port":
			e.Port = value
		case "identityfile":
			e.IdentityFiles = append(e.IdentityFiles, value)
		case "forwardagent":
			e.ForwardAgent = value
		case "stricthostkeychecking":
			e.StrictHostKeyChecking = value
		}
	}
	return e
}

// expandTildePath expands a leading `~/` against home; `~user` forms are left
// alone (they are not the operator's home and ssh resolves them itself).
func expandTildePath(path, home string) string {
	if path == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return path
}

// runSSHGBinary executes the real `ssh -F <config> -G -- <alias>`.
func runSSHGBinary(configPath, alias string, timeout time.Duration) (string, error) {
	bin, err := exec.LookPath("ssh")
	if err != nil {
		return "", fmt.Errorf("ssh binary not found on PATH (install OpenSSH to use ssh-config verification): %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-F", configPath, "-G", "--", alias)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("ssh -G timed out after %s", timeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("ssh -G failed for alias %q: %s", alias, msg)
	}
	return stdout.String(), nil
}

func runSSHGViaSeam(configPath, alias string, timeout time.Duration) (string, error) {
	return sshGSeam(configPath, alias, timeout)
}

// runSSHG is the package-internal entry used by the verify path.
func runSSHG(configPath, alias string, timeout time.Duration) (effectiveSSH, error) {
	out, err := runSSHGViaSeam(configPath, alias, timeout)
	if err != nil {
		return effectiveSSH{}, err
	}
	return parseSSHGOutput(out), nil
}

// verifyCheck is one line of the verification report.
type verifyCheck struct {
	Name string
	Want string
	Got  string
	OK   bool
}

func (c verifyCheck) String() string {
	status := "ok"
	if !c.OK {
		status = "MISMATCH"
	}
	return fmt.Sprintf("  %-24s want %-28q got %q (%s)", c.Name, c.Want, c.Got, status)
}

// verifyReport is the full verification outcome for one managed entry.
type verifyReport struct {
	Checks []verifyCheck
}

func (r verifyReport) AllOK() bool {
	for _, c := range r.Checks {
		if !c.OK {
			return false
		}
	}
	return true
}

func (r verifyReport) FailureText() string {
	var b strings.Builder
	b.WriteString("verification FAILED — the effective ssh config does not match the managed entry:\n")
	for _, c := range r.Checks {
		if !c.OK {
			b.WriteString(c.String() + "\n")
		}
	}
	b.WriteString("an earlier block in the config file (managed or not) may be shadowing this entry, or the entry was edited between the markers; run 'bunker ssh-config list' and inspect the file")
	return b.String()
}

// verifyManagedEntry resolves alias through the REAL ssh binary and compares
// the effective values against the managed entry's intent. The error return
// is for "could not run ssh at all"; every resolvable disagreement is a
// MISMATCH check in the report, not an error.
func verifyManagedEntry(configPath string, e sshConfigEntry, timeout time.Duration) (verifyReport, error) {
	return verifyManagedEntryWithBaseline(configPath, "", false, e, timeout)
}

// verifyManagedEntryWithBaseline adds the EFFECTIVENESS probe on top of the
// plain per-check comparison: when probe is set, withoutBlock (the config
// content minus this alias's managed block) is written to a throwaway copy
// in the same directory — so relative Include paths resolve identically —
// and re-resolved through the real ssh binary. If the resolution is
// identical without the managed block, the block drives nothing: it is
// absent, fully shadowed by an earlier block, or entirely redundant with
// ssh's own defaults, and the verification FAILS even when every per-check
// value happens to match intent.
func verifyManagedEntryWithBaseline(configPath, withoutBlock string, probe bool, e sshConfigEntry, timeout time.Duration) (verifyReport, error) {
	eff, err := runSSHG(configPath, e.Alias, timeout)
	if err != nil {
		return verifyReport{}, err
	}
	home, _ := os.UserHomeDir()
	checks := make([]verifyCheck, 0, 7)

	// Absence is EVIDENCE-BASED, never inferred from HostName alone: `ssh -G`
	// echoes an unknown alias back as its own HostName, but a managed entry
	// whose HostName legitimately EQUALS the alias produces the same line —
	// so only a hostname that DIFFERS from the intent AND equals the alias
	// counts as the absent/shadowed signal (the baseline probe below is what
	// catches the fully-indistinguishable case).
	absent := eff.HostName != e.HostName && eff.HostName == e.Alias
	hostWant := e.HostName
	if absent {
		hostWant = e.HostName + " (entry absent or shadowed: ssh resolved the alias to itself)"
	}
	checks = append(checks, verifyCheck{Name: "hostname", Want: hostWant, Got: eff.HostName, OK: eff.HostName == e.HostName})

	portWant := e.Port
	if portWant == "" {
		portWant = "22"
	}
	checks = append(checks, verifyCheck{Name: "port", Want: portWant, Got: eff.Port, OK: eff.Port == portWant})

	if e.User != "" {
		checks = append(checks, verifyCheck{Name: "user", Want: e.User, Got: eff.User, OK: eff.User == e.User})
	}

	if e.IdentityFile != "" {
		wantAbs := expandTildePath(e.IdentityFile, home)
		found := false
		for _, f := range eff.IdentityFiles {
			if expandTildePath(f, home) == wantAbs {
				found = true
				break
			}
		}
		checks = append(checks, verifyCheck{
			Name: "identityfile", Want: e.IdentityFile,
			Got: strings.Join(eff.IdentityFiles, ", "), OK: found,
		})
	}

	faWant := "no"
	if e.ForwardAgent {
		faWant = "yes"
	}
	checks = append(checks, verifyCheck{Name: "forwardagent", Want: faWant, Got: eff.ForwardAgent, OK: strings.EqualFold(eff.ForwardAgent, faWant)})

	// The safety floor: host-key checking must be on. The dangerous values
	// (`no`, which OpenSSH 10 canonicalizes to `false` in -G output, plus
	// off/0) mean the host key is NOT verified — whether the downgrade comes
	// from a wildcard block or /etc/ssh/ssh_config, it is exactly the kind
	// of thing this report exists to surface, never to paper over. `ask`
	// (interactive verification) counts as on.
	shc := eff.StrictHostKeyChecking
	shcOK := sshHostCheckingOn(shc)
	checks = append(checks, verifyCheck{Name: "stricthostkeychecking", Want: "accept-new (or yes)", Got: shc, OK: shcOK})

	if probe {
		checks = append(checks, effectivenessCheck(configPath, withoutBlock, eff, e.Alias, timeout))
	}

	return verifyReport{Checks: checks}, nil
}

// effectivenessCheck resolves the alias once WITHOUT the managed block (on a
// throwaway copy staged next to the real config) and compares: an identical
// resolution means the managed block drives nothing, so the verification
// fails with the evidence named. Probe failures are reported honestly as
// "not probed" rather than guessed.
func effectivenessCheck(configPath, withoutBlock string, eff effectiveSSH, alias string, timeout time.Duration) verifyCheck {
	check := verifyCheck{Name: "managed-block-effect", Want: "the managed block drives the resolution"}
	probePath, cleanup, serr := stageWithoutBlockCopy(configPath, withoutBlock)
	if serr != nil {
		check.Got = fmt.Sprintf("not probed (%v)", serr)
		check.OK = true
		return check
	}
	defer cleanup()
	out2, perr := runSSHGViaSeam(probePath, alias, timeout)
	if perr != nil {
		check.Got = fmt.Sprintf("not probed (baseline resolution failed: %v)", perr)
		check.OK = true
		return check
	}
	if reflect.DeepEqual(eff, parseSSHGOutput(out2)) {
		check.Got = "identical resolution WITHOUT the block — absent, fully shadowed by an earlier block, or all values are ssh defaults"
		check.OK = false
		return check
	}
	check.Got = "the block changes the resolution (re-resolved without it to confirm)"
	check.OK = true
	return check
}

// stageWithoutBlockCopy writes content to a 0600 throwaway file in the
// config's own directory (the same directory keeps relative Include paths
// resolving identically) and returns its path plus a cleanup func.
func stageWithoutBlockCopy(configPath, content string) (string, func(), error) {
	dir := filepath.Dir(configPath)
	tmp, err := os.CreateTemp(dir, ".bunker-verify-*")
	if err != nil {
		return "", nil, fmt.Errorf("stage without-block copy: %w", err)
	}
	path := tmp.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", nil, fmt.Errorf("chmod %s: %w", path, err)
	}
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", nil, fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("close %s: %w", path, err)
	}
	return path, cleanup, nil
}

// sshHostCheckingOn reports whether an effective StrictHostKeyChecking value
// still verifies host keys. Unknown values fail closed.
func sshHostCheckingOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "accept-new", "yes", "true", "ask":
		return true
	default:
		return false
	}
}

// identityResult reports one generated identity.
type identityResult struct {
	PublicKey   string // "ssh-ed25519 AAAA... comment"
	Fingerprint string // SHA256:...
	PrivateKey  string
}

// sshKeygenSeam is the identity-generation seam (stubbed in unit tests).
var sshKeygenSeam = func(args []string) (string, error) {
	return runBounded("ssh-keygen", args, execTimeout)
}

// generateIdentity creates a new ed25519 keypair at path via the real
// ssh-keygen. It refuses to overwrite anything — key lifecycle operations
// must never destroy an existing identity as a side effect — and a FAILED
// generation leaves no orphaned key files behind: whatever ssh-keygen wrote
// before failing (a truncated private key, an unreported keypair) is removed,
// because the caller never received a public key to install and leftover
// files would block every retry with "already exists". Only files this call
// created are ever removed: the pre-check guarantees nothing pre-existed, so
// an existing key is never touched.
func generateIdentity(path, comment string) (identityResult, error) {
	for _, p := range []string{path, path + ".pub"} {
		if _, err := os.Stat(p); err == nil {
			return identityResult{}, fmt.Errorf("refusing to generate identity: %s already exists (key lifecycle never overwrites; remove it explicitly first)", p)
		}
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return identityResult{}, fmt.Errorf("create %s: %w", dir, err)
		}
	}
	res, err := generateIdentityOnce(path, comment)
	if err != nil {
		if cleanupErr := removeOrphanedIdentityFiles(path); cleanupErr != nil {
			return identityResult{}, fmt.Errorf("%v; additionally the orphaned key files could not be removed (%v) — remove %s and %s.pub manually before retrying", err, cleanupErr, path, path)
		}
		return identityResult{}, err
	}
	return res, nil
}

// generateIdentityOnce runs the keygen seam and reads back the generated
// identity; every error return after the seam ran must be treated by the
// caller as "files may exist on disk now".
func generateIdentityOnce(path, comment string) (identityResult, error) {
	if _, err := sshKeygenSeam([]string{"-t", "ed25519", "-f", path, "-N", "", "-C", comment}); err != nil {
		return identityResult{}, fmt.Errorf("ssh-keygen: %w", err)
	}
	pub, err := os.ReadFile(path + ".pub")
	if err != nil {
		return identityResult{}, fmt.Errorf("read generated public key: %w", err)
	}
	fp, err := keyFingerprint(path)
	if err != nil {
		return identityResult{}, err
	}
	return identityResult{
		PublicKey:   strings.TrimSpace(string(pub)),
		Fingerprint: fp,
		PrivateKey:  path,
	}, nil
}

// removeOrphanedIdentityFiles removes a failed generation's key files. It is
// only ever called after the pre-existing-files check passed, so it can never
// destroy an identity the operator had before the call.
func removeOrphanedIdentityFiles(path string) error {
	var problems []string
	for _, p := range []string{path, path + ".pub"} {
		if rmErr := os.Remove(p); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			problems = append(problems, fmt.Sprintf("%s: %v", p, rmErr))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; "))
}

// keyFingerprint returns the SHA256 fingerprint of a private/public key file
// via `ssh-keygen -lf`.
func keyFingerprint(path string) (string, error) {
	out, err := runBounded("ssh-keygen", []string{"-lf", path}, execTimeout)
	if err != nil {
		return "", fmt.Errorf("fingerprint %s: %w", path, err)
	}
	line := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	fields := strings.Fields(line)
	if len(fields) >= 2 {
		return fields[1], nil
	}
	return line, nil
}

// sshExitError carries a child binary's non-zero exit code without losing
// it to string conversion (ssh-add distinguishes rc 1 = no identities from
// rc 2 = no agent).
type sshExitError struct {
	code int
	msg  string
}

func (e *sshExitError) Error() string { return e.msg }

// runBounded executes name with args under a context timeout, returning
// stdout. A non-zero exit surfaces stderr in the error while keeping the
// exit code as an *sshExitError.
func runBounded(name string, args []string, timeout time.Duration) (string, error) {
	bin, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s binary not found on PATH (install OpenSSH): %w", name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%s timed out after %s", name, timeout)
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = fmt.Sprintf("%s exited with status %d", name, exitErr.ExitCode())
			}
			return "", &sshExitError{code: exitErr.ExitCode(), msg: msg}
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return stdout.String(), nil
}

// normalizeLifetime converts a Go duration string into the plain-seconds form
// `ssh-add -t` accepts, bounded by agentLifetimeCap. Empty input is not valid
// here — the caller defaults before calling.
func normalizeLifetime(in string) (string, error) {
	d, err := time.ParseDuration(in)
	if err != nil {
		return "", fmt.Errorf("invalid --lifetime %q (want a Go duration, e.g. 30m, 4h, 1h30m)", in)
	}
	if d <= 0 {
		return "", fmt.Errorf("--lifetime must be positive, got %q", in)
	}
	if d < time.Second {
		return "", fmt.Errorf("--lifetime %s is below the 1s minimum: ssh-add -t takes whole seconds, and a subsecond duration would truncate to 0, which ssh-agent treats as NO expiry", in)
	}
	if d > agentLifetimeCap {
		return "", fmt.Errorf("--lifetime %s exceeds the %s cap (a key in a running agent is an unattended credential; opt into shorter windows, not longer ones)", d, agentLifetimeCap)
	}
	return strconv.Itoa(int(d.Seconds())), nil
}

// agentListKeys runs `ssh-add -l`. Return codes: 0 = identities listed,
// 1 = agent reachable with no identities, 2 = no agent. The error return is
// non-nil only when the agent is unreachable or the binary is missing.
func agentListKeys() (keys []string, rc int, err error) {
	if os.Getenv("SSH_AUTH_SOCK") == "" {
		return nil, 2, fmt.Errorf("no SSH agent: SSH_AUTH_SOCK is not set — start your desktop agent or run: eval $(ssh-agent)")
	}
	out, err := runBounded("ssh-add", []string{"-l"}, execTimeout)
	if err == nil {
		for _, l := range strings.Split(out, "\n") {
			if strings.TrimSpace(l) != "" {
				keys = append(keys, strings.TrimSpace(l))
			}
		}
		return keys, 0, nil
	}
	var exitErr *sshExitError
	if errors.As(err, &exitErr) {
		if exitErr.code == 1 {
			return nil, 1, nil
		}
		return nil, exitErr.code, fmt.Errorf("no usable SSH agent (SSH_AUTH_SOCK=%s): start one with 'eval $(ssh-agent)' or enable your desktop agent", os.Getenv("SSH_AUTH_SOCK"))
	}
	return nil, 2, err
}

// agentAddIdentity loads path into the running agent with the given lifetime
// (already normalized to seconds via normalizeLifetime).
func agentAddIdentity(keyPath, lifetimeSeconds string) error {
	if os.Getenv("SSH_AUTH_SOCK") == "" {
		return fmt.Errorf("no SSH agent: SSH_AUTH_SOCK is not set — start your desktop agent or run: eval $(ssh-agent); bunker never starts a background agent of its own (an agent you did not start is an agent you forgot about)")
	}
	_, err := runBounded("ssh-add", []string{"-t", lifetimeSeconds, "--", keyPath}, execTimeout)
	if err != nil {
		return fmt.Errorf("ssh-add: %w", err)
	}
	return nil
}

// agentRemoveIdentity unloads path from the running agent (`ssh-add -d`).
func agentRemoveIdentity(keyPath string) error {
	if os.Getenv("SSH_AUTH_SOCK") == "" {
		return fmt.Errorf("no SSH agent: SSH_AUTH_SOCK is not set — nothing to remove")
	}
	_, err := runBounded("ssh-add", []string{"-d", "--", keyPath}, execTimeout)
	if err != nil {
		return fmt.Errorf("ssh-add -d: %w", err)
	}
	return nil
}
