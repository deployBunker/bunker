package cli

// `bunker ssh-config` — the client-local OpenSSH integration lifecycle:
// register Bunker targets (agents or plain hosts) as MANAGED Host blocks in
// the operator's ~/.ssh/config so `ssh <alias>` (and scp/rsync/editors)
// simply work, manage the identities behind them, and drive the ssh-agent
// safely.
//
// Design contracts (each pinned by tests):
//
//   - add/remove/list/verify operate ONLY on bunker-managed marker blocks;
//     every byte outside them is preserved (sshconfig_store.go), and an
//     unmanaged `Host <alias>` block that would shadow the entry is a
//     refusal, never a silent overwrite.
//   - add is idempotent (a byte-identical re-add rewrites nothing) and
//     transactional: the post-write verification runs the REAL `ssh -G`,
//     and a failed verification rolls the file back byte-exactly.
//   - Safe defaults: `StrictHostKeyChecking accept-new` (pin the host key on
//     first use, refuse changes afterwards — never `no`, never
//     UserKnownHostsFile=/dev/null) and `ForwardAgent no` unless the
//     operator passes --forward-agent, which prints an explicit warning:
//     forwarding exposes the agent's keys to the remote host and is not a
//     mechanism for unattended automation.
//   - Honest limits: a passing verification proves CONFIG RESOLUTION only —
//     not reachability, authorization, or host integrity, and accept-new is
//     trust-on-first-use. Nothing here claims confinement or security from
//     the config file alone.
//   - Agent safety: no SSH_AUTH_SOCK means refuse with the remedy (the CLI
//     never spawns a background agent of its own); identities load with a
//     bounded lifetime by default (4h, --no-expiry is explicit opt-out);
//     every add/remove is confirmed by re-reading `ssh-add -l`.
//
// Two source modes for add:
//   - agent mode (--agent <id> [--server S]): resolves user/host from the
//     daemon's GetAgent (same resolution as `bunker ssh`) and defaults the
//     key to ~/.bunker/keys/<agent-id>. Keys come FROM the server, so
//     --generate-key is refused here.
//   - host mode (--host H [--user U] [--port N]): an operator-managed
//     target (e.g. a bunker server host); --generate-key creates a fresh
//     ed25519 identity under <bunker state>/ssh-identities/<alias>.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	v1 "github.com/deployBunker/bunker/proto/bunker/v1"
)

// defaultAgentLifetime is the bounded ssh-agent lifetime applied unless the
// operator asks otherwise.
const defaultAgentLifetime = "4h"

// normalizeSSHHostName strips the `[…]` wrapper ssh COMMAND LINES use for
// IPv6 literals. ssh_config's HostName takes the bare literal (`HostName
// ::1`); a bracketed value verifies fine under `ssh -G` (it echoes the
// brackets) but can never be connected to, so the CLI normalizes instead of
// writing a dead entry. A non-wrapped value passes through unchanged.
func normalizeSSHHostName(host string) string {
	if len(host) >= 3 && strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}

// validateSSHKeyFlagValue refuses --key values that cannot be written as a
// safe ssh_config IdentityFile argument. Unlike HostName/User, a PATH may
// contain spaces or tabs — it is rendered as a quoted ssh_config argument
// (see renderSSHConfigValue, proven against the real ssh binary); quotes,
// backslashes, control characters and leading comment starters cannot be
// expressed safely and are refused. Checked BEFORE the existence probe so
// the operator sees the real rule, not "file does not exist".
func validateSSHKeyFlagValue(path string) error {
	if err := validateSSHIdentityFile(path); err != nil {
		return fmt.Errorf("--key: %w", err)
	}
	return nil
}

func NewSSHConfigCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ssh-config",
		Short: "Manage OpenSSH client config entries, identities and the ssh-agent for Bunker targets",
		Long: `Manage this machine's OpenSSH client integration for Bunker targets.

bunker ssh-config add      Register a managed Host block in ~/.ssh/config so
                           plain ` + "`ssh <alias>`" + ` (scp, rsync, editor remotes) works.
                           Sources: --agent <id> [--server S] resolves the
                           agent via the daemon (key: ~/.bunker/keys/<id>), or
                           --host H [--user U] [--port N] for operator-managed
                           targets. Idempotent: re-running with the same
                           settings rewrites nothing. A pre-existing unmanaged
                           'Host <alias>' block is a refusal — it would shadow
                           the managed entry — never an overwrite.
bunker ssh-config remove   Remove the managed block (and only it), optionally
                           purging the identity the entry pointed at — purging
                           is allowed only for keys inside the bunker state
                           dir.
bunker ssh-config list     List managed entries with key presence, fingerprints
                           and ssh-agent load state (--json for machines).
bunker ssh-config verify   Resolve the alias through the REAL ssh binary
                           (ssh -G) and compare against the managed intent.
bunker ssh-config agent    Load/unload the entry's identity in the RUNNING
                           ssh-agent. Requires SSH_AUTH_SOCK (bunker never
                           starts a background agent of its own). Identities
                           load with a bounded lifetime (default 4h;
                           --no-expiry to opt out explicitly).

Safe defaults, stated plainly:
  - Entries pin the host key on first use (StrictHostKeyChecking
    accept-new) against your real ~/.ssh/known_hosts and never disable
    host-key checking. accept-new is trust-on-first-use: it does not protect
    a compromised FIRST connection.
  - ForwardAgent is off unless --forward-agent is given. Agent forwarding
    hands your loaded agent keys to the remote host (its admin and anything
    running there can use them); it is for interactive convenience only and
    is NOT a mechanism for unattended access.
  - A passing verify proves CONFIG RESOLUTION only — that ssh resolves the
    alias the way the entry says. It does NOT prove reachability,
    authorization, or any property of the remote host, and it is not a
    confinement or security guarantee.`,
	}
	cmd.AddCommand(newSSHConfigAddCommand())
	cmd.AddCommand(newSSHConfigRemoveCommand())
	cmd.AddCommand(newSSHConfigListCommand())
	cmd.AddCommand(newSSHConfigVerifyCommand())
	cmd.AddCommand(newSSHConfigAgentCommand())
	return cmd
}

// sshConfigFlagPath resolves the --file flag to the config path: the flag
// value when set, else ~/.ssh/config.
func sshConfigFlagPath(cmd *cobra.Command) (string, error) {
	if f := cmd.Flags().Lookup("file"); f != nil && f.Changed && strings.TrimSpace(f.Value.String()) != "" {
		return f.Value.String(), nil
	}
	return defaultSSHConfigPath()
}

