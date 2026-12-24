package api

import (
	"net/http"
	"runtime"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/provider"
)

// configResponse is every Config the Router hands the UI (GET/PUT /config,
// profile activate), stamped with two facts about the Router's host. Both
// are response-only — never stored: PUT /config decodes into
// contracts.Config, which drops them.
//
// Platform is the host's runtime.GOOS. It's the Router's host that matters
// (it spawns the pipeline that holds the sleep inhibitor), so the Settings
// screen reads the OS from here rather than sniffing navigator.
//
// FallbackDir is the folder a session with no Dir of its own, no workspace
// primary repo and no Config.DefaultDir starts in. The Router spawns the
// Session Service with neither -cwd nor a cmd.Dir, so that child — and the
// provider child after it — inherit the Router's own cwd, which is s.root.
// Omitted when the Router couldn't read its cwd.
type configResponse struct {
	contracts.Config
	Platform    string `json:"platform"`
	FallbackDir string `json:"fallback_dir,omitempty"`
}

func (s *server) configResponse(cfg contracts.Config) configResponse {
	return configResponse{Config: cfg, Platform: runtime.GOOS, FallbackDir: s.root}
}

func (s *server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.data.Config(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.configResponse(cfg))
}

// fastModelStatusResponse is the Settings Fast Model panel's live status: the
// effective mode (fastmodel.EffectiveMode, the resolution every Fast Model
// caller shares) and, in provider mode, whether the resolved provider
// actually supports background completions — the signal the UI needs to
// show the "your provider doesn't support background completions" status
// line. Providers describes every registered provider, so Settings can
// speak to the provider picked in an unsaved draft too.
type fastModelStatusResponse struct {
	Mode              contracts.FastModelMode   `json:"mode"`
	ProviderName      string                    `json:"provider_name,omitempty"`
	ProviderCompleter bool                      `json:"provider_completer"`
	Providers         []fastModelProviderStatus `json:"providers"`
}

// fastModelProviderStatus is one provider's Fast Model support: whether it
// implements provider.Completer and, when it declares one
// (provider.CompleteFootprinter), what each call leaves behind. A nil
// Footprint is "takes no stance", not "leaves nothing".
type fastModelProviderStatus struct {
	Name      string                  `json:"name"`
	Completer bool                    `json:"completer"`
	Footprint *fastModelFootprintJSON `json:"footprint,omitempty"`
}

// fastModelFootprintJSON is provider.CompleteFootprint on the wire.
type fastModelFootprintJSON struct {
	LeavesSession bool     `json:"leaves_session"`
	Cleanup       string   `json:"cleanup,omitempty"`
	UnaskedTools  []string `json:"unasked_tools,omitempty"`
	Note          string   `json:"note,omitempty"`
}

func fastModelProviderStatusOf(p provider.Provider) fastModelProviderStatus {
	st := fastModelProviderStatus{Name: p.Name()}
	if _, ok := p.(provider.Completer); !ok {
		return st
	}
	st.Completer = true
	if fp, ok := p.(provider.CompleteFootprinter); ok {
		f := fp.CompleteFootprint()
		st.Footprint = &fastModelFootprintJSON{LeavesSession: f.LeavesSession, Cleanup: f.Cleanup, UnaskedTools: f.UnaskedTools, Note: f.Note}
	}
	return st
}

func (s *server) handleFastModelStatus(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.data.Config(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	mode := fastmodel.EffectiveMode(cfg, s.fastModelFlagBaseURL)
	resp := fastModelStatusResponse{Mode: mode, Providers: []fastModelProviderStatus{}}
	if s.providers != nil {
		for _, name := range s.providers.Names() {
			if p, err := s.providers.Get(name); err == nil {
				resp.Providers = append(resp.Providers, fastModelProviderStatusOf(p))
			}
		}
	}
	if mode == contracts.FastModelModeProvider {
		resp.ProviderName = fastmodel.ProviderName(cfg)
		if s.providers != nil {
			if p, err := s.providers.Get(resp.ProviderName); err == nil {
				_, resp.ProviderCompleter = p.(provider.Completer)
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var cfg contracts.Config
	if !decode(w, r, &cfg) {
		return
	}
	if err := s.data.UpdateConfig(r.Context(), &cfg); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.configResponse(cfg))
}

func (s *server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	profiles, err := s.data.Profiles(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, profiles)
}

func (s *server) handleCreateProfile(w http.ResponseWriter, r *http.Request) {
	var p contracts.Profile
	if !decode(w, r, &p) {
		return
	}
	if err := s.data.CreateProfile(r.Context(), &p); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	var p contracts.Profile
	if !decode(w, r, &p) {
		return
	}
	p.ID = r.PathValue("id")
	if err := s.data.UpdateProfile(r.Context(), &p); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	if err := s.data.DeleteProfile(r.Context(), r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *server) handleActivateProfile(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.data.ActivateProfile(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.configResponse(cfg))
}
