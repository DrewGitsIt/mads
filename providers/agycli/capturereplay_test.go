package agycli

// The capture replay: with MADS_FAKE_AGY_CAPTURE=<file> the stand-in serves
// one committed capture's agent side byte for byte — every s2c line as agy
// 1.6.3 sent it, only response ids renumbered to the client's — walking the
// capture as the client's requests arrive. A request the capture doesn't
// have next (the engine sets the mode with session/set_config_option where
// the capture driver used session/set_mode; the reader's session/close
// after a load the capture went on prompting) jumps to that method's next
// line if the capture has one, else is answered {}. So the engine and the
// reader run against agy's own bytes, not the scripted fake's idea of them.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

type capLine struct {
	Dir string     `json:"dir"`
	Msg fagMessage `json:"msg"`
	raw json.RawMessage
}

func fagReplayMain(path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		fagFail("capture: %v", err)
	}
	var lines []capLine
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var entry struct {
			Dir string          `json:"dir"`
			Msg json.RawMessage `json:"msg"`
		}
		if json.Unmarshal([]byte(l), &entry) != nil {
			fagFail("capture line %q", l)
		}
		var m fagMessage
		_ = json.Unmarshal(entry.Msg, &m)
		lines = append(lines, capLine{Dir: entry.Dir, Msg: m, raw: entry.Msg})
	}
	ids := map[string]json.RawMessage{} // capture request id -> client's
	cursor := 0
	emit := func() {
		for ; cursor < len(lines) && lines[cursor].Dir != "c2s"; cursor++ {
			l := lines[cursor]
			if l.Msg.Method == "" && len(l.Msg.ID) > 0 {
				var obj map[string]json.RawMessage
				_ = json.Unmarshal(l.raw, &obj)
				if id, ok := ids[string(l.Msg.ID)]; ok {
					obj["id"] = id
				}
				out, _ := json.Marshal(obj)
				fmt.Println(string(out))
				continue
			}
			fmt.Println(string(l.raw))
		}
	}
	find := func(match func(fagMessage) bool) int {
		for i := cursor; i < len(lines); i++ {
			if lines[i].Dir == "c2s" && match(lines[i].Msg) {
				return i
			}
		}
		return -1
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var m fagMessage
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Method == "/usage" {
			fagFail("the client sent /usage")
		}
		var at int
		if m.Method == "" {
			at = find(func(c fagMessage) bool { return c.Method == "" })
		} else {
			at = find(func(c fagMessage) bool { return c.Method == m.Method })
		}
		if at < 0 {
			if m.Method != "" && len(m.ID) > 0 {
				fagSend(fagMessage{ID: m.ID, Result: json.RawMessage(`{}`)})
			}
			continue
		}
		if len(m.ID) > 0 && m.Method != "" {
			ids[string(lines[at].Msg.ID)] = m.ID
		}
		cursor = at + 1
		emit()
	}
}

// captureProvider is the adapter against one capture.
func captureProvider(t *testing.T, capture string) *Provider {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path, err := filepath.Abs(filepath.Join("testdata", "captures", capture))
	if err != nil {
		t.Fatal(err)
	}
	return New(Config{Bin: exe, Env: []string{"MADS_FAKE_AGY=1", "MADS_FAKE_AGY_DIR=" + t.TempDir(), "MADS_FAKE_AGY_CAPTURE=" + path}})
}

// shownItem is one conversation item as a keyed consumer sees it.
type shownItem struct {
	role, key, text, kind, title, name string
}