func newSSHConfigAddCommand() *cobra.Command {
	var (
		serverName   string
		agentID      string
		host         string
		user         string
		port         uint32
		key          string
		generateKey  bool
		forwardAgent bool
		noVerify     bool
	)
	cmd := &cobra.Command{
		Use:   "add <alias>",
		Short: "Add or update a managed Host block in the ssh config (idempotent, non-destructive)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias := args[0]
			if err := validateSSHAlias(alias); err != nil {
				return err
			}
			if (agentID == "") == (host == "") {
				return fmt.Errorf("choose exactly one source: --agent <id> (resolve via the daemon) or --host <host> (explicit target)")
			}
			if port > 65535 {
				return fmt.Errorf("--port %d is out of range (ssh ports are 1-65535)", port)
			}
			if generateKey && agentID != "" {
				return fmt.Errorf("--generate-key is only valid with --host: an agent's SSH key comes from the server (recover it with 'bunker key fetch <agent-id>')")
			}
			if generateKey && key != "" {
				return fmt.Errorf("--generate-key and --key are mutually exclusive")
			}
			confPath, err := sshConfigFlagPath(cmd)
			if err != nil {
				return err
			}
			s, err := openSSHConfigStore(confPath)
			if err != nil {
				return err
			}

			prev, rerr := s.read()
			if rerr != nil {
				return rerr
			}
			var generated *identityResult
			var entry sshConfigEntry
			if agentID != "" {
				entry, err = resolveAgentModeEntry(alias, agentID, serverName, key, port)
				if err != nil {
					return err
				}
			} else {
				entry, generated, err = buildHostModeEntry(alias, host, user, port, key, generateKey)
				if err != nil {
					return err
				}
			}
			entry.ForwardAgent = forwardAgent

			out := cmd.OutOrStdout()
			if warn := s.permWarning(); warn != "" {
				_, _ = fmt.Fprintln(out, warn)
			}
			// Writing THROUGH a symlinked config is never silent: name the
			// link and the file that will actually receive the block.
			if target := s.symlinkTarget(); target != "" {
				_, _ = fmt.Fprintf(out, "note: %s is a symlink to %s — the managed block is written to the target file; the link itself is preserved\n", confPath, target)
			}

			// Conflict check happens on the pre-write content; the store
			// re-checks under the lock, this copy just fails fast.
			if line, conflict := unmanagedShadowsManaged(string(prev), alias); conflict {
				return fmt.Errorf("refusing to add %q: line %d of %s already has an unmanaged 'Host %s' block (it would shadow the managed entry); remove or rename that block yourself, or choose another alias", alias, line, confPath, alias)
			}
			// Capture the alias's pre-add block (if any) for the rollback: a
			// failed verification must undo ONLY our block, never restore a
			// stale full-file snapshot (that would erase concurrent edits).
			prevBlock, hadPrevBlock := managedBlockText(string(prev), alias)

			updated := false
			{
				existing, ferr := s.findEntry(alias)
				updated = ferr == nil && existing != nil
			}
			added, err := s.addEntry(entry)
			if err != nil {
				return err
			}
			if added {
				verb := "written"
				if updated {
					verb = "updated"
				}
				_, _ = fmt.Fprintf(out, "managed entry %s for alias %q -> %s\n", verb, alias, confPath)
			} else {
				_, _ = fmt.Fprintf(out, "managed entry for alias %q unchanged (already identical)\n", alias)
			}
			_, _ = fmt.Fprintf(out, "  hostname: %s  port: %s  user: %s\n", entry.HostName, entry.Port, orDash(entry.User))
			_, _ = fmt.Fprintf(out, "  identity: %s\n", orDash(entry.IdentityFile))

			if generated != nil {
				_, _ = fmt.Fprintf(out, "  generated identity %s (fingerprint %s)\n", generated.PrivateKey, generated.Fingerprint)
				_, _ = fmt.Fprintln(out, "  public key (append it to ~/.ssh/authorized_keys on the target):")
				_, _ = fmt.Fprintln(out, "    "+generated.PublicKey)
			}

			if forwardAgent {
				_, _ = fmt.Fprintln(out, "  WARNING: agent forwarding is ON for this entry. Your loaded ssh-agent keys are exposed to the remote host — its admin and anything executing there can use them while the session lives. Forwarding is for interactive convenience only; it is not a mechanism for unattended access, and bunker does not treat it as safe.")
			}

			if noVerify {
				_, _ = fmt.Fprintln(out, "verification: skipped (--no-verify) — this proves nothing about how ssh resolves the alias")
				return nil
			}
			// Effectiveness baseline: the config content minus OUR block.
			// Reading the CURRENT file (not the pre-add snapshot) keeps the
			// probe exact even when a concurrent writer landed in between.
			without := string(prev)
			if cur, cerr := s.read(); cerr == nil {
				if w, werr := spliceRemoveEntry(string(cur), alias); werr == nil {
					without = w
				}
			}
			res, verr := verifyManagedEntryWithBaseline(confPath, without, true, entry, execTimeout)
			if verr != nil {
				// Could not even ask ssh — roll back our block and fail.
				if added {
					if rerr := s.revertEntry(alias, prevBlock, hadPrevBlock); rerr != nil {
						return fmt.Errorf("verification failed (%v) AND the rollback failed (%v) — remove the block manually: bunker ssh-config remove %s", verr, rerr, alias)
					}
					return fmt.Errorf("verification failed and the write was rolled back: %w", verr)
				}
				return verr
			}
			if !res.AllOK() {
				if added {
					if rerr := s.revertEntry(alias, prevBlock, hadPrevBlock); rerr != nil {
						return fmt.Errorf("%s\nadditionally, the rollback failed (%v) — remove the block manually: bunker ssh-config remove %s", res.FailureText(), rerr, alias)
					}
					return errors.New(res.FailureText() + "\n(the attempted write was rolled back)")
				}
				return errors.New(res.FailureText())
			}
			_, _ = fmt.Fprintln(out, "verified with ssh -G: ssh resolves this alias exactly as the entry intends.")
			_, _ = fmt.Fprintln(out, "  This verifies CONFIG RESOLUTION only — not reachability, authorization, or host integrity; accept-new pins the host key on first use (TOFU).")
			return nil
		},
	}
	cmd.Flags().StringVar(&serverName, "server", "", "Server alias (required unless BUNKER_SESSION_TARGET is set; mutating commands never fall back to the shared active default)")
	cmd.Flags().StringVar(&agentID, "agent", "", "Register this agent (resolve user/host/key via the daemon)")
	cmd.Flags().StringVar(&host, "host", "", "Explicit target host (alternative to --agent); a single token with no whitespace or control characters (written into the ssh config verbatim); IPv6 literals: bare ::1 or [::1] (brackets are normalized away)")
	cmd.Flags().StringVar(&user, "user", "", "SSH user (host mode; default: ssh's own login-name default; a single token, no whitespace)")
	cmd.Flags().Uint32Var(&port, "port", 0, "SSH port (default 22; 1-65535)")
	cmd.Flags().StringVar(&key, "key", "", "Identity file to point the entry at (agent mode default: ~/.bunker/keys/<agent-id>; paths with spaces are fine — written as a quoted ssh_config argument; quotes, backslashes and control characters are refused)")
	cmd.Flags().BoolVar(&generateKey, "generate-key", false, "Host mode only: create a fresh ed25519 identity under the bunker state dir (never overwrites)")
	cmd.Flags().BoolVar(&forwardAgent, "forward-agent", false, "Set ForwardAgent yes (unsafe: exposes your loaded agent keys to the remote host; see help)")
	cmd.Flags().BoolVar(&noVerify, "no-verify", false, "Skip the post-write ssh -G verification (not recommended)")
	cmd.Flags().String("file", "", "Target ssh config file (default ~/.ssh/config)")
	return cmd
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// resolveAgentModeEntry resolves user/host/key for --agent mode using the
// same daemon resolution as `bunker ssh`.
func resolveAgentModeEntry(alias, agentID, serverName, keyFlag string, port uint32) (sshConfigEntry, error) {
	cfg, err := LoadCLIConfig()
	if err != nil {
		return sshConfigEntry{}, fmt.Errorf("load config: %w", err)
	}
	resolved, berr := SessionScopedTarget(serverName, cfg.ActiveServer)
	if berr != nil {
		return sshConfigEntry{}, berr
	}
	entry, ok := cfg.Servers[resolved]
	if !ok {
		return sshConfigEntry{}, fmt.Errorf("server %q not found in config", resolved)
	}
	client := newBunkerdClient(entry)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req := connect.NewRequest(&v1.GetAgentRequest{AgentId: agentID})
	if token := resolveToken(entry); token != "" {
		req.Header().Set("Authorization", "Bearer "+token)
	}
	resp, err := client.GetAgent(ctx, req)
	if err != nil {
		return sshConfigEntry{}, fmt.Errorf("get agent info: %w", err)
	}
	agent := resp.Msg.GetAgent()
	if agent == nil {
		return sshConfigEntry{}, fmt.Errorf("agent %q not found", agentID)
	}
	userAtHost, err := resolveUserAtHost(entry, agent.GetSshfsMount(), "")
	if err != nil {
		return sshConfigEntry{}, fmt.Errorf("resolve agent host: %w", err)
	}
	user, host, _ := strings.Cut(userAtHost, "@")
	host = normalizeSSHHostName(host)

	keyPath := keyFlag
	if keyPath == "" {
		keyPath, err = defaultSSHKeyPath(agentID)
		if err != nil {
			return sshConfigEntry{}, err
		}
	} else if err := validateSSHKeyFlagValue(keyPath); err != nil {
		return sshConfigEntry{}, err
	}
	if _, serr := os.Stat(keyPath); serr != nil {
		return sshConfigEntry{}, fmt.Errorf("SSH key for agent %s not found at %s — recover it with 'bunker key fetch %s', or pass --key", agentID, keyPath, agentID)
	}
	return sshConfigEntry{
		Alias:        alias,
		HostName:     host,
		User:         user,
		Port:         sshConfigPortString(port),
		IdentityFile: keyPath,
		Server:       resolved,
		Agent:        agentID,
	}, nil
}

