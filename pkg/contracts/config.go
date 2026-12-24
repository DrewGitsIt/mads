package contracts

import (
	"fmt"
	"net/url"
	"strings"
)

// AgentSelectionMode controls how a session picks its agent (HANDOFF §2.1 /
// docs/REBUILD-SPEC.md §10): light does minimal agent-matching, full runs
// the complete selection pipeline.
type AgentSelectionMode string

const (
	AgentSelectionLight AgentSelectionMode = "light"
	AgentSelectionFull  AgentSelectionMode = "full"
)

// AgentSelectionModes is the full registry, for validation and enumeration.
var AgentSelectionModes = []AgentSelectionMode{AgentSelectionLight, AgentSelectionFull}

// Valid reports whether m is a registered agent selection mode.
func (m AgentSelectionMode) Valid() bool {
	for _, v := range AgentSelectionModes {
		if m == v {
			return true
		}
	}
	return false
}

// ModelTier is the default cost/capability tier new sessions bind to
// (HANDOFF §2.1 / docs/REBUILD-SPEC.md §10) absent a more specific override.
type ModelTier string

const (
	ModelTierCheapest ModelTier = "cheapest"
	ModelTierBalanced ModelTier = "balanced"
	ModelTierBest     ModelTier = "best"
)

// ModelTiers is the full registry, for validation and enumeration.
var ModelTiers = []ModelTier{ModelTierCheapest, ModelTierBalanced, ModelTierBest}

// Valid reports whether t is a registered model tier.
func (t ModelTier) Valid() bool {
	for _, v := range ModelTiers {
		if t == v {
			return true
		}
	}
	return false
}

// ExportFormat is the file format /export downloads a conversation as. The
// zero value means "ask": the first export shows a Markdown / JSON dialog.
type ExportFormat string

const (
	ExportFormatMarkdown ExportFormat = "md"
	ExportFormatJSON     ExportFormat = "json"
)

// Valid reports whether f is a stored preference: "" (ask), "md" or "json".
func (f ExportFormat) Valid() bool {
	return f == "" || f == ExportFormatMarkdown || f == ExportFormatJSON
}

// DelegateFade is Settings' "Fade out subagent cards after inactivity": how
// long a finished delegate keeps its row in the session rail. Measured from
// when it finished — a running delegate never fades. Empty means the default,
// DelegateFade10m, so every stored config predating it reads as that.
type DelegateFade string

const (
	DelegateFadeImmediate DelegateFade = "0m"
	DelegateFade10m       DelegateFade = "10m"
	DelegateFadeNever     DelegateFade = "never"
)

// DelegateFades is the full registry, for validation and enumeration.
var DelegateFades = []DelegateFade{DelegateFadeImmediate, DelegateFade10m, DelegateFadeNever}

// Valid reports whether f is a registered fade, or empty (the default).
func (f DelegateFade) Valid() bool {
	if f == "" {
		return true
	}
	for _, v := range DelegateFades {
		if f == v {
			return true
		}
	}
	return false
}

// ThemeMode is the display theme (MADS-UX §3.9 Theme & Palette panel):
// dark/light are explicit choices, system follows the OS preference.
type ThemeMode string

const (
	ThemeDark   ThemeMode = "dark"
	ThemeLight  ThemeMode = "light"
	ThemeSystem ThemeMode = "system"
)

// ThemeModes is the full registry, for validation and enumeration.
var ThemeModes = []ThemeMode{ThemeDark, ThemeLight, ThemeSystem}

// Valid reports whether m is a registered theme mode.
func (m ThemeMode) Valid() bool {
	for _, v := range ThemeModes {
		if m == v {
			return true
		}
	}
	return false
}

// StreamSpeed sets how fast the conversation reveals streamed text, decoupled
// from the model's raw delivery rate. "off" (Native) renders as tokens
// arrive; the rest are a reading pace in words per minute — slow and fast
// are presets, custom reads StreamWPM — held even when the agent finished
// long before the reveal does.
type StreamSpeed string

const (
	StreamSpeedOff    StreamSpeed = "off"
	StreamSpeedSlow   StreamSpeed = "slow"
	StreamSpeedFast   StreamSpeed = "fast"
	StreamSpeedCustom StreamSpeed = "custom"
	// StreamSpeedMedium is retired (the characters-per-second pacer's middle
	// preset). Still valid so a config row that holds it keeps saving; the
	// UI reads it as fast.
	StreamSpeedMedium StreamSpeed = "medium"
)

