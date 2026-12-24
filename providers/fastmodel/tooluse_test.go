package fastmodel

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/providers/provider"
)

// scriptedBackend answers each Complete with the next scripted reply, and
// records the prompts it was sent.
type scriptedBackend struct {
	replies []scriptedReply
	prompts []string
}

type scriptedReply struct {
	text string
	err  error
}

func (b *scriptedBackend) Complete(_ context.Context, _, prompt, _ string) (string, provider.Usage, error) {
	b.prompts = append(b.prompts, prompt)
	r := b.replies[len(b.prompts)-1]
	return r.text, provider.Usage{InputTokens: 10, OutputTokens: 1}, r.err
}

var toolUse = &provider.CompleteToolUseError{Tool: "run_command", Refused: true}

type titleOut struct {
	Title string `json:"title"`
}

// A completion stopped for reaching for a tool is a reply that couldn't be
// used: Do retries it with feedback naming the tool, and succeeds on a good
// reply.
func TestDoRetriesToolUseWithFeedback(t *testing.T) {
	b := &scriptedBackend{replies: []scriptedReply{{err: toolUse}, {text: `{"title":"ok"}`}}}
	r := NewWithBackend(b, Config{})
	var out titleOut
	usage, err := r.Do(context.Background(), Job{Prompt: "name it"}, &out)
	if err != nil || out.Title != "ok" {
		t.Fatalf("Do = %v, %+v; want the retried title", err, out)
	}
	if len(b.prompts) != 2 || !strings.Contains(b.prompts[1], `"run_command"`) {
		t.Fatalf("prompts = %q; want a retry naming the tool", b.prompts)
	}
	if usage.InputTokens != 20 {
		t.Errorf("usage = %+v; want both attempts counted", usage)
	}
}

// Out of attempts, a tool-reaching completion ends as ErrUnusableOutput, so
// a best-effort caller skips it (IsSkippable) instead of failing the job.
func TestDoToolUseExhaustedIsSkippable(t *testing.T) {
	b := &scriptedBackend{replies: []scriptedReply{{err: toolUse}, {err: toolUse}, {err: toolUse}}}
	r := NewWithBackend(b, Config{})
	var out titleOut
	_, err := r.Do(context.Background(), Job{Prompt: "name it"}, &out)
	if !errors.Is(err, ErrUnusableOutput) || !IsSkippable(err) {
		t.Fatalf("Do = %v; want skippable ErrUnusableOutput", err)
	}
	if len(b.prompts) != 3 {
		t.Errorf("attempts = %d; want 3", len(b.prompts))
	}
}

// A transport failure is still the caller's problem: no retry.
func TestDoTransportErrorNotRetried(t *testing.T) {
	b := &scriptedBackend{replies: []scriptedReply{{err: errors.New("boom")}}}
	r := NewWithBackend(b, Config{})
	var out titleOut
	if _, err := r.Do(context.Background(), Job{Prompt: "x"}, &out); err == nil || IsSkippable(err) || len(b.prompts) != 1 {
		t.Fatalf("Do = %v after %d attempts; want one unretried transport error", err, len(b.prompts))
	}
}

// DoText (commit and land drafts) gets the same bounded retry for a
// tool-reaching completion, and ends as ErrUnusableOutput when it keeps
// reaching.
func TestDoTextRetriesToolUse(t *testing.T) {
	b := &scriptedBackend{replies: []scriptedReply{{err: toolUse}, {text: "Fix the thing"}}}
	r := NewWithBackend(b, Config{})
	text, _, err := r.DoText(context.Background(), Job{Prompt: "write it"})
	if err != nil || text != "Fix the thing" || len(b.prompts) != 2 {
		t.Fatalf("DoText = %q, %v after %d attempts", text, err, len(b.prompts))
	}
	b = &scriptedBackend{replies: []scriptedReply{{err: toolUse}, {err: toolUse}, {err: toolUse}}}
	r = NewWithBackend(b, Config{})
	if _, _, err := r.DoText(context.Background(), Job{Prompt: "write it"}); !errors.Is(err, ErrUnusableOutput) || len(b.prompts) != 3 {
		t.Fatalf("DoText = %v after %d attempts; want ErrUnusableOutput after 3", err, len(b.prompts))
	}
	b = &scriptedBackend{replies: []scriptedReply{{err: errors.New("boom")}}}
	r = NewWithBackend(b, Config{})
	if _, _, err := r.DoText(context.Background(), Job{Prompt: "write it"}); err == nil || errors.Is(err, ErrUnusableOutput) || len(b.prompts) != 1 {
		t.Fatalf("DoText transport = %v after %d attempts", err, len(b.prompts))
	}
}
