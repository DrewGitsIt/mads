package provider

import (
	"slices"
	"testing"
)

func TestPlainText(t *testing.T) {
	for _, tc := range []struct {
		in, text string
		links    []string
	}{
		{"plain", "plain", nil},
		{"\x1b[1;34mblue\x1b[0m bold", "blue bold", nil},
		{"go \x1b]8;;https://example.com/a\x1b\\here\x1b]8;;\x1b\\ now", "go here now", []string{"https://example.com/a"}},
		{"\x1b]8;id=1;https://example.com/b\x07link\x1b]8;;\x07", "link", []string{"https://example.com/b"}},
		{"\x1b]0;title\x07after", "after", nil},
		{"carriage\r return", "carriage return", nil},
	} {
		text, links := PlainText(tc.in)
		if text != tc.text || !slices.Equal(links, tc.links) {
			t.Errorf("PlainText(%q) = %q, %q; want %q, %q", tc.in, text, links, tc.text, tc.links)
		}
	}
}
