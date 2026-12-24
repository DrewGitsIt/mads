package fastmodel

import (
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/provider"
)

// FlagFallback is the -fastmodel-* flag trio a service was started with: the
// endpoint a pre-mode-selector install configured on the command line rather
// than in Config. Every service that runs Fast Model jobs (the Router, and
// the Session Service children it passes the same flags to) resolves through
// it identically.
type FlagFallback struct {
	BaseURL   string
	APIKeyEnv string
	Model     string
}

// DefaultProviderName is the provider "use my provider" mode resolves when
// Config names no default provider.
const DefaultProviderName = "claude-code"

// EffectiveMode is the Fast Model mode in effect for cfg. It can't just be
// cfg.FastModelEffectiveMode(): that helper only knows about Config, but a
// pre-mode-selector install may have configured its endpoint entirely via
// the -fastmodel-* flags (Config.FastModelBaseURL empty) — that install's
// unset FastModelMode must still resolve to endpoint, not provider, or Fast
// Model silently stops working on upgrade.
func EffectiveMode(cfg contracts.Config, flagBaseURL string) contracts.FastModelMode {
	if cfg.FastModelMode != "" {
		return cfg.FastModelMode
	}
	if cfg.FastModelBaseURL != "" || flagBaseURL != "" {
		return contracts.FastModelModeEndpoint
	}
	return contracts.FastModelModeProvider
}

// ProviderName is the provider "use my provider" mode resolves for cfg.
func ProviderName(cfg contracts.Config) string {
	if cfg.DefaultProvider == "" {
		return DefaultProviderName
	}
	return cfg.DefaultProvider
}

// Resolve implements the Fast Model resolution order (spec §11/§13): explicit
// endpoint mode wins (Config fields, else the -fastmodel-* flags) -> provider
// mode resolves the user's default provider from providers and relies on
// NewDynamic's backend to go dormant if it doesn't implement
// provider.Completer -> off mode leaves it unconfigured. It is what every
// NewDynamic resolve func returns, so the Router's jobs and a session's
// in-session synthesis can never disagree about which backend runs.
func Resolve(cfg contracts.Config, flags FlagFallback, providers *provider.Registry) DynamicConfig {
	switch EffectiveMode(cfg, flags.BaseURL) {
	case contracts.FastModelModeOff:
		return DynamicConfig{}
	case contracts.FastModelModeEndpoint:
		baseURL, apiKeyEnv, model := cfg.FastModelBaseURL, cfg.FastModelAPIKeyEnv, cfg.FastModel
		if baseURL == "" {
			baseURL, apiKeyEnv, model = flags.BaseURL, flags.APIKeyEnv, flags.Model
		}
		return DynamicConfig{Model: model, BaseURL: baseURL, APIKeyEnv: apiKeyEnv}
	default: // FastModelModeProvider
		if providers == nil {
			return DynamicConfig{Model: cfg.FastModel}
		}
		p, err := providers.Get(ProviderName(cfg))
		if err != nil {
			// Unknown/unregistered provider: dormant, same as a
			// Completer-less one — never a hard failure here.
			return DynamicConfig{Model: cfg.FastModel}
		}
		return DynamicConfig{Model: cfg.FastModel, Provider: p}
	}
}
