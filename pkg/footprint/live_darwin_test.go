//go:build darwin

package footprint

import (
	"reflect"
	"testing"
)

func TestParseLsofCwds(t *testing.T) {
	out := "p1\nn/\np42\nfcwd\nn/Users/x/repo/wt\npbad\nn/ignored\np7\nnrelative\n"
	want := map[int]string{1: "/", 42: "/Users/x/repo/wt"}
	if got := parseLsofCwds(out); !reflect.DeepEqual(got, want) {
		t.Errorf("parseLsofCwds = %v, want %v", got, want)
	}
}
