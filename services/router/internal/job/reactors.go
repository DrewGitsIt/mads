package job

import "github.com/drewkidwell/mads/services/router/internal/reaction"

// Reactors are the Router's owed-once reactions over jobs' Deps, as
// main.go runs them on one reaction.Engine (docs/REACTIONS-DESIGN.md).
func Reactors(jobs *Runner) []reaction.Reactor {
	return []reaction.Reactor{
		NewDigestReactor(jobs),
		NewSignalReactor(jobs),
		NewFolderNoticeReactor(jobs),
		NewSynthesisReactor(jobs),
	}
}
