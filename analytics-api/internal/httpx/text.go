package httpx

import (
	"strings"
	"unicode/utf8"
)

// ValidText reports whether PostgreSQL can hold s as text: valid UTF-8 without NUL.
func ValidText(s string) bool { return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0 }

// CleanText makes s storable (invalid UTF-8 and NUL become U+FFFD) and cuts it to at most
// maxBytes without splitting a character.
func CleanText(s string, maxBytes int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "�"), "\x00", "�")
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}
