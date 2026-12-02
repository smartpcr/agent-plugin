//go:build unix && !linux

package subprocess

import (
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// sessionProcs is the live processes of the session leader leads. These
// systems have no /proc: ps lists every process with its group, and Getsid
// keeps the members of the leader's session.
func sessionProcs(leader int) ([]sessionProc, error) {
	b, err := exec.Command("ps", "-A", "-o", "pid=,pgid=,stat=").Output()
	if err != nil {
		return nil, err
	}
	var out []sessionProc
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || strings.HasPrefix(f[2], "Z") {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		pgid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		if sid, err := unix.Getsid(pid); err == nil && sid == leader {
			out = append(out, sessionProc{pid: pid, pgid: pgid})
		}
	}
	return out, nil
}
