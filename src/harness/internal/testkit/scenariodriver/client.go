//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Send runs one session verb on the serve of proc.
func Send(ctx context.Context, root, proc string, c Call) ([]string, error) {
	if err := CheckProc(proc); err != nil {
		return nil, err
	}
	st, err := ReadState(root, proc)
	if err != nil {
		return nil, err
	}
	return sendTo(ctx, st, st.Token, c)
}

func sendTo(ctx context.Context, st State, token string, c Call) ([]string, error) {
	body, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, TurnWait+15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+st.Addr+"/v1/call", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set(TokenHeader, token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("serve of %s at %s: %w", st.Proc, st.Addr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden {
		return nil, Refusef("driver/token", "serve of %s refused the token", st.Proc)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("serve of %s answered %s", st.Proc, resp.Status)
	}
	var rep Reply
	if err := json.NewDecoder(resp.Body).Decode(&rep); err != nil {
		return nil, err
	}
	if rep.Code != "" {
		return rep.Lines, &Refusal{Code: rep.Code, Msg: rep.Error}
	}
	return rep.Lines, nil
}

// Kill hard-kills the dsh child of proc (TerminateProcess on Windows, SIGKILL
// on POSIX: no clean stop) and every delete worker of the home, through
// subprocess.KillPid. Each pid is killed only while it is still the process
// that was recorded (its start identity matches), so a stale record never ends
// another process that reused the pid. It is idempotent only where that is
// confirmed: no serve state, or a recorded pid with no process or with another
// process, is success. A worker record is removed only once its process is
// confirmed gone; a record read that the worker's own replacement of it
// contends with is retried (readRecord), and a record that stays unreadable,
// does not parse or names no pid, or a failed kill, is returned. It returns
// what it killed.
func Kill(root, proc string) ([]string, error) {
	if err := CheckProc(proc); err != nil {
		return nil, err
	}
	var killed []string
	workers, err := filepath.Glob(filepath.Join(StateDir(root), "delete-*.json"))
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, path := range workers {
		data, err := readRecord(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var p Progress
		if err == nil {
			err = json.Unmarshal(data, &p)
		}
		if err == nil && p.Pid <= 0 {
			err = fmt.Errorf("names no pid")
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("delete worker record %s: %w", path, err))
			continue
		}
		was, err := subprocess.KillPid(p.Pid, p.PidStart)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if was {
			killed = append(killed, fmt.Sprintf("worker=%d", p.Pid))
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	st, err := ReadState(root, proc)
	var refusal *Refusal
	switch {
	case errors.As(err, &refusal) && refusal.Code == "driver/no-serve":
		killed = append(killed, "killed=none")
	case err != nil:
		errs = append(errs, err)
	default:
		was, err := subprocess.KillPid(st.DshPid, st.DshPidStart)
		switch {
		case err != nil:
			errs = append(errs, err)
		case was:
			killed = append(killed, fmt.Sprintf("killed=%d", st.DshPid))
		default:
			killed = append(killed, "killed=none")
		}
	}
	return killed, errors.Join(errs...)
}