// buildHostModeEntry assembles the entry for --host mode, generating an
// identity when asked. The identity result (for the printed public key +
// fingerprint) is returned alongside.
func buildHostModeEntry(alias, host, user string, port uint32, key string, generateKey bool) (sshConfigEntry, *identityResult, error) {
	e := sshConfigEntry{
		Alias:    alias,
		HostName: normalizeSSHHostName(host),
		User:     user,
		Port:     sshConfigPortString(port),
	}
	if generateKey {
		stateDir, err := bunkerStateDir()
		if err != nil {
			return e, nil, err
		}
		path := filepath.Join(stateDir, "ssh-identities", alias)
		res, err := generateIdentity(path, "bunker-ssh-config "+alias)
		if err != nil {
			return e, nil, err
		}
		e.IdentityFile = res.PrivateKey
		return e, &res, nil
	}
	if key != "" {
		if err := validateSSHKeyFlagValue(key); err != nil {
			return e, nil, err
		}
		if _, err := os.Stat(key); err != nil {
			return e, nil, fmt.Errorf("--key %s does not exist (create it or drop the flag)", key)
		}
		e.IdentityFile = key
	}
	return e, nil, nil
}

func sshConfigPortString(port uint32) string {
	if port == 0 {
		return "22"
	}
	return fmt.Sprintf("%d", port)
}

