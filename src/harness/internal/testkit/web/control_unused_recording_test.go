//go:build scenario && lanecontrol_unused_recording

package web

// The unused-recording control (TC-19s, M3-DOD-3): the recording carries one
// reply more than the lane asks for, so the UnusedRecordings tripwire must fail
// the lane.
func init() { lane.extraReply = true }
