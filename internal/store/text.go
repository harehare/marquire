package store

import "strings"

// Text makes a message from outside safe to store: valid UTF-8 without NUL, both of which
// PostgreSQL insists on, and at most limit bytes.
func Text(s string, limit int) string {
	if len(s) > limit {
		s = s[:limit]
	}

	return strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
}
