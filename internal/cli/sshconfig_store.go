package cli

// The bunker-managed OpenSSH config store: everything `bunker ssh-config`
// needs to add/remove/list Host blocks in the operator's ~/.ssh/config
// without ever touching bytes it does not own.
//
// Managed blocks live between exact marker lines:
//
//	# BEGIN bunker-managed <alias>
//	Host <alias>
//	    ...
//	# END bunker-managed <alias>
//
// Contract (each point pinned by sshconfig_store_test.go):
//
//   - Byte-exact preservation: parsing splits on "\n" and re-joins, so any
//     content outside a managed block — comments, other Host blocks, CRLF
//     endings, indentation — survives every operation unchanged. An add that
//     would not change the file does not rewrite it at all (true idempotence:
//     the mtime never moves for a no-op).
//   - Only managed blocks mutate. An unmanaged `Host <alias>` line (exact,
//     case-sensitive pattern match — ssh_config(5) semantics) is a conflict
//     and the add refuses: ssh resolves first-obtained-value-wins, so an
//     earlier unmanaged block would silently shadow ours. Wildcards are not
//     refused here; the real `ssh -G` verification is what catches any
//     effective shadowing, whatever its source.
//   - Concurrency: every mutation takes an exclusive flock on
//     <path>.bunker-lock, re-reads the file under the lock, and lands via a
//     temp-file + rename in the same directory. Readers never see a torn
//     file, and concurrent writers cannot lose each other's blocks.
//   - Symlinks are followed only to a REGULAR FILE, and the atomic write
//     lands on the resolved target — the link itself is never replaced (a
//     dotfile-managed config stays one file). A dangling link, link loop,
//     link to a directory/special file, or a link into a world-writable
//     target directory is refused; the CLI prints the resolved target so
//     writing through a link is never silent.
//   - Fail-closed on structure and permissions: an unclosed or mismatched
//     marker pair is an error (never a silent partial rewrite), and a
//     world/group-writable config file or parent directory is refused with
//     the remedy named — ssh itself rejects such files, and silently fixing
//     the operator's permissions would be an unexpected mutation.
//
// Limitations stated honestly (the command help repeats them): this store
// only ever proves what the FILE will resolve to. It does not enforce
// anything on the remote host, and `StrictHostKeyChecking accept-new` pins a
// host key on first use (TOFU) — it is not protection against a compromised
// first connection.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	// sshConfigManagedBegin / sshConfigManagedEnd are the exact marker
	// prefixes. The alias follows after a single space and is validated on
	// parse, so markers stay single-line and unambiguous.
	sshConfigManagedBegin = "# BEGIN bunker-managed "
	sshConfigManagedEnd   = "# END bunker-managed "

	// lockSuffix is appended to the config path for the flock target. The
	// file is created 0600 and intentionally left behind: removing it under a
	// concurrent writer would break the lock.
	lockSuffix = ".bunker-lock"

	// metadataPrefix carries the server/agent provenance inside the block.
	metadataPrefix = "# bunker: "
)

// sshConfigEntry is one managed Host block's intent.
type sshConfigEntry struct {
	Alias        string
	HostName     string
	User         string // "" => no User line (ssh falls back to the login name)
	Port         string // always rendered; add() fills "22"
	IdentityFile string // "" => no IdentityFile / IdentitiesOnly lines
	ForwardAgent bool   // default false; add only sets true on --forward-agent
	Server       string // provenance metadata, "" => "-"
	Agent        string // provenance metadata, "" => "-"
}

// sshConfigPart is one segment of the parsed file: either a managed block
// (with its alias) or a run of unrelated text.
type sshConfigPart struct {
	managed bool
	alias   string
	text    string
}

// splitLines/joinLines are byte-exact: join(split(s, "\n"), "\n") == s for
// every input, including CRLF content and a missing trailing newline.
func splitLines(s string) []string { return strings.Split(s, "\n") }
func joinLines(l []string) string  { return strings.Join(l, "\n") }

// managedMarker returns one marker line for tests and rendering.
func managedMarker(alias string, end bool) string {
	if end {
		return sshConfigManagedEnd + alias + "\n"
	}
	return sshConfigManagedBegin + alias + "\n"
}

