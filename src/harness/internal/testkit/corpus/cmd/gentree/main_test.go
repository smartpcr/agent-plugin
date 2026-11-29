package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunExitCodes(t *testing.T) {
	shape := filepath.Join(t.TempDir(), "shape.json")
	if err := os.WriteFile(shape, []byte(`{"seed":7,"files":2,"dirs":1,
		"depthHistogram":[{"depth":1,"dirs":1,"files":1},{"depth":2,"dirs":0,"files":1}],
		"extensions":[{"ext":".go","files":2}],
		"sizeHistogram":[{"bits":10,"files":2}],
		"patterns":[{"pattern":"TODO","regex":"TODO","hitsPerMillionLines":10,"lines":["// TODO x"]}],
		"ignore":["bin/"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	full := t.TempDir()
	if err := os.WriteFile(filepath.Join(full, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "tree")
	for _, c := range []struct {
		name string
		args []string
		want int
		says string
	}{
		{"no out", nil, 2, "usage"},
		{"extra arg", []string{"-out", out, "x"}, 2, "usage"},
		{"bad flag", []string{"-nope"}, 2, "not defined"},
		{"missing shape", []string{"-shape", filepath.Join(full, "none.json"), "-out", out}, 2, "gentree:"},
		{"not empty", []string{"-shape", shape, "-out", full}, 2, "not empty"},
		{"written", []string{"-shape", shape, "-out", out}, 0, "tree sha256 "},
	} {
		var stdout, stderr bytes.Buffer
		got := run(c.args, &stdout, &stderr)
		if got != c.want || !strings.Contains(stdout.String()+stderr.String(), c.says) {
			t.Errorf("%s: exit %d, output %q %q; want %d and %q", c.name, got, stdout.String(), stderr.String(), c.want, c.says)
		}
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 2 {
		t.Fatalf("written tree: %d entries, %v; want a file and a directory", len(entries), err)
	}
}