// StreamSpeeds is the full registry, for validation and enumeration.
var StreamSpeeds = []StreamSpeed{StreamSpeedOff, StreamSpeedSlow, StreamSpeedFast, StreamSpeedCustom, StreamSpeedMedium}

// StreamWPM bounds for StreamSpeedCustom. Zero means "unset" (the UI's
// default pace).
const (
	MinStreamWPM = 60
	MaxStreamWPM = 2000
)

// Valid reports whether s is a registered stream speed.
func (s StreamSpeed) Valid() bool {
	for _, v := range StreamSpeeds {
		if s == v {
			return true
		}
	}
	return false
}

// EnvMode controls how much of the process environment a spawned agent CLI
// sees (env_mode, distinct from trust — trust governs what an agent can DO,
// env_mode governs what it can SEE). inherit is the pre-existing behavior:
// the agent gets the full environment of whatever spawned it. isolated
// restricts it to a curated base allowlist plus the profile's bound mads
// credentials plus its EnvPassthrough names — see pkg/agentenv, the single
// shared construction helper both spawn sites use.
type EnvMode string

const (
	// EnvModeInherit is also the zero value, so an unset EnvMode behaves
	// exactly like today's env handling with no migration needed.
	EnvModeInherit  EnvMode = "inherit"
	EnvModeIsolated EnvMode = "isolated"
)

// EnvModes is the full registry, for validation and enumeration.
var EnvModes = []EnvMode{EnvModeInherit, EnvModeIsolated}

// Valid reports whether m is a registered env mode.
func (m EnvMode) Valid() bool {
	for _, v := range EnvModes {
		if m == v {
			return true
		}
	}
	return false
}

// Palettes is the full registry of design-system palettes (data-palette
// values the tokens stylesheet defines), for validation and enumeration. It
// mirrors ui/src/tokens/palettes.yaml, in the same order; tokens.test.ts fails
// if they drift. The first is the default.
var Palettes = []string{
	"clay", "rosewood", "dune", "aubergine", "sakura", "ember",
	"space", "glacier", "harbor", "lagoon", "synthwave",
	"moss", "citrus", "graphite", "ink",
}

// ValidPalette reports whether p is a registered palette.
func ValidPalette(p string) bool {
	for _, v := range Palettes {
		if p == v {
			return true
		}
	}
	return false
}

// FeatureFlags are opt-in behaviors gated behind the Advanced settings panel
// (MADS-UX §3.7) — off by default since their supporting UI/backend is
// partial or absent.
type FeatureFlags struct {
	MultiRepo      bool `json:"multi_repo"`
	LinkedSessions bool `json:"linked_sessions"`
	RemoteRegistry bool `json:"remote_registry"`
	// Developer shows settings for testing mads itself (the update manifest
	// URL). The stored UpdateFeedURL is only used while this is on.
	Developer bool `json:"developer"`
	// FootprintAutoCleanup lets Footprint's automation clean up after
	// agents by itself (docs/FOOTPRINT-DESIGN.md, Passive cleanup): clear
	// rebuildable folders (T1) and remove work already in main (T2, archived,
	// with a receipt and Undo). On by default since validation passed
	// (docs/footprint-validation.md, P12); Settings > Experimental turns it
	// off, and off it only logs what it would do. An install whose stored
	// config never set it gets the default.
	FootprintAutoCleanup bool `json:"footprint_auto_cleanup"`
}

