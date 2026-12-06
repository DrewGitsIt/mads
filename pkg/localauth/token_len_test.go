package localauth

import (
	"os"
	"strings"
	"testing"
)

// A token of exactly minTokenLen bytes is valid (a hand-written one,
// newline and all); one byte fewer is refused as truncated.
func TestTokenLengthBoundary(t *testing.T) {
	tests := []struct {
		name    string
		length  int
		wantErr bool
	}{
		{"one byte short", minTokenLen - 1, true},
		{"exactly the minimum", minTokenLen, false},
		{"one byte over", minTokenLen + 1, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			tok := strings.Repeat("a", tc.length)
			if err := os.WriteFile(Path(home), []byte(tok+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := ReadToken(home)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ReadToken err = %v, want error: %v", err, tc.wantErr)
			}
			if !tc.wantErr && got != tok {
				t.Errorf("ReadToken = %q, want %q", got, tok)
			}
		})
	}
}
