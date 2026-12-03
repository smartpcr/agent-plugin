// Command soffice is the test kit's fake LibreOffice (service:fake-soffice); see
// package fakesoffice for its switches.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
)

func main() {
	record(fmt.Sprintf("start %d", os.Getpid()))
	args := os.Args[1:]
	if has(args, "--version") {
		v := os.Getenv("FAKE_SOFFICE_VERSION")
		if v == "" {
			v = fakesoffice.Version
		}
		fmt.Println(v)
		return
	}
	to, outdir := value(args, "--convert-to"), value(args, "--outdir")
	if to == "" || outdir == "" || len(args) == 0 {
		fmt.Fprintln(os.Stderr, "fake soffice: want --convert-to <fmt> --outdir <dir> <input>")
		os.Exit(2)
	}
	in := args[len(args)-1]
	record(fmt.Sprintf("convert %d %s", os.Getpid(), strings.Join(args, " ")))
	if n, _ := strconv.Atoi(os.Getenv("FAKE_SOFFICE_NOISE")); n > 0 {
		noise := strings.Repeat("warn: fake soffice noise line\n", n/30+1)[:n]
		os.Stderr.WriteString(noise)
	}
	if d, err := time.ParseDuration(os.Getenv("FAKE_SOFFICE_SLEEP")); err == nil {
		time.Sleep(d)
	}
	if code, _ := strconv.Atoi(os.Getenv("FAKE_SOFFICE_EXIT")); code != 0 {
		fmt.Fprintln(os.Stderr, "fake soffice: failing as asked")
		os.Exit(code)
	}
	ext, _, _ := strings.Cut(to, ":")
	body := []byte(fakesoffice.PDF)
	if ext != "pdf" {
		b, err := os.ReadFile(in)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake soffice:", err)
			os.Exit(1)
		}
		body = b
	}
	out := filepath.Join(outdir, strings.TrimSuffix(filepath.Base(in), filepath.Ext(in))+"."+ext)
	if err := os.WriteFile(out, body, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "fake soffice:", err)
		os.Exit(1)
	}
	fmt.Printf("convert %s -> %s using filter : %s\n", in, out, to)
}

func has(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func value(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func record(line string) {
	p := os.Getenv("FAKE_SOFFICE_RECORD")
	if p == "" {
		return
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}