func newSSHConfigRemoveCommand() *cobra.Command {
	var purgeKey bool
	cmd := &cobra.Command{
		Use:   "remove <alias>",
		Short: "Remove the managed Host block (unrelated config is preserved; unknown aliases are reported, not fatal)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias := args[0]
			if err := validateSSHAlias(alias); err != nil {
				return err
			}
			confPath, err := sshConfigFlagPath(cmd)
			if err != nil {
				return err
			}
			s, err := openSSHConfigStore(confPath)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if target := s.symlinkTarget(); target != "" {
				_, _ = fmt.Fprintf(out, "note: %s is a symlink to %s — the change is written to the target file; the link itself is preserved\n", confPath, target)
			}

			entry, err := s.findEntry(alias)
			if err != nil {
				return err
			}

			// Fail-closed BEFORE any mutation: a purge outside the bunker
			// state dir is refused outright.
			if purgeKey && entry != nil && entry.IdentityFile != "" {
				if err := ensureManagedIdentityPath(entry.IdentityFile); err != nil {
					return err
				}
			}

			res, err := s.removeEntry(alias)
			if err != nil {
				return err
			}
			switch {
			case res.notManaged:
				_, _ = fmt.Fprintf(out, "no managed ssh-config entry for %q; an unmanaged 'Host %s' block exists in %s and was left untouched\n", alias, alias, confPath)
				return nil
			case !res.removed:
				_, _ = fmt.Fprintf(out, "no managed ssh-config entry for %q in %s\n", alias, confPath)
				return nil
			}
			_, _ = fmt.Fprintf(out, "removed managed entry for %q from %s\n", alias, confPath)
			if len(res.unmanaged) > 0 {
				where := fmt.Sprintf("line %d", res.unmanaged[0])
				if len(res.unmanaged) > 1 {
					where = fmt.Sprintf("lines %v", res.unmanaged)
				}
				if res.managedLine > 0 && res.unmanaged[0] < res.managedLine {
					_, _ = fmt.Fprintf(out, "note: an unmanaged 'Host %s' block at %s of %s also matches this alias — it preceded the managed block, so it was shadowing the managed entry all along; with the block removed it now resolves %q outright\n", alias, where, confPath, alias)
				} else {
					_, _ = fmt.Fprintf(out, "note: an unmanaged 'Host %s' block at %s of %s also matches this alias — it cannot shadow first-obtained-wins values while the managed block stands, and after this removal it now resolves %q\n", alias, where, confPath, alias)
				}
			}

			if !purgeKey || entry == nil || entry.IdentityFile == "" {
				if entry != nil && entry.IdentityFile != "" {
					_, _ = fmt.Fprintf(out, "identity file kept: %s (add --purge-key to delete it)\n", entry.IdentityFile)
				}
				return nil
			}
			key := entry.IdentityFile
			// Credential hygiene BEFORE the delete: both `ssh-keygen -lf`
			// (fingerprint) and `ssh-add -d` (unload) read the key FILE, so
			// deleting first would make unloading impossible and leave the
			// credential usable in the running ssh-agent. Order:
			// fingerprint -> unload -> verify unload -> delete files.
			agentNote := ""
			if os.Getenv("SSH_AUTH_SOCK") != "" {
				fp, ferr := keyFingerprint(key)
				keys, _, lerr := agentListKeys()
				loaded := false
				if lerr == nil && ferr == nil {
					for _, k := range keys {
						if strings.Contains(k, fp) {
							loaded = true
							break
						}
					}
				}
				switch {
				case lerr != nil:
					agentNote = fmt.Sprintf("warning: could not inspect the running ssh-agent (%v); the key may still be loaded — check: ssh-add -l\n", lerr)
				case loaded || ferr != nil: // loaded (or unloadable to tell): try the unload
					if rerr := agentRemoveIdentity(key); rerr != nil {
						agentNote = fmt.Sprintf("warning: the key may still be loaded in your ssh-agent (%v); run: ssh-add -d %s\n", rerr, key)
					} else if ferr == nil {
						stillLoaded := false
						if keys2, _, lerr2 := agentListKeys(); lerr2 == nil {
							for _, k := range keys2 {
								if strings.Contains(k, fp) {
									stillLoaded = true
									break
								}
							}
						}
						if stillLoaded {
							agentNote = fmt.Sprintf("warning: ssh-add -d reported success but %s is STILL listed by ssh-add -l\n", fp)
						} else {
							agentNote = "unloaded the identity from the running ssh-agent\n"
						}
					} else {
						agentNote = "unloaded the identity from the running ssh-agent (fingerprint unavailable for a re-check)\n"
					}
				}
				// Not loaded by fingerprint: nothing to unload, no noise.
			}
			if err := os.Remove(key); err != nil && !os.IsNotExist(err) {
				_, _ = fmt.Fprintf(out, "warning: could not delete identity %s: %v\n", key, err)
				if agentNote != "" {
					_, _ = fmt.Fprint(out, agentNote)
				}
				return nil
			}
			_ = os.Remove(key + ".pub")
			_, _ = fmt.Fprintf(out, "purged identity %s (and its .pub)\n", key)
			if agentNote != "" {
				_, _ = fmt.Fprint(out, agentNote)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&purgeKey, "purge-key", false, "Also delete the identity file the entry pointed at (bunker-state-dir keys only)")
	cmd.Flags().String("file", "", "Target ssh config file (default ~/.ssh/config)")
	return cmd
}

// ensureManagedIdentityPath refuses to purge anything outside the bunker
// state dir: agent keys (keys/) and generated identities (ssh-identities/)
// are ours; arbitrary operator paths are not.
func ensureManagedIdentityPath(path string) error {
	stateDir, err := bunkerStateDir()
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	stateAbs, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(stateAbs, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("refusing --purge-key: %s is outside the bunker state dir (%s); delete it yourself if you no longer need it", path, stateAbs)
	}
	return nil
}

func newSSHConfigListCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List managed ssh-config entries (fingerprints, agent load state)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			confPath, err := sshConfigFlagPath(cmd)
			if err != nil {
				return err
			}
			s, err := openSSHConfigStore(confPath)
			if err != nil {
				return err
			}
			entries, err := s.entries()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(entries) == 0 {
				_, _ = fmt.Fprintf(out, "no managed ssh-config entries in %s\n", confPath)
				return nil
			}

			loaded := map[string]bool{} // fingerprint -> loaded
			if os.Getenv("SSH_AUTH_SOCK") != "" {
				if keys, _, lerr := agentListKeys(); lerr == nil {
					for _, k := range keys {
						fields := strings.Fields(k)
						if len(fields) >= 2 {
							loaded[fields[1]] = true
						}
					}
				}
			}

			type row struct {
				Alias        string `json:"alias"`
				HostName     string `json:"hostname"`
				User         string `json:"user"`
				Port         string `json:"port"`
				IdentityFile string `json:"identity_file"`
				KeyPresent   bool   `json:"key_present"`
				Fingerprint  string `json:"fingerprint,omitempty"`
				AgentLoaded  bool   `json:"agent_loaded"`
				ForwardAgent bool   `json:"forward_agent"`
				Server       string `json:"server,omitempty"`
				Agent        string `json:"agent,omitempty"`
			}
			rows := make([]row, 0, len(entries))
			for _, e := range entries {
				r := row{
					Alias: e.Alias, HostName: e.HostName, User: e.User, Port: e.Port,
					IdentityFile: e.IdentityFile, ForwardAgent: e.ForwardAgent,
					Server: e.Server, Agent: e.Agent,
				}
				if e.IdentityFile != "" {
					if _, err := os.Stat(e.IdentityFile); err == nil {
						r.KeyPresent = true
						if fp, ferr := keyFingerprint(e.IdentityFile); ferr == nil {
							r.Fingerprint = fp
							r.AgentLoaded = loaded[fp]
						}
					}
				}
				rows = append(rows, r)
			}

			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(rows)
			}
			_, _ = fmt.Fprintf(out, "%-28s %-24s %-16s %-6s %-9s %-28s %-6s %s\n", "ALIAS", "HOSTNAME", "USER", "PORT", "KEY", "FINGERPRINT", "AGENT", "FORWARD")
			for _, r := range rows {
				keyState := "missing"
				fp := "-"
				if r.KeyPresent {
					keyState = "present"
					if r.Fingerprint != "" {
						fp = r.Fingerprint
					}
				}
				agentState := "-"
				if r.KeyPresent {
					agentState = "no"
					if r.AgentLoaded {
						agentState = "LOADED"
					}
				}
				fwd := "no"
				if r.ForwardAgent {
					fwd = "YES"
				}
				_, _ = fmt.Fprintf(out, "%-28s %-24s %-16s %-6s %-9s %-28s %-6s %s\n", r.Alias, r.HostName, orDash(r.User), r.Port, keyState, fp, agentState, fwd)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Emit machine-readable JSON")
	cmd.Flags().String("file", "", "Target ssh config file (default ~/.ssh/config)")
	return cmd
}

func newSSHConfigVerifyCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "verify <alias>",
		Short: "Resolve the alias through the real ssh binary and compare against the managed entry",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias := args[0]
			confPath, err := sshConfigFlagPath(cmd)
			if err != nil {
				return err
			}
			s, err := openSSHConfigStore(confPath)
			if err != nil {
				return err
			}
			entry, err := s.findEntry(alias)
			if err != nil {
				return err
			}
			if entry == nil {
				return fmt.Errorf("no managed ssh-config entry for %q in %s", alias, confPath)
			}
			// Effectiveness baseline: resolve once WITHOUT this alias's block.
			current, rerr := s.read()
			if rerr != nil {
				return rerr
			}
			without, werr := spliceRemoveEntry(string(current), alias)
			res, err := verifyManagedEntryWithBaseline(confPath, without, werr == nil, *entry, execTimeout)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for _, c := range res.Checks {
				_, _ = fmt.Fprintln(out, c.String())
			}
			if !res.AllOK() {
				return errors.New(res.FailureText())
			}
			_, _ = fmt.Fprintln(out, "verified with ssh -G: config resolution only — not reachability, authorization, or host integrity; accept-new pins the host key on first use (TOFU).")
			return nil
		},
	}
	cmd.Flags().String("file", "", "Target ssh config file (default ~/.ssh/config)")
	return cmd
}

func newSSHConfigAgentCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Load/unload a managed entry's identity in the running ssh-agent (bounded lifetimes by default)",
		Long: `Drive the RUNNING ssh-agent for managed entries.

agent add <alias>     Load the entry's identity with a bounded lifetime
                      (default 4h; --lifetime DURATION or --no-expiry to
                      opt out explicitly). A key in your agent is usable by
                      anything that can reach the agent socket; the bound
                      limits how long that window stays open. The add is
                      verified by re-reading ssh-add -l.
agent list            List loaded identities and annotate managed aliases.
agent remove <alias>  Unload the entry's identity and verify it is gone.

bunker never starts a background ssh-agent of its own: an agent you did not
start is an agent you forget about. Without SSH_AUTH_SOCK these verbs
refuse with the remedy instead.`,
	}
	cmd.AddCommand(newSSHConfigAgentAddCommand())
	cmd.AddCommand(newSSHConfigAgentListCommand())
	cmd.AddCommand(newSSHConfigAgentRemoveCommand())
	return cmd
}

