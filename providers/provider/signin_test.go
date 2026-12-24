package provider

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

// A wrapped SignInRequiredError matches ErrSignInRequired, yields its
// account under errors.As, and keeps the harness's own cause reachable.
func TestSignInRequiredError(t *testing.T) {
	cause := errors.New("session/new: Authentication required")
	err := fmt.Errorf("antigravity: %w", &SignInRequiredError{Account: "antigravity:/home/me", Err: cause})
	if !errors.Is(err, ErrSignInRequired) || !errors.Is(err, cause) {
		t.Fatalf("errors.Is on %v: want ErrSignInRequired and the cause", err)
	}
	var e *SignInRequiredError
	if !errors.As(err, &e) || e.Account != "antigravity:/home/me" {
		t.Fatalf("errors.As = %+v", e)
	}
	if got := err.Error(); got != "antigravity: provider: sign-in required: session/new: Authentication required" {
		t.Errorf("text = %q", got)
	}
	if got := (&SignInRequiredError{}).Error(); got != ErrSignInRequired.Error() {
		t.Errorf("no cause: %q", got)
	}
	// Any other error isn't one.
	if errors.Is(fmt.Errorf("start: %w", cause), ErrSignInRequired) {
		t.Error("a plain error matched ErrSignInRequired")
	}
}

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
