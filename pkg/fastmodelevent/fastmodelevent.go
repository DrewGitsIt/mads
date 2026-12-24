// Package fastmodelevent turns providers/fastmodel's per-call records into
// fastmodel.call events on the Data Service's event log, so how each
// provider fares at Fast Model jobs is a query away (GET
// /events?types=fastmodel.call), from the Router and every Session Service
// child alike.
package fastmodelevent

import (
	"context"
	"encoding/json"
	"log"
	"time"
	"unicode/utf8"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/fastmodel"
)

// appendTimeout bounds one event append: the record is worth a short wait,
// never a stalled job.
const appendTimeout = 5 * time.Second

// Appender is the slice of pkg/dataclient the observer needs.
type Appender interface {
	Append(ctx context.Context, env *contracts.Envelope) error
}

// Observer returns a fastmodel.Observer appending one fastmodel.call per
// call through data. service names the process ("router", "session");
// defaultSessionID scopes calls whose context carries no session (a Session
// Service child's own session), and may be empty. The append ignores the
// call's cancellation, so a timed-out job still leaves its record.
func Observer(data Appender, service, defaultSessionID string) fastmodel.Observer {
	return func(ctx context.Context, rec fastmodel.CallRecord) {
		env := Envelope(rec, service, defaultSessionID)
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), appendTimeout)
		defer cancel()
		if err := data.Append(actx, env); err != nil {
			log.Printf("fastmodel: append %s (%s, %s): %v", contracts.FastModelCall, rec.Kind, rec.Outcome, err)
		}
	}
}

// Envelope is rec as a fastmodel.call event.
func Envelope(rec fastmodel.CallRecord, service, defaultSessionID string) *contracts.Envelope {
	p := contracts.FastModelCallPayload{
		Service:                  service,
		Provider:                 rec.Provider,
		Model:                    rec.Model,
		Kind:                     rec.Kind,
		JobID:                    rec.JobID,
		Outcome:                  string(rec.Outcome),
		Attempts:                 rec.Attempts,
		LatencyMS:                rec.Latency.Milliseconds(),
		InputTokens:              rec.InputTokens,
		OutputTokens:             rec.OutputTokens,
		CacheCreationInputTokens: rec.CacheCreationInputTokens,
		CacheReadInputTokens:     rec.CacheReadInputTokens,
		Error:                    truncate(rec.Error, 600),
	}
	for _, tu := range rec.ToolUses {
		p.ToolUses = append(p.ToolUses, contracts.FastModelToolUse{Tool: tu.Tool, Refused: tu.Refused})
	}
	raw, err := json.Marshal(p)
	if err != nil {
		raw = json.RawMessage(`{}`)
	}
	sessionID := rec.SessionID
	if sessionID == "" {
		sessionID = defaultSessionID
	}
	return &contracts.Envelope{Type: contracts.FastModelCall, SessionID: sessionID, Payload: raw}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + " …"
}
