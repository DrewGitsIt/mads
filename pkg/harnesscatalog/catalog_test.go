package harnesscatalog

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/drewkidwell/mads/pkg/agentenv"
)

func TestEmbeddedCatalogLoads(t *testing.T) {
	hs, err := Load(files)
	if err != nil {
		t.Fatalf("embedded catalog: %v", err)
	}
	var adapters []string
	for _, h := range hs {
		if h.Adapter != "" {
			adapters = append(adapters, h.Adapter)
		}
	}
	slices.Sort(adapters)
	// One entry per shipped adapter, keyed by its provider.Registry name.
	if want := []string{"claude-code", "codex", "goose", "hermes", "kiro-cli"}; !slices.Equal(adapters, want) {
		t.Errorf("adapters = %v; want %v", adapters, want)
	}
	if len(hs) <= len(adapters) {
		t.Errorf("%d entries; want detect-only harnesses too", len(hs))
	}
}

// A supported harness's config home is only the user's if pkg/shellenv
// adopts the variable that relocates it and isolated mode passes it.
func TestAdapterHomeVarsAreAdoptedAndPassedThrough(t *testing.T) {
	for _, h := range All() {
		if h.Adapter == "" {
			continue
		}
		paths := append([]string{h.Config.Home}, h.Locations...)
		for _, p := range paths {
			for _, v := range EnvVars(p) {
				if !slices.Contains(agentenv.HarnessHomeVars, v) {
					t.Errorf("%s reads $%s (%q), which agentenv.HarnessHomeVars lacks", h.ID, v, p)
				}
			}
		}
	}
}

func TestLookups(t *testing.T) {
	if h, ok := ByAdapter("codex"); !ok || h.Bin != "codex" {
		t.Errorf("ByAdapter(codex) = %+v, %v", h, ok)
	}
	if h, ok := ByBin("hermes-acp"); !ok || h.ID != "hermes" {
		t.Errorf("ByBin(hermes-acp) = %+v, %v", h, ok)
	}
	if _, ok := ByAdapter("fake"); ok {
		t.Error("the fake provider has no catalog entry")
	}
	if h, ok := ByID("gemini"); !ok || h.Adapter != "" {
		t.Errorf("gemini should be detect-only: %+v, %v", h, ok)
	}
}

const valid = `schema: 1
id: demo
display_name: Demo
bin: demo
locations: [~/.local/bin/demo]
version: { args: [--version], parse: semverish }
`

func loadOne(t *testing.T, name, body string) error {
	t.Helper()
	_, err := Load(fstest.MapFS{"harnesses/" + name: {Data: []byte(body)}})
	return err
}

func TestValidation(t *testing.T) {
	if err := loadOne(t, "demo.yaml", valid); err != nil {
		t.Fatalf("valid file refused: %v", err)
	}
	cases := map[string]struct{ file, body, want string }{
		"unknown key":                   {"demo.yaml", valid + "locatoins: []\n", "locatoins"},
		"newer schema":                  {"demo.yaml", strings.Replace(valid, "schema: 1", "schema: 2", 1), "update mads"},
		"id vs file name":               {"other.yaml", valid, "match the file name"},
		"relative location":             {"demo.yaml", strings.Replace(valid, "~/.local/bin/demo", "bin/demo", 1), "absolute"},
		"glob location":                 {"demo.yaml", strings.Replace(valid, "~/.local/bin/demo", "/opt/*/demo", 1), "globs"},
		"wrong binary name":             {"demo.yaml", strings.Replace(valid, "~/.local/bin/demo", "~/.local/bin/other", 1), "binary name"},
		"mid-path variable":             {"demo.yaml", strings.Replace(valid, "~/.local/bin/demo", "/opt/$X/demo", 1), "leading"},
		"bad parse":                     {"demo.yaml", strings.Replace(valid, "semverish", "fancy", 1), "semverish or raw"},
		"adapter needs hint":            {"demo.yaml", valid + "adapter: demo\n", "install.hint"},
		"relative auth":                 {"demo.yaml", valid + "auth: [{file: a.json, means: signed_in}]\n", "no config.home"},
		"update for an unknown channel": {"demo.yaml", valid + "updates: {channels: {nope: {run: [update]}}}\n", "not one of this harness's channels"},
		"update with two actions":       {"demo.yaml", valid + "updates: {channels: {\"*\": {run: [update], manual: x}}}\n", "exactly one of"},
		"two latest sources":            {"demo.yaml", valid + "updates: {latest: {npm: a, github: b/c}}\n", "one source"},
		"bad github repo":               {"demo.yaml", valid + "updates: {latest: {github: nope}}\n", "owner/repo"},
		"command path":                  {"demo.yaml", valid + "updates: {channels: {\"*\": {command: [/usr/bin/brew, upgrade]}}}\n", "bare program name"},
	}
	for name, c := range cases {
		err := loadOne(t, c.file, c.body)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v; want one mentioning %q", name, err, c.want)
		}
	}

	dup := fstest.MapFS{
		"harnesses/demo.yaml":  {Data: []byte(valid)},
		"harnesses/demo2.yaml": {Data: []byte(strings.Replace(valid, "id: demo", "id: demo2", 1))},
	}
	if _, err := Load(dup); err == nil || !strings.Contains(err.Error(), "duplicate bin:demo") {
		t.Errorf("two entries for one binary: err = %v", err)
	}
}

