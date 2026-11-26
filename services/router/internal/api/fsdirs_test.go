package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/dircomplete"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// newFSDirsServer is newTestServer with GET /fs/dirs's home set to home
// and no platform rules, plus its Data Service client for seeding.
func newFSDirsServer(t *testing.T, home string) (*httptest.Server, *dataclient.Client) {
	t.Helper()
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	opts := testOptions(t, data, sup)
	opts.Dirs = &dircomplete.Completer{
		Home:      home,
		Protected: func(string, string) bool { return false },
		Slow:      func(string) bool { return false },
	}
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	return srv, data
}

func getCompletions(t *testing.T, srv string, prefix string, header http.Header) []string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv+"/fs/dirs?prefix="+url.QueryEscape(prefix), nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /fs/dirs %q: status %d", prefix, resp.StatusCode)
	}
	body := decodeJSON[dircomplete.Response](t, resp)
	if body.Completions == nil {
		t.Fatal("completions is null, want a list")
	}
	out := make([]string, len(body.Completions))
	for i, c := range body.Completions {
		out[i] = c.Path
	}
	return out
}

func mkdirs(t *testing.T, root string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// A relative name is looked up under the parents of recent session folders
// (newest first), then workspace repos, then the default folder.
func TestFSDirsRelativeRoots(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mkdirs(t, base, "old/proj", "old/mads-old", "new/proj", "new/mads", "ws/wsrepo", "ws/mads-ws", "def/home-dir", "def/mads-def")
	srv, data := newFSDirsServer(t, base)
	ctx := context.Background()

	for _, dir := range []string{filepath.Join(base, "old", "proj"), filepath.Join(base, "new", "proj"), filepath.Join(base, "new", "proj")} {
		if err := data.CreateSession(ctx, &contracts.Session{Name: "s", Provider: "fake", Dir: dir}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond) // distinct created_at
	}
	ws := &contracts.Workspace{Name: "ws", Repos: []contracts.WorkspaceRepo{{Path: filepath.Join(base, "ws", "wsrepo"), Primary: true}}}
	if err := data.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	updateConfig(t, srv.URL, func(c *contracts.Config) { c.DefaultDir = filepath.Join(base, "def", "home-dir") })

	got := getCompletions(t, srv.URL, "mads", nil)
	want := []string{
		filepath.Join(base, "new", "mads"),
		filepath.Join(base, "old", "mads-old"),
		filepath.Join(base, "ws", "mads-ws"),
		filepath.Join(base, "def", "mads-def"),
	}
	if !slices.Equal(got, want) {
		t.Errorf("completions = %v\nwant %v", got, want)
	}
}

func TestFSDirsAbsoluteAndTilde(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mkdirs(t, home, "repo/mads", "repo/Mads2", "repo/.hidden")
	srv, _ := newFSDirsServer(t, home)

	if got, want := getCompletions(t, srv.URL, home+"/repo/ma", nil), []string{filepath.Join(home, "repo", "mads"), filepath.Join(home, "repo", "Mads2")}; !slices.Equal(got, want) {
		t.Errorf("absolute = %v, want %v", got, want)
	}
	if got, want := getCompletions(t, srv.URL, "~/repo/.h", nil), []string{filepath.Join(home, "repo", ".hidden")}; !slices.Equal(got, want) {
		t.Errorf("tilde hidden = %v, want %v", got, want)
	}
	if got := getCompletions(t, srv.URL, "", nil); len(got) != 0 {
		t.Errorf("empty prefix = %v, want none", got)
	}
}

// Relayed over the mesh, a request completes only under the host's home.
func TestFSDirsMeshHeldToHome(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mkdirs(t, base, "home/repo/mads", "elsewhere/mads-x")
	home := filepath.Join(base, "home")
	srv, _ := newFSDirsServer(t, home)
	relayed := http.Header{contracts.MeshRelayHeader: {"phone"}}

	outside := filepath.Join(base, "elsewhere") + "/m"
	if got := getCompletions(t, srv.URL, outside, nil); len(got) != 1 {
		t.Errorf("local, outside home = %v, want listed", got)
	}
	if got := getCompletions(t, srv.URL, outside, relayed); len(got) != 0 {
		t.Errorf("relayed, outside home = %v, want none", got)
	}
	if got, want := getCompletions(t, srv.URL, "~/repo/m", relayed), []string{filepath.Join(home, "repo", "mads")}; !slices.Equal(got, want) {
		t.Errorf("relayed, in home = %v, want %v", got, want)
	}
}