// sshAliasRe defines the accepted alias form: no whitespace, no ssh pattern
// metacharacters (*?!), no path/quote hazards, 1..128 chars. The alias lands
// in marker lines, in `Host` patterns, and in generated identity file names —
// all of which must stay unambiguous.
var sshAliasRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func validateSSHAlias(alias string) error {
	if !sshAliasRe.MatchString(alias) {
		return fmt.Errorf("invalid ssh-config alias %q (want: starts with a letter or digit; only letters, digits, '.', '_', '-' allowed; no whitespace or ssh pattern characters; max 128 chars)", alias)
	}
	return nil
}

// validateSSHConfigEntry refuses an entry whose rendered values could
// corrupt the config file or smuggle ssh-config directives into the managed
// block. HostName, User and IdentityFile are written inline as
// `keyword value` lines: a whitespace or control character in any of them
// either makes ssh reject the whole file (`garbage at end of line` is a
// FATAL config error — every subsequent ssh run fails) or ends the line
// early so the remainder becomes directives, e.g. `StrictHostKeyChecking
// no` injected ahead of the block's own safe default would silently win
// (first obtained value wins in ssh_config(5)). The provenance metadata
// (Server / Agent) lands on the block's `# bunker: ...` COMMENT line, where
// a newline would end the comment early and smuggle live directives ahead
// of the safe defaults — the same rule applies (see
// validateSSHMetadataValue). The store refuses such values outright,
// whatever flag or daemon response produced them.
func validateSSHConfigEntry(e sshConfigEntry) error {
	if err := validateSSHAlias(e.Alias); err != nil {
		return err
	}
	if e.HostName == "" {
		return errors.New("managed entry needs a HostName (nothing to resolve)")
	}
	if err := validateSSHTokenValue("HostName", e.HostName); err != nil {
		return err
	}
	if e.User != "" {
		if err := validateSSHTokenValue("User", e.User); err != nil {
			return err
		}
	}
	if e.IdentityFile != "" {
		if err := validateSSHIdentityFile(e.IdentityFile); err != nil {
			return err
		}
	}
	port, perr := strconv.Atoi(e.Port)
	if perr != nil || port < 1 || port > 65535 {
		return fmt.Errorf("invalid Port %q (want 1-65535)", e.Port)
	}
	if err := validateSSHMetadataValue("Server", e.Server); err != nil {
		return err
	}
	if err := validateSSHMetadataValue("Agent", e.Agent); err != nil {
		return err
	}
	return nil
}

// validateSSHTokenValue requires one printable, whitespace-free token that
// does not START with a ssh_config comment starter: the value lands verbatim
// on a single config line and must not be able to end that line early or
// start a directive of its own. A leading '#' is worse than cosmetic — ssh
// reads the rest of the line as a comment, so HostName loses its argument
// and the WHOLE config file dies with "Missing argument" (fatal for every
// alias, not just this entry; measured on OpenSSH 10.2). Leading ';' is
// refused alongside it (a comment starter on other ssh versions); a '#'
// or ';' MID-token is inert (parsed as part of the value) and stays legal.
func validateSSHTokenValue(field, value string) error {
	if value == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	if len(value) > 255 {
		return fmt.Errorf("%s is too long (%d bytes, max 255)", field, len(value))
	}
	if c := value[0]; c == '#' || c == ';' {
		return fmt.Errorf("%s %q must not start with %q — a ssh_config comment starter at the start of a token makes ssh drop the value and fail the whole config file with \"Missing argument\"", field, value, string(c))
	}
	for _, r := range value {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("%s %q must be a single token with no whitespace or control characters (it is written into the ssh config verbatim; a space or newline would corrupt the file or smuggle in extra directives)", field, value)
		}
	}
	return nil
}

