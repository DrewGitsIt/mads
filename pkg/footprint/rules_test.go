package footprint

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestClassifyIgnored(t *testing.T) {
	arts, rebuild := classifyIgnored([]ignoredPath{
		{Rel: "ui/node_modules", Dir: true},
		{Rel: "ui/test-results", Dir: true},
		{Rel: "app/build", Dir: true},
		{Rel: "router.log"},
		{Rel: "trace.trace.zip"},
		{Rel: ".env"},
		{Rel: ".cache", Dir: true},
	})
	wantArts := []contracts.FootprintArtifact{
		{Path: "ui/test-results/", Kind: contracts.ArtifactTestOutput},
		{Path: "router.log", Kind: contracts.ArtifactLog},
		{Path: "trace.trace.zip", Kind: contracts.ArtifactTestOutput},
	}
	if !reflect.DeepEqual(arts, wantArts) {
		t.Errorf("artifacts = %+v, want %+v", arts, wantArts)
	}
	if want := []string{"ui/node_modules", "app/build"}; !reflect.DeepEqual(rebuild, want) {
		t.Errorf("rebuildables = %v, want %v", rebuild, want)
	}
}

func TestListIgnored(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "node_modules/\ntest-results/\n*.log\n")
	write("node_modules/x/index.js", "x")
	write("ui/test-results/report.json", "{}")
	write("debug.log", "log")
	write("src/main.go", "package main")
	got, err := listIgnored(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []ignoredPath{{Rel: "debug.log"}, {Rel: "node_modules", Dir: true}, {Rel: "ui/test-results", Dir: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("listIgnored = %+v, want %+v", got, want)
	}
}
