package provider_test

import (
	"context"
	"testing"

	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
)

func TestCanResumeUnknownWithoutCapability(t *testing.T) {
	p := fake.New()
	if _, ok := any(p).(provider.ResumeChecker); ok {
		t.Skip("fake gained the capability")
	}
	st, err := provider.CanResume(context.Background(), p, "x")
	if err != nil || st.Status != provider.ResumeUnknown {
		t.Fatalf("got %+v, %v; want unknown", st, err)
	}
	r := provider.NewRegistry()
	if err := r.Register(p); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.CanResume(context.Background(), p.Name(), "x"); st.Status != provider.ResumeUnknown {
		t.Fatalf("registry: %+v", st)
	}
	if st, err := r.CanResume(context.Background(), "nope", "x"); err != nil || st.Status != provider.ResumeUnknown {
		t.Fatalf("unregistered: %+v, %v", st, err)
	}
}
