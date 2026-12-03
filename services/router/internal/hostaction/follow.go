package hostaction

import (
	"context"
	"encoding/json"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
)

// FollowGrants keeps every runner's actions to what their starters may
// still do: once a paired device's grant here drops below a kind's Level, or
// it is unpaired, its live actions of that kind are cancelled. It follows
// the log from its head until ctx ends.
func FollowGrants(ctx context.Context, data *dataclient.Client, runners ...*Runner) {
	types := []string{string(contracts.DeviceGrantChanged), string(contracts.DeviceUnpaired)}
	var since int64 = -1
	for ctx.Err() == nil {
		if since < 0 {
			head, err := data.EventsHead(ctx)
			if err != nil {
				sleepCtx(ctx, time.Second)
				continue
			}
			since = head
		}
		ch, err := data.Stream(ctx, since, "", types)
		if err != nil {
			sleepCtx(ctx, time.Second)
			continue
		}
		for env := range ch {
			since = env.Seq
			var c contracts.DeviceChange
			if json.Unmarshal(env.Payload, &c) != nil {
				continue
			}
			for _, r := range runners {
				r.GrantChanged(c.Fingerprint, c.Level, env.Type == contracts.DeviceUnpaired)
			}
		}
		sleepCtx(ctx, time.Second)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
