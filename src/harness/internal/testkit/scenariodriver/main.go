//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
)

// Exit statuses of every verb.
const (
	ExitOK      = 0
	ExitRefused = 1 // a product refusal (session/owned, ...) or a failed step
	ExitUsage   = 2
)

// Verbs lists every verb Main runs; delete-worker is internal to delete-begin.
var Verbs = []string{"serve", "pid", "create", "resume", "begin", "prompt", "close",
	"fork", "images", "large", "delete", "delete-begin", "requests", "kill", "fs3-edit",
	"upload-begin", "maintain", "feedback", "feedback-log",
	"human2-sdk", "human2-web", "human2-log", "human2-classify", "human6-log",
	"tools3-call", "log", "tools3-fixture", "tools3-ps", "tools3-kill", "cli3-call", "cli3-run", "cli3-log", "cli3-person",
	"tools2-run", "tools2-log",
	"tools4-call", "tools4-second", "tools4-loop",
	"ptc2-run", "ptc3-run", "ptc3-script", "ptc-log", "ptc4-call", "jobs1-call",
	"storage3-full", "storage3-lock"}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// Main runs `dsh-scenario-driver <verb> [flags]` and returns its exit status.
// Result lines go to stdout; a refusal is printed there as "error: <code>: ..."
// and a usage error to stderr.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "usage: dsh-scenario-driver <%s> [flags]\n", strings.Join(Verbs, "|"))
		return ExitUsage
	}
	if isClaudeProxy(args) {
		return claudeProxy(args, os.Stdin, stderr)
	}
	verb := args[0]
	if verb == "fs3-edit" {
		return editMain(args[1:], stderr)
	}
	if verb == "human2-classify" {
		return human2ClassifyMain(args[1:], stdout, stderr)
	}
	if verb == "human6-log" {
		return human6Main(args[1:], stdout, stderr)
	}
	switch verb {
	case "tools3-fixture":
		return tools3FixtureMain(args[1:], stderr)
	case "tools3-ps":
		return tools3PsMain(args[1:], stdout, stderr)
	case "tools3-kill":
		return tools3KillMain(args[1:], stdout, stderr)
	case "cli3-run":
		return cli3RunMain(args[1:], stdout, stderr)
	case "cli3-log":
		return cli3LogMain(args[1:], stdout, stderr)
	case "cli3-person":
		return cli3PersonMain(args[1:], stdout, stderr)
	case "tools4-loop":
		return tools4LoopMain(args[1:], stderr)
	case "tools2-run":
		return tools2RunMain(args[1:], stdout, stderr)
	case "tools2-log":
		return tools2LogMain(args[1:], stdout, stderr)
	case "ptc2-run":
		return ptc2RunMain(args[1:], stdout, stderr)
	case "ptc3-run":
		return ptc3RunMain(args[1:], stdout, stderr)
	case "ptc3-script":
		return ptc3ScriptMain(args[1:], stderr)
	case "ptc-log":
		return ptcLogMain(args[1:], stdout, stderr)
	case "storage3-full":
		return storage3FullMain(stdout)
	case "storage3-lock":
		return storage3LockMain(args[1:], stdout, stderr)
	}
	if slices.Contains(Human2Verbs, verb) {
		return human2Main(verb, args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet(verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("home", "", "the harness home")
	proc := fs.String("proc", "", "the serve to use (session verbs, serve, kill)")
	session := fs.String("session", "", "the session id")
	text := fs.String("text", "", "the prompt text (create, resume, begin, prompt), or the remark (feedback)")
	image := fs.String("image", "", "create, resume, prompt: an image file the prompt carries inline")
	bin := fs.String("bin", "", "serve: the dsh binary (default $DSH_BIN)")
	workspace := fs.String("workspace", "", "serve: the dsh child's and its sessions' working directory")
	route := fs.String("route", "", "serve: the provider route of every session")
	model := fs.String("model", "", "serve: the model of that route")
	replay := fs.Int("replay", 0, "serve: add a keyless llm.replay route of n replies and select it")
	seed := fs.Bool("seed", false, "create: add the STORE-6 images and spill file once the turn is done")
	noTurn := fs.Bool("no-turn", false, "resume: take the lease only, run no turn")
	genJPEG := fs.Int("gen-jpeg", 0, "create, resume, upload-begin: carry the generated 20MP JPEG of this seed (>0) as --image")
	awaitServe := fs.Bool("await-serve", false, "session verbs: wait up to ServeWait for the serve of --proc to come up, rather than refusing driver/no-serve")
	script := fs.String("script", "", "serve: an authored replay script ("+Tools3Script+") in place of --replay")
	mode := fs.String("mode", "", "tools3-call: deadline or cancel; jobs1-call: kill or host-kill")
	pids := fs.String("pids", "", "tools3-call, jobs1-call: the directory the fixture records its pids under")
	answerer := fs.String("answerer", "", "serve --script tools2: none serves no approval handler")
	sent := fs.Bool("sent", false, "create, resume: print image_seen and image_sha256 of the image the requests the verb caused carried")
	var layers, insert multi
	fs.Var(&insert, "insert", "serve: a catalogue item to insert ("+ClaudeCodeItem+", over the claude on PATH)")
	fs.Var(&layers, "layer", "serve: a --layer file for dsh (repeatable)")
	if err := fs.Parse(args[1:]); err != nil {
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "usage: %s takes no arguments, got %q\n", verb, fs.Args())
		return ExitUsage
	}
	if *root == "" {
		fmt.Fprintf(stderr, "usage: %s needs --home\n", verb)
		return ExitUsage
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return ExitUsage
	}
	if *image != "" {
		if *image, err = filepath.Abs(*image); err == nil {
			_, err = os.Stat(*image)
		}
		if err != nil {
			fmt.Fprintf(stderr, "usage: --image: %v\n", err)
			return ExitUsage
		}
	}
	if *genJPEG > 0 {
		if *image != "" {
			fmt.Fprintln(stderr, "usage: --gen-jpeg and --image exclude each other")
			return ExitUsage
		}
		if *image, err = GenJPEG(abs, *genJPEG); err != nil {
			fmt.Fprintf(stderr, "usage: --gen-jpeg: %v\n", err)
			return ExitUsage
		}
	}
	if *awaitServe {
		if err := AwaitServe(abs, *proc, ServeWait); err != nil {
			fmt.Fprintf(stdout, "error: %v\n", err)
			return ExitRefused
		}
	}
	var before map[string]string
	if *sent {
		before = captureFiles(abs, *proc)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var lines []string
	switch verb {
	case "tools3-call", "jobs1-call":
		if err = needs(verb, map[string]string{"proc": *proc, "mode": *mode, "pids": *pids}); err == nil {
			lines, err = Send(ctx, abs, *proc, Call{Verb: verb, Mode: *mode, Pids: *pids})
		}
	case "tools4-call", "ptc4-call":
		if err = needs(verb, map[string]string{"proc": *proc, "pids": *pids}); err == nil {
			lines, err = Send(ctx, abs, *proc, Call{Verb: verb, Pids: *pids})
		}
	case "tools4-second":
		if err = needs(verb, map[string]string{"proc": *proc}); err == nil {
			lines, err = Send(ctx, abs, *proc, Call{Verb: verb})
		}
	case "cli3-call":
		if err = needs(verb, map[string]string{"proc": *proc}); err == nil {
			lines, err = Send(ctx, abs, *proc, Call{Verb: verb})
		}
	case "log":
		if err = needs(verb, map[string]string{"proc": *proc, "session": *session}); err == nil {
			lines, err = Send(ctx, abs, *proc, Call{Verb: verb, Session: *session})
		}
	case "serve":
		if *script != "" {
			if err = needs(verb, map[string]string{"proc": *proc}); err == nil {
				err = Serve(ctx, ServeOptions{Home: abs, Proc: *proc, Bin: *bin, Workspace: *workspace, Layers: layers, Insert: insert, Route: *route, Model: *model, Replay: *replay, Script: *script, Answerer: *answerer, Stderr: stderr})
			}
			break
		}
		fallthrough
	default:
		lines, err = run(ctx, verb, abs, *proc, *session, *text, *image, *bin, *workspace, *route, *model, insert, *replay, layers, *seed, *noTurn, stderr)
	}
	if *sent && err == nil {
		var more []string
		more, err = SentImage(abs, *proc, before)
		lines = append(lines, more...)
	}
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	var usage *UsageError
	switch {
	case err == nil:
		return ExitOK
	case errors.As(err, &usage):
		fmt.Fprintln(stderr, err)
		return ExitUsage
	default:
		fmt.Fprintf(stdout, "error: %v\n", err)
		return ExitRefused
	}
}

func needs(verb string, vals map[string]string) error {
	for name, v := range vals {
		if v == "" {
			return Usagef("%s needs --%s", verb, name)
		}
	}
	return nil
}

func run(ctx context.Context, verb, root, proc, session, text, image, bin, workspace, route, model string, insert []string, replay int, layers []string, seed, noTurn bool, stderr io.Writer) ([]string, error) {
	switch verb {
	case "serve":
		if err := needs(verb, map[string]string{"proc": proc}); err != nil {
			return nil, err
		}
		return nil, Serve(ctx, ServeOptions{Home: root, Proc: proc, Bin: bin, Workspace: workspace, Layers: layers, Insert: insert, Route: route, Model: model, Replay: replay, Stderr: stderr})
	case "pid", "prompt":
		if err := needs(verb, map[string]string{"proc": proc}); err != nil {
			return nil, err
		}
		return Send(ctx, root, proc, Call{Verb: verb, Session: session, Text: text, Image: image})
	case "create":
		if err := needs(verb, map[string]string{"proc": proc}); err != nil {
			return nil, err
		}
		lines, err := Send(ctx, root, proc, Call{Verb: verb, Text: text, Image: image})
		if err != nil || !seed {
			return lines, err
		}
		id := strings.TrimPrefix(lines[0], "session=")
		if _, err := Send(ctx, root, proc, Call{Verb: "close", Session: id}); err != nil {
			return lines, err
		}
		return lines, Seed(ctx, root, id)
	case "resume", "begin", "close":
		if err := needs(verb, map[string]string{"proc": proc, "session": session}); err != nil {
			return nil, err
		}
		if verb == "resume" && noTurn {
			verb = "acquire"
		}
		if verb != "resume" {
			image = ""
		}
		return Send(ctx, root, proc, Call{Verb: verb, Session: session, Text: text, Image: image})
	case "kill":
		if err := needs(verb, map[string]string{"proc": proc}); err != nil {
			return nil, err
		}
		return Kill(root, proc)
	case "large":
		id, err := Large(ctx, root)
		if err != nil {
			return nil, err
		}
		return []string{"session=" + id}, nil
	case "requests":
		if err := needs(verb, map[string]string{"proc": proc}); err != nil {
			return nil, err
		}
		return Requests(ctx, root, proc, session)
	case "upload-begin":
		if err := needs(verb, map[string]string{"proc": proc, "session": session}); err != nil {
			return nil, err
		}
		return Send(ctx, root, proc, Call{Verb: verb, Session: session, Text: text, Image: image})
	case "maintain":
		return Maintain(ctx, root)
	}
	if err := needs(verb, map[string]string{"session": session}); err != nil {
		return nil, err
	}
	switch verb {
	case "fork":
		id, err := Fork(ctx, root, session)
		if err != nil {
			return nil, err
		}
		return []string{"fork=" + id, "session=" + id}, nil
	case "images":
		paths, err := Images(ctx, root, session)
		var lines []string
		for _, p := range paths {
			lines = append(lines, "image="+p)
		}
		return lines, err
	case "delete":
		if err := Delete(ctx, root, session); err != nil {
			return nil, err
		}
		return []string{"deleted=" + session}, nil
	case "delete-begin":
		p, err := DeleteBegin(ctx, root, session)
		if err != nil {
			return nil, err
		}
		return []string{"chunk=1", fmt.Sprintf("worker=%d", p.Pid), fmt.Sprintf("deleted=%d", p.Deleted)}, nil
	case "delete-worker":
		return nil, DeleteWorker(ctx, root, session)
	case "feedback":
		if err := needs(verb, map[string]string{"text": text}); err != nil {
			return nil, err
		}
		return Feedback(ctx, root, session, text)
	case "feedback-log":
		return FeedbackLog(ctx, root, session)
	}
	return nil, Usagef("no verb %q (verbs: %s)", verb, strings.Join(Verbs, ", "))
}
