package foo

import "testing"

func TestLive(t *testing.T) {
	if Live(1) != 0 {
		t.Fatal("Live(1)")
	}
}

func TestParent(t *testing.T) {
	t.Run("sub1", func(t *testing.T) {})
	t.Run("sub2", func(t *testing.T) {})
}