func newSSHConfigAgentAddCommand() *cobra.Command {
	var lifetime string
	var noExpiry bool
	cmd := &cobra.Command{
		Use:   "add <alias>",
		Short: "Load the managed entry's identity into the running ssh-agent (default lifetime 4h)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias := args[0]
			if noExpiry && lifetime != "" {
				return fmt.Errorf("--lifetime and --no-expiry are mutually exclusive")
			}
			if lifetime == "" {
				lifetime = defaultAgentLifetime
			}
			secs := lifetime
			if !noExpiry {
				var err error
				if secs, err = normalizeLifetime(lifetime); err != nil {
					return err
				}
			}
			confPath, err := sshConfigFlagPath(cmd)
			if err != nil {
				return err
			}
			s, err := openSSHConfigStore(confPath)
			if err != nil {
				return err
			}
			entry, err := s.findEntry(alias)
			if err != nil {
				return err
			}
			if entry == nil {
				return fmt.Errorf("no managed ssh-config entry for %q in %s", alias, confPath)
			}
			if entry.IdentityFile == "" {
				return fmt.Errorf("entry %q has no identity file to load", alias)
			}
			if err := requireAgentSocket(); err != nil {
				return err
			}
			if _, err := os.Stat(entry.IdentityFile); err != nil {
				return fmt.Errorf("identity file %s is missing", entry.IdentityFile)
			}
			fp, err := keyFingerprint(entry.IdentityFile)
			if err != nil {
				return err
			}
			if err := agentAddIdentity(entry.IdentityFile, secs); err != nil {
				return err
			}
			// Confirm by re-reading the agent: "ran ssh-add" is not "loaded".
			keys, _, lerr := agentListKeys()
			loaded := false
			if lerr == nil {
				for _, k := range keys {
					if strings.Contains(k, fp) {
						loaded = true
						break
					}
				}
			}
			out := cmd.OutOrStdout()
			if !loaded {
				return fmt.Errorf("ssh-add did not report an error, but %s is NOT listed by ssh-add -l — refusing to claim the key is loaded", fp)
			}
			if noExpiry {
				_, _ = fmt.Fprintf(out, "loaded %s into the running ssh-agent (verified via ssh-add -l)\n", fp)
				_, _ = fmt.Fprintf(out, "  lifetime: NO EXPIRY (explicitly requested) — the key stays usable until the agent exits; treat this as a standing credential\n")
			} else {
				d, _ := time.ParseDuration(lifetime)
				_, _ = fmt.Fprintf(out, "loaded %s into the running ssh-agent (verified via ssh-add -l)\n", fp)
				_, _ = fmt.Fprintf(out, "  lifetime: %s (expires automatically; re-run this command to refresh)\n", orDuration(d, lifetime))
			}
			_, _ = fmt.Fprintln(out, "  anything that can reach your agent socket can now use this key until it expires")
			return nil
		},
	}
	cmd.Flags().StringVar(&lifetime, "lifetime", "", "Agent lifetime as a Go duration (default 4h, capped at 168h)")
	cmd.Flags().BoolVar(&noExpiry, "no-expiry", false, "Load WITHOUT a lifetime bound (explicit opt-out; discouraged)")
	cmd.Flags().String("file", "", "Target ssh config file (default ~/.ssh/config)")
	return cmd
}

func orDuration(d time.Duration, fallback string) string {
	if d > 0 {
		return d.String()
	}
	return fallback
}

func newSSHConfigAgentListCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List loaded ssh-agent identities, annotated with managed aliases",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			keys, rc, err := agentListKeys()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if rc == 1 || len(keys) == 0 {
				_, _ = fmt.Fprintln(out, "the running ssh-agent has no loaded identities")
				return nil
			}
			// Annotate managed aliases by fingerprint match (best effort).
			byFp := map[string]string{}
			if confPath, cerr := sshConfigFlagPath(cmd); cerr == nil {
				if s, cerr := openSSHConfigStore(confPath); cerr == nil {
					if entries, cerr := s.entries(); cerr == nil {
						for _, e := range entries {
							if e.IdentityFile == "" {
								continue
							}
							if fp, ferr := keyFingerprint(e.IdentityFile); ferr == nil {
								byFp[fp] = e.Alias
							}
						}
					}
				}
			}
			_, _ = fmt.Fprintln(out, "fingerprint                                          type      comment                managed alias")
			for _, k := range keys {
				fields := strings.Fields(k)
				for len(fields) < 3 {
					fields = append(fields, "-")
				}
				alias := "-"
				if a, ok := byFp[fields[1]]; ok {
					alias = a
				}
				_, _ = fmt.Fprintf(out, "%-52s %-9s %-22s %s\n", fields[1], keyTypeOf(k), fields[2], alias)
			}
			return nil
		},
	}
	cmd.Flags().String("file", "", "Target ssh config file (default ~/.ssh/config)")
	return cmd
}

