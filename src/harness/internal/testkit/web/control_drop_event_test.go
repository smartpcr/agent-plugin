//go:build scenario && lanecontrol_drop_event

package web

import "bytes"

// The drop-event control (TC-19s, M3-DOD-3): the lane's proxy drops the event
// that appends the answer after the approval to the transcript. That answer
// reaches the open page on the live tail only (a send redraws the page, so an
// earlier frame would be healed by the redraw, and a preview on the live line
// by the node that follows it), so the page never keeps it and the lane must
// fail: on the missing reply, or on a reload that shows a node the page did
// not.
func init() {
	lane.drop = func(frame []byte) bool {
		return bytes.Contains(frame, []byte(`beforeend:#transcript`)) && bytes.Contains(frame, []byte(laneAnswer))
	}
}
