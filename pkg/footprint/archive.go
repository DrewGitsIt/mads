package footprint

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/sessionwt"
)

// Archived branch tips live at
//
//	refs/mads/archive/<YYYY-MM-DD>[-N]/<branch>
//
// <YYYY-MM-DD> is the UTC date the branch was removed; <branch> is the
// branch name verbatim (slashes and all). When that ref already exists with
// a different commit (the same branch name removed twice in a day) — or
// can't be created because of a ref directory/file clash — the date
// component gets a -2, -3, … suffix instead of the branch name, so the
// branch is always recovered exactly: a branch really named "fix-2" is never
// mistaken for a second "fix".
//
// Archive time is day precision: ArchivedAt is midnight UTC of that date,
// so an archive is kept between 30 and 31 days. That keeps the ref name the
// only record (no reflog or side file to lose or get out of step).
//
// Refs under the prefix that don't follow this layout aren't mads' and are
// neither listed nor swept.

// archiveDateLayout is the ref's date component.
const archiveDateLayout = "2006-01-02"

// archiveMaxSuffix bounds the -N search for a free archive ref.
const archiveMaxSuffix = 100

// archiveRefName is the n-th (1 = unsuffixed) archive ref for branch.
func archiveRefName(at time.Time, n int, branch string) string {
	dir := at.UTC().Format(archiveDateLayout)
	if n > 1 {
		dir += "-" + strconv.Itoa(n)
	}
	return contracts.FootprintArchivePrefix + dir + "/" + branch
}

// parseArchiveRef splits an archive ref into the branch, the archive date
// and its -N suffix (1 when none). ok is false for anything not in the
// layout above.
func parseArchiveRef(ref string) (branch string, at time.Time, n int, ok bool) {
	rest, found := strings.CutPrefix(ref, contracts.FootprintArchivePrefix)
	if !found {
		return "", time.Time{}, 0, false
	}
	dir, branch, found := strings.Cut(rest, "/")
	if !found || branch == "" || len(dir) < len(archiveDateLayout) {
		return "", time.Time{}, 0, false
	}
	at, err := time.Parse(archiveDateLayout, dir[:len(archiveDateLayout)])
	if err != nil {
		return "", time.Time{}, 0, false
	}
	n = 1
	if suf := dir[len(archiveDateLayout):]; suf != "" {
		digits, found := strings.CutPrefix(suf, "-")
		v, err := strconv.Atoi(digits)
		if !found || err != nil || v < 2 || strconv.Itoa(v) != digits {
			return "", time.Time{}, 0, false
		}
		n = v
	}
	return branch, at.UTC(), n, true
}