// validateSSHMetadataValue is the provenance rule for the entry's Server and
// Agent metadata. The values are rendered verbatim onto the managed block's
// single `# bunker: server=<server> agent=<agent>` COMMENT line: a newline
// (or any other control character) would END that comment early and smuggle
// live ssh_config directives AHEAD of the block's safe defaults — e.g.
// `UserKnownHostsFile /dev/null` would TOFU-nullify the entry and still
// verify green, because verification inspects only the resolution keys.
// Whitespace is refused too, so the values also survive the parse-back
// round trip (fields are split on whitespace) that keeps re-adds
// byte-identical. Empty stays legal: it renders as the "-" placeholder.
func validateSSHMetadataValue(field, value string) error {
	if value == "" {
		return nil
	}
	if len(value) > 255 {
		return fmt.Errorf("%s metadata is too long (%d bytes, max 255)", field, len(value))
	}
	for _, r := range value {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("%s metadata %q must be a single token with no whitespace or control characters (it is written verbatim into the managed block's provenance comment; a newline or space would end the comment early and smuggle live ssh directives ahead of the block's safe defaults)", field, value)
		}
	}
	return nil
}

// validateSSHIdentityFile is the IdentityFile-safe rule. Unlike HostName and
// User (which must be single tokens), a PATH may legitimately contain spaces
// or tabs — ssh_config(5) quoted arguments express those safely, and
// renderSSHConfigValue quotes any value that needs it (verified against the
// real ssh binary). What quoting cannot express is refused: control
// characters (a newline would still end the config line inside quotes), an
// embedded double quote or backslash (whose escape handling inside quoted
// arguments is not portable to rely on for a credential path), a leading
// ssh_config comment starter, and anything over 255 bytes.
func validateSSHIdentityFile(path string) error {
	if path == "" {
		return errors.New("IdentityFile must not be empty")
	}
	if len(path) > 255 {
		return fmt.Errorf("IdentityFile is too long (%d bytes, max 255)", len(path))
	}
	if c := path[0]; c == '#' || c == ';' {
		return fmt.Errorf("IdentityFile %q must not start with %q — a ssh_config comment starter makes ssh drop the value and fail the whole config file", path, string(c))
	}
	for _, r := range path {
		switch {
		case r == '"' || r == '\\':
			return fmt.Errorf("IdentityFile %q must not contain %q (a double quote or backslash cannot be written into a ssh config argument safely; rename the key file instead)", path, string(r))
		case r != '	' && r < ' ', r == 0x7f:
			return fmt.Errorf("IdentityFile %q must not contain control characters (a newline would corrupt the ssh config even inside quotes)", path)
		}
	}
	return nil
}

// renderSSHConfigValue renders a value as one ssh_config argument: plain
// when it is a single token, otherwise a double-quoted argument —
// ssh_config(5) lets a quoted argument contain spaces, and OpenSSH honors
// `\"` and `\\` escapes inside one (verified against the real binary). The
// round trip is closed by unquoteSSHValue when the block is parsed back.
func renderSSHConfigValue(value string) string {
	if !strings.ContainsAny(value, " 	") {
		return value
	}
	const bs = byte(92) // backslash
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == '"' || c == bs {
			b.WriteByte(bs)
		}
		b.WriteByte(c)
	}
	return `"` + b.String() + `"`
}

// unquoteSSHValue strips ssh_config quoted-argument syntax: a value wrapped
// in double quotes loses its quotes and its `\"` / `\\` escapes; unquoted
// values pass through unchanged.
func unquoteSSHValue(value string) string {
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return value
	}
	inner := value[1 : len(value)-1]
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			i++
		}
		b.WriteByte(inner[i])
	}
	return b.String()
}

