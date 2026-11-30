//go:build scenario && lanecontrol_script_error

package web

// The script-error control (TC-19s, M3-DOD-3): every document throws once it
// has loaded, so the console-error tripwire must fail the lane.
func init() {
	lane.script = `setTimeout(() => { throw new Error("lanecontrol_script_error"); }, 0);`
}
