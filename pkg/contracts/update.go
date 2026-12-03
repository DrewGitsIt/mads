package contracts

import "time"

// The update.* event types are registered in event.go; these are their
// payloads (docs/RELEASES-DESIGN.md decisions 25 and 26).

// UpdateBy is the paired device that asked for an update on this host: its
// fingerprint and the name this host knows it by.
type UpdateBy struct {
	Device string `json:"device"`
	Name   string `json:"name,omitempty"`
}

// UpdateRequestedPayload is update.requested's payload.
type UpdateRequestedPayload struct {
	Version string    `json:"version"`
	By      *UpdateBy `json:"by,omitempty"`
}

// UpdateStagedPayload is update.staged's payload.
type UpdateStagedPayload struct {
	Version string    `json:"version"`
	By      *UpdateBy `json:"by,omitempty"`
}

// UpdateWaitingPayload is update.waiting's payload: what the switch is
// waiting for.
type UpdateWaitingPayload struct {
	Version string     `json:"version"`
	Busy    UpdateBusy `json:"busy"`
	By      *UpdateBy  `json:"by,omitempty"`
}

// UpdateBusy is how much work held a when-idle switch back.
type UpdateBusy struct {
	Turns         int `json:"turns"`
	PipelineTasks int `json:"pipeline_tasks"`
}

// UpdateSwitchedPayload is update.switched's payload.
type UpdateSwitchedPayload struct {
	From string    `json:"from"`
	To   string    `json:"to"`
	By   *UpdateBy `json:"by,omitempty"`
	At   time.Time `json:"at,omitzero"`
}

// UpdateRolledBackPayload is update.rolled_back's payload.
type UpdateRolledBackPayload struct {
	From   string    `json:"from"`
	To     string    `json:"to"`
	Reason string    `json:"reason"`
	By     *UpdateBy `json:"by,omitempty"`
}
