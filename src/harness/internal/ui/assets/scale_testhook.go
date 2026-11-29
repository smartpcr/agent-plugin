//go:build testhook || scenario || e2e

package assets

import (
	"os"
	"strconv"
)

// A test build multiplies the reconnect delays by EnvReconnectScale, read when a
// page is drawn; an unset, unparsable or non-positive value is 1. No release
// build carries any of these tags.
func init() {
	scale = func() float64 {
		f, err := strconv.ParseFloat(os.Getenv(EnvReconnectScale), 64)
		if err != nil || f <= 0 {
			return 1
		}
		return f
	}
}
