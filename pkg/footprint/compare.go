package footprint

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// Compare counts commits only in a, only in b, and shared — all excluding
// commits reachable from central — and finds where they part. a and b are
// local branch names (bare, or "refs/heads/…"); they come from HTTP query
// params, so anything else is rejected and every ref reaches git fully
// qualified after --end-of-options.
func Compare(ctx context.Context, repo, central, a, b string) (contracts.FootprintCompare, error) {
	res := contracts.FootprintCompare{A: a, B: b}
	refA, err := localBranchRef(ctx, repo, a)
	if err != nil {
		return res, err
	}
	refB, err := localBranchRef(ctx, repo, b)
	if err != nil {
		return res, err
	}
	shaA, err := resolveCommit(ctx, repo, refA)
	if err != nil {
		return res, err
	}
	shaB, err := resolveCommit(ctx, repo, refB)
	if err != nil {
		return res, err
	}
	centralSHA, err := resolveCommit(ctx, repo, central)
	if err != nil {
		return res, err
	}
	// a...b is the symmetric difference: left = only in a, right = only
	// in b. ^central drops what central already has.
	o, err := git(ctx, repo, "rev-list", "--left-right", "--count", "--end-of-options", shaA+"..."+shaB, "^"+centralSHA)
	if err != nil {
		return res, err
	}
	f := strings.Fields(o)
	if len(f) != 2 {
		return res, fmt.Errorf("footprint: unexpected rev-list --left-right output %q", o)
	}
	if res.OnlyA, err = strconv.Atoi(f[0]); err != nil {
		return res, err
	}
	if res.OnlyB, err = strconv.Atoi(f[1]); err != nil {
		return res, err
	}
	o, err = git(ctx, repo, "rev-list", "--count", "--end-of-options", shaA, shaB, "^"+centralSHA)
	if err != nil {
		return res, err
	}
	union, err := strconv.Atoi(strings.TrimSpace(o))
	if err != nil {
		return res, err
	}
	res.Shared = union - res.OnlyA - res.OnlyB
	mb, err := mergeBaseGit(ctx, repo, shaA, shaB)
	if err != nil || mb == "" {
		return res, err
	}
	res.MergeBase = mb
	o, err = git(ctx, repo, "show", "-s", "--format=%ct", "--end-of-options", mb)
	if err != nil {
		return res, err
	}
	ct, err := strconv.ParseInt(strings.TrimSpace(o), 10, 64)
	if err != nil {
		return res, err
	}
	t := time.Unix(ct, 0).UTC()
	res.PartAt = &t
	return res, nil
}

// localBranchRef turns a branch name from a caller into its full ref,
// refusing anything that isn't a well-formed, existing local branch.
func localBranchRef(ctx context.Context, repo, name string) (string, error) {
	short := strings.TrimPrefix(name, "refs/heads/")
	if short == "" || strings.HasPrefix(short, "-") || strings.ContainsAny(short, " \t\n\x00") {
		return "", fmt.Errorf("footprint: %q is not a local branch name", name)
	}
	ref := "refs/heads/" + short
	if _, err := git(ctx, repo, "check-ref-format", ref); err != nil {
		return "", fmt.Errorf("footprint: %q is not a local branch name", name)
	}
	if _, err := git(ctx, repo, "show-ref", "--verify", "--quiet", ref); err != nil {
		return "", fmt.Errorf("footprint: no local branch %q", short)
	}
	return ref, nil
}
