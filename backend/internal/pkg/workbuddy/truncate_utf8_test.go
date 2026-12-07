//go:build unit

package workbuddy

import (
	"testing"
	"unicode/utf8"
)

func TestTruncateAtUTF8Boundary(t *testing.T) {
	for _, tt := range []struct {
		s    string
		n    int
		want string
	}{
		{"abc", 2, "ab…"},
		{"a中文", 3, "a…"},
		{"a中文", 4, "a中…"},
		{"a😀b", 4, "a…"},
		{"a😀b", 5, "a😀…"},
		{"中", 1, "…"},
		{"中", 3, "中"},
	} {
		if got := truncate(tt.s, tt.n); got != tt.want || !utf8.ValidString(got) {
			t.Errorf("truncate(%q, %d) = %q, want %q", tt.s, tt.n, got, tt.want)
		}
	}
}