// parseSSHConfigParts splits content into managed/unmanaged segments. It is a
// structural scanner only: it never interprets unmanaged lines.
func parseSSHConfigParts(content string) ([]sshConfigPart, error) {
	var parts []sshConfigPart
	var text strings.Builder
	open := -1 // index into parts of the currently open managed block
	lines := splitLines(content)
	for i, line := range lines {
		if open < 0 {
			if alias, ok := cutManagedMarker(line, sshConfigManagedBegin); ok {
				if err := validateSSHAlias(alias); err != nil {
					return nil, fmt.Errorf("line %d: malformed managed marker: %w", i+1, err)
				}
				parts = append(parts, sshConfigPart{managed: false, text: text.String()})
				text.Reset()
				parts = append(parts, sshConfigPart{managed: true, alias: alias, text: line})
				open = len(parts) - 1
				continue
			}
			if _, ok := cutManagedMarker(line, sshConfigManagedEnd); ok {
				return nil, fmt.Errorf("line %d: END marker without a matching BEGIN", i+1)
			}
			text.WriteString(line)
			if i < len(lines)-1 {
				text.WriteString("\n")
			}
			continue
		}
		// Inside an open managed block.
		parts[open].text += "\n" + line
		if alias, ok := cutManagedMarker(line, sshConfigManagedEnd); ok {
			if alias != parts[open].alias {
				return nil, fmt.Errorf("line %d: END marker for %q mismatches its BEGIN marker for %q", i+1, alias, parts[open].alias)
			}
			// The newline that terminated the END line belongs to the block
			// whenever another line follows (a missing trailing newline at
			// EOF is the only case where it does not). Dropping it would make
			// the next append merge onto the END marker.
			if i < len(lines)-1 {
				parts[open].text += "\n"
			}
			open = -1
		}
	}
	if open >= 0 {
		return nil, fmt.Errorf("managed block %q (starting line %d) is never closed: add the matching %s%s line, or remove the whole block manually before running bunker ssh-config again",
			parts[open].alias,
			1+strings.Count(joinLines(lines[:indexOfManagedStart(lines, parts[open])]), "\n"),
			sshConfigManagedEnd, parts[open].alias)
	}
	parts = append(parts, sshConfigPart{managed: false, text: text.String()})
	return parts, nil
}

// cutManagedMarker recognizes one marker line and returns the alias after the
// prefix (whitespace-trimmed). Anything else after the alias is malformed and
// reported via validateSSHAlias by the caller.
func cutManagedMarker(line, prefix string) (string, bool) {
	rest, ok := strings.CutPrefix(line, prefix)
	if !ok {
		return "", false
	}
	return strings.TrimSpace(rest), true
}

// indexOfManagedStart finds the 0-based line index where a managed part began
// (used only for error messages).
func indexOfManagedStart(lines []string, part sshConfigPart) int {
	want := sshConfigManagedBegin + part.alias
	for i, line := range lines {
		if strings.HasPrefix(line, want) {
			return i
		}
	}
	return 0
}

// renderManagedBlock returns the exact bytes of one managed block, trailing
// newline included.
func renderManagedBlock(e sshConfigEntry) string {
	var b strings.Builder
	b.WriteString(managedMarker(e.Alias, false))
	b.WriteString("Host " + e.Alias + "\n")
	b.WriteString("    # managed by 'bunker ssh-config add' — do not edit between the markers\n")
	server, agent := e.Server, e.Agent
	if server == "" {
		server = "-"
	}
	if agent == "" {
		agent = "-"
	}
	b.WriteString("    " + metadataPrefix + "server=" + server + " agent=" + agent + "\n")
	b.WriteString("    HostName " + e.HostName + "\n")
	if e.User != "" {
		b.WriteString("    User " + e.User + "\n")
	}
	b.WriteString("    Port " + e.Port + "\n")
	if e.IdentityFile != "" {
		// A path with spaces is legal — it lands as a QUOTED ssh_config
		// argument (ssh_config(5)); validateSSHIdentityFile has already
		// refused everything quoting cannot express.
		b.WriteString("    IdentityFile " + renderSSHConfigValue(e.IdentityFile) + "\n")
		b.WriteString("    IdentitiesOnly yes\n")
	}
	// Safe defaults, stated in the help: pin the host key on first use and
	// refuse changes afterwards (never `no`), and never forward the agent
	// unless the operator asked for it with --forward-agent.
	b.WriteString("    StrictHostKeyChecking accept-new\n")
	if e.ForwardAgent {
		b.WriteString("    ForwardAgent yes\n")
	} else {
		b.WriteString("    ForwardAgent no\n")
	}
	b.WriteString("    ConnectTimeout 10\n")
	b.WriteString(managedMarker(e.Alias, true))
	return b.String()
}

