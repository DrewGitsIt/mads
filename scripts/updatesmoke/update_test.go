// Package updatesmoke is the release gate's update smoke (W7.5): the real
// `mads update` CLI against a real Router, which reverse-proxies /update/* to
// a real Update Service, which checks and stages a signed test release. Only
// the Update Service is built differently from a release: with -tags
// updatetest it also trusts the test key (pkg/update/keys_testtag.go).
// Everything runs under t.TempDir(); nothing here touches the machine's own
// mads state or its default ports.
package updatesmoke

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
)

const (
	runningVersion = "v1.0.0"
	newVersion     = "v1.1.0"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file))) // scripts/updatesmoke/ -> repo root
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// build compiles pkg stamped as runningVersion into dir/name.
func build(t *testing.T, dir, name, pkg string, tags ...string) string {
	t.Helper()
	out := filepath.Join(dir, name)
	args := []string{"build", "-ldflags", "-X github.com/drewkidwell/mads/pkg/buildinfo.version=" + runningVersion}
	if len(tags) > 0 {
		args = append(args, "-tags", strings.Join(tags, ","))
	}
	args = append(args, "-o", out, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = repoRoot(t)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, b)
	}
	return out
}

// startService runs bin until the test ends, logging to a file in logDir.
func startService(t *testing.T, logDir, name, bin string, env []string, addr string, args ...string) {
	t.Helper()
	logPath := filepath.Join(logDir, name+".log")
	lf, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env, cmd.Stdout, cmd.Stderr, cmd.Dir = env, lf, lf, logDir
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
		if t.Failed() {
			b, _ := os.ReadFile(logPath)
			t.Logf("--- %s log ---\n%s", name, b)
		}
		_ = lf.Close()
	})
	deadline := time.Now().Add(60 * time.Second)
	for {
		select {
		case <-exited:
			b, _ := os.ReadFile(logPath)
			t.Fatalf("%s exited at startup:\n%s", name, b)
		default:
		}
		resp, err := http.Get("http://" + addr + "/health") //nolint:noctx // local test service
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not answer /health on %s", name, addr)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestUpdateEndToEnd: check, stage and an apply request (when idle), each
// through the real CLI -> Router proxy -> Update Service -> signed release.
func TestUpdateEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the CLI and three services")
	}
	home := t.TempDir()
	bins := t.TempDir()
	logs := t.TempDir()
	if !strings.HasPrefix(home, os.TempDir()) {
		t.Fatalf("home %s is not under the temp dir", home)
	}
	mads := build(t, bins, "mads", "./cmd/mads")
	dataBin := build(t, bins, "data", "./services/data")
	routerBin := build(t, bins, "router", "./services/router")
	updateBin := build(t, bins, "update", "./services/update", "updatetest")

	rel := updatetest.Serve(t, newVersion, updatetest.Options{Notes: "e2e notes", WithApp: true})
	der, err := x509.MarshalPKIXPublicKey(rel.Keys[0])
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "test-release-key.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := localauth.LoadOrCreate(home); err != nil {
		t.Fatal(err)
	}
	// This process plays the `mads up` of an AppImage shell (decision 20): the
	// Update Service reads its identity from up.json and stages the matching package.
	appFile := filepath.Join(t.TempDir(), "mads.AppImage")
	if err := os.WriteFile(appFile, []byte("old app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := upctl.WriteState(home, upctl.State{PID: os.Getpid(), Version: runningVersion,
		App: &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0", ShellAPI: 1, Path: appFile}}); err != nil {
		t.Fatal(err)
	}
	dataAddr, routerAddr, updateAddr := freeAddr(t), freeAddr(t), freeAddr(t)
	base := append(os.Environ(), "MADS_HOME="+home, "HOME="+home)
	startService(t, logs, "data", dataBin, base, dataAddr, "-addr", dataAddr)
	startService(t, logs, "update", updateBin, append(base, "MADS_UPDATE_TEST_KEYS="+keyFile), updateAddr,
		"-addr", updateAddr, "-data-url", "http://"+dataAddr, "-router-url", "http://"+routerAddr,
		"-manifest-url", rel.ManifestURL)
	startService(t, logs, "router", routerBin, base, routerAddr, "-addr", routerAddr,
		"-data-url", "http://"+dataAddr, "-update-addr", updateAddr, "-ui-dist", filepath.Join(home, "no-ui"))

	run := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, mads, append([]string{"update"}, args...)...)
		cmd.Env = append(base, "MADS_ROUTER_URL=http://"+routerAddr)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("mads update %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	mustContain := func(out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("output lacks %q:\n%s", w, out)
			}
		}
	}

	mustContain(run("check"), "current version: "+runningVersion, "update available: "+newVersion, "e2e notes")

	mustContain(run("stage"), "staged "+newVersion)
	if _, err := os.Stat(installdir.New(home).Dir(newVersion)); err != nil {
		t.Errorf("the staged tree is not under versions/: %v", err)
	}

	// The app package for this shell was staged beside the services, hash-verified.
	want := rel.Apps[upctl.AppAppImage]
	staged, err := os.ReadFile(filepath.Join(home, "staged", "app", newVersion, want.Name))
	if err != nil || string(staged) != string(want.Body) {
		t.Errorf("staged app package: %q, %v", staged, err)
	}
	var st struct {
		App *struct {
			Action     string `json:"action"`
			StagedPath string `json:"staged_path"`
		} `json:"app"`
	}
	tok, err := localauth.ClientToken(home)
	if err != nil {
		t.Fatal(err)
	}
	req0, _ := http.NewRequest(http.MethodGet, "http://"+routerAddr+"/update/status", nil)
	localauth.SetBearer(req0, tok)
	resp, err := http.DefaultClient.Do(req0)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if st.App == nil || st.App.Action != "install" || !strings.HasSuffix(st.App.StagedPath, want.Name) {
		t.Errorf("status app through the Router = %+v, want an install of %s", st.App, want.Name)
	}
	// No `mads up` from here on, as in a dev run.
	if err := upctl.ClearState(home); err != nil {
		t.Fatal(err)
	}

	mustContain(run("apply"), "recorded the switch to "+newVersion, "mads up isn't running")
	req, err := upctl.ReadRequest(home)
	if err != nil || req == nil || req.Name != newVersion || req.Mode != upctl.ModeWhenIdle {
		t.Fatalf("request file after apply = %+v, %v; want %s when_idle", req, err, newVersion)
	}
	// status also asks the Router for the busy count (Update Service -> Router
	// /update/internal/busy), so it proves the callback leg.
	mustContain(run("status"), "pending: switch to "+newVersion+" (when_idle)", "download: staged "+newVersion, "busy: 0 working, 0 pipeline tasks")

	mustContain(run("cancel"), "no switch pending")
	if r, _ := upctl.ReadRequest(home); r != nil {
		t.Errorf("request survives cancel: %+v", r)
	}
}
