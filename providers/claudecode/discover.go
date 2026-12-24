package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// discoverTimeout bounds a probe that never gets its answer — a claude build
// too old to know the subtype answers nothing at all rather than erroring,
// so the read below would otherwise block until the process exits on its
// own. Startup discovery runs every provider concurrently and must not be
// held by one stalled binary.
const discoverTimeout = 30 * time.Second

// discoverRequestID tags the probe's control request so the reply is matched
// by id rather than by position — the stream carries a system/init line and
// may carry unrelated control traffic ahead of the answer.
const discoverRequestID = "mads-models"

// controlResponseLine is the stream-json envelope for a control_response.
// The doubly-nested Response is the wire shape, not a modelling choice: the
// outer layer carries the envelope (subtype/request_id/error) and the inner
// one the subtype's own payload, left raw for the caller to decode.
type controlResponseLine struct {
	Type     string `json:"type"`
	Response struct {
		Subtype   string          `json:"subtype"`
		RequestID string          `json:"request_id"`
		Error     string          `json:"error"`
		Response  json.RawMessage `json:"response"`
	} `json:"response"`
}

// wireModel is one entry of the harness's selectable model catalog. Value is
// what --model accepts: both concrete ids ("claude-opus-5") and floating
// aliases ("opus", "default") appear, and the aliases are the point — they
// track the latest model without mads re-pinning anything. ResolvedModel is
// the concrete id an alias currently points at; it is read for display only,
// never substituted for Value, or selecting "opus" would freeze to whatever
// it happened to resolve to at discovery time.
type wireModel struct {
	Value         string `json:"value"`
	ResolvedModel string `json:"resolvedModel"`
	DisplayName   string `json:"displayName"`
	Description   string `json:"description"`
	// SupportedEffortLevels is the harness's own list of the --effort levels
	// this model takes (absent on models with no effort control, e.g. Haiku
	// 4.5). Read from list_models, not pinned, so it follows the binary.
	SupportedEffortLevels []string `json:"supportedEffortLevels"`
}

