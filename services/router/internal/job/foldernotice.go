package job

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/linkwrap"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
)

// folderNoticeMaxFiles caps how many changed files the notice names; the
// rest are counted.
const folderNoticeMaxFiles = 20

// FolderNoticeReactor is the folder-change notice reaction
// (docs/REACTIONS-DESIGN.md, "Folder-change notices"), keyed by session: a
// pipeline task merged into an isolated session's folder while its agent
// was still working (docs/SESSION-WORKTREES-DESIGN.md D8, merge.completed
// with waited_out, not a Land) is owed one system-attributed message
// naming the files that changed under it, so it re-reads them before
// editing over the merge. The pipeline process can't reach the session
// child; the Router can.
//
// The notice is for the agent that was working when the merge landed, so
// it is owed only while the session is live and hasn't started since the
// merge; otherwise it is consumed (a later run starts from the files as
// they are, and the conversation's card already says what changed).
// Delivered through the child's injection queue, so a mid-turn agent reads
// it when its turn ends. A failed delivery to a live session is a Retry.
type FolderNoticeReactor struct {
	jobs *Runner
}

// NewFolderNoticeReactor builds the folder-change notice reaction over
// jobs' Deps (the Data Service, the session resolver).
func NewFolderNoticeReactor(jobs *Runner) *FolderNoticeReactor {
	return &FolderNoticeReactor{jobs: jobs}
}

func (r *FolderNoticeReactor) Name() contracts.Reactor { return contracts.ReactorFolderNotice }

func (r *FolderNoticeReactor) Types() []contracts.EventType {
	return []contracts.EventType{contracts.MergeCompleted}
}

// Debounce is none: the agent should hear before it edits again.
func (r *FolderNoticeReactor) Debounce(context.Context) time.Duration { return 0 }

// Keys is env's session, for a merge that calls for a notice.
func (r *FolderNoticeReactor) Keys(_ context.Context, env contracts.Envelope) ([]string, error) {
	if _, ok := folderMergeFor(env); !ok || env.SessionID == "" {
		return nil, nil
	}
	return []string{env.SessionID}, nil
}

// Subject is the session itself.
func (r *FolderNoticeReactor) Subject(_ context.Context, key string) (string, error) {
	return key, nil
}

// folderMerge is one merge.completed that calls for a notice.
type folderMerge struct {
	seq       int64
	taskTitle string
	files     []string
}

// folderMergeFor reads env as a notice-worthy merge: waited out, not a
// session Land, with files to name.
func folderMergeFor(env contracts.Envelope) (folderMerge, bool) {
	var p struct {
		Kind      string   `json:"kind"`
		WaitedOut bool     `json:"waited_out"`
		Files     []string `json:"files"`
		TaskTitle string   `json:"task_title"`
	}
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		log.Printf("folder notice: decode merge.completed payload for %s (seq %d): %v", env.SessionID, env.Seq, err)
		return folderMerge{}, false
	}
	if !p.WaitedOut || p.Kind == "land" || len(p.Files) == 0 {
		return folderMerge{}, false
	}
	return folderMerge{seq: env.Seq, taskTitle: p.TaskTitle, files: p.Files}, true
}

// Reconcile tells session key's live agent about each owed merge it was
// working through, oldest first.
func (r *FolderNoticeReactor) Reconcile(ctx context.Context, key string, owed reaction.Owed) reaction.Outcome {
	var out reaction.Outcome
	if err := r.jobs.Run(ctx, func(ctx context.Context, deps Deps) error {
		out = r.reconcile(ctx, deps, key, owed)
		return nil
	}); err != nil {
		return reaction.Retry{Err: err}
	}
	return out
}

func (r *FolderNoticeReactor) reconcile(ctx context.Context, deps Deps, key string, owed reaction.Owed) reaction.Outcome {
	consume := reaction.Consumed{Through: owed.Through()}
	var merges []folderMerge
	for _, env := range owed.Events {
		if m, ok := folderMergeFor(env); ok {
			merges = append(merges, m)
		}
	}
	if len(merges) == 0 || deps.Resolver == nil {
		return consume
	}
	addr, live := deps.Resolver.SessionAddr(key)
	if !live {
		return consume // not running: a later run starts from the files as they are
	}
	lastStart, err := lastAgentStart(ctx, deps.Data, key, merges[0].seq)
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("folder notice: read starts: %w", err)}
	}
	attribution := contracts.Attribution{
		SourceName: implicitSourceName, Kind: linkwrap.KindNotice, Relation: linkwrap.RelationPipelineRun,
	}
	delivered := owed.Marker
	for _, m := range merges {
		if m.seq < lastStart {
			continue // the run it was for has ended
		}
		if err := deliverDigest(ctx, addr, FolderNotice(m.taskTitle, m.files), attribution); err != nil {
			// Keep what was delivered: the marker moves past it, and the
			// rest stays owed.
			if delivered > owed.Marker {
				if _, aerr := deps.Data.AdvanceReactorCursor(ctx, contracts.ReactorFolderNotice, key, owed.Marker, delivered); aerr != nil {
					log.Printf("folder notice: %s: move the marker past what was delivered: %v (it may be delivered again)", key, aerr)
				}
			}
			return reaction.Retry{Err: fmt.Errorf("folder notice: deliver to %s: %w", key, err)}
		}
		delivered = m.seq
	}
	return consume
}

// FolderNotice is the message a folder-change notice sends.
func FolderNotice(taskTitle string, files []string) string {
	task := "A pipeline task"
	if t := strings.TrimSpace(taskTitle); t != "" {
		task = fmt.Sprintf("The pipeline task %q", t)
	}
	shown := files
	if len(shown) > folderNoticeMaxFiles {
		shown = shown[:folderNoticeMaxFiles]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s merged into your folder while you were working; these files changed:\n", task)
	for _, f := range shown {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	if more := len(files) - len(shown); more > 0 {
		fmt.Fprintf(&b, "- … and %d more\n", more)
	}
	b.WriteString("Re-read them before editing.")
	return b.String()
}