// archiveTip saves tip under a free archive ref for branch and returns the
// ref. An existing ref already holding tip is reused (re-running a cleanup
// doesn't pile up copies). Refs are only ever created, never overwritten:
// update-ref with an empty old value fails if the ref appeared meanwhile.
// Caller holds the repo lock.
func archiveTip(ctx context.Context, repo string, now time.Time, branch, tip string) (string, error) {
	var lastErr error
	for n := 1; n <= archiveMaxSuffix; n++ {
		ref := archiveRefName(now, n, branch)
		if cur, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", ref); err == nil && cur != "" {
			if cur == tip {
				return ref, nil
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		_, err := git(ctx, repo, "update-ref", "-m", "mads footprint: archive "+branch, ref, tip, "")
		if err == nil {
			return ref, nil
		}
		lastErr = err
	}
	return "", fmt.Errorf("no free archive ref for %s: %w", branch, lastErr)
}

// archiveEntry is one listed archive ref with its sort keys.
type archiveEntry struct {
	contracts.FootprintArchived
	n int
}

// listArchiveRepo lists one repo's archive refs (unsorted).
func listArchiveRepo(ctx context.Context, repo string) ([]archiveEntry, error) {
	out, err := git(ctx, repo, "for-each-ref",
		"--format=%(refname)%00%(objectname)%00%(contents:subject)",
		contracts.FootprintArchivePrefix)
	if err != nil {
		return nil, err
	}
	var res []archiveEntry
	for _, l := range lines(out) {
		f := strings.SplitN(l, "\x00", 3)
		if len(f) < 2 {
			continue
		}
		branch, at, n, ok := parseArchiveRef(f[0])
		if !ok {
			continue
		}
		e := archiveEntry{n: n, FootprintArchived: contracts.FootprintArchived{
			Repo:       repo,
			Branch:     branch,
			Ref:        f[0],
			Tip:        f[1],
			ArchivedAt: at,
			ExpiresAt:  at.Add(contracts.FootprintArchiveRetention),
		}}
		if len(f) == 3 {
			e.Subject = f[2]
		}
		res = append(res, e)
	}
	return res, nil
}

// ListArchive lists archived branch tips (refs/mads/archive/*) across repos,
// newest first (same day: the later -N copy first; then by repo, branch).
// A repo that can't be read is left out.
func ListArchive(ctx context.Context, repos []string) []contracts.FootprintArchived {
	var all []archiveEntry
	seen := map[string]bool{}
	for _, repo := range repos {
		if seen[repo] {
			continue
		}
		seen[repo] = true
		es, err := listArchiveRepo(ctx, repo)
		if err != nil {
			continue
		}
		all = append(all, es...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if !a.ArchivedAt.Equal(b.ArchivedAt) {
			return a.ArchivedAt.After(b.ArchivedAt)
		}
		if a.n != b.n {
			return a.n > b.n
		}
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		return a.Branch < b.Branch
	})
	out := make([]contracts.FootprintArchived, 0, len(all))
	for _, e := range all {
		out = append(out, e.FootprintArchived)
	}
	return out
}

// Restore recreates the archived branch at its tip (no folder). It refuses
// when a branch of that name already exists.
//
// Only refs in the archive layout are accepted, and the archive ref is kept
// (it expires on its own), so a restore can be repeated after deleting the
// branch again. Runs under the repo lock.
func Restore(ctx context.Context, repo, ref string) (string, error) {
	if !strings.HasPrefix(ref, contracts.FootprintArchivePrefix) {
		return "", fmt.Errorf("%s is not an archived branch", ref)
	}
	branch, _, _, ok := parseArchiveRef(ref)
	if !ok {
		return "", fmt.Errorf("%s is not an archived branch", ref)
	}
	if _, err := git(ctx, repo, "check-ref-format", "--branch", branch); err != nil {
		return "", fmt.Errorf("%q isn't a valid branch name", branch)
	}
	err := sessionwt.WithLock(ctx, repo, func() error {
		tip, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if err != nil || tip == "" {
			return fmt.Errorf("no archived tip at %s", ref)
		}
		if _, exists := branchTip(ctx, repo, branch); exists {
			return fmt.Errorf("a branch named %s already exists", branch)
		}
		if _, err := git(ctx, repo, "branch", "--", branch, tip); err != nil {
			return fmt.Errorf("couldn't create %s: %w", branch, err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return branch, nil
}

// SweepArchive deletes archive refs older than contracts.FootprintArchiveRetention.
//
// An archive goes once ExpiresAt is before now. Each delete names the
// commit it expects (update-ref -d <ref> <tip>), so a ref rewritten since
// the listing is left alone. Runs under each repo's lock; returns how many
// refs were deleted and every repo's error joined.
func SweepArchive(ctx context.Context, repos []string, now time.Time) (int, error) {
	count := 0
	var errs []error
	seen := map[string]bool{}
	for _, repo := range repos {
		if seen[repo] {
			continue
		}
		seen[repo] = true
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		err := sessionwt.WithLock(ctx, repo, func() error {
			es, err := listArchiveRepo(ctx, repo)
			if err != nil {
				return err
			}
			var rerrs []error
			for _, e := range es {
				if !e.ExpiresAt.Before(now) {
					continue
				}
				if _, err := git(ctx, repo, "update-ref", "-d", e.Ref, e.Tip); err != nil {
					rerrs = append(rerrs, err)
					continue
				}
				count++
			}
			return errors.Join(rerrs...)
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("sweep %s: %w", repo, err))
		}
	}
	return count, errors.Join(errs...)
}
