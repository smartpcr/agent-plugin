//go:build linux

package subprocess

import (
	"os"
	"strconv"
)

// sessionProcs is the live processes of the session leader leads, read from
// /proc: stat field [3] after the command name is the session, [2] the group.
func sessionProcs(leader int) ([]sessionProc, error) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	sid := strconv.Itoa(leader)
	var out []sessionProc
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		f := procStat(pid)
		if f == nil || f[3] != sid || f[0] == "Z" || f[0] == "X" {
			continue
		}
		pgid, _ := strconv.Atoi(f[2])
		out = append(out, sessionProc{pid: pid, pgid: pgid})
	}
	return out, nil
}
