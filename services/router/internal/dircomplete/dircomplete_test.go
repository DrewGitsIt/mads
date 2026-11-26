package dircomplete

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// tree makes each relative folder path under root and returns root,
// symlink-resolved (macOS temp dirs sit behind /var -> /private/var).
func tree(t *testing.T, dirs ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func names(cs []Completion) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

func paths(cs []Completion) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Path
	}
	return out
}

// noRules is a Completer with no platform rules, over home.
func noRules(home string) *Completer {
	return &Completer{
		Home:      home,
		Protected: func(string, string) bool { return false },
		Slow:      func(string) bool { return false },
	}
}

func TestAbsolutePrefix(t *testing.T) {
	root := tree(t, "repo/mads", "repo/mads-ui", "repo/other")
	if err := os.WriteFile(filepath.Join(root, "repo", "made.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	c := noRules(root)

	got := c.Complete(context.Background(), Request{Prefix: root + "/repo/ma"})
	if want := []string{"mads", "mads-ui"}; !slices.Equal(names(got), want) {
		t.Fatalf("names = %v, want %v (folders only)", names(got), want)
	}
	if got[0].Path != filepath.Join(root, "repo", "mads") {
		t.Errorf("path = %q", got[0].Path)
	}

	// A trailing "/" lists everything in the folder.
	got = c.Complete(context.Background(), Request{Prefix: root + "/repo/"})
	if want := []string{"mads", "mads-ui", "other"}; !slices.Equal(names(got), want) {
		t.Errorf("trailing slash names = %v, want %v", names(got), want)
	}

	// Nothing there: no completions, not an error.
	if got := c.Complete(context.Background(), Request{Prefix: root + "/nope/x"}); len(got) != 0 {
		t.Errorf("missing folder = %v, want none", got)
	}
}

func TestTildeExpansion(t *testing.T) {
	home := tree(t, "repo/mads", "repo/notes")
	got := noRules(home).Complete(context.Background(), Request{Prefix: "~/repo/m"})
	if want := []string{filepath.Join(home, "repo", "mads")}; !slices.Equal(paths(got), want) {
		t.Errorf("paths = %v, want %v", paths(got), want)
	}
	if got := noRules(home).Complete(context.Background(), Request{Prefix: "~"}); len(got) != 0 {
		t.Errorf(`"~" alone = %v, want none`, got)
	}
}

func TestCaseInsensitiveExactCaseFirst(t *testing.T) {
	root := tree(t, "Projects", "photos", "Pictures-old", "public")
	got := noRules(root).Complete(context.Background(), Request{Prefix: root + "/p"})
	// Exact-case ("p…") first, then the rest, each group by name.
	if want := []string{"photos", "public", "Pictures-old", "Projects"}; !slices.Equal(names(got), want) {
		t.Errorf("names = %v, want %v", names(got), want)
	}
}

func TestHiddenOnlyWhenTyped(t *testing.T) {
	root := tree(t, ".config", ".cache", "code")
	c := noRules(root)
	if got := c.Complete(context.Background(), Request{Prefix: root + "/"}); !slices.Equal(names(got), []string{"code"}) {
		t.Errorf("no dot typed: %v, want [code]", names(got))
	}
	if got := c.Complete(context.Background(), Request{Prefix: root + "/."}); !slices.Equal(names(got), []string{".cache", ".config"}) {
		t.Errorf("dot typed: %v, want [.cache .config]", names(got))
	}
	if got := c.Complete(context.Background(), Request{Prefix: "co", Roots: []string{root}}); !slices.Equal(names(got), []string{"code"}) {
		t.Errorf("relative, no dot: %v, want [code]", names(got))
	}
}

func TestRelativeAcrossRootsRankedAndDeduped(t *testing.T) {
	base := tree(t, "recent/mads", "recent/mads-old", "ws/mads", "ws/mapper", "default/Maps", "default/zz")
	recent, ws, def := filepath.Join(base, "recent"), filepath.Join(base, "ws"), filepath.Join(base, "default")
	c := noRules(base)

	// Roots are given best first; recent listed twice dedupes.
	got := c.Complete(context.Background(), Request{Prefix: "ma", Roots: []string{recent, ws, recent, def}})
	want := []string{
		filepath.Join(recent, "mads"), filepath.Join(recent, "mads-old"),
		filepath.Join(ws, "mads"), filepath.Join(ws, "mapper"),
		filepath.Join(def, "Maps"),
	}
	if !slices.Equal(paths(got), want) {
		t.Errorf("paths = %v\nwant %v", paths(got), want)
	}

	// A relative path drills under each root.
	if err := os.MkdirAll(filepath.Join(ws, "mads", "ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	got = c.Complete(context.Background(), Request{Prefix: "mads/u", Roots: []string{recent, ws}})
	if want := []string{filepath.Join(ws, "mads", "ui")}; !slices.Equal(paths(got), want) {
		t.Errorf("drill paths = %v, want %v", paths(got), want)
	}

	// The same folder reached from two roots (a root inside another) once.
	got = c.Complete(context.Background(), Request{Prefix: "recent/mads-o", Roots: []string{base, base + "/"}})
	if len(got) != 1 {
		t.Errorf("dedupe: %v, want one", got)
	}
}

func TestProtectedSkippedInRelativeLookupOnly(t *testing.T) {
	home := tree(t, "Documents/mads-notes", "repo/mads")
	docs := filepath.Join(home, "Documents")
	var read atomic.Int32
	c := &Completer{
		Home:      home,
		Protected: func(h, dir string) bool { return protectedOn("darwin", h, dir) },
		Slow:      func(string) bool { return false },
		ReadDir: func(dir string) ([]os.DirEntry, error) {
			if dir == docs {
				read.Add(1)
			}
			return os.ReadDir(dir)
		},
	}
	got := c.Complete(context.Background(), Request{Prefix: "mads", Roots: []string{docs, filepath.Join(home, "repo")}})
	if want := []string{filepath.Join(home, "repo", "mads")}; !slices.Equal(paths(got), want) {
		t.Errorf("relative paths = %v, want %v", paths(got), want)
	}
	if read.Load() != 0 {
		t.Errorf("relative lookup read ~/Documents %d times, want 0", read.Load())
	}

	// Typed explicitly, it lists.
	got = c.Complete(context.Background(), Request{Prefix: "~/Documents/m"})
	if want := []string{filepath.Join(docs, "mads-notes")}; !slices.Equal(paths(got), want) {
		t.Errorf("typed paths = %v, want %v", paths(got), want)
	}
}

func TestProtectedOnDarwin(t *testing.T) {
	home := "/Users/u"
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{"/Users/u/Desktop", true},
		{"/Users/u/Documents/x", true},
		{"/Users/u/Downloads", true},
		{"/Users/u/Pictures", true},
		{"/Users/u/Movies", true},
		{"/Users/u/Music", true},
		{"/Users/u/Library", true},
		{"/Users/u/Library/Mobile Documents/com~apple~CloudDocs", true},
		{"/Users/u", false},
		{"/Users/u/repo", false},
		{"/Users/u/DocumentsOld", false},
		{"/Users/other/Documents", false},
	} {
		if got := protectedOn("darwin", home, tc.dir); got != tc.want {
			t.Errorf("darwin %s = %v, want %v", tc.dir, got, tc.want)
		}
	}
	if protectedOn("linux", home, "/Users/u/Documents") {
		t.Error("linux has no TCC")
	}
}

func TestSlowRootsSkippedInRelativeLookup(t *testing.T) {
	base := tree(t, "mnt/mads", "repo/mads")
	slowRoot := filepath.Join(base, "mnt")
	c := noRules(base)
	c.Slow = func(dir string) bool { return dir == slowRoot }
	got := c.Complete(context.Background(), Request{Prefix: "ma", Roots: []string{slowRoot, filepath.Join(base, "repo")}})
	if want := []string{filepath.Join(base, "repo", "mads")}; !slices.Equal(paths(got), want) {
		t.Errorf("relative = %v, want %v", paths(got), want)
	}
	if got := c.Complete(context.Background(), Request{Prefix: slowRoot + "/ma"}); len(got) != 1 {
		t.Errorf("typed slow root = %v, want it listed", got)
	}
	for dir, want := range map[string]bool{"/mnt": true, "/mnt/nas/x": true, "/media/usb": true, "/run/media/u/d": true, "/mntx": false, "/home/u": false} {
		if got := underSlowRoot(dir); got != want {
			t.Errorf("underSlowRoot(%s) = %v, want %v", dir, got, want)
		}
	}
}

func TestTimeoutSkipsRootFromThenOn(t *testing.T) {
	base := tree(t, "hung/mads", "repo/mads")
	hung := filepath.Join(base, "hung")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var hungReads atomic.Int32
	c := noRules(base)
	c.Timeout = 30 * time.Millisecond
	c.ReadDir = func(dir string) ([]os.DirEntry, error) {
		if strings.HasPrefix(dir, hung) {
			hungReads.Add(1)
			<-release
		}
		return os.ReadDir(dir)
	}
	roots := []string{hung, filepath.Join(base, "repo")}

	start := time.Now()
	got := c.Complete(context.Background(), Request{Prefix: "ma", Roots: roots})
	if want := []string{filepath.Join(base, "repo", "mads")}; !slices.Equal(paths(got), want) {
		t.Errorf("paths = %v, want %v", paths(got), want)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("took %v: the hung root wasn't cut off", took)
	}

	// Skipped from then on, and so is everything under it.
	c.Complete(context.Background(), Request{Prefix: "ma", Roots: roots})
	c.Complete(context.Background(), Request{Prefix: hung + "/mads/"})
	if n := hungReads.Load(); n != 1 {
		t.Errorf("hung folder read %d times, want 1", n)
	}
}

func TestCap(t *testing.T) {
	var dirs []string
	for i := range 30 {
		dirs = append(dirs, fmt.Sprintf("d%02d", i))
	}
	root := tree(t, dirs...)
	c := noRules(root)
	if got := c.Complete(context.Background(), Request{Prefix: root + "/d"}); len(got) != DefaultMax {
		t.Errorf("len = %d, want %d", len(got), DefaultMax)
	}
	c.Max = 3
	if got := c.Complete(context.Background(), Request{Prefix: root + "/d"}); !slices.Equal(names(got), []string{"d00", "d01", "d02"}) {
		t.Errorf("Max 3 = %v", names(got))
	}
}

func TestWithinHome(t *testing.T) {
	base := tree(t, "home/repo/mads", "outside/mads-secret")
	home, outside := filepath.Join(base, "home"), filepath.Join(base, "outside")
	// A link in home pointing out of it, and one pointing to a folder in it.
	if err := os.Symlink(outside, filepath.Join(home, "repo", "mads-out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "repo", "mads"), filepath.Join(home, "mads-link")); err != nil {
		t.Fatal(err)
	}
	c := noRules(home)
	ctx := context.Background()

	// Locally both links complete, under their own names and paths.
	got := c.Complete(ctx, Request{Prefix: home + "/repo/mads"})
	if want := []string{"mads", "mads-out"}; !slices.Equal(names(got), want) {
		t.Errorf("local = %v, want %v", names(got), want)
	}
	if got := c.Complete(ctx, Request{Prefix: outside + "/m"}); len(got) != 1 {
		t.Errorf("local outside home = %v, want listed", got)
	}

	// Over the mesh: nothing outside home, links only into it, by their
	// resolved paths.
	got = c.Complete(ctx, Request{Prefix: home + "/repo/mads", WithinHome: true})
	if want := []string{filepath.Join(home, "repo", "mads")}; !slices.Equal(paths(got), want) {
		t.Errorf("mesh = %v, want %v", paths(got), want)
	}
	if got := c.Complete(ctx, Request{Prefix: outside + "/m", WithinHome: true}); len(got) != 0 {
		t.Errorf("mesh outside home = %v, want none", got)
	}
	if got := c.Complete(ctx, Request{Prefix: home + "/repo/mads-out/", WithinHome: true}); len(got) != 0 {
		t.Errorf("mesh through an outbound link = %v, want none", got)
	}
	got = c.Complete(ctx, Request{Prefix: "~/mads-l", WithinHome: true})
	if want := []string{filepath.Join(home, "repo", "mads")}; !slices.Equal(paths(got), want) {
		t.Errorf("mesh link into home = %v, want %v", paths(got), want)
	}
	// Relative roots outside home contribute nothing over the mesh.
	got = c.Complete(ctx, Request{Prefix: "mads", Roots: []string{outside, filepath.Join(home, "repo")}, WithinHome: true})
	if want := []string{filepath.Join(home, "repo", "mads")}; !slices.Equal(paths(got), want) {
		t.Errorf("mesh relative = %v, want %v", paths(got), want)
	}
}
