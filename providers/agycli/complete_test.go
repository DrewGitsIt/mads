package agycli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

func completeProvider(t *testing.T, dir string) *Provider {
	t.Helper()
	p := testProvider(t, dir)
	p.cfg.StateDir = t.TempDir()
	return p
}

func complete(t *testing.T, p *Provider, req provider.CompleteRequest) (provider.CompleteResult, error) {
	t.Helper()
	res, err := p.Complete(context.Background(), req)
	acprpc.WaitCompleteCleanups()
	return res, err
}

// requests reads the fake's request log.
func rawRequests(t *testing.T, dir string) []map[string]any {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(dir, "requests.jsonl"))
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func storedConversations(dir string) []string {
	paths, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	return paths
}

func TestCompleteWiresAgyKnobs(t *testing.T) {
	dir := t.TempDir()
	p := completeProvider(t, dir)
	res, err := complete(t, p, provider.CompleteRequest{System: "SYS", Prompt: "persona"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "persona: SYS\n\n" + acprpc.CompleteGuard; res.Text != want {
		t.Fatalf("text %q, want the system prompt plus guard via _meta", res.Text)
	}
	var sawMode bool
	for _, r := range rawRequests(t, dir) {
		params, _ := r["params"].(map[string]any)
		switch r["method"] {
		case "session/new":
			if mcp, _ := params["mcpServers"].([]any); len(mcp) != 0 {
				t.Fatalf("mcpServers %v: want none", mcp)
			}
			cwd, _ := params["cwd"].(string)
			if !strings.Contains(filepath.Base(cwd), "mads-complete-") {
				t.Fatalf("cwd %q: want a scratch dir", cwd)
			}
			if _, ok := params["_meta"].(map[string]any)["antigravity"].(map[string]any)["eagerMcpServers"]; ok {
				t.Fatal("MCP _meta on a completion")
			}
		case "session/set_config_option":
			if params["configId"] == "mode" && params["value"] == "default" {
				sawMode = true
			}
		case "session/prompt":
			for _, b := range params["prompt"].([]any) {
				if strings.Contains(b.(map[string]any)["text"].(string), "/usage") {
					t.Fatal("/usage sent")
				}
			}
		}
	}
	if !sawMode {
		t.Fatal("mode default never set")
	}
	// The conversation is cleaned with agy's own CLI, by its id only.
	cleaned, _ := os.ReadFile(filepath.Join(dir, "cleaned"))
	if ids := strings.Fields(string(cleaned)); len(ids) != 1 {
		t.Fatalf("cleaned %v: want the call's conversation once", ids)
	}
	if left := storedConversations(dir); len(left) != 0 {
		t.Fatalf("conversations left: %v", left)
	}
	if raw, err := os.ReadFile(acprpc.LedgerPathIn(p.cfg.StateDir)); err == nil {
		t.Fatalf("ledger left: %s", raw)
	}
}

func TestCompleteSelectsModel(t *testing.T) {
	dir := t.TempDir()
	res, err := complete(t, completeProvider(t, dir), provider.CompleteRequest{Prompt: "model", Model: "gemini-4-hydrogen-low"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "model: gemini-4-hydrogen-low" {
		t.Fatalf("text %q", res.Text)
	}
}

func TestCompleteStopsOnUnaskedSearch(t *testing.T) {
	// search_web runs unasked in default (mac-default-search-web.jsonl).
	dir := t.TempDir()
	_, err := complete(t, completeProvider(t, dir), provider.CompleteRequest{Prompt: "search-web"})
	var tu *provider.CompleteToolUseError
	if !errors.As(err, &tu) || tu.Refused {
		t.Fatalf("err %v: want an unasked CompleteToolUseError", err)
	}
}

func TestModelsCleansUpTheDiscoveryConversation(t *testing.T) {
	// Discovery's session/new leaves a conversation agy keeps (research:
	// 7a56f5c0…, 416 KB, untitled); it is cleaned after the probe.
	dir := t.TempDir()
	if _, err := completeProvider(t, dir).Models(context.Background()); err != nil {
		t.Fatal(err)
	}
	if left := storedConversations(dir); len(left) != 0 {
		t.Fatalf("conversations left: %v", left)
	}
}

func TestCompleteFootprint(t *testing.T) {
	p := New(Config{})
	fp := p.CompleteFootprint()
	if fp.LeavesSession || fp.Cleanup != "agy conversations clean" || !slices.Equal(fp.UnaskedTools, []string{"read", "search"}) {
		t.Fatalf("%+v", fp)
	}
	cc := p.completeConfig()
	if cc.Mode != "default" || !slices.Equal(cc.SpawnArgs, []string{"acp"}) || !slices.Equal(cc.UnaskedClasses, []string{"read", "search"}) {
		t.Fatalf("%+v", cc)
	}
	argv := cc.Cleanup.Command("2ec9ca08-2f1b-4425-9e70-262537848d7b")
	if !slices.Equal(argv[1:], []string{"conversations", "clean", "--yes", "2ec9ca08-2f1b-4425-9e70-262537848d7b"}) {
		t.Fatalf("cleanup argv %v", argv)
	}
	var _ provider.Completer = p
	var _ provider.CompleteFootprinter = p
}

// agy's quota notice arrives as an ordinary reply: it must come back as a
// rate-limit error (with the reset time) so Fast Model stops instead of
// retrying it, and a commit draft can't take the notice as its message.
func TestQuotaReachedIsRateLimit(t *testing.T) {
	rle := quotaReached("⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 159h4m8s.")
	if rle == nil {
		t.Fatal("quota notice not recognised")
	}
	if want := 159*time.Hour + 4*time.Minute + 8*time.Second; rle.RetryAfter != want {
		t.Errorf("RetryAfter = %s, want %s", rle.RetryAfter, want)
	}
	if quotaReached("⚠ Individual quota reached. Please upgrade your subscription to increase your limits.") == nil {
		t.Error("quota notice without a reset time not recognised")
	}
	for _, normal := range []string{
		`{"title":"Fix quota display"}`,
		"Handle quota reached errors in the agy adapter",
		"Track when the quota reached its limit",
		"",
	} {
		if quotaReached(normal) != nil {
			t.Errorf("quotaReached(%q) flagged a normal reply", normal)
		}
	}
}
