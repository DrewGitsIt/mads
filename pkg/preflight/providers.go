package preflight

import (
	"context"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/harnesscatalog"
	"github.com/drewkidwell/mads/pkg/harnessinv"
)

// providerBinary describes how to detect and version-probe one provider's
// underlying binary. Keyed by provider.Provider.Name() in
// knownProviderBinaries below — only providers actually registered in the
// Router's provider.Registry are ever probed, and only if this package
// knows how.
type providerBinary struct {
	Bin          string
	VersionArgs  []string
	ParseVersion func(output string) (version string, ok bool)
	InstallHint  string
	// InstallURL/InstallCommand: the vendor's install page and its
	// documented macOS/Linux one-liner, verbatim — never a command of our
	// own invention.
	InstallURL     string
	InstallCommand string
	// Ready, when set, is asked before the version probe runs: a non-nil
	// error means running the binary at all would do harm, so the check
	// reports the provider not installed (with the error as detail) and
	// never probes. hermes: running hermes-acp under a home with no
	// dependency install starts a ~600 MB one (pkg/hermesinstall). Even
	// `--version`, which hermes exempts from that today
	// (venv_sync.py:363), isn't relied on.
	Ready func(path string) error
}

// knownProviderBinaries has one entry per shipped adapter, keyed by its
// provider.Registry name, built from pkg/harnesscatalog: the binary, its
// version probe and the vendor's install guidance all come from the
// catalog's YAML (docs/HARNESS-DETECTION-DESIGN.md D2). What YAML can't
// express stays here: readyChecks.
var knownProviderBinaries = fromCatalog()

// readyChecks are the Go-side Ready hooks, by adapter name: the same ones
// pkg/harnessinv runs before probing (hermes's dependency-install guard).
var readyChecks = harnessinv.ReadyChecks

func fromCatalog() map[string]providerBinary {
	out := map[string]providerBinary{}
	for _, h := range harnesscatalog.All() {
		if h.Adapter == "" {
			continue
		}
		out[h.Adapter] = providerBinary{
			Bin:            h.Bin,
			VersionArgs:    h.Version.Args,
			ParseVersion:   h.Version.ParseVersion,
			InstallHint:    h.Install.Hint,
			InstallURL:     h.Install.URL,
			InstallCommand: h.Install.Command,
			Ready:          readyChecks[h.Adapter],
		}
	}
	return out
}

func checkProviderBinary(ctx context.Context, name string, spec providerBinary) Check {
	checkName := "provider:" + name
	path, err := binlocate.Find(spec.Bin)
	if err != nil {
		return Check{
			Name: checkName, Healthy: false, NotInstalled: true,
			Detail:     spec.Bin + " not found on PATH or in known install locations",
			FixHint:    spec.InstallHint,
			InstallURL: spec.InstallURL, InstallCommand: spec.InstallCommand,
		}
	}
	if spec.Ready != nil {
		if err := spec.Ready(path); err != nil {
			return Check{
				Name: checkName, Healthy: false, NotInstalled: true,
				Detail:  "found at " + path + " but not usable here: " + err.Error(),
				FixHint: spec.InstallHint, InstallURL: spec.InstallURL, InstallCommand: spec.InstallCommand,
			}
		}
	}
	out, err := runVersion(ctx, path, spec.VersionArgs...)
	if err != nil {
		return Check{Name: checkName, Healthy: false, Detail: "found at " + path + " but version check failed: " + err.Error(), FixHint: spec.InstallHint}
	}
	version, ok := spec.ParseVersion(out)
	if !ok {
		return Check{Name: checkName, Healthy: true, Detail: "found at " + path + "; version could not be parsed from output"}
	}
	if compat, known := compatMatrix[name]; known {
		if ok, unproven, guidance := compat.evaluate(version); !ok {
			return Check{Name: checkName, Healthy: false, Warning: unproven, Detail: name + " v" + version + " detected", FixHint: guidance, Version: version}
		}
	}
	return Check{Name: checkName, Healthy: true, Detail: name + " v" + version, Version: version}
}

// ProviderInstalled reports whether provider name's binary is on this
// machine and usable — the model picker's "installed" (GET /providers),
// which leaves a provider that isn't out of the picker. It is the first
// half of checkProviderBinary: a lookup and, for hermes, the Ready check,
// both file stats, never an exec, so it is cheap enough for every listing.
// A provider this package knows no binary for (fake) is always installed.
// detail says why not, as preflight's Check.Detail would.
func ProviderInstalled(name string) (installed bool, detail string) {
	spec, known := knownProviderBinaries[name]
	if !known {
		return true, ""
	}
	path, err := binlocate.Find(spec.Bin)
	if err != nil {
		return false, spec.Bin + " not found on PATH or in known install locations"
	}
	if spec.Ready != nil {
		if err := spec.Ready(path); err != nil {
			return false, "found at " + path + " but not usable here: " + err.Error()
		}
	}
	return true, ""
}

// checkFromInventory is checkProviderBinary's answer read from the
// harness inventory instead of a fresh probe: the same rows, with the
// chosen copy's path, version and the inventory's notices.
func checkFromInventory(name string, spec providerBinary, inv harnessinv.Inventory) Check {
	checkName := "provider:" + name
	notInstalled := Check{
		Name: checkName, Healthy: false, NotInstalled: true,
		Detail:     spec.Bin + " not found on PATH or in known install locations",
		FixHint:    spec.InstallHint,
		InstallURL: spec.InstallURL, InstallCommand: spec.InstallCommand,
	}
	var h *harnessinv.Harness
	for i := range inv.Harnesses {
		if inv.Harnesses[i].Adapter == name {
			h = &inv.Harnesses[i]
		}
	}
	if h == nil {
		return notInstalled
	}
	var chosen *harnessinv.Copy
	for i := range h.Copies {
		if h.Copies[i].Chosen {
			chosen = &h.Copies[i]
		}
	}
	if chosen == nil {
		for _, c := range h.Copies {
			if c.DesktopApp {
				notInstalled.Detail += " (" + c.Path + " is the desktop app, not the CLI)"
				break
			}
		}
		return notInstalled
	}
	path := chosen.Path
	if chosen.Unusable != "" {
		notInstalled.Detail = "found at " + path + " but not usable here: " + chosen.Unusable
		return notInstalled
	}
	if chosen.Version == "" {
		if chosen.VersionError == harnessinv.NoVersionInOutput {
			return Check{Name: checkName, Healthy: true, Detail: "found at " + path + "; version could not be parsed from output", Path: path}
		}
		return Check{Name: checkName, Healthy: false, Detail: "found at " + path + " but version check failed: " + chosen.VersionError, FixHint: spec.InstallHint, Path: path}
	}
	version := chosen.Version
	if compat, known := compatMatrix[name]; known {
		if ok, unproven, guidance := compat.evaluate(version); !ok {
			return Check{Name: checkName, Healthy: false, Warning: unproven, Detail: name + " v" + version + " detected", FixHint: guidance, Version: version, Path: path}
		}
	}
	return Check{Name: checkName, Healthy: true, Detail: name + " v" + version, Version: version, Path: path}
}