// keyTypeOf extracts the trailing "(ED25519)" key type from an ssh-add -l
// row, if present.
func keyTypeOf(line string) string {
	if i := strings.LastIndex(line, "("); i >= 0 && strings.HasSuffix(line, ")") {
		return strings.Trim(line[i:], "()")
	}
	return "-"
}

func newSSHConfigAgentRemoveCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove <alias>",
		Short: "Unload the managed entry's identity from the running ssh-agent (verified)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			alias := args[0]
			confPath, err := sshConfigFlagPath(cmd)
			if err != nil {
				return err
			}
			s, err := openSSHConfigStore(confPath)
			if err != nil {
				return err
			}
			entry, err := s.findEntry(alias)
			if err != nil {
				return err
			}
			if entry == nil {
				return fmt.Errorf("no managed ssh-config entry for %q in %s", alias, confPath)
			}
			if entry.IdentityFile == "" {
				return fmt.Errorf("entry %q has no identity file", alias)
			}
			if err := requireAgentSocket(); err != nil {
				return err
			}
			fp, err := keyFingerprint(entry.IdentityFile)
			if err != nil {
				return err
			}
			// Already unloaded is a reported outcome, not an error.
			if keys, _, lerr := agentListKeys(); lerr == nil {
				found := false
				for _, k := range keys {
					if strings.Contains(k, fp) {
						found = true
						break
					}
				}
				if !found {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "identity %s (%s) is not loaded in the running ssh-agent\n", fp, entry.IdentityFile)
					return nil
				}
			}
			if err := agentRemoveIdentity(entry.IdentityFile); err != nil {
				return err
			}
			keys, _, lerr := agentListKeys()
			if lerr == nil {
				for _, k := range keys {
					if strings.Contains(k, fp) {
						return fmt.Errorf("ssh-add -d reported success but %s is STILL listed by ssh-add -l", fp)
					}
				}
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "unloaded %s from the running ssh-agent (verified via ssh-add -l)\n", fp)
			return nil
		},
	}
	cmd.Flags().String("file", "", "Target ssh config file (default ~/.ssh/config)")
	return cmd
}

// requireAgentSocket refuses agent verbs when SSH_AUTH_SOCK is unset: bunker
// never starts a background ssh-agent of its own (an agent the operator did
// not start is an agent they forget about), so the remedy is named instead.
func requireAgentSocket() error {
	if os.Getenv("SSH_AUTH_SOCK") == "" {
		return fmt.Errorf("no SSH agent: SSH_AUTH_SOCK is not set — start your desktop agent or run: eval $(ssh-agent); bunker never starts a background agent of its own")
	}
	return nil
}

// permWarning surfaces a group-writable parent directory (allowed, but the
// operator should know).
func (s *sshConfigStore) permWarning() string {
	if s.groupWritableDir() {
		return fmt.Sprintf("note: %s is group-writable — anyone in that group can replace your ssh config; consider chmod go-w on it", filepath.Dir(s.path))
	}
	return ""
}

// managedBlockText returns the exact text of the alias's managed block in
// content, and whether one exists (used to capture the pre-add state for
// revertEntry).
func managedBlockText(content, alias string) (string, bool) {
	parts, err := parseSSHConfigParts(content)
	if err != nil {
		return "", false
	}
	for _, p := range parts {
		if p.managed && p.alias == alias {
			return p.text, true
		}
	}
	return "", false
}

// revertEntry undoes one addEntry: it removes the alias's managed block
// (fresh add) or puts the previous block text back in its place (update).
// Unlike restoring a pre-write snapshot byte-for-byte, this leaves every
// OTHER byte of the file untouched — including edits a concurrent writer
// landed after the caller's snapshot was taken — so a failed-verification
// rollback can never erase someone else's change. When the block is no
// longer present (a concurrent writer already removed it), this is a no-op.
func (s *sshConfigStore) revertEntry(alias string, prevBlock string, hadPrev bool) error {
	return s.mutate(func(content string) (string, error) {
		parts, err := parseSSHConfigParts(content)
		if err != nil {
			return "", err
		}
		found := false
		var b strings.Builder
		for _, p := range parts {
			if p.managed && p.alias == alias {
				found = true
				if hadPrev {
					b.WriteString(prevBlock)
				}
				continue
			}
			b.WriteString(p.text)
		}
		if !found {
			return content, nil // nothing of ours to revert
		}
		return b.String(), nil
	})
}
