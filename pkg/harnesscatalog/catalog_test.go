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
	if want := []string{"antigravity", "claude-code", "codex", "goose", "hermes", "kiro-cli"}; !slices.Equal(adapters, want) {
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
	if h, ok := ByID("qwen"); !ok || h.Adapter != "" {
		t.Errorf("qwen should be detect-only: %+v, %v", h, ok)
	}
	if h, ok := ByAdapter("antigravity"); !ok || h.ID != "agy" || h.Bin != "agy" {
		t.Errorf("ByAdapter(antigravity) = %+v, %v", h, ok)
	}
	// Gemini CLI stopped serving consumer accounts on 2026-06-18; agy
	// replaced it (docs/ANTIGRAVITY-ADAPTER-DESIGN.md decision 8).
	if _, ok := ByID("gemini"); ok {
		t.Error("the gemini entry was dropped")
	}
	if _, ok := ByBin("gemini"); ok {
		t.Error("no entry should claim the gemini binary")
	}
}

func TestAgyEntry(t *testing.T) {
	h, ok := ByID("agy")
	if !ok {
		t.Fatal("no agy entry")
	}
	if h.DisplayName != "Antigravity (Gemini)" || h.Adapter != "antigravity" || h.Bin != "agy" {
		t.Errorf("agy = %q / %q / %q", h.DisplayName, h.Adapter, h.Bin)
	}
	if !slices.Equal(h.Locations, []string{"~/.local/bin/agy"}) {
		t.Errorf("locations = %v", h.Locations)
	}
	if !slices.Equal(h.Version.Args, []string{"--version"}) {
		t.Errorf("version args = %v", h.Version.Args)
	}
	for out, want := range map[string]string{"1.6.3": "1.6.3", "1.6.3\n": "1.6.3"} {
		if got, ok := h.Version.ParseVersion(out); !ok || got != want {
			t.Errorf("ParseVersion(%q) = %q, %v; want %q", out, got, ok, want)
		}
	}
	get := func(k string) string { return map[string]string{"HOME": "/home/u"}[k] }
	if got := h.ConfigHome(get); got != "/home/u/.gemini/antigravity-cli" {
		t.Errorf("config home = %q", got)
	}
	// One existence-only marker; never `agy login --status` (network).
	if len(h.Auth) != 1 || h.Auth[0].File != "antigravity-oauth-token-unified" || h.Auth[0].Means != "signed_in" || h.Auth[0].Note == "" {
		t.Errorf("auth = %+v", h.Auth)
	}
	if got := h.ChannelOf("/home/u/.local/bin/agy"); got != "agy-installer" {
		t.Errorf("ChannelOf(installer copy) = %q", got)
	}
	if got := h.ChannelOf("/opt/elsewhere/agy"); got != "" {
		t.Errorf("ChannelOf(unknown copy) = %q", got)
	}
	// The vendor's guidance, verbatim.
	if h.Install.URL != "https://antigravity.google/docs/getting-started?tab=cli" ||
		h.Install.Command != "curl -fsSL https://antigravity.google/cli/install.sh | bash" ||
		!strings.Contains(h.Install.Hint, "~/.local/bin/agy") {
		t.Errorf("install = %+v", h.Install)
	}
	// Closed source: no latest source. The installer's copy updates with
	// `agy update`; an unrecognised copy gets no command.
	if h.Updates.Latest != (Latest{}) {
		t.Errorf("latest = %+v; want none", h.Updates.Latest)
	}
	if a, ok := h.UpdateFor("agy-installer"); !ok || !slices.Equal(a.Run, []string{"update"}) || a.Bin != "" {
		t.Errorf("agy-installer update = %+v, %v", a, ok)
	}
	if _, ok := h.UpdateFor(""); ok {
		t.Error("an unrecognised agy copy must not get agy update")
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
		"unknown track":                 {"demo.yaml", valid + "updates: {channels: {\"*\": {run: [update], track: nope}}}\n", "no track"},
		"two track sources":             {"demo.yaml", valid + "updates: {tracks: {brew: {cask: a, formula: b}}}\n", "one source"},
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
