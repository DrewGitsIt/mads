package preflight

import "github.com/drewkidwell/mads/pkg/shellenv"

// checkShellEnv reports where this mads got its PATH from
// (docs/HARNESS-DETECTION-DESIGN.md, decision 2: silent capture, with a
// line saying where PATH came from). A skipped capture (hermetic runs,
// MADS_SHELL_ENV=off) has no row; a failed one is a caution, since mads
// still works off its own PATH and binlocate's known locations.
func checkShellEnv(r *shellenv.Result) (Check, bool) {
	if r == nil || r.Source == shellenv.SourceSkipped {
		return Check{}, false
	}
	c := Check{Name: "shell_env", Detail: r.Summary()}
	if r.Source == shellenv.SourceFailed {
		c.Warning = true
		c.FixHint = "mads couldn't read your shell's PATH, so harnesses installed in directories your shell adds (~/.local/bin, nvm, Homebrew) may not be found. Check that " + r.Shell + " starts without waiting for input, then restart mads."
		return c, true
	}
	c.Healthy = true
	return c, true
}
