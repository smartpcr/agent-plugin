// Command stubbrowser stands in for Chromium in the preflight tests of
// internal/testkit/browser; testkit/dshbin builds it.
//
// `--version` prints "Chromium $DSH_STUBBROWSER_VERSION"; with
// DSH_STUBBROWSER_VERSION_HANG naming a file that does not exist, it creates it
// and waits until it is killed, so only the first such run hangs. Any other run is a
// headless start: with DSH_STUBBROWSER_HANG=1 it never answers the DevTools pipe
// and waits until it is killed; with DSH_STUBBROWSER_CDP=1 it serves one blank
// page over the pipe (see serve); otherwise it exits 1 at once. With
// DSH_STUBBROWSER_PIDS set, a headless start first appends its process id, one
// line, to that file, so a test can check the process has exited.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

func main() {
	if slices.Contains(os.Args[1:], "--version") {
		if path := os.Getenv("DSH_STUBBROWSER_VERSION_HANG"); path != "" {
			if f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL, 0o600); err == nil {
				f.Close()
				for {
					time.Sleep(time.Hour)
				}
			}
		}
		fmt.Printf("Chromium %s\n", os.Getenv("DSH_STUBBROWSER_VERSION"))
		return
	}
	if path := os.Getenv("DSH_STUBBROWSER_PIDS"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "stubbrowser:", err)
			os.Exit(1)
		}
		fmt.Fprintln(f, os.Getpid())
		f.Close()
	}
	if os.Getenv("DSH_STUBBROWSER_CDP") == "1" {
		in, out, err := pipes()
		if err != nil {
			fmt.Fprintln(os.Stderr, "stubbrowser:", err)
			os.Exit(1)
		}
		serve(in, out, os.Getenv("DSH_STUBBROWSER_EVAL_HANG") == "1")
		return
	}
	if os.Getenv("DSH_STUBBROWSER_HANG") == "1" {
		for {
			time.Sleep(time.Hour)
		}
	}
	fmt.Fprintln(os.Stderr, "stubbrowser: no headless mode")
	os.Exit(1)
}

// pipes are the DevTools pipe's ends: on Windows the handles
// --remote-debugging-io-pipes names (commands in, then replies out), elsewhere
// file descriptors 3 and 4.
func pipes() (in io.Reader, out io.Writer, err error) {
	for _, a := range os.Args[1:] {
		v, ok := strings.CutPrefix(a, "--remote-debugging-io-pipes=")
		if !ok {
			continue
		}
		r, w, _ := strings.Cut(v, ",")
		hr, err := strconv.ParseUint(r, 10, 64)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", a, err)
		}
		hw, err := strconv.ParseUint(w, 10, 64)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", a, err)
		}
		return os.NewFile(uintptr(hr), "devtools-in"), os.NewFile(uintptr(hw), "devtools-out"), nil
	}
	return os.NewFile(3, "devtools-in"), os.NewFile(4, "devtools-out"), nil
}

// message is one DevTools protocol message, NUL-terminated on the pipe.
type message struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    any             `json:"result,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
}

// serve answers the DevTools protocol as far as chromedp needs to start a
// browser, attach its one blank page, evaluate in it and close it: discovering
// targets announces the page, attaching to it opens session "S1", every
// Runtime.evaluate is true (with evalHang, only chromedp's "self" probe is
// answered and every other evaluation never is), Browser.close ends the
// process, and every other command succeeds empty. It returns when the pipe
// closes.
func serve(in io.Reader, out io.Writer, evalHang bool) {
	r := bufio.NewReader(in)
	send := func(m message) {
		b, err := json.Marshal(m)
		if err != nil {
			panic(err)
		}
		if _, err := out.Write(append(b, 0)); err != nil {
			os.Exit(1)
		}
	}
	empty := map[string]any{}
	announced := false
	for {
		raw, err := r.ReadBytes(0)
		if err != nil {
			return
		}
		var m message
		if err := json.Unmarshal(raw[:len(raw)-1], &m); err != nil || m.ID == 0 {
			continue
		}
		reply := message{ID: m.ID, SessionID: m.SessionID, Result: empty}
		switch m.Method {
		case "Browser.getVersion":
			reply.Result = map[string]any{"protocolVersion": "1.3", "product": "HeadlessChrome/" + os.Getenv("DSH_STUBBROWSER_VERSION"), "revision": "", "userAgent": "", "jsVersion": ""}
		case "Target.attachToTarget":
			reply.Result = map[string]any{"sessionId": "S1"}
		case "Page.addScriptToEvaluateOnNewDocument":
			reply.Result = map[string]any{"identifier": "1"}
		case "Runtime.evaluate":
			var p struct {
				Expression string `json:"expression"`
			}
			_ = json.Unmarshal(m.Params, &p)
			if evalHang && p.Expression != "self" {
				continue
			}
			reply.Result = map[string]any{"result": map[string]any{"type": "boolean", "value": true}}
		case "Browser.close":
			send(reply)
			os.Exit(0)
		}
		send(reply)
		if m.Method == "Target.setDiscoverTargets" && m.SessionID == "" && !announced {
			announced = true
			send(message{Method: "Target.targetCreated", Params: json.RawMessage(`{"targetInfo":{"targetId":"T1","type":"page","title":"","url":"about:blank","attached":false,"canAccessOpener":false}}`)})
		}
	}
}
