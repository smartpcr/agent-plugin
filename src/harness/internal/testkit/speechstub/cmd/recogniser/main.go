// Command recogniser is the test kit's speech recogniser; see package speechstub
// for its switches.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "recogniser: want <wav> [language]")
		os.Exit(2)
	}
	wav, language := args[0], ""
	if len(args) > 1 {
		language = args[1]
	}
	b, err := os.ReadFile(wav)
	if err != nil {
		fmt.Fprintln(os.Stderr, "recogniser:", err)
		os.Exit(2)
	}
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		fmt.Fprintln(os.Stderr, "recogniser: not a RIFF/WAVE file")
		os.Exit(2)
	}
	record(fmt.Sprintf("transcribe %s %s %d %d", wav, language, len(b), os.Getpid()))
	if d, err := time.ParseDuration(os.Getenv("SPEECHSTUB_SLEEP")); err == nil && d > 0 {
		time.Sleep(d)
	}
	if code, _ := strconv.Atoi(os.Getenv("SPEECHSTUB_EXIT")); code != 0 {
		fmt.Fprintln(os.Stderr, "recogniser: failing as told")
		os.Exit(code)
	}
	if n, _ := strconv.Atoi(os.Getenv("SPEECHSTUB_NOISE")); n > 0 {
		fmt.Print(strings.Repeat("x", n))
	}
	if os.Getenv("SPEECHSTUB_BLANK") != "" {
		if field := os.Getenv("SPEECHSTUB_JSON"); field != "" {
			fmt.Printf("{%q: null}\n", field)
			return
		}
		fmt.Println("  ")
		return
	}
	text := os.Getenv("SPEECHSTUB_TEXT")
	if text == "" {
		text = speechstub.Text
	}
	if field := os.Getenv("SPEECHSTUB_JSON"); field != "" {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{field: text})
		return
	}
	fmt.Println(text)
}

func record(line string) {
	path := os.Getenv("SPEECHSTUB_RECORD")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}