// Models probes the live binary for its selectable model catalog via the
// stream-json `list_models` control request: spawn, write the one request,
// close stdin, read the matching control_response, exit. No LLM call and no
// turn is involved, so the probe is free and takes about as long as node
// takes to boot.
//
// The catalog is not a property of the claude version alone — the settings
// cascade's `availableModels` allowlist and the account's own entitlement
// both shape it — which is why it is asked for rather than pinned. Config
// .Models short-circuits the probe for tests and for operators who want a
// fixed list; when it is empty a probe failure wraps
// provider.ErrDiscoveryUnavailable rather than falling back to a static
// list, matching the kirocli and acprpc precedent.
func (p *Provider) Models(ctx context.Context) ([]provider.Model, error) {
	if len(p.cfg.Models) > 0 {
		return append([]provider.Model{}, p.cfg.Models...), nil
	}

	raw, err := p.controlProbe(ctx, discoverTimeout, nil, discoverRequestID, "list_models")
	if err != nil {
		return nil, fmt.Errorf("claude model discovery: %w", err)
	}
	var resp struct {
		Models []wireModel `json:"models"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("claude model discovery: %w: %w", err, provider.ErrDiscoveryUnavailable)
	}
	return toModels(resp.Models), nil
}

// controlProbe asks a fresh `claude -p` process one stream-json control
// request and returns the inner payload of its answer: spawn, write the
// request, close stdin, read the matching control_response, exit. No turn
// is sent, so no tokens are spent and no transcript is written. modelArgs
// go before the shared flags (get_settings's --model). Every error wraps
// provider.ErrDiscoveryUnavailable except a failure to marshal the
// request, which is a bug.
func (p *Provider) controlProbe(ctx context.Context, timeout time.Duration, modelArgs []string, requestID, subtype string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// --strict-mcp-config with an empty set keeps the probe hermetic: the
	// user's MCP servers are irrelevant to a control question and
	// connecting them would add startup latency and outbound traffic to
	// what should be a local question.
	args := append(append([]string{}, modelArgs...),
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"-p",
	)
	args = append(args, p.cfg.ExtraArgs...)

	cmd := exec.CommandContext(ctx, p.bin(), args...)
	cmd.Env = p.env(nil)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", err, provider.ErrDiscoveryUnavailable)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", err, provider.ErrDiscoveryUnavailable)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%w: %w", err, provider.ErrDiscoveryUnavailable)
	}
	// The process is a probe, not a session: whatever happens below, it must
	// not outlive this call. Kill is unconditional — a clean exit has already
	// been asked for by the stdin close, and Wait reaps either way.
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	req, err := json.Marshal(map[string]any{
		"type":       "control_request",
		"request_id": requestID,
		"request":    map[string]any{"subtype": subtype},
	})
	if err != nil {
		return nil, err
	}
	if _, err := stdin.Write(append(req, '\n')); err != nil {
		return nil, fmt.Errorf("%w: %w", err, provider.ErrDiscoveryUnavailable)
	}
	// EOF on stdin tells claude there is no turn coming, so it answers the
	// pending control request and exits instead of waiting for a prompt.
	_ = stdin.Close()

	sc := bufio.NewScanner(stdout)
	// The system/init line carries the full tool, skill and slash-command
	// inventory and outgrows the 64K default on a rich install.
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var line controlResponseLine
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			continue // a non-control line (system/init, result, ...)
		}
		if line.Type != "control_response" || line.Response.RequestID != requestID {
			continue
		}
		if line.Response.Subtype != "success" {
			detail := line.Response.Error
			if detail == "" {
				detail = line.Response.Subtype
			}
			return nil, fmt.Errorf("%s: %w", detail, provider.ErrDiscoveryUnavailable)
		}
		return line.Response.Response, nil
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", err, provider.ErrDiscoveryUnavailable)
	}
	// Stream ended with no answer: the binary predates the subtype, or it
	// exited early (not logged in, bad flag). stderr usually says which;
	// it is only complete, and only safe to read, once Wait has reaped the
	// process and its copying goroutine.
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	reaped = true
	detail := strings.TrimSpace(stderr.String())
	if detail == "" {
		detail = "no control_response for " + subtype + " (claude too old?)"
	}
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(ctxErr, context.DeadlineExceeded) {
		detail = "timed out after " + timeout.String() + ": " + detail
	}
	return nil, fmt.Errorf("%s: %w", detail, provider.ErrDiscoveryUnavailable)
}

// toModels narrows the wire catalog to the platform's Model shape. The
// harness lists in picker order and marks no entry as current, but its
// "default" pseudo-entry is the selection a session gets with no --model, so
// that is what carries Default.
func toModels(wire []wireModel) []provider.Model {
	models := make([]provider.Model, 0, len(wire))
	for _, m := range wire {
		name := m.DisplayName
		if name == "" {
			name = m.Value
		}
		name = withResolvedVersion(name, m)
		model := provider.Model{
			ID:      m.Value,
			Name:    name,
			Default: m.Value == "default",
		}
		for _, level := range m.SupportedEffortLevels {
			model.Efforts = append(model.Efforts, provider.Effort{ID: level})
		}
		models = append(models, model)
	}
	return models
}

// withResolvedVersion appends the version an alias currently resolves to
// when the harness's label leaves it out: some claude releases name the
// alias "Opus", others "Opus 5.5", and the picker should read the same on
// either. A label that already carries a digit is taken as versioned and
// kept, and "default" is skipped — a bare version says nothing without the
// family it belongs to. ID is untouched; this is display only.
func withResolvedVersion(name string, m wireModel) string {
	if m.Value == "default" || strings.ContainsAny(name, "0123456789") {
		return name
	}
	if v := modelVersion(m.ResolvedModel); v != "" {
		return name + " " + v
	}
	return name
}

// modelVersion reads the dotted version off a concrete model id:
// "claude-opus-5-5" → "5.5", "claude-fable-5-1[1m]" → "5.1". Trailing
// numeric segments make the version; a date stamp ("-20251001") is not part
// of it. An id with no version tail yields "".
func modelVersion(id string) string {
	if i := strings.IndexByte(id, '['); i >= 0 {
		id = id[:i]
	}
	parts := strings.Split(id, "-")
	if n := len(parts); n > 0 && len(parts[n-1]) == 8 && isDigits(parts[n-1]) {
		parts = parts[:n-1]
	}
	start := len(parts)
	for start > 0 && isDigits(parts[start-1]) {
		start--
	}
	if start == len(parts) || start == 0 {
		return ""
	}
	return strings.Join(parts[start:], ".")
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
