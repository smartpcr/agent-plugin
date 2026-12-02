// Command record captures the DH-T-XTERM-9 conformance corpus: each recording is a
// real program run in a pseudo terminal (a pty on POSIX, ConPTY on Windows) through
// world/subprocess, driven by scripted keystrokes, with every byte it wrote saved as
// <name>.bin and its size and tier as <name>.json. Terminal queries are answered by
// the harness screen, as the terminal service does.
//
//	go -C src/harness run ./internal/world/terminal/screen/testdata/xterm/record -out internal/world/terminal/screen/testdata/xterm [-only name]
//
// gen.mjs then adds the xterm.js reference grid to each <name>.json.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/screen"
)

var launch = sandbox.Trusted("xterm corpus recorder: fixed programs an operator runs by hand")

// step sends keys once the output since the previous step holds want (at once
// when want is empty), after a settle pause.
type step struct {
	want string
	keys string
}

type recording struct {
	name, tier string
	goos       string // "" is any system
	cols, rows int
	argv       []string
	env        []string
	setup      func(dir string) error
	steps      []step
}

func corpus(dir string) []recording {
	long := strings.Repeat("0123456789", 13)
	return []recording{
		{name: "bash", tier: "must", goos: "linux", cols: 80, rows: 24,
			argv: []string{"bash", "--noprofile", "--norc", "-i"}, env: []string{"PS1=\\u$ "},
			steps: []step{
				{"$ ", "printf '\\e[1;31mred bold\\e[0m plain \\e[38;5;208morange\\e[0m \\e[48;2;0;0;128mtruecolor\\e[0m\\n'\r"},
				{"$ ", "seq 1 30\r"},
				{"30", "echo " + long + "\r"},
				{"$ ", "printf 'tab\\there\\rCR\\n'; echo done\r"},
				{"done", "exit\r"},
			}},
		{name: "zsh", tier: "must", goos: "linux", cols: 80, rows: 24,
			argv: []string{"zsh", "-i"}, env: []string{"ZDOTDIR=" + dir},
			// The zsh modules may live outside the compiled-in path (an unpacked package).
			setup: func(dir string) error {
				rc := "PROMPT='%# '; RPROMPT='[rp]'\n"
				if mp := os.Getenv("MODULE_PATH"); mp != "" {
					rc = "module_path=(" + mp + ")\n" + rc
				}
				return os.WriteFile(filepath.Join(dir, ".zshenv"), []byte(rc), 0o644)
			},
			steps: []step{
				{"% ", "print -P '%F{green}green%f %Bbold%b'\r"},
				{"% ", "printf 'no newline'\r"},
				{"% ", "for i in {1..28}; do echo line $i; done\r"},
				{"line 28", "echo " + long + "\r"},
				{"% ", "exit\r"},
			}},
		{name: "pwsh-conpty", tier: "must", goos: "windows", cols: 80, rows: 24,
			argv: []string{"pwsh", "-NoLogo", "-NoProfile", "-NoExit", "-Command", "function prompt { 'PS> ' }"},
			steps: []step{
				{"PS>", "Write-Host 'red' -ForegroundColor Red; Write-Host 'on blue' -BackgroundColor DarkBlue\r"},
				{"PS>", "1..30\r"},
				{"30", "'" + long + "'\r"},
				{"PS>", "Get-Date -Year 2001 -Month 2 -Day 3 -Format yyyy-MM-dd\r"},
				{"2001-02-03", "exit\r"},
			}},
		{name: "git-log-pager", tier: "must", goos: "linux", cols: 80, rows: 24,
			argv: []string{"git", "-C", filepath.Join(dir, "repo"), "log", "--color=always", "--decorate"},
			env:  []string{"GIT_PAGER=less", "LESS=R"},
			setup: func(dir string) error {
				repo := filepath.Join(dir, "repo")
				if err := run(dir, "git", "init", "-q", "-b", "main", repo); err != nil {
					return err
				}
				for i := 1; i <= 12; i++ {
					if err := run(repo, "git", "-c", "user.name=Corpus", "-c", "user.email=corpus@example.invalid",
						"commit", "-q", "--allow-empty", "-m", fmt.Sprintf("commit number %d", i)); err != nil {
						return err
					}
				}
				return nil
			},
			steps: []step{{":", " "}, {"", "k"}, {"", "q"}}},
		{name: "less", tier: "must", goos: "linux", cols: 80, rows: 24,
			argv: []string{"less", filepath.Join(dir, "text.txt")},
			setup: func(dir string) error {
				var b strings.Builder
				for i := 1; i <= 60; i++ {
					fmt.Fprintf(&b, "line %02d %s\n", i, strings.Repeat("ab", i%45))
				}
				return os.WriteFile(filepath.Join(dir, "text.txt"), []byte(b.String()), 0o644)
			},
			steps: []step{{"text.txt", "jjj"}, {"", " "}, {"", "/line 50\r"}, {"line 50", "q"}}},
		{name: "progress", tier: "must", goos: "linux", cols: 60, rows: 12,
			argv: []string{"bash", "--noprofile", "--norc", "-c", `for i in $(seq 0 5 100); do
  n=$((i/5)); bar=$(printf '%*s' $n '' | tr ' ' '#'); printf '\r\e[32m[%-20s]\e[0m %3d%%' "$bar" $i; sleep 0.01
done; printf '\n'; for s in '|' '/' '-' '\\'; do printf '%s\b' "$s"; done; printf 'ok\e[K\n'; printf 'abc\e[2Dxy\e[1;1H\e[2Kfirst\e[12;1H'`}},
		{name: "wide", tier: "must", goos: "linux", cols: 20, rows: 8,
			argv: []string{"bash", "--noprofile", "--norc", "-c", `printf '漢字かな混じり文の行\n'
printf '1234567890123456789漢\n'
printf 'e\xcc\x81 cafe\xcc\x81 n\xcc\x83\n'
printf 'smile 😀 ok\n'
printf '\e[2;3H*'`}},
		{name: "vim", tier: "should", goos: "linux", cols: 80, rows: 24,
			argv: []string{"vim", "-u", "NONE", "-i", "NONE", "-N", "-n", filepath.Join(dir, "edit.txt")},
			setup: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "edit.txt"), []byte("first\nsecond\n"), 0o644)
			},
			steps: []step{{"edit.txt", ":syntax on\r"}, {"", "Go" + long + "\x1b"}, {"", ":set number\r"}, {"", "gg"}}},
		{name: "top", tier: "should", goos: "linux", cols: 80, rows: 24,
			argv:  []string{"top", "-d", "0.3"},
			steps: []step{{"PID", ""}, {"", ""}}},
	}
}

