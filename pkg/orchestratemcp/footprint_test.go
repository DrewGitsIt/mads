package orchestratemcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func runFootprint(t *testing.T, srvOpts func(*Server), routerURL string, reqLines ...string) []rpcResponse {
	t.Helper()
	var out bytes.Buffer
	srv := New(routerURL, "ses_asked", "tok", false, strings.NewReader(strings.Join(reqLines, "\n")+"\n"), &out)
	srvOpts(srv)
	if err := srv.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	var resps []rpcResponse
	for _, line := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n") {
		var r rpcResponse
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		resps = append(resps, r)
	}
	return resps
}

// footprint_reply is only listed (and callable) when the Runner mounted it
// for a pending question, and a footprint-only server has no link tools.
func TestFootprintReplyToolListing(t *testing.T) {
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	plain := runFootprint(t, func(*Server) {}, noRouter(t).URL, list)
	if _, ok := toolsByName(t, plain[0])["footprint_reply"]; ok {
		t.Fatal("footprint_reply must not be listed without a pending question")
	}
	with := runFootprint(t, func(s *Server) { s.WithFootprintReply() }, noRouter(t).URL, list)
	tools := toolsByName(t, with[0])
	if _, ok := tools["footprint_reply"]; !ok || tools["message_session"] == nil {
		t.Fatalf("with a question and links: %v", tools)
	}
	only := runFootprint(t, func(s *Server) { s.WithFootprintReply().WithoutLinkTools() }, noRouter(t).URL, list)
	tools = toolsByName(t, only[0])
	if len(tools) != 1 || tools["footprint_reply"] == nil {
		t.Fatalf("footprint-only server lists %v, want just footprint_reply", tools)
	}
	schema := tools["footprint_reply"]["inputSchema"].(map[string]any)
	enum := schema["properties"].(map[string]any)["answer"].(map[string]any)["enum"].([]any)
	if len(enum) != 3 || enum[0] != "ship" || enum[1] != "drop" || enum[2] != "keep" {
		t.Fatalf("answer enum = %v", enum)
	}
	if req := schema["required"].([]any); len(req) != 3 {
		t.Fatalf("required = %v", req)
	}
}

func TestFootprintReplyCall(t *testing.T) {
	router, calls := fakeRouter(t, "ses_asked", defaultSubjects, 200, `{"status":"recorded"}`)
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"footprint_reply","arguments":{"work":"Sign in","answer":"drop","reason":"abandoned"}}}`
	resps := runFootprint(t, func(s *Server) { s.WithFootprintReply().WithoutLinkTools() }, router.URL, call)
	text, isErr := resultText(t, resps[0])
	if isErr || !strings.Contains(text, "recorded") {
		t.Fatalf("result %q isErr=%v", text, isErr)
	}
	if len(*calls) != 1 || (*calls)[0].Method != "POST" || (*calls)[0].Path != "/sessions/ses_asked/footprint/reply" ||
		(*calls)[0].Body["answer"] != "drop" || (*calls)[0].Body["work"] != "Sign in" || (*calls)[0].Actor != "session-ses_asked" {
		t.Fatalf("router calls: %+v", *calls)
	}

	// The Router's refusal comes back as a tool error the agent can read.
	refuse, _ := fakeRouter(t, "ses_asked", defaultSubjects, 409, `{"error":"there is no question from Footprint waiting for your answer"}`)
	resps = runFootprint(t, func(s *Server) { s.WithFootprintReply() }, refuse.URL, call)
	if text, isErr := resultText(t, resps[0]); !isErr || !strings.Contains(text, "no question") {
		t.Fatalf("refusal %q isErr=%v", text, isErr)
	}

	// Not mounted: unknown tool; link tools off: unknown too.
	resps = runFootprint(t, func(*Server) {}, noRouter(t).URL, call)
	if resps[0].Error == nil {
		t.Fatal("unmounted footprint_reply must be an unknown tool")
	}
	resps = runFootprint(t, func(s *Server) { s.WithFootprintReply().WithoutLinkTools() }, noRouter(t).URL,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"message_session","arguments":{"session":"x","text":"y"}}}`)
	if resps[0].Error == nil {
		t.Fatal("link tools must be unknown on a footprint-only server")
	}
}