// parseManagedBlock reads one managed block's text back into an entry
// (list/verify/agent verbs). Keywords are matched case-insensitively per
// ssh_config(5).
func parseManagedBlock(text string) (sshConfigEntry, error) {
	var e sshConfigEntry
	var sawHost bool
	for _, line := range splitLines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			if meta, ok := strings.CutPrefix(line, metadataPrefix); ok {
				for _, f := range strings.Fields(meta) {
					if v, ok := strings.CutPrefix(f, "server="); ok {
						e.Server = v
					}
					if v, ok := strings.CutPrefix(f, "agent="); ok {
						e.Agent = v
					}
				}
			}
			continue
		}
		key, value, _ := strings.Cut(line, " ")
		value = unquoteSSHValue(strings.TrimSpace(value))
		switch strings.ToLower(key) {
		case "host":
			e.Alias = firstExactPattern(value)
			sawHost = true
		case "hostname":
			e.HostName = value
		case "user":
			e.User = value
		case "port":
			e.Port = value
		case "identityfile":
			e.IdentityFile = value
		case "forwardagent":
			e.ForwardAgent = strings.EqualFold(strings.TrimSpace(value), "yes")
		}
	}
	if !sawHost || e.Alias == "" || e.HostName == "" {
		return e, fmt.Errorf("managed block does not contain a usable Host/HostName pair")
	}
	return e, nil
}

// firstExactPattern returns the first whitespace-separated Host pattern —
// bunker blocks always carry exactly one.
func firstExactPattern(value string) string {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// scanHostAliasLines walks the parsed file and reports:
//   - managedLine: the 1-based line of the `Host <alias>` pattern line inside
//     the alias's MANAGED block (0 when the alias is not managed here);
//   - unmanaged: the 1-based lines of UNMANAGED `Host` pattern lines whose
//     pattern list contains alias exactly (case-sensitive, ssh_config(5)
//     semantics).
//
// Line accounting mirrors the original unmanagedHostConflict arithmetic so
// the numbers match the bytes on disk.
func scanHostAliasLines(content, alias string) (managedLine int, unmanaged []int) {
	parts, err := parseSSHConfigParts(content)
	if err != nil {
		// A structurally broken file is reported before this scan runs in
		// every caller; treat it as no-occurrence here.
		return 0, nil
	}
	lineNo := 0
	for _, p := range parts {
		if p.managed {
			if managedLine == 0 {
				for idx, line := range splitLinesManaged(p.text) {
					fields := strings.Fields(line)
					if len(fields) >= 2 && strings.EqualFold(fields[0], "host") && fields[1] == alias {
						managedLine = lineNo + idx + 1
						break
					}
				}
			}
			lineNo += len(splitLinesManaged(p.text))
			continue
		}
		for _, line := range splitLinesManaged(p.text) {
			lineNo++
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			pats, isHost := hostLinePatterns(trimmed)
			if !isHost {
				continue
			}
			for _, pat := range pats {
				if pat == alias {
					unmanaged = append(unmanaged, lineNo)
					break
				}
			}
		}
	}
	return managedLine, unmanaged
}

// hostLinePatterns reports whether a trimmed, non-comment config line is a
// `Host` pattern line and, if so, returns its pattern list. ssh_config(5)
// separates a keyword from its arguments with ANY whitespace (spaces or
// tabs) or an optional '=' sign, optionally glued (`Host=demo`) or spaced
// (`Host = demo`) — the conflict scan must recognize every shape ssh itself
// accepts, or an unmanaged block written that way would be invisible to it
// and shadow the managed block silently. The scan is exact-match on the
// pattern list; wildcards are not a conflict here (the `ssh -G` verification
// is what catches effective shadowing of any shape).
func hostLinePatterns(trimmed string) ([]string, bool) {
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return nil, false
	}
	key := fields[0]
	args := fields[1:]
	if eq := strings.Index(key, "="); eq >= 0 {
		// Glued `Keyword=arg[=arg...]` form: the remainder after the first
		// '=' is the first argument, any further whitespace-separated tokens
		// follow.
		args = append([]string{key[eq+1:]}, args...)
		key = key[:eq]
	}
	if !strings.EqualFold(key, "host") {
		return nil, false
	}
	var pats []string
	for _, a := range args {
		if a != "" && a != "=" { // a spaced `Host = demo` leaves a bare "=" token
			pats = append(pats, a)
		}
	}
	return pats, len(pats) > 0
}

