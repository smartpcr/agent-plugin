//go:build scenario && lanecontrol_drop_event

package web

import "bytes"

// The drop-event control (TC-19s, M3-DOD-3): the lane's proxy drops the first
// live frame that carries a transcript node, so the page never draws it and the
// lane must fail on the missing reply.
func init() {
	lane.drop = func(frame []byte) bool { return bytes.Contains(frame, []byte(`t-node`)) }
}
