// Command stubdsh stands in for `dsh web` in the web test kit's own tests
// (TC-15s, DH-T-WEBAPP-12): run as `stubdsh --home H [--layer L] web --port 0
// --no-open`, it listens on IPv4 loopback, prints the launch link the way
// host.launch does, answers every request with a small page, and plays
// DSH_STUBDSH_PLAY attempts of the replay layer L: it writes that many request
// files into the layer's requests directory, as the replay player does. It runs
// until it is stopped.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

var requestsLine = regexp.MustCompile(`(?m)^\s*requests:\s*(".*")\s*$`)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "stubdsh:", err)
		os.Exit(2)
	}
}

func run(args []string) error {
	var layer string
	web := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--layer":
			if i+1 < len(args) {
				layer = args[i+1]
				i++
			}
		case "web":
			web = true
		}
	}
	if !web {
		return fmt.Errorf("only the web subcommand is stubbed: %q", args)
	}
	if err := play(layer); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "dsh: open http://%s/?token=stubtoken\n", ln.Addr())
	return http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, "<!doctype html><title>stub dsh</title><main id=\"main\">stub</main>")
	}))
}

// play writes DSH_STUBDSH_PLAY request files into the layer's requests directory.
func play(layer string) error {
	n, _ := strconv.Atoi(os.Getenv("DSH_STUBDSH_PLAY"))
	if layer == "" || n <= 0 {
		return nil
	}
	b, err := os.ReadFile(layer)
	if err != nil {
		return err
	}
	m := requestsLine.FindSubmatch(b)
	if m == nil {
		return fmt.Errorf("%s names no requests directory", layer)
	}
	dir, err := strconv.Unquote(string(m[1]))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for i := range n {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%03d.json", i)), []byte("{}\n"), 0o600); err != nil {
			return err
		}
	}
	return nil
}
