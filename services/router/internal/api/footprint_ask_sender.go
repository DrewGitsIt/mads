package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// askSender is the Router's FootprintAskSender: the same wake and delivery
// a linked session's message gets (deliverLinkMessage), as Footprint.
type askSender struct{ s *server }

func (a askSender) Deliver(ctx context.Context, sessionID string, req contracts.InjectRequest) error {
	status, _, err := a.s.injectToSession(ctx, sessionID, req)
	var wf *wakeFailure
	if errors.As(err, &wf) {
		var we *wakeError
		if errors.As(wf.err, &we) && we.code == "provider_missing" {
			return errors.New("its provider isn't available")
		}
		return fmt.Errorf("it couldn't be woken: %v", wf.err)
	}
	if err != nil {
		return fmt.Errorf("the question couldn't be delivered: %v", err)
	}
	if status != http.StatusAccepted {
		return fmt.Errorf("the session didn't accept the question (status %d)", status)
	}
	return nil
}

func (a askSender) RefreshTools(sessionID string) { a.s.notifyOrchestrateRefresh(sessionID) }