// splitLinesManaged splits a part's text into its PHYSICAL lines: a trailing
// "\n" is a terminator, not an extra line (splitLines would yield a phantom
// empty element for it and inflate every line number after the part).
func splitLinesManaged(text string) []string {
	lines := splitLines(text)
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

// unmanagedHostConflict reports whether an UNMANAGED line hosts an exact
// `Host` pattern equal to alias (case-sensitive, ssh_config(5) semantics),
// and at which 1-based line. Used by the FRESH-ADD path: addEntry appends
// the managed block LAST, so any unmanaged occurrence would precede it and
// shadow it (first obtained value wins).
func unmanagedHostConflict(content string, alias string) (int, bool) {
	if _, unmanaged := scanHostAliasLines(content, alias); len(unmanaged) > 0 {
		return unmanaged[0], true
	}
	return 0, false
}

// unmanagedShadowsManaged is the position-aware conflict test used by add
// and remove: an unmanaged `Host <alias>` line only shadows a managed block
// when it PRECEDES it — ssh_config resolves first-obtained-value-wins, so a
// later twin cannot shadow. When the alias has no managed block yet (a fresh
// add appends last), any unmanaged occurrence would precede the new block
// and shadows. The returned line is the 1-based position of the shadowing
// (or would-shadow) unmanaged block.
func unmanagedShadowsManaged(content, alias string) (int, bool) {
	managedLine, unmanaged := scanHostAliasLines(content, alias)
	if len(unmanaged) == 0 {
		return 0, false
	}
	if managedLine == 0 || unmanaged[0] < managedLine {
		return unmanaged[0], true
	}
	return unmanaged[0], false
}

// spliceAddEntry returns content with e's managed block added or replaced.
// The result is byte-identical to the input outside managed blocks. It
// returns an error for structurally broken input (the parse error wins).
func spliceAddEntry(content string, e sshConfigEntry) (string, error) {
	if err := validateSSHAlias(e.Alias); err != nil {
		return "", err
	}
	parts, err := parseSSHConfigParts(content)
	if err != nil {
		return "", err
	}
	block := renderManagedBlock(e)
	var b strings.Builder
	replaced := false
	for _, p := range parts {
		if p.managed && p.alias == e.Alias {
			if p.text == block {
				return content, nil // byte-identical: true no-op
			}
			b.WriteString(block)
			replaced = true
			continue
		}
		b.WriteString(p.text)
	}
	if !replaced {
		// Append at the end; keep exactly one newline between the operator's
		// last line and our block.
		s := b.String()
		if s != "" && !strings.HasSuffix(s, "\n") {
			s += "\n"
		}
		b.Reset()
		b.WriteString(s)
		b.WriteString(block)
	}
	return b.String(), nil
}

// spliceRemoveEntry returns content with the alias's managed block removed.
// Unrelated bytes are preserved exactly.
func spliceRemoveEntry(content string, alias string) (string, error) {
	parts, err := parseSSHConfigParts(content)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	removed := false
	for _, p := range parts {
		if p.managed && p.alias == alias {
			removed = true
			continue
		}
		b.WriteString(p.text)
	}
	if !removed {
		return "", fmt.Errorf("no managed entry for %q", alias)
	}
	return b.String(), nil
}

// sshConfigStore points at one OpenSSH config file (default ~/.ssh/config,
// or the --file override).
type sshConfigStore struct {
	path string
}

// openSSHConfigStore validates the path's directory and returns the store.
func openSSHConfigStore(path string) (*sshConfigStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("empty ssh config path")
	}
	return &sshConfigStore{path: path}, nil
}

// defaultSSHConfigPath resolves the operator's ~/.ssh/config.
func defaultSSHConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, ".ssh", "config"), nil
}

func (s *sshConfigStore) read() ([]byte, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", s.path, err)
	}
	return data, nil
}

