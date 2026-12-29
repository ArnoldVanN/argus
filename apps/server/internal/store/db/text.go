package db

import "strings"

// Text returns the first size bytes of s, with a replacement character for
// what Postgres refuses to store: bytes that aren't UTF-8, and NUL.
func Text(s string, size int) string {
	s = strings.ToValidUTF8(s[:min(size, len(s))], "\uFFFD")
	return strings.ReplaceAll(s, "\x00", "\uFFFD")
}
