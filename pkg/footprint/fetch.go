package footprint

import (
	"context"
	"slices"
	"time"
)

// fetchTimeout bounds one repo's fetch; the Router fetches repos in
// parallel and a hung remote must not hold the refresh.
const fetchTimeout = 20 * time.Second

// fetch fetches origin (else the first remote). It writes FETCH_HEAD on
// purpose: its mtime is FootprintCentral.FetchedAt.
func fetch(ctx context.Context, repo string) error {
	out, err := git(ctx, repo, "remote")
	if err != nil {
		return err
	}
	remotes := lines(out)
	if len(remotes) == 0 {
		return nil
	}
	remote := remotes[0]
	if slices.Contains(remotes, "origin") {
		remote = "origin"
	}
	_, err = gitTimed(ctx, fetchTimeout, repo, "fetch", "--quiet", remote)
	return err
}