// Config is the single-row global application configuration (MADS-UX §3.7
// Settings): pipeline/synthesis defaults, session defaults, appearance, and
// operational limits. One row per install — see
// services/data/internal/store/config.go.
type Config struct {
	// Pipeline & synthesis (§3.7 Pipeline & synthesis panel).
	SynthesisMode      SynthesisMode      `json:"synthesis_mode"`
	AgentSelectionMode AgentSelectionMode `json:"agent_selection_mode"`
	DefaultModelTier   ModelTier          `json:"default_model_tier"`
	CostAlertCents     int                `json:"cost_alert_cents,omitempty"`

	// PipelineStageTimeoutMinutes bounds how long a single pipeline stage
	// (one agent invocation) may run before the engine kills it as stuck
	// (services/pipeline/engine/engine.go). This used to be two different,
	// hardcoded numbers depending on launch path: cmd/mads/run.go's CLI
	// path defaulted to 30m, while services/pipeline/main.go — the
	// Router-spawned pipeline child that backs every UI-launched run —
	// never set it at all and silently fell through to the engine's own
	// internal 10m default. That meant identical templates timed out twice
	// as fast from the UI as from the CLI, with no setting anywhere to
	// change either. 0/absent means the default
	// (DefaultPipelineStageTimeoutMinutes), same absent-means-default
	// contract as ShadowRetentionDays below, so an install whose stored
	// config predates this field gets the default rather than a validation
	// error or a silent 0-minute timeout (which would kill every stage
	// instantly). The default is 30m, not 10m: a stage timing out too early
	// silently kills a long-running agent mid-task, which is the bug this
	// field exists to fix — the safer failure mode is a run that takes
	// longer than expected, not one that gets truncated.
	PipelineStageTimeoutMinutes int `json:"pipeline_stage_timeout_minutes"`

	// SynthesisAutoApprove applies every synthesis proposal immediately on
	// creation, skipping manual review (spec §4's "power-user preference").
	// Zero value (false) is the correct default: a fresh install reviews
	// proposals before they become real tasks/notes.
	SynthesisAutoApprove bool `json:"synthesis_auto_approve"`

	// AllowSleepDuringPipelines turns off the OS sleep/idle inhibitor a
	// pipeline run otherwise holds for its duration (pkg/inhibit, via
	// engine.Config.DisableSleepInhibit). It is negatively named on
	// purpose: the zero value (false) means "prevent sleep", so every
	// stored config that predates this field decodes to the correct
	// default with no migration — the same zero-value-is-default idiom as
	// SynthesisAutoApprove above. A positively named "prevent sleep" bool
	// would decode to false (sleep allowed) on every pre-field install.
	// Read once at run launch (pipelinerun.SleepInhibitDisabled, shared by
	// the UI and CLI launch paths); runs already in progress are unaffected.
	AllowSleepDuringPipelines bool `json:"allow_sleep_during_pipelines"`

	// AutoCommitMessages is Settings' "Write commit messages for me"
	// (docs/SESSION-WORKTREES-DESIGN.md D5): a session Commit sent with no
	// message has the Fast Model draft one and commits every uncommitted
	// session file — the header's one-click path. Off by default, which is
	// also what every stored config predating it decodes to.
	AutoCommitMessages bool `json:"auto_commit_messages"`

	// HideDelegatesInSessionList is the inverse of Settings' "Expose
	// subagents in session list" (docs/DELEGATES-DESIGN.md): the rail's
	// nested rows for a session's harness-run subagents. Negatively named so
	// the zero value — every stored config predating it — shows them, the
	// same idiom as AllowSleepDuringPipelines.
	HideDelegatesInSessionList bool `json:"hide_delegates_in_session_list"`
	// DelegateFade is Settings' "Fade out subagent cards after inactivity"
	// (see DelegateFade); empty is the 10-minute default.
	DelegateFade DelegateFade `json:"delegate_fade,omitempty"`

	// ExportFormat is Settings' "Export format": what /export downloads
	// without asking. Empty (every config predating it) asks on first use.
	ExportFormat ExportFormat `json:"export_format,omitempty"`

	// HiddenProviders and HiddenModels are Settings › Agents & models'
	// Providers card: what the Launchpad's model picker leaves out. Stored
	// as what's hidden, not what's shown, so a provider installed or a
	// model pulled later appears with no extra step. HiddenModels is keyed
	// by provider name, since model ids are only unique within one. A
	// hidden provider or model that is a default still starts sessions;
	// the picker keeps showing whichever one a session would start with.
	// Per device, like the rest of Config: what's installed is.
	HiddenProviders []string            `json:"hidden_providers,omitempty"`
	HiddenModels    map[string][]string `json:"hidden_models,omitempty"`

	// Session defaults (§3.7 General panel).
	DefaultWorkspace string       `json:"default_workspace,omitempty"`
	DefaultProvider  string       `json:"default_provider,omitempty"`
	DefaultTrust     SessionTrust `json:"default_trust"`
	// DefaultDir, DefaultModel, DefaultAgent and DefaultIsolation complete
	// the set the Launchpad's "Save as my defaults" writes in one go — every
	// pill under the hero prompt has a Config fallback, below a workspace's
	// own Defaults and above the builtins (resolveSessionDefaultsSourced).
	// DefaultModel only applies while the resolved provider is
	// DefaultProvider: a model id is meaningless to any other harness.
	// DefaultAgent may be "auto". Empty means "no default" for each.
	DefaultDir       string `json:"default_dir,omitempty"`
	DefaultModel     string `json:"default_model,omitempty"`
	DefaultAgent     string `json:"default_agent,omitempty"`
	DefaultIsolation string `json:"default_isolation,omitempty"`
	DefaultTemplate  string `json:"default_template,omitempty"`
	FastModel        string `json:"fast_model,omitempty"`

	// FastModelBaseURL/FastModelAPIKeyEnv configure the Settings-driven Fast
	// Model backend (spec §11/§13): an OpenAI-compatible endpoint the Router
	// resolves per job spawn, falling back to the -fastmodel-* flags and then
	// to unset (jobs skip silently). FastModelAPIKeyEnv is the credential
	// NAME only — never a value — same pattern as CredentialBindings below.
	FastModelBaseURL   string `json:"fast_model_base_url,omitempty"`
	FastModelAPIKeyEnv string `json:"fast_model_api_key_env,omitempty"`

	// FastModelMode selects the backend tier (see FastModelMode). Empty is a
	// pre-mode-selector install — see FastModelEffectiveMode.
	FastModelMode FastModelMode `json:"fast_model_mode,omitempty"`

	// Appearance (§3.7 General + §3.9 Theme & Palette panels).
	DisplayMode   string      `json:"display_mode"`
	Keybindings   string      `json:"keybindings"`
	Theme         ThemeMode   `json:"theme"`
	Palette       string      `json:"palette"`
	StreamSpeed   StreamSpeed `json:"stream_speed"`
	StreamWPM     int         `json:"stream_wpm,omitempty"` // custom StreamSpeed's words per minute
	EditorCommand string      `json:"editor_command,omitempty"`

	// ReduceMotion turns animation off in the UI regardless of the OS
	// setting; false follows the OS's prefers-reduced-motion. It never
	// touches StreamSpeed — pacing is how fast words arrive, not motion.
	ReduceMotion bool `json:"reduce_motion,omitempty"`

	// Operational limits (§3.7 General panel, restart-required).
	ConcurrencyLimit    int          `json:"concurrency_limit"`
	SynthesisDebounceMS int          `json:"synthesis_debounce_ms"`
	DigestDebounceMS    int          `json:"digest_debounce_ms"`
	LogRetentionDays    int          `json:"log_retention_days"`
	FeatureFlags        FeatureFlags `json:"feature_flags"`

	// ShadowRetentionDays is how long an archived (inactive) session keeps
	// its shadow git store before the retention sweep removes it
	// (docs/SHADOW-GIT-DIFFS-ADR.md: 30 days decided, config-overridable;
	// deliberately no global size cap). 0/absent means the default
	// (DefaultShadowRetentionDays), so clients that PUT a config without
	// this field stay on the default instead of failing validation.
	ShadowRetentionDays int `json:"shadow_retention_days"`

	// OnboardingComplete gates the first-run wizard (§3.9): false until the
	// wizard's last step finishes.
	OnboardingComplete bool `json:"onboarding_complete"`

	// UpdateFeedURL is the update manifest URL (the stored name predates the
	// signed manifest; docs/RELEASES-DESIGN.md decision 17). Empty means the
	// default, the latest release's manifest.json; point it at one release's
	// manifest.json to try a prerelease. Used only while feature_flags.developer
	// is on; otherwise stored but ignored.
	UpdateFeedURL string `json:"update_feed_url,omitempty"`

	// UpdateAutoCheck is Settings' "Check for updates automatically"
	// (docs/RELEASES-DESIGN.md decision 15): the Update Service checks its
	// manifest at start and about daily. Absent (nil) means ON, so every
	// stored config that predates the field, and every client that PUTs a
	// config without it, keeps checking; a pointer because the zero value of
	// a plain bool would read as OFF. Read it through UpdateAutoCheckOn.
	UpdateAutoCheck *bool `json:"update_auto_check,omitempty"`

	// UpdateAutoDownload is Settings' "Download updates automatically"
	// (docs/RELEASES-DESIGN.md decision 27): when a check finds a newer
	// release this device can take, the Update Service stages it (services and
	// this platform's app package) without a click. Absent (nil) means ON, like
	// UpdateAutoCheck, and for the same reason it is a pointer. Turn it off on a
	// metered connection; the Update button then downloads first. Read it
	// through UpdateAutoDownloadOn.
	UpdateAutoDownload *bool `json:"update_auto_download,omitempty"`

	// NotificationsEnabled is Settings' "Notifications on this device"
	// (docs/NOTIFICATIONS-DESIGN.md): switched off, this device is never a
	// target for the notifications of sessions it hosts. Absent (nil) means
	// ON, for the same reason as UpdateAutoCheck. Read it through
	// NotificationsOn.
	NotificationsEnabled *bool `json:"notifications_enabled,omitempty"`

	// ActiveProfileID is the currently active profile, empty if none
	// (profiles-v2). Install state, not itself part of any profile snapshot —
	// set by profile activation, alongside the captured fields it restores.
	ActiveProfileID string `json:"active_profile_id,omitempty"`

	// CredentialBindings is the live set of credential NAMES active for this
	// install (profiles-v2, spec §13 — names only, values never cross into
	// the Data Service). Empty/absent means "all stored credentials active"
	// (backward compatible with pre-profiles-v2 installs).
	CredentialBindings []string `json:"credential_bindings,omitempty"`

	// EnvMode controls what a spawned agent's process environment looks
	// like (see EnvMode doc). Empty behaves as EnvModeInherit.
	EnvMode EnvMode `json:"env_mode,omitempty"`

	// EnvPassthrough is the list of global env var NAMES explicitly allowed
	// through to a spawned agent in isolated mode, on top of the base
	// allowlist and bound credentials. Ignored in inherit mode.
	EnvPassthrough []string `json:"env_passthrough,omitempty"`
}

