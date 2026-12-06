// Package site tests the documentation website that website/ builds from docs/ with
// the Hugo this module pins (DH-D-TOOLCHAIN-8, DH-ADR-TOOLCHAIN-15). Run it with
// GOWORK=off from tools/hugo: go test ./... (-update rewrites the golden). The
// site's inputs lie outside this module, where go test's cache does not look: after
// editing only docs/ or website/, add -count=1 (the docs workflow always does).
package site

import (
	"bytes"
	"crypto/sha256"
	"flag"
	"fmt"
	"html"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite "+golden)

const (
	root       = "../.."
	hugoModule = "github.com/gohugoio/hugo"
	// base is the path of baseURL in website/hugo.toml, the prefix of every page.
	base   = "/agent-plugin/"
	golden = "testdata/site/operator-guide.golden"
)

// out is the site the tests read, built once by TestMain.
var out string

func TestMain(m *testing.M) {
	flag.Parse()
	dir, err := os.MkdirTemp("", "dshsite")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	out = dir
	code := 1
	if msg, err := hugo(dir); err != nil {
		fmt.Fprintf(os.Stderr, "the site build failed: %v\n%s", err, msg)
	} else {
		code = m.Run()
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// hugo builds website/ into dir with warnings as errors, as the docs workflow does.
func hugo(dir string) ([]byte, error) {
	cmd := exec.Command("go", "tool", "hugo", "--source", filepath.Join(root, "website"), "--panicOnWarning", "--quiet", "--destination", dir)
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	return cmd.CombinedOutput()
}

func read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// DH-T-TOOLCHAIN-13 (pages and links): every Markdown file under docs/, and the
// protocol reference, has a page, and every internal link of the built pages
// resolves to a built page and, when it names one, to an anchor of that page.
//
//dsh:test DH-T-TOOLCHAIN-13
func TestEveryPageBuiltAndEveryLinkResolves(t *testing.T) {
	want := []string{"index.html", "reference/protocol/index.html"}
	docs := filepath.Join(root, "docs")
	err := filepath.WalkDir(docs, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".md" {
			return err
		}
		rel, _ := filepath.Rel(docs, p)
		page := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(filepath.ToSlash(rel)), ".md"), "_index")
		want = append(want, path.Join(page, "index.html"))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(w))); err != nil {
			t.Errorf("no page %s", w)
		}
	}

	href := regexp.MustCompile(`\shref="([^"]*)"`)
	id := regexp.MustCompile(`\sid="([^"]*)"`)
	ids := map[string]map[string]bool{}
	anchors := func(file string) map[string]bool {
		if a, ok := ids[file]; ok {
			return a
		}
		a := map[string]bool{}
		if data, err := os.ReadFile(file); err == nil {
			for _, m := range id.FindAllSubmatch(data, -1) {
				a[html.UnescapeString(string(m[1]))] = true
			}
		}
		ids[file] = a
		return a
	}
	links := 0
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".html" {
			return err
		}
		for _, m := range href.FindAllSubmatch(read(t, p), -1) {
			raw := html.UnescapeString(string(m[1]))
			u, err := url.Parse(raw)
			if err != nil {
				t.Errorf("%s: link %q: %v", p, raw, err)
				continue
			}
			target := p
			switch {
			case u.IsAbs():
				continue
			case strings.HasPrefix(u.Path, base):
				target = filepath.Join(out, filepath.FromSlash(strings.TrimPrefix(u.Path, base)))
				if strings.HasSuffix(u.Path, "/") {
					target = filepath.Join(target, "index.html")
				}
			case u.Path != "":
				t.Errorf("%s: link %q is neither on the site nor absolute", p, raw)
				continue
			}
			links++
			if _, err := os.Stat(target); err != nil {
				t.Errorf("%s: link %q names no built page", p, raw)
			} else if u.Fragment != "" && !anchors(target)[u.Fragment] {
				t.Errorf("%s: link %q names no anchor of its page", p, raw)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if links < 1000 {
		t.Errorf("only %d internal links were checked", links)
	}
}

// Stage 9.1, "Operator guide covers the lifecycle": the rendered guide equals its
// golden and has the sections install, first start, upgrade, uninstall and runtime
// prerequisites, and its uninstall section keeps the harness home.
func TestOperatorGuideGolden(t *testing.T) {
	page := read(t, filepath.Join(out, "operator", "guide", "index.html"))
	start, end := bytes.Index(page, []byte("<main>")), bytes.Index(page, []byte("</main>"))
	if start < 0 || end < start {
		t.Fatal("the guide page has no <main>")
	}
	got := append(bytes.Clone(page[start:end+len("</main>")]), '\n')
	if *update {
		if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, read(t, golden)) {
		t.Errorf("the rendered operator guide differs from %s; rerun with -update and review the difference", golden)
	}
	for _, section := range []string{"install", "first-start", "upgrade", "uninstall", "runtime-prerequisites"} {
		if !bytes.Contains(got, []byte(`<h2 id="`+section+`">`)) {
			t.Errorf("the rendered guide has no %s section", section)
		}
	}
	uninstall, _, _ := bytes.Cut(got[bytes.Index(got, []byte(`id="uninstall"`))+1:], []byte("<h2 "))
	if !bytes.Contains(uninstall, []byte("the harness home stays")) {
		t.Error("the rendered uninstall section does not keep the harness home")
	}
}

// DH-T-TOOLCHAIN-13 (diagrams): each vendored file equals its website/vendor.tsv
// record (SHA-256 and size) and is published unchanged; every page with a mermaid
// diagram references the vendored script once, and no other page loads it.
//
//dsh:test DH-T-TOOLCHAIN-13
func TestVendoredMermaidMatchesItsManifest(t *testing.T) {
	const script = "static/vendor/mermaid/mermaid.min.js"
	site := filepath.Join(root, "website")
	recorded := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(read(t, filepath.Join(site, "vendor.tsv")))), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 7 {
			t.Fatalf("vendor.tsv: %q has %d fields, want 7 (path, package, sha256, size, version, licence, source)", line, len(f))
		}
		recorded[f[0]] = true
		data := read(t, filepath.Join(site, filepath.FromSlash(f[0])))
		if sum := fmt.Sprintf("%x", sha256.Sum256(data)); sum != f[2] || strconv.Itoa(len(data)) != f[3] {
			t.Errorf("%s: sha256 %s size %d, vendor.tsv records %s size %s", f[0], sum, len(data), f[2], f[3])
		}
		if !bytes.Equal(read(t, filepath.Join(out, filepath.FromSlash(strings.TrimPrefix(f[0], "static/")))), data) {
			t.Errorf("the site publishes %s changed", f[0])
		}
	}
	err := filepath.WalkDir(filepath.Join(site, "static", "vendor"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(site, p)
		if !recorded[filepath.ToSlash(rel)] {
			t.Errorf("%s is vendored but has no vendor.tsv record", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !recorded[script] {
		t.Fatalf("vendor.tsv records no %s", script)
	}

	tag := []byte(`<script src="` + base + strings.TrimPrefix(script, "static/") + `"></script>`)
	diagrams := 0
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".html" {
			return err
		}
		page := read(t, p)
		has, refs := bytes.Contains(page, []byte(`<pre class="mermaid">`)), bytes.Count(page, tag)
		if has {
			diagrams++
		}
		if want := map[bool]int{true: 1, false: 0}[has]; refs != want {
			t.Errorf("%s: diagram %v, references the vendored script %d times, want %d", p, has, refs, want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if diagrams == 0 {
		t.Error("no built page has a mermaid diagram; the docs hold several")
	}
}

// DH-T-TOOLCHAIN-13 (isolation): Hugo is pinned in this module only; src/harness
// neither requires it nor lists it under go list -deps ./cmd/dsh; no other
// workflow builds the site and the docs workflow builds no dsh; and the site
// sources hold no package.json and call no asset bundler.
//
//dsh:test DH-T-TOOLCHAIN-13
func TestHugoStaysInTheToolsModule(t *testing.T) {
	if mod := string(read(t, "go.mod")); !strings.Contains(mod, "\ntool "+hugoModule+"\n") || !strings.Contains(mod, "\t"+hugoModule+" v") {
		t.Errorf("tools/hugo/go.mod does not pin %s as its tool", hugoModule)
	}
	for _, line := range strings.Split(string(read(t, filepath.Join(root, "src", "harness", "go.mod"))), "\n") {
		if slices.Contains(strings.Fields(line), hugoModule) {
			t.Errorf("src/harness/go.mod requires Hugo: %q", strings.TrimSpace(line))
		}
	}
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}} {{with .Module}}{{.Path}}{{end}}", "./cmd/dsh")
	list.Dir = filepath.Join(root, "src", "harness")
	list.Env = append(os.Environ(), "GOWORK=", "GOFLAGS=")
	deps, err := list.Output()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/dsh: %v", err)
	}
	if !bytes.Contains(deps, []byte("/src/harness/cmd/dsh ")) {
		t.Fatalf("go list -deps ./cmd/dsh did not list cmd/dsh:\n%s", deps)
	}
	for _, line := range strings.Split(string(deps), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == hugoModule {
			t.Errorf("dsh depends on Hugo: %s", f[0])
		}
	}

	workflows, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.yml"))
	if err != nil || len(workflows) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	for _, w := range workflows {
		text := string(read(t, w))
		docs := filepath.Base(w) == "docs.yml"
		if !docs && (strings.Contains(text, "tools/hugo") || strings.Contains(text, "website")) {
			t.Errorf("%s builds the site; only docs.yml may", w)
		}
		if docs && (strings.Contains(text, "cmd/dsh") || strings.Contains(text, "src/harness")) {
			t.Errorf("docs.yml builds or tests dsh")
		}
	}

	bundler := regexp.MustCompile(`\b(js\.Build|js\.Batch|babel|css\.PostCSS|resources\.PostCSS|css\.TailwindCSS|css\.Sass|toCSS)\b`)
	for _, dir := range []string{filepath.Join(root, "website"), "."} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if d.Name() == "package.json" {
				t.Errorf("%s: the site sources hold a package.json", p)
			}
			if ext := filepath.Ext(p); (ext == ".html" || ext == ".toml") && bundler.Match(read(t, p)) {
				t.Errorf("%s calls an asset bundler", p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
