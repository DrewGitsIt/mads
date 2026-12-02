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
