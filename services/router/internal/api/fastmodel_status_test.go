package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// footprinted is a Completer that declares what it leaves behind.
type footprinted struct{ *fake.Fake }

func (footprinted) Name() string { return "agy" }
func (footprinted) CompleteFootprint() provider.CompleteFootprint {
	return provider.CompleteFootprint{LeavesSession: false, Cleanup: "agy conversations clean", UnaskedTools: []string{"read", "search"}}
}

// noComplete is a provider without Completer.
type noComplete struct{ provider.Provider }

func (noComplete) Name() string { return "kiro-cli" }

// GET /fast-model/status describes every registered provider's Fast Model
// support, so Settings can speak to a provider picked in an unsaved draft:
// Completer or not, and the footprint only when one is declared (nil is
// "no stance", never "nothing").
func TestFastModelStatusDescribesEveryProvider(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	opts := testOptions(t, data, sup)
	reg := provider.NewRegistry()
	for _, p := range []provider.Provider{fake.New(), footprinted{fake.New()}, noComplete{fake.New()}} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	opts.Providers = reg
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	setDefaultProvider(t, srv.URL, "agy")

	resp, err := http.Get(srv.URL + "/fast-model/status")
	if err != nil {
		t.Fatal(err)
	}
	type footprint struct {
		LeavesSession bool     `json:"leaves_session"`
		Cleanup       string   `json:"cleanup"`
		UnaskedTools  []string `json:"unasked_tools"`
		Note          string   `json:"note"`
	}
	status := decodeJSON[struct {
		Mode              string `json:"mode"`
		ProviderName      string `json:"provider_name"`
		ProviderCompleter bool   `json:"provider_completer"`
		Providers         []struct {
			Name      string     `json:"name"`
			Completer bool       `json:"completer"`
			Footprint *footprint `json:"footprint"`
		} `json:"providers"`
	}](t, resp)
	if status.Mode != "provider" || status.ProviderName != "agy" || !status.ProviderCompleter {
		t.Fatalf("status = %+v", status)
	}
	byName := map[string]int{}
	for i, p := range status.Providers {
		byName[p.Name] = i
	}
	if len(status.Providers) != 3 {
		t.Fatalf("providers = %+v, want all 3", status.Providers)
	}
	agy := status.Providers[byName["agy"]]
	if !agy.Completer || agy.Footprint == nil || agy.Footprint.Cleanup != "agy conversations clean" || len(agy.Footprint.UnaskedTools) != 2 {
		t.Errorf("agy = %+v", agy)
	}
	if f := status.Providers[byName["fake"]]; !f.Completer || f.Footprint != nil {
		t.Errorf("fake = %+v, want completer with no stated footprint", f)
	}
	if k := status.Providers[byName["kiro-cli"]]; k.Completer || k.Footprint != nil {
		t.Errorf("kiro-cli = %+v, want no completer", k)
	}
}
