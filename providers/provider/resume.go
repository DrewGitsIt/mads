package provider

import (
	"context"
	"time"
)

// Resume statuses (ResumeState.Status).
const (
	// ResumeAvailable: the agent's store holds the conversation.
	ResumeAvailable = "available"
	// ResumeExpiring: the store still holds it, but the agent's retention
	// window has passed and it deletes it at its next launch.
	ResumeExpiring = "expiring"
	// ResumeExpired: the store doesn't hold it (pruned or never there).
	ResumeExpired = "expired"
	// ResumeUnknown: this provider can't tell, or its store couldn't be
	// read. Callers treat it as "try, and handle the failure".
	ResumeUnknown = "unknown"
)

// ResumeState is the answer to "can this session still resume?".
type ResumeState struct {
	// Status is one of the Resume* constants.
	Status string `json:"status"`
	// Detail is one human-readable line on why.
	Detail string `json:"detail,omitempty"`
	// ExpiresAt is when the agent's retention deletes the conversation, when
	// the provider can compute it (past, for ResumeExpiring).
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// ResumeChecker is the optional capability of an adapter that can answer
// from its agent's own store alone: no process started, milliseconds. An
// unreadable store is ResumeUnknown with a nil error; a non-nil error is
// reserved for a bad call (an empty ref).
type ResumeChecker interface {
	CanResume(ctx context.Context, ref string) (ResumeState, error)
}

// CanResume asks p whether ref can still resume. A provider without the
// capability answers ResumeUnknown.
func CanResume(ctx context.Context, p Provider, ref string) (ResumeState, error) {
	rc, ok := p.(ResumeChecker)
	if !ok {
		return ResumeState{Status: ResumeUnknown, Detail: "this provider can't check its store"}, nil
	}
	return rc.CanResume(ctx, ref)
}

// CanResume is Registry's form: name's provider, unknown if it isn't
// registered.
func (r *Registry) CanResume(ctx context.Context, name, ref string) (ResumeState, error) {
	p, err := r.Get(name)
	if err != nil {
		return ResumeState{Status: ResumeUnknown, Detail: err.Error()}, nil
	}
	return CanResume(ctx, p, ref)
}