// RestartRequiredFields lists Config JSON field names whose change only
// takes effect after a service restart (profiles-v2 switch UX): used to
// badge a profile switch's restart-required fields separately from the ones
// that apply live.
var RestartRequiredFields = map[string]bool{
	"concurrency_limit":     true,
	"log_retention_days":    true,
	"synthesis_debounce_ms": true,
}

// DefaultShadowRetentionDays is the decided post-archive shadow-store
// retention (docs/SHADOW-GIT-DIFFS-ADR.md, Resolutions), applied when
// ShadowRetentionDays is 0/absent.
const DefaultShadowRetentionDays = 30

// UpdateAutoCheckOn reports whether the automatic update check is enabled:
// on unless UpdateAutoCheck is explicitly false.
func (c *Config) UpdateAutoCheckOn() bool {
	return c.UpdateAutoCheck == nil || *c.UpdateAutoCheck
}

// UpdateAutoDownloadOn reports whether a found update is downloaded in the
// background: on unless UpdateAutoDownload is explicitly false.
func (c *Config) UpdateAutoDownloadOn() bool {
	return c.UpdateAutoDownload == nil || *c.UpdateAutoDownload
}

// NotificationsOn reports whether this device's notifications are enabled:
// on unless NotificationsEnabled is explicitly false.
func (c *Config) NotificationsOn() bool {
	return c.NotificationsEnabled == nil || *c.NotificationsEnabled
}

