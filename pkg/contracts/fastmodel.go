package contracts

// Fast Model call outcomes (FastModelCallPayload.Outcome).
const (
	FastModelOutcomeOK             = "ok"
	FastModelOutcomeUnusableOutput = "unusable_output"
	FastModelOutcomeToolUse        = "tool_use"
	FastModelOutcomeTransportError = "transport_error"
	FastModelOutcomeUnconfigured   = "unconfigured"
)

// FastModelCallPayload is FastModelCall's payload: one Fast Model job call
// (providers/fastmodel Runner.Do/DoText), retries included.
type FastModelCallPayload struct {
	// Service is the process that ran the call: "router" or "session".
	Service string `json:"service"`
	// Provider is the registered provider that served it, "endpoint" for
	// the OpenAI-compatible endpoint, empty when nothing resolved.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// Kind labels the job: title, summary, digest, turndigest, retro,
	// agentgen, capinfer, personapick, commit_draft, land_draft, synthesis,
	// noop, or "unlabeled".
	Kind  string `json:"kind"`
	JobID string `json:"job_id,omitempty"`
	// Outcome is one of the FastModelOutcome* values.
	Outcome  string `json:"outcome"`
	Attempts int    `json:"attempts"`
	// ToolUses lists every attempt the provider stopped because the model
	// reached for a tool, recovered or not. Outcome is "tool_use" only
	// when the last attempt was one.
	ToolUses     []FastModelToolUse `json:"tool_uses,omitempty"`
	LatencyMS    int64              `json:"latency_ms"`
	InputTokens  int                `json:"input_tokens"`
	OutputTokens int                `json:"output_tokens"`
	// CacheCreationInputTokens/CacheReadInputTokens: the prompt-cache
	// tokens a provider bills apart from InputTokens, summed over attempts.
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	// Error is the final error's text, for any outcome but "ok".
	Error string `json:"error,omitempty"`
}

// FastModelToolUse is one tool-use stop: the harness's tool name, and
// whether the provider refused it (true) or the harness ran it unasked.
type FastModelToolUse struct {
	Tool    string `json:"tool"`
	Refused bool   `json:"refused"`
}