func TestExpand(t *testing.T) {
	env := map[string]string{"HOME": "/home/u", "CODEX_HOME": "/data/codex"}
	get := func(k string) string { return env[k] }
	cases := map[string]string{
		"${CODEX_HOME:-~/.codex}/auth.json": "/data/codex/auth.json",
		"${KIRO_HOME:-~/.kiro}":             "/home/u/.kiro",
		"~/.local/bin/x":                    "/home/u/.local/bin/x",
		"/opt/x":                            "/opt/x",
		"${GEMINI_CLI_HOME:-~}/.gemini":     "/home/u/.gemini",
	}
	for in, want := range cases {
		if got, ok := Expand(in, get); !ok || got != want {
			t.Errorf("Expand(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	if got, ok := Expand("${UNSET_VAR}/x", get); ok {
		t.Errorf("Expand of an unset variable with no default = %q; want not ok", got)
	}

	codex, _ := ByID("codex")
	if got := codex.ConfigHome(get); got != "/data/codex" {
		t.Errorf("codex ConfigHome = %q", got)
	}
	locs := codex.ExpandedLocations(get)
	if !slices.Contains(locs, filepath.Join("/data/codex", "packages/standalone/current/bin/codex")) {
		t.Errorf("codex locations don't honour CODEX_HOME: %v", locs)
	}
}

func TestChannelOf(t *testing.T) {
	codex, _ := ByID("codex")
	for path, want := range map[string]string{
		"/home/u/.codex/packages/standalone/releases/0.172.0-x86_64/bin/codex": "codex-standalone",
		"/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex":     "chatgpt-app",
		"/somewhere/else/codex": "",
	} {
		if got := codex.ChannelOf(path); got != want {
			t.Errorf("ChannelOf(%q) = %q; want %q", path, got, want)
		}
	}
}

func TestParseVersion(t *testing.T) {
	semver := Version{Parse: "semverish"}
	for out, want := range map[string]string{
		"2.1.322 (Claude Code)":                            "2.1.322",
		"codex-cli 0.171.0-alpha.13":                       "0.171.0",
		" 1.57.1\n":                                        "1.57.1",
		"crush version v0.104.0":                           "0.104.0",
		"GitHub Copilot CLI 1.0.88.\nRun 'copilot update'": "1.0.88",
	} {
		if got, ok := semver.ParseVersion(out); !ok || got != want {
			t.Errorf("semverish(%q) = %q, %v; want %q", out, got, ok, want)
		}
	}
	if _, ok := semver.ParseVersion("grok"); ok {
		t.Error("semverish parsed a non-version")
	}
	raw := Version{Parse: "raw"}
	if got, ok := raw.ParseVersion("\n2026.11.30-ab12cd\n"); !ok || got != "2026.11.30-ab12cd" {
		t.Errorf("raw = %q, %v", got, ok)
	}
}

func TestUpdateFor(t *testing.T) {
	goose, _ := ByID("goose")
	if a, ok := goose.UpdateFor("goose-desktop"); !ok || a.Manual == "" {
		t.Errorf("goose-desktop = %+v, %v; want a manual note (never goose update)", a, ok)
	}
	if a, ok := goose.UpdateFor("homebrew"); !ok || a.Command[0] != "brew" {
		t.Errorf("homebrew = %+v, %v", a, ok)
	}
	if _, ok := goose.UpdateFor("something-else"); ok {
		t.Error("goose has no fallback: an unknown channel must not get goose update")
	}
	codex, _ := ByID("codex")
	if a, ok := codex.UpdateFor(""); !ok || a.Run[0] != "update" {
		t.Errorf("codex unknown channel = %+v, %v; want the * fallback", a, ok)
	}
}