func run(dir string, argv ...string) error {
	c := exec.Command(argv[0], argv[1:]...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %v: %s", argv, err, out)
	}
	return nil
}

func main() {
	out := flag.String("out", ".", "corpus directory")
	only := flag.String("only", "", "record only this recording")
	flag.Parse()
	dir, err := os.MkdirTemp("", "xterm-corpus-")
	if err != nil {
		fail(err)
	}
	defer os.RemoveAll(dir)
	for _, r := range corpus(dir) {
		if (*only != "" && r.name != *only) || (r.goos != "" && r.goos != runtime.GOOS) {
			continue
		}
		if r.setup != nil {
			if err := r.setup(dir); err != nil {
				fail(err)
			}
		}
		b, marks, err := record(r, dir)
		if err != nil {
			fail(fmt.Errorf("%s: %w", r.name, err))
		}
		if err := os.WriteFile(filepath.Join(*out, r.name+".bin"), b, 0o644); err != nil {
			fail(err)
		}
		meta, _ := json.MarshalIndent(map[string]any{"cols": r.cols, "rows": r.rows, "tier": r.tier, "marks": marks}, "", "  ")
		if err := os.WriteFile(filepath.Join(*out, r.name+".json"), append(meta, '\n'), 0o644); err != nil {
			fail(err)
		}
		fmt.Printf("%s: %d bytes\n", r.name, len(b))
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "record:", err)
	os.Exit(1)
}

// record runs r and returns its output and the offsets at which a step sent keys,
// where gen.mjs and the test compare a frame besides the final one.
func record(r recording, dir string) ([]byte, []int, error) {
	env := subprocess.Env(append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TERM=xterm-256color",
		"LANG=C.UTF-8", "LC_ALL=C.UTF-8", "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}, r.env...))
	prog, err := subprocess.Lookup(r.argv[0], env)
	if err != nil {
		return nil, nil, err
	}
	argv := append([]string{prog}, r.argv[1:]...)
	term, err := subprocess.StartTerminal(context.Background(), subprocess.Spec{Argv: argv, Dir: dir, Env: env, Launch: launch},
		proc.Size{Cols: r.cols, Rows: r.rows})
	if err != nil {
		return nil, nil, err
	}
	scr := screen.New(screen.Options{Cols: r.cols, Rows: r.rows})
	var (
		mu    sync.Mutex
		all   []byte
		mark  int
		marks []int
		done  = make(chan struct{})
	)
	go func() {
		defer close(done)
		b := make([]byte, 4096)
		for {
			n, err := term.Read(b)
			if n > 0 {
				mu.Lock()
				all = append(all, b[:n]...)
				mu.Unlock()
				if rep, _ := scr.Write(b[:n]); len(rep) > 0 {
					_, _ = term.Write(rep)
				}
			}
			if err != nil {
				return
			}
		}
	}()
	since := func() string {
		mu.Lock()
		defer mu.Unlock()
		return string(all[mark:])
	}
	for _, s := range r.steps {
		deadline := time.Now().Add(15 * time.Second)
		for s.want != "" && !strings.Contains(since(), s.want) {
			if time.Now().After(deadline) {
				return nil, nil, fmt.Errorf("no %q in %q", s.want, since())
			}
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(400 * time.Millisecond)
		mu.Lock()
		mark = len(all)
		if mark > 0 && (len(marks) == 0 || marks[len(marks)-1] != mark) {
			marks = append(marks, mark)
		}
		mu.Unlock()
		if s.keys != "" {
			if _, err := term.Write([]byte(s.keys)); err != nil {
				return nil, nil, err
			}
		}
	}
	select {
	case <-term.Exited():
	case <-time.After(2 * time.Second):
	}
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = term.Close(ctx)
	<-done
	mu.Lock()
	defer mu.Unlock()
	return all, marks, nil
}
