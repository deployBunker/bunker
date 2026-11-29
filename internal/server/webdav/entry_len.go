package webdav

// PERF-025: the snapshot op's X-Bunker-Max-Bytes budget used to measure every
// entry with a throwaway json.Marshal — a second full encode of each entry
// that the envelope marshal then repeated for real. The helpers here compute
// an entry's encoded length arithmetically and DECLINE (ok=false) the moment
// exactness is not provable, so the caller falls back to json.Marshal and the
// booked byte count stays identical to the shipped accounting on every input.

// needsJSONEscape reports whether encoding/json's default encoder (HTML
// escaping ON) would rewrite s, which is what makes an arithmetic length
// wrong. Anything non-ASCII is treated as escaping-risk so the fallback stays
// exact: the encoder passes valid multi-byte runes through untouched, but it
// rewrites invalid UTF-8 bytes to U+FFFD, and distinguishing the two
// byte-by-byte is exactly the work this fast path exists to avoid.
func needsJSONEscape(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' || c >= 0x80 {
			return true
		}
	}
	return false
}

// protoIntLen is the decimal digit count json.Marshal produces for v; a
// negative value adds the one-byte sign.
func protoIntLen(v int64) int {
	if v == 0 {
		return 1
	}
	n := 0
	if v < 0 {
		n++
		v = -v
	}
	for v > 0 {
		n++
		v /= 10
	}
	return n
}

// protoEncodedLen is the exact length json.Marshal would produce for e, or
// ok=false when any field needs escaping and the caller must marshal instead.
// The field list and order mirror snapshotEntry's json tags (path, type,
// size, mtime_unix_ms, mode, hash?, link_target?); TestProtoEncodedLenIsExact
// pins the arithmetic against the real encoder byte for byte, and
// TestProtoBudgetAccountingIdentical pins the booked budget at the walk level.
func protoEncodedLen(e snapshotEntry) (int, bool) {
	if needsJSONEscape(e.Path) || needsJSONEscape(e.Type) || needsJSONEscape(e.Mode) ||
		needsJSONEscape(e.Hash) || needsJSONEscape(e.LinkTarget) {
		return 0, false
	}
	n := 2 // enclosing braces
	n += len(`"path":"`) + len(e.Path) + 1
	n += 1 + len(`"type":"`) + len(e.Type) + 1
	n += 1 + len(`"size":`) + protoIntLen(e.Size)
	n += 1 + len(`"mtime_unix_ms":`) + protoIntLen(e.MtimeUnixMS)
	n += 1 + len(`"mode":"`) + len(e.Mode) + 1
	if e.Hash != "" {
		n += 1 + len(`"hash":"`) + len(e.Hash) + 1
	}
	if e.LinkTarget != "" {
		n += 1 + len(`"link_target":"`) + len(e.LinkTarget) + 1
	}
	return n, true
}
