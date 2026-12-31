package notify

import (
	"testing"
	"unicode/utf16"
)

func TestTruncate(t *testing.T) {
	for _, tc := range []struct {
		text string
		n    int
		want string
	}{
		{"ab", 3, "ab"},
		{"a😀", 3, "a😀"},
		{"a😀b", 2, "a"},
	} {
		if got := string(utf16.Decode(truncate(tc.text, tc.n))); got != tc.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", tc.text, tc.n, got, tc.want)
		}
	}
}
