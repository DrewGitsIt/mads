package footprint

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// Helpers for the automation's receipts and Undo (docs/FOOTPRINT-DESIGN.md,
// "Cleaned up is a receipt"). All read-only.

// FoundInMainAt is when the work whose tip is tip landed in central: the
// commit time of the first commit on central's first-parent line that
// contains tip. For a branch merged with a merge commit that is the merge;
// for a fast-forward it is the tip itself (central's line runs through it).
// central is the repo's central ref ("main", "origin/main").
//
// ok is false when tip is not an ancestor of central: work that landed as a
// squash or by equal patches has no commit that contains it, and a receipt
// then says nothing about when rather than guess.
func FoundInMainAt(ctx context.Context, repo, central, tip string) (time.Time, bool) {
	if repo == "" || central == "" || tip == "" {
		return time.Time{}, false
	}
	if _, err := git(ctx, repo, "merge-base", "--is-ancestor", tip, central); err != nil {
		return time.Time{}, false
	}
	// Oldest first: the first commit of central's first-parent line that has
	// tip in its history. --ancestry-path keeps only commits descended from
	// tip; tip itself is excluded by the range, so fall back to it when tip
	// is on the line (no such commit, or central is tip).
	out, err := git(ctx, repo, "rev-list", "--first-parent", "--ancestry-path", "--reverse", "--format=%H %ct", tip+".."+central)
	var first string
	if err == nil {
		for _, l := range lines(out) {
			if strings.HasPrefix(l, "commit ") {
				continue
			}
			first = l
			break
		}
	}
	// The first-parent line may not pass through tip's own merge point (tip
	// sits on a side branch); then the first descendant on the line is the
	// merge, which is what we want. When tip is itself on the line, the
	// first descendant is its successor: use tip's own time instead.
	onLine := false
	if line, lerr := git(ctx, repo, "rev-list", "--first-parent", central); lerr == nil {
		for _, h := range lines(line) {
			if h == tip {
				onLine = true
				break
			}
		}
	}
	if onLine || first == "" {
		first = ""
		if s, err := git(ctx, repo, "show", "-s", "--format=%H %ct", tip); err == nil {
			first = s
		}
	}
	fields := strings.Fields(first)
	if len(fields) != 2 {
		return time.Time{}, false
	}
	var sec int64
	if _, err := fmt.Sscanf(fields[1], "%d", &sec); err != nil {
		return time.Time{}, false
	}
	return time.Unix(sec, 0).UTC(), true
}

// ArchiveExpiry is when the archive ref ref is swept: its date plus
// contracts.FootprintArchiveRetention (SweepArchive's rule). ok is false for
// a ref outside the archive layout.
func ArchiveExpiry(ref string) (time.Time, bool) {
	_, at, _, ok := parseArchiveRef(ref)
	if !ok {
		return time.Time{}, false
	}
	return at.Add(contracts.FootprintArchiveRetention), true
}

// RestorePreflight says what would stop restoring refs into repo, without
// changing anything: the branch names that now exist again (taken), and the
// refs whose archived tip is gone (missing). Restore itself re-checks under
// the repo lock; this is for refusing a multi-ref Undo before it restores
// any.
func RestorePreflight(ctx context.Context, repo string, refs []string) (taken, missing []string) {
	for _, ref := range refs {
		branch, _, _, ok := parseArchiveRef(ref)
		if !ok {
			missing = append(missing, ref)
			continue
		}
		if _, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
			missing = append(missing, ref)
			continue
		}
		if _, exists := branchTip(ctx, repo, branch); exists {
			taken = append(taken, branch)
		}
	}
	return taken, missing
}