// mutate runs fn under the exclusive lock with a fresh read and lands the
// result atomically. fn receives the current content (nil when the file does
// not exist yet) and returns the new content.
//
// Symlink safety: the write lands on the symlink's RESOLVED target (temp
// file + rename in the target's directory), never on the link itself —
// renaming over a symlink would replace it with a regular file and leave
// dotfile-manager setups with two silently diverging copies of the config.
// The link is followed only to a regular file (see
// resolveSSHConfigWritePath); every other shape is refused.
func (s *sshConfigStore) mutate(fn func(content string) (string, error)) error {
	writePath, err := resolveSSHConfigWritePath(s.path)
	if err != nil {
		return err
	}
	mode, err := checkSSHConfigPerms(writePath)
	if err != nil {
		return err
	}
	// The link's own directory matters too when it differs from the target's:
	// it hosts the lock file, and anyone who can write there can swap the
	// symlink itself to point somewhere else.
	if linkDir := filepath.Dir(s.path); linkDir != filepath.Dir(writePath) {
		if err := refuseWorldWritableDir(linkDir); err != nil {
			return err
		}
	}
	unlock, err := lockSSHConfigFile(s.path + lockSuffix)
	if err != nil {
		return fmt.Errorf("lock %s: %w", s.path+lockSuffix, err)
	}
	defer unlock()

	current, err := readSSHConfigContent(writePath)
	if err != nil {
		return err
	}
	next, err := fn(current)
	if err != nil {
		return err
	}
	if next == current {
		return nil // nothing to write
	}
	return writeAtomic(writePath, []byte(next), mode)
}

// resolveSSHConfigWritePath returns the path a mutation may write to. A
// symlinked config is followed ONLY to a regular file — the safe case, where
// the atomic temp+rename update replaces the target's bytes in place and the
// symlink itself survives (and keeps pointing where the operator's dotfile
// manager put it). Everything else fails closed: a dangling link, a link
// loop, a link to a directory or any special file is refused with the reason
// named, and the link is left exactly as found.
func resolveSSHConfigWritePath(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return path, nil // fresh file: nothing to resolve
		}
		return "", fmt.Errorf("lstat %s: %w", path, err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("%s is a symlink whose target cannot be resolved (%v); fix or remove the link and run bunker ssh-config again", path, err)
	}
	rfi, err := os.Lstat(resolved)
	if err != nil {
		return "", fmt.Errorf("lstat %s (the symlink target of %s): %w", resolved, path, err)
	}
	if !rfi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is a symlink to %s, which is not a regular file (%s); refusing to manage it through the link", path, resolved, rfi.Mode())
	}
	return resolved, nil
}

// symlinkTarget returns the resolved write target when the config is a
// symlink ("" when it is not). The CLI surfaces it so writing THROUGH a
// link is never silent.
func (s *sshConfigStore) symlinkTarget() string {
	resolved, err := resolveSSHConfigWritePath(s.path)
	if err != nil || resolved == s.path {
		return ""
	}
	return resolved
}

// checkSSHConfigPerms refuses to mutate an insecure target and resolves the
// mode any rewrite must preserve. A NEW file lands as 0600. Policy:
//   - the config FILE must not be group/world-writable (OpenSSH itself
//     refuses such a file with "Bad owner or permissions");
//   - the parent directory must not be WORLD-writable (anyone could then
//     replace the file); a group-writable directory is allowed but reported,
//     because shared-group setups legitimately run that way.
//
// path is the RESOLVED write target (a symlinked config is checked at the
// file its link points at — that is the file ssh reads and the file a
// mutation would replace).
func checkSSHConfigPerms(path string) (fs.FileMode, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("create %s: %w", dir, err)
	}
	if err := refuseWorldWritableDir(dir); err != nil {
		return 0, err
	}
	mode := fs.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		if fi.IsDir() {
			return 0, fmt.Errorf("%s is a directory", path)
		}
		mode = fi.Mode().Perm()
		if mode&0o022 != 0 {
			return 0, fmt.Errorf("refusing to manage %s: file is group/world-writable (%v) and ssh itself would ignore it; run: chmod 600 %s", path, mode, path)
		}
	}
	return mode, nil
}

// refuseWorldWritableDir refuses a world-writable directory: anyone could
// then replace the config (or, for a symlinked config, swap the link itself).
func refuseWorldWritableDir(dir string) error {
	di, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("stat %s: %w", dir, err)
	}
	if perm := di.Mode().Perm(); perm&0o002 != 0 {
		return fmt.Errorf("refusing to manage the ssh config: directory %s is world-writable (%v); run: chmod o-w %s", dir, perm, dir)
	}
	return nil
}

