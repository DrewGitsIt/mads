package contracts

// Harness change kinds (HarnessChangedPayload.Change).
const (
	HarnessInstalled = "installed"
	HarnessRemoved   = "removed"
	HarnessUpdated   = "updated"
	HarnessSwitched  = "switched"
)

// HarnessChangedPayload is HarnessChanged's payload. Prev* are empty for
// "installed"; Path and Version are empty for "removed".
type HarnessChangedPayload struct {
	// Harness is the pkg/harnesscatalog id; Adapter the provider name.
	Harness     string `json:"harness"`
	Adapter     string `json:"adapter,omitempty"`
	Change      string `json:"change"`
	Path        string `json:"path,omitempty"`
	Version     string `json:"version,omitempty"`
	Channel     string `json:"channel,omitempty"`
	PrevPath    string `json:"prev_path,omitempty"`
	PrevVersion string `json:"prev_version,omitempty"`
}

// HarnessActionPayload is the payload of a remote harness action's
// milestones (harness.update_*, harness.pin_changed). Never carries the
// update's output: that stays on the starter's long-poll.
type HarnessActionPayload struct {
	Harness string `json:"harness"`
	// Update: the command run, the versions before and after, and why it
	// failed.
	Command     string `json:"command,omitempty"`
	FromVersion string `json:"from_version,omitempty"`
	ToVersion   string `json:"to_version,omitempty"`
	Error       string `json:"error,omitempty"`
	// Pin: the copy pinned, "" when the pin was cleared.
	Path string `json:"path,omitempty"`
}
