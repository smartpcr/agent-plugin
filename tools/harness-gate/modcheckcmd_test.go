package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck"
)

// TestModcheckCommandPassesOnRepository runs "harness-gate modcheck" as the M5
// scenario does, from tools/harness-gate with no --root: it finds the checkout and
// passes (M5-C-3).
func TestModcheckCommandPassesOnRepository(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runModcheck(nil, &out, &errb); code != 0 {
		t.Fatalf("modcheck exited %d:\n%s%s", code, out.String(), errb.String())
	}
	root, err := workspaceRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	repo, err := modcheck.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("harness-gate modcheck: passed: %d product, %d test and %d tools modules; every cloud module has its %s record\n",
		len(repo.Mods), len(repo.Tests), len(repo.Tools), modcheck.LibsDir)
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
}

// TestModcheckCommandNamesUnjustifiedCloudModule: a copy of the module files whose
// src/harness/go.mod adds an AWS module with no docs/harness/libs record fails,
// naming the file, the module and M5-C-3.
func TestModcheckCommandNamesUnjustifiedCloudModule(t *testing.T) {
	repo, root := filepath.Join("..", ".."), t.TempDir()
	files := map[string]string{}
	for _, name := range []string{"go.work", "src/go/go.mod", "src/sdk/go.mod", "src/harness/go.mod", "src/harness/go.sum"} {
		data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(data)
	}
	files["src/harness/go.mod"] += "\nrequire github.com/aws/aws-sdk-go-v2/config v1.33.27 // indirect\n"
	writeFiles(t, root, files)

	var out, errb bytes.Buffer
	code := runModcheck([]string{"--root", filepath.Join(root, "src", "harness")}, &out, &errb)
	if code != 1 {
		t.Fatalf("modcheck exited %d, want 1:\n%s%s", code, out.String(), errb.String())
	}
	for _, want := range []string{"src/harness/go.mod:", "github.com/aws/aws-sdk-go-v2/config", "aws-sdk-go-v2.md does not exist", "M5-C-3"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}
