package job

import "github.com/drewkidwell/mads/services/router/internal/reaction"

// Reactors are the Router's owed-once reactions over jobs' Deps, as
// main.go runs them on one reaction.Engine (docs/REACTIONS-DESIGN.md).
// resolveFastModel gates synthesis on a configured endpoint.
func Reactors(jobs *Runner, resolveFastModel FastModelResolver) []reaction.Reactor {
	return []reaction.Reactor{
		NewDigestReactor(jobs),
		NewSignalReactor(jobs),
		NewFolderNoticeReactor(jobs),
		NewSynthesisReactor(jobs, resolveFastModel),
	}
}