// liveItems runs one captured turn on a keyed session and folds its events
// into items (foldItems).
func liveItems(t *testing.T, p *Provider) []shownItem {
	t.Helper()
	ctx := context.Background()
	sess, err := p.Start(ctx, provider.StartOptions{Mode: provider.ModeACP, Cwd: t.TempDir(), Keyed: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sess.Close() }()
	return foldItems(sendTurn(t, sess, "the captured prompt"))
}

// foldItems folds one keyed turn's events into the items the chat shows:
// text and thinking chunks joined per key, a tool call as its latest
// tool_use showed it, its result.
func foldItems(events []provider.Event) []shownItem {
	var items []shownItem
	index := map[string]int{}
	add := func(it shownItem) {
		id := it.role + "\x00" + it.key
		if i, ok := index[id]; ok {
			items[i].text += it.text
			if it.role == "tool" {
				items[i].kind, items[i].title, items[i].name = it.kind, it.title, it.name
			}
			return
		}
		index[id] = len(items)
		items = append(items, it)
	}
	for _, ev := range events {
		switch ev.Kind {
		case provider.EventText:
			add(shownItem{role: "agent", key: ev.Key, text: ev.Text})
		case provider.EventThinking:
			if ev.Text != "" {
				add(shownItem{role: "thinking", key: ev.Key, text: ev.Text})
			}
		case provider.EventToolUse:
			add(shownItem{role: "tool", key: ev.Key, kind: string(ev.Tool.Kind), title: ev.Tool.Title, name: ev.Tool.Name})
		case provider.EventToolResult:
			add(shownItem{role: "tool_result", key: ev.Key, text: ev.Text})
		}
	}
	return items
}

func storedItems(rows []provider.Message) []shownItem {
	var out []shownItem
	for _, m := range rows {
		it := shownItem{role: m.Role, key: m.Key, text: m.Text}
		switch m.Role {
		case "user":
			continue
		case "tool":
			it.text, it.kind, it.title, it.name = "", string(m.Tool.Kind), m.Tool.Title, m.Tool.Name
		}
		out = append(out, it)
	}
	return out
}

// TestCapturedLiveKeysEqualCapturedLoad is the stable_keys, stored_thinking
// and stored_tool_display evidence on agy's own bytes: each live capture's
// first turn, streamed keyed through the engine, shows exactly the items —
// key, text, tool kind, title and name — that the capture of a later
// session/load of the same conversation reads back through the
// TranscriptReader.
func TestCapturedLiveKeysEqualCapturedLoad(t *testing.T) {
	for _, tc := range []struct {
		live, load, ref string
		users           int
		keys            string // the live items, role:key
	}{
		// A write_file call with its diff content, then the reply (step-3).
		{"linux-full.jsonl", "linux-load.jsonl", "e1369b8c-aa14-4079-86fe-52a5a8a9ae51", 2,
			"tool:call_3840062101950848186 tool_result:call_3840062101950848186 agent:step-3:0"},
		// A thought (step-1), the invoke_subagent call, two replies
		// (step-3, step-5).
		{"mac-subagent-watch.jsonl", "mac-load-subagent-parent.jsonl", "71db798d-cb02-48c5-acda-d07c3615abe6", 1,
			"thinking:step-1:0 tool:call_16217373148107157993 tool_result:call_16217373148107157993 agent:step-3:0 agent:step-5:0"},
		// Two calls asked about and allowed, titles rendered against the
		// workspace's real path, then the reply (step-5).
		{"mac-trust-default-allow.jsonl", "mac-compact-focus.jsonl", "0f92766b-69b6-4a6e-b639-ecea9369ad7d", 1,
			"tool:call_9672672448710440611 tool_result:call_9672672448710440611 tool:call_6313537428417894161 tool_result:call_6313537428417894161 agent:step-5:0"},
	} {
		t.Run(tc.live, func(t *testing.T) {
			live := liveItems(t, captureProvider(t, tc.live))
			var keys []string
			for _, it := range live {
				keys = append(keys, it.role+":"+it.key)
			}
			if got := strings.Join(keys, " "); got != tc.keys {
				t.Fatalf("live items %s, want %s", got, tc.keys)
			}
			rows, err := captureProvider(t, tc.load).KeyedTranscript(context.Background(), tc.ref)
			if err != nil {
				t.Fatal(err)
			}
			users := 0
			for _, m := range rows {
				if m.Role == "user" {
					users++
				}
			}
			if users != tc.users {
				t.Fatalf("%d user rows, want %d: %+v", users, tc.users, rows)
			}
			stored := storedItems(rows)
			// The load may hold later turns (linux-load: the cancelled
			// second prompt); the first turn's items lead.
			if len(stored) < len(live) {
				t.Fatalf("stored %d items, streamed %d:\nlive   %+v\nstored %+v", len(stored), len(live), live, stored)
			}
			for i := range live {
				if live[i] != stored[i] {
					t.Errorf("item %d:\nlive   %+v\nstored %+v", i, live[i], stored[i])
				}
			}
		})
	}
}
