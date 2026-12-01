package tools_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/pwsh"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
)

// recordingHost is the real endpoint, recording each lease's environment so
// the test knows every token it minted.
type recordingHost struct {
	htools.ScriptHost
	mu   *sync.Mutex
	envs *[][]string
}

func (h recordingHost) Open(g htools.ScriptGrant) (htools.ScriptLease, error) {
	l, err := h.ScriptHost.Open(g)
	if err == nil {
		h.mu.Lock()
		*h.envs = append(*h.envs, l.Env())
		h.mu.Unlock()
	}
	return l, err
}

// hostShell is this lane's real shell executor with its spill in l, its tool
// name, and how it writes a command that runs argv and exits with its status:
// pwsh on Windows, bash elsewhere. Each is required where it is the lane's shell.
func hostShell(t *testing.T, l home.Layout) (*shellexec.Executor, string, func(argv ...string) string) {
	t.Helper()
	h := shellexec.LocalHost(os.Environ())
	sp, err := spilllocal.New(l, spilllocal.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	opts := shellexec.Options{Sandbox: localSandbox(t), Env: builder(), Spill: sp}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	if runtime.GOOS == "windows" {
		p, err := pwsh.Find("", false, h)
		if err != nil {
			t.Fatalf("pwsh is required on the Windows lane: %v", err)
		}
		e, err := pwsh.New(pwsh.Config{Path: p.Path, Timeout: 60 * time.Second}, h, opts)
		if err != nil {
			t.Fatal(err)
		}
		return e, shelltools.PwshName, func(argv ...string) string {
			q := make([]string, len(argv))
			for i, a := range argv {
				q[i] = quote(a)
			}
			return "& " + strings.Join(q, " ") + "; exit $LASTEXITCODE"
		}
	}
	if _, err := bash.Find("", h); err != nil {
		if runtime.GOOS == "linux" {
			t.Fatalf("bash is required on the Linux lane: %v", err)
		}
		t.Skipf("no bash on this lane: %v", err)
	}
	e, err := bash.New(bash.Config{Timeout: 60 * time.Second}, h, opts)
	if err != nil {
		t.Fatal(err)
	}
	return e, shelltools.BashName, func(argv ...string) string {
		q := make([]string, len(argv))
		for i, a := range argv {
			q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		return strings.Join(q, " ")
	}
}

// scanRows reopens the closed home's database and reads every column of every
// row of every table as SQLite returns it, so a value stored across overflow
// pages is seen whole; no value may hold a token. A row must hold seen (a
// value the session did log) or the scan proves nothing.
func scanRows(t *testing.T, l home.Layout, tokens map[string]bool, seen string) {
	t.Helper()
	st, err := sqlite.OpenHome(bg, l)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(bg) }()
	rows, found := 0, false
	err = st.ReadTx(bg, func(tx *sql.Tx) error {
		var tables []string
		q, err := tx.Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
		if err != nil {
			return err
		}
		for q.Next() {
			var n string
			if err := q.Scan(&n); err != nil {
				return err
			}
			tables = append(tables, n)
		}
		if err := q.Err(); err != nil {
			return err
		}
		if err := q.Close(); err != nil {
			return err
		}
		for _, tab := range tables {
			q, err := tx.Query(`SELECT * FROM "` + strings.ReplaceAll(tab, `"`, `""`) + `"`)
			if err != nil {
				return err
			}
			cols, err := q.Columns()
			if err != nil {
				return err
			}
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			for q.Next() {
				if err := q.Scan(ptrs...); err != nil {
					return err
				}
				rows++
				for i, v := range vals {
					var s string
					switch v := v.(type) {
					case []byte:
						s = string(v)
					case string:
						s = v
					default:
						continue
					}
					found = found || strings.Contains(s, seen)
					for tok := range tokens {
						if strings.Contains(s, tok) {
							t.Errorf("table %s column %s holds a token", tab, cols[i])
						}
					}
				}
			}
			if err := q.Err(); err != nil {
				return fmt.Errorf("table %s: %w", tab, err)
			}
			if err := q.Close(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if rows == 0 || !found {
		t.Fatalf("row scan: %d rows, %q found %v; the scan read nothing the session wrote", rows, seen, found)
	}
}

type fileIn struct {
	Path string `json:"path" dsh:"required"`
}

type fileOut struct {
	Text string `json:"text"`
}

// TestShellRunsDshToolThroughTheEndpoint (TC-10, DH-T-TOOLS-10): the lane's
// real shell, allowed to host script calls, runs the real dsh binary; ten
// hosting calls each run `dsh tool call read_file`, each gets the file's
// contents and leaves exactly one tool/endpoint-call, and an eleventh runs
// `dsh tool list`, which names the reachable tools. Once its hosting call has
// ended, a second dsh process holding the first call's token is refused with
// status 4. With the home's store closed, none of the eleven tokens appears in
// any file of the home (the SQLite database and its journal, the spill files)
// or in any log line.
//
//dsh:test DH-T-TOOLS-10
func TestShellRunsDshToolThroughTheEndpoint(t *testing.T) {
	dsh := dshbin.Path(t)
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	e, name, command := hostShell(t, l)
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(e); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(file, []byte("endpoint end-to-end contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var envs [][]string
	r := newRigAt(t, l, reg, sandbox.DangerFullAccess, func(root *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
		if _, err := shelltools.Mount(root, svc, deps, shelltools.OneShotConfig{}); err != nil {
			return err
		}
		read := htools.Define(htools.Spec[fileIn, fileOut]{Name: "read_file", Description: "Reads a file.",
			Run: func(_ context.Context, in fileIn, _ htools.Run) (fileOut, error) {
				b, err := os.ReadFile(in.Path)
				return fileOut{Text: string(b)}, err
			}})
		if _, err := svc.RegisterSet(root, []*htools.Declaration{read}); err != nil {
			return err
		}
		ep, err := endpoint.New(svc, endpoint.Config{})
		if err != nil {
			return err
		}
		t.Cleanup(func() { _ = ep.Close() })
		if _, err := svc.SetScriptHost(root, endpoint.Name, recordingHost{ep, &mu, &envs}); err != nil {
			return err
		}
		_, err = svc.AllowScriptCalls(root, name)
		return err
	})

	for i := range 10 {
		got, _ := r.run(name, map[string]any{"command": command(dsh, "tool", "call", "read_file", "--arg", "path="+file)})
		out, ok := got.Value.(shelltools.Result)
		if got.IsError || !ok || out.ExitCode != 0 || !strings.Contains(out.Stdout.Tail, "endpoint end-to-end contents") {
			t.Fatalf("call %d: %+v", i, got)
		}
		var calls []string
		for _, ev := range r.last {
			if strings.HasPrefix(ev, htools.EndpointCallType.Name()+" ") {
				calls = append(calls, ev)
			}
		}
		if len(calls) != 1 || !strings.Contains(calls[0], `"outcome":"ok"`) {
			t.Fatalf("call %d: endpoint calls logged = %v, want one ok", i, calls)
		}
	}
	got, _ := r.run(name, map[string]any{"command": command(dsh, "tool", "list")})
	out, ok := got.Value.(shelltools.Result)
	if got.IsError || !ok || out.ExitCode != 0 || !strings.Contains(out.Stdout.Tail, "read_file\t") || !strings.Contains(out.Stdout.Tail, name+"\t") {
		t.Fatalf("dsh tool list: %+v", got)
	}

	tokens := map[string]bool{}
	for _, env := range envs {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, htools.EnvToken+"="); ok {
				tokens[v] = true
			}
		}
	}
	if len(envs) != 11 || len(tokens) != 11 {
		t.Fatalf("%d leases with %d distinct tokens, want 11 and 11", len(envs), len(tokens))
	}

	// A second process with the first call's environment, after that call.
	second := exec.Command(dsh, "tool", "call", "read_file", "--arg", "path="+file)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(kv), "DSH_TOOL_") {
			second.Env = append(second.Env, kv)
		}
	}
	second.Env = append(second.Env, envs[0]...)
	var stderr bytes.Buffer
	second.Stderr = &stderr
	var exit *exec.ExitError
	if err := second.Run(); !errors.As(err, &exit) || exit.ExitCode() != 4 {
		t.Fatalf("a second process with an ended call's token: %v, stderr %q; want exit status 4", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "token") {
		t.Errorf("the refusal does not name the token: %q", stderr.String())
	}

	for _, h := range r.handles {
		_ = h.Close(bg)
	}
	if err := r.st.Close(bg); err != nil {
		t.Fatal(err)
	}
	scanned := 0
	err := filepath.WalkDir(l.Root(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		scanned++
		for tok := range tokens {
			if bytes.Contains(b, []byte(tok)) {
				t.Errorf("%s holds a token", p)
			}
		}
		return nil
	})
	if err != nil || scanned == 0 {
		t.Fatalf("home scan: %d files, %v", scanned, err)
	}
	if _, err := os.Stat(l.DB()); err != nil {
		t.Fatalf("the session database was not scanned: %v", err)
	}
	scanRows(t, l, tokens, filepath.Base(file))
	for _, m := range r.logs.Messages() {
		line := m.Name + " " + m.Text
		if m.Err != nil {
			line += " " + m.Err.Error()
		}
		for tok := range tokens {
			if strings.Contains(line, tok) {
				t.Errorf("a log line holds a token: %s", line)
			}
		}
	}
}
