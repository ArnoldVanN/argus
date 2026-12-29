package db

import "testing"

func TestText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		size int
		want string
	}{
		{"", 5, ""},
		{"héllo", 100, "héllo"},
		{"hello", 4, "hell"},
		{"hé", 2, "h\uFFFD"},
		{"a\xffb", 100, "a\uFFFDb"},
		{"a\x00b", 100, "a\uFFFDb"},
	} {
		if got := Text(tc.in, tc.size); got != tc.want {
			t.Errorf("Text(%q, %d) = %q, want %q", tc.in, tc.size, got, tc.want)
		}
	}
}
