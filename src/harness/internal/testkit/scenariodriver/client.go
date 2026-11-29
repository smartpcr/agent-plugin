//go:build testhook && e2e

package scenariodriver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"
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
// on POSIX: no clean stop) and every delete worker of the home. It is
// idempotent: no serve, or a process already gone, is success. It returns what
// it killed.
func Kill(root, proc string) ([]string, error) {
	if err := CheckProc(proc); err != nil {
		return nil, err
	}
	var killed []string
	workers, _ := filepath.Glob(filepath.Join(StateDir(root), "delete-*.json"))
	for _, path := range workers {
		var p Progress
		if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &p) == nil && p.Pid > 0 {
			if hardKill(p.Pid) {
				killed = append(killed, fmt.Sprintf("worker=%d", p.Pid))
			}
		}
		_ = os.Remove(path)
	}
	st, err := ReadState(root, proc)
	if err != nil {
		if _, ok := err.(*Refusal); ok {
			return append(killed, "killed=none"), nil
		}
		return killed, err
	}
	if hardKill(st.DshPid) {
		killed = append(killed, fmt.Sprintf("killed=%d", st.DshPid))
	} else {
		killed = append(killed, "killed=none")
	}
	return killed, nil
}

// hardKill kills pid without a clean stop and reports whether it was there.
func hardKill(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer p.Release()
	return p.Kill() == nil
}
