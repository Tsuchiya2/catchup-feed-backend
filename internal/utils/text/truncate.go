package text

import "unicode/utf8"

// TruncateBytes returns s limited to at most limit bytes. The cut is backed
// off to a rune boundary so multi-byte text (Japanese article bodies) is
// never split into invalid UTF-8. The bool reports whether anything was cut.
//
// A non-positive limit means "no limit" and returns s unchanged.
//
// It is used to keep an article body under a
// provider's input ceiling (internal/infra/summarizer: maxInputChars).
func TruncateBytes(s string, limit int) (string, bool) {
	if limit <= 0 || len(s) <= limit {
		return s, false
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}