// readSSHConfigContent reads the config file's content; a missing file
// yields empty content rather than an error.
func readSSHConfigContent(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return string(data), nil
}

// groupWritableDir reports whether the config's parent directory carries the
// group-write bit (a hygiene note, not a refusal — see checkPerms).
func (s *sshConfigStore) groupWritableDir() bool {
	di, err := os.Stat(filepath.Dir(s.path))
	if err != nil {
		return false
	}
	return di.Mode().Perm()&0o020 != 0
}

// addEntry adds or updates one managed block. added=false means the block was
// already byte-identical (the file was not touched at all). The entry is
// validated BEFORE anything is parsed or written: an unsafe HostName/User/
// Port/IdentityFile is refused with the file untouched (see
// validateSSHConfigEntry for the corruption/injection rationale).
func (s *sshConfigStore) addEntry(e sshConfigEntry) (bool, error) {
	if err := validateSSHConfigEntry(e); err != nil {
		return false, err
	}
	added := false
	err := s.mutate(func(content string) (string, error) {
		// Position-aware: an unmanaged `Host <alias>` line only shadows when
		// it precedes the managed block (fresh adds append last, so any
		// occurrence precedes a NEW block; updates keep the block in place).
		if line, conflict := unmanagedShadowsManaged(content, e.Alias); conflict {
			return "", fmt.Errorf("refusing to add %q: line %d of %s already has an unmanaged 'Host %s' block (it would shadow the managed entry); remove or rename that block yourself, or choose another alias", e.Alias, line, s.path, e.Alias)
		}
		next, err := spliceAddEntry(content, e)
		if err != nil {
			return "", err
		}
		added = next != content
		return next, nil
	})
	return added, err
}

// sshRemoveResult is the outcome of one removeEntry call.
type sshRemoveResult struct {
	removed     bool  // a managed block for the alias was removed
	notManaged  bool  // no managed block; only unmanaged Host lines match
	managedLine int   // 1-based line of the removed block's `Host` line (0 when absent)
	unmanaged   []int // 1-based lines of unmanaged `Host` lines matching the alias
}

// removeEntry removes one managed block. The unmanaged-conflict test is
// POSITION-AWARE: an unmanaged `Host <alias>` line AFTER the managed block
// cannot shadow it (ssh_config resolves first-obtained-value-wins), so it
// never blocks a removal — the caller reports it instead, because once the
// managed block is gone that unmanaged block is what resolves the alias.
func (s *sshConfigStore) removeEntry(alias string) (sshRemoveResult, error) {
	var res sshRemoveResult
	err := s.mutate(func(content string) (string, error) {
		res.managedLine, res.unmanaged = scanHostAliasLines(content, alias)
		next, rerr := spliceRemoveEntry(content, alias)
		if rerr != nil {
			// no managed entry: report, don't fail
			if len(res.unmanaged) > 0 {
				res.notManaged = true
			}
			return content, nil
		}
		res.removed = true
		return next, nil
	})
	return res, err
}

// entries parses every managed block in the file (list verb). A missing file
// yields no entries.
func (s *sshConfigStore) entries() ([]sshConfigEntry, error) {
	data, err := s.read()
	if err != nil {
		return nil, err
	}
	parts, err := parseSSHConfigParts(string(data))
	if err != nil {
		return nil, err
	}
	var out []sshConfigEntry
	for _, p := range parts {
		if !p.managed {
			continue
		}
		e, err := parseManagedBlock(p.text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.path, err)
		}
		out = append(out, e)
	}
	return out, nil
}

// findEntry returns the managed entry for alias, or nil when absent.
func (s *sshConfigStore) findEntry(alias string) (*sshConfigEntry, error) {
	all, err := s.entries()
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Alias == alias {
			return &all[i], nil
		}
	}
	return nil, nil
}

// writeAtomic lands content via a temp file + rename in the target's
// directory, preserving mode.
func writeAtomic(path string, content []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".sshconfig-*")
	if err != nil {
		return fmt.Errorf("stage write of %s: %w", path, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op after a successful rename
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return fmt.Errorf("chmod %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", tmpName, path, err)
	}
	return nil
}
