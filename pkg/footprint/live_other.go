//go:build !linux && !darwin

package footprint

import "context"

// processCwds has no implementation here: no process is ever reported live
// (liveProcessIn returns false, nil), so the only liveness guard on these
// platforms is ExecOptions.LiveFolder.
func processCwds(ctx context.Context) (map[int]string, error) { return nil, nil }