// DefaultPipelineStageTimeoutMinutes is applied when PipelineStageTimeoutMinutes
// is 0/absent — see its doc comment for why 30m (the pre-existing CLI
// default) was chosen over the engine's lower internal default.
const DefaultPipelineStageTimeoutMinutes = 30

// DefaultConfig is the config a fresh install starts with, before the
// first-run wizard runs.
func DefaultConfig() Config {
	return Config{
		SynthesisMode:      SynthesisLight,
		AgentSelectionMode: AgentSelectionLight,
		DefaultModelTier:   ModelTierBalanced,

		PipelineStageTimeoutMinutes: DefaultPipelineStageTimeoutMinutes,

		// TrustLimited, not TrustFull — HANDOFF §2.1: a fresh install
		// shouldn't default new sessions to unattended full-trust execution.
		DefaultTrust: TrustLimited,

		DisplayMode: "comfortable",
		Keybindings: "default",
		Theme:       ThemeDark,
		Palette:     "clay",
		StreamSpeed: StreamSpeedOff,

		ConcurrencyLimit:    3,
		SynthesisDebounceMS: 2000,
		DigestDebounceMS:    2000,
		LogRetentionDays:    30,
		ShadowRetentionDays: DefaultShadowRetentionDays,
		FeatureFlags:        FeatureFlags{FootprintAutoCleanup: true},

		OnboardingComplete: false,
	}
}

