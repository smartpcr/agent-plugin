//go:build testhook && e2e

// Package scenariodriver is the DH-E-STORE scenario driver (G2, K3; architecture.md
// sec. 3.2.2): the program the STORE-1, STORE-2 and STORE-6 command templates of
// tools/harness-gate/inputs/guarded-dh-s-16.env name. It has two halves:
//
//   - serve, the START template's foreground process for {proc}: it starts
//     `$DSH_BIN --home {home} [--layer L]... --profile sdk` as its child over
//     stdio (src/sdk/sdk on pipes the driver owns, the child spawned through
//     world/subprocess), writes the state file {home}.driver/{proc}.json beside
//     the home, serves a token-guarded JSON API on 127.0.0.1 and exits when its
//     child exits;
//   - the verbs, short-lived commands: session verbs (pid, create, resume,
//     begin, prompt, close) call serve over loopback; store verbs (fork, images,
//     large, delete, delete-begin, requests) open the home's SQLite store in the
//     driver's own process; kill hard-kills the dsh child of {proc} and the
//     delete workers it recorded.
//
// The package is built only with -tags testhook,e2e: no release build links it
// (INV-G3). README.md documents the verbs, their output and exit codes.
package scenariodriver

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// State is the state file of one serve: {home}.driver/{proc}.json.
type State struct {
	Proc      string    `json:"proc"`
	DriverPid int       `json:"driverPid"`
	DshPid    int       `json:"dshPid"`
	Addr      string    `json:"addr"`
	Token     string    `json:"token"`
	Home      string    `json:"home"`
	StartedAt time.Time `json:"startedAt"`
}

var procName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// CheckProc refuses a {proc} that is not one short lower-case name, so it can
// never name a path outside the state directory.
func CheckProc(proc string) error {
	if !procName.MatchString(proc) {
		return Usagef("--proc %q is not a name of [a-z0-9-] (at most 32)", proc)
	}
	return nil
}

// StateDir is {home}.driver: beside the home, never inside it, so a listing of
// the home's files sees nothing of the driver.
func StateDir(root string) string { return filepath.Clean(root) + ".driver" }

// StatePath is the state file of proc.
func StatePath(root, proc string) string { return filepath.Join(StateDir(root), proc+".json") }

// ReadState reads the state file of proc; a missing one is a refusal naming it.
func ReadState(root, proc string) (State, error) {
	data, err := os.ReadFile(StatePath(root, proc))
	if os.IsNotExist(err) {
		return State{}, Refusef("driver/no-serve", "no serve for proc %s on %s (%s is absent)", proc, root, StatePath(root, proc))
	}
	if err != nil {
		return State{}, err
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return State{}, fmt.Errorf("state file %s: %w", StatePath(root, proc), err)
	}
	return s, nil
}

// writeJSON writes v to path privately and atomically (a reader never sees half a
// file), making the state directory when needed.
func writeJSON(path string, v any) error {
	if err := home.EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + "." + newToken()[:8] + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// newToken is 32 random hex digits.
func newToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Refusal is a product refusal: exit status 1, Code first on its line.
type Refusal struct {
	Code string
	Msg  string
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Msg }

// Refusef is a Refusal.
func Refusef(code, format string, args ...any) error {
	return &Refusal{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// UsageError is a bad command line: exit status 2.
type UsageError struct{ Msg string }

func (u *UsageError) Error() string { return "usage: " + u.Msg }

// Usagef is a UsageError.
func Usagef(format string, args ...any) error { return &UsageError{Msg: fmt.Sprintf(format, args...)} }
