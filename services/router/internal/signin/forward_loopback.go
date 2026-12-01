//go:build mesh_loopback

package signin

import (
	"os"
	"strconv"
)

// Built with -tags mesh_loopback (the Playwright harness's Router, whose
// two stacks share one machine): $MADS_TEST_SIGNIN_FORWARD_SHIFT moves a
// forward's listener that many ports above the host CLI's, which holds the
// port itself on this same loopback.
func init() {
	forwardPortShift, _ = strconv.Atoi(os.Getenv("MADS_TEST_SIGNIN_FORWARD_SHIFT"))
}