// ValidateConfig checks every field and reports every failure together
// (spec §10.3's "report every error at once" — the Settings validate-all
// acceptance criterion), rather than stopping at the first problem.
func ValidateConfig(c *Config) *ValidationError {
	v := &ValidationError{}

	if !c.SynthesisMode.Valid() {
		v.Add("synthesis_mode", "must be one of: off, light, full")
	}
	if !c.AgentSelectionMode.Valid() {
		v.Add("agent_selection_mode", "must be one of: light, full")
	}
	if !c.DefaultModelTier.Valid() {
		v.Add("default_model_tier", "must be one of: cheapest, balanced, best")
	}
	if c.CostAlertCents < 0 {
		v.Add("cost_alert_cents", "must not be negative")
	}
	if c.DefaultTrust != "" && !c.DefaultTrust.Valid() {
		v.Add("default_trust", "must be one of: "+SessionTrustChoices())
	}
	if c.DefaultIsolation != "" && c.DefaultIsolation != IsolationWorktree && c.DefaultIsolation != IsolationCurrentDir {
		v.Add("default_isolation", "must be one of: worktree, current_dir")
	}
	if c.EnvMode != "" && !c.EnvMode.Valid() {
		v.Add("env_mode", "must be one of: inherit, isolated")
	}
	if !c.DelegateFade.Valid() {
		v.Add("delegate_fade", "must be one of: 0m, 10m, never")
	}
	if !c.ExportFormat.Valid() {
		v.Add("export_format", "must be one of: md, json (or empty to ask)")
	}
	if !c.Theme.Valid() {
		v.Add("theme", "must be one of: dark, light, system")
	}
	if c.StreamSpeed != "" && !c.StreamSpeed.Valid() {
		v.Add("stream_speed", "must be one of: off, slow, fast, custom")
	}
	if c.StreamWPM != 0 && (c.StreamWPM < MinStreamWPM || c.StreamWPM > MaxStreamWPM) {
		v.Add("stream_wpm", fmt.Sprintf("must be between %d and %d", MinStreamWPM, MaxStreamWPM))
	}
	if c.Palette != "" && !ValidPalette(c.Palette) {
		v.Add("palette", "must be one of: "+strings.Join(Palettes, ", "))
	}
	if c.ConcurrencyLimit < 1 {
		v.Add("concurrency_limit", "must be at least 1")
	}
	if c.SynthesisDebounceMS < 0 {
		v.Add("synthesis_debounce_ms", "must not be negative")
	}
	if c.DigestDebounceMS < 0 {
		v.Add("digest_debounce_ms", "must not be negative")
	}
	if c.ShadowRetentionDays < 0 {
		v.Add("shadow_retention_days", "must not be negative")
	}
	if c.PipelineStageTimeoutMinutes < 0 {
		v.Add("pipeline_stage_timeout_minutes", "must not be negative")
	}
	if c.LogRetentionDays < 1 {
		v.Add("log_retention_days", "must be at least 1")
	}
	if c.UpdateFeedURL != "" {
		u, err := url.Parse(c.UpdateFeedURL)
		if err != nil || !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") {
			v.Add("update_feed_url", "must be an absolute http(s) URL")
		}
	}
	if c.FastModelBaseURL != "" {
		u, err := url.Parse(c.FastModelBaseURL)
		if err != nil || !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") {
			v.Add("fast_model_base_url", "must be an absolute http(s) URL")
		}
	}
	if c.FastModelMode != "" && !c.FastModelMode.Valid() {
		v.Add("fast_model_mode", "must be one of: provider, endpoint, off")
	}

	return v
}

// FastModelEffectiveMode resolves the mode actually in effect, honoring
// installs from before the three-way mode selector existed: an unset
// FastModelMode defaults to endpoint if FastModelBaseURL was already
// configured (preserving that install's working setup), else provider (the
// new zero-config default — spec: "flips the default from dormant to
// working").
func (c *Config) FastModelEffectiveMode() FastModelMode {
	if c.FastModelMode != "" {
		return c.FastModelMode
	}
	if c.FastModelBaseURL != "" {
		return FastModelModeEndpoint
	}
	return FastModelModeProvider
}
