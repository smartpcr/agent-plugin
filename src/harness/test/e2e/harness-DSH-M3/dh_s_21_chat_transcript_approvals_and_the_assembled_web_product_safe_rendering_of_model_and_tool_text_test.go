//go:build e2e

package e2e

// Step definitions of
// dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_safe_rendering_of_model_and_tool_text.feature:
// C76, the one sanitizer internal/ui/render (TC-11g, TC-10s). Proofs: the
// committed corpus goldens, archtest rule 1 over packages the go tool loads (the
// ephemeral package loader), and an in-process 4 MiB render. Nothing is skipped.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
)

// sfrCorpusConfig is the Config the committed goldens were recorded under
// (internal/ui/render/render_test.go corpusConfig): small bounds so the
// oversized case stays a small file. Every case at or below its MaxBytes must
// also render identically under the product's default Config.
var sfrCorpusConfig = render.Config{MaxBytes: 2048, MaxCodeBytes: 512}

const sfrRoot = `<div class="sanitized" hx-disable>`

var sfrEN = ui.Req{Lang: "en"}

// sfrHXAttr matches an attacker-supplied hx-* (or data-hx-*) attribute in a
// corpus source.
var sfrHXAttr = regexp.MustCompile(`(?i)\b(data-)?hx-[a-z:-]+\s*=`)

type sfrCase struct {
	name, src, golden, got string
}

type sfrState struct {
	module string
	cases  []sfrCase

	realPkgs   []archtest.Package
	realLoaded []archtest.Loaded
	violations []string
	forgeries  []string

	body string
	out  string
}

// sfrModuleRoot is the harness module directory: the nearest go.mod above the
// test's working directory.
func sfrModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the e2e package")
		}
		dir = parent
	}
}

// sfrGoList runs the go tool's list in dir with args and env added: the
// ephemeral package loader of TC-10s.
func sfrGoList(dir string, env []string, args ...string) ([]byte, error) {
	tool, err := exec.LookPath("go")
	if err != nil {
		return nil, fmt.Errorf("the go tool is required: %w", err)
	}
	cmd := exec.Command(tool, append([]string{"list"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %v in %s: %w\n%s", args, dir, err, stderr.String())
	}
	return out, nil
}

func sfrRule1() (archtest.Rule, error) {
	for _, r := range archtest.Rules {
		if strings.HasPrefix(r.Name, "rule 1:") {
			return r, nil
		}
	}
	return archtest.Rule{}, errors.New("archtest.Rules has no rule 1")
}

// --- Scenario: Hostile corpus renders inert ---

func (s *sfrState) everyCorpusCase() error {
	mod, err := sfrModuleRoot()
	if err != nil {
		return err
	}
	dir := filepath.Join(mod, "internal", "ui", "render", "testdata", "corpus")
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no TC-11g corpus case under %s", dir)
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(filepath.Base(f), ".md")
		golden, err := os.ReadFile(filepath.Join(dir, name+".golden"))
		if err != nil {
			return fmt.Errorf("case %s has no committed golden: %w", name, err)
		}
		s.cases = append(s.cases, sfrCase{name: name, src: string(src), golden: string(golden)})
	}
	return nil
}

func (s *sfrState) renderEachCase() error {
	small := render.New(sfrCorpusConfig)
	for i := range s.cases {
		c := &s.cases[i]
		c.got = small.Markdown(sfrEN, c.src).String()
		if len(c.src) <= sfrCorpusConfig.MaxBytes {
			if def := render.Markdown(sfrEN, c.src).String(); def != c.got {
				return fmt.Errorf("case %s: render.Markdown (default Config) differs from the corpus Config below its bounds:\n default %q\n corpus  %q", c.name, def, c.got)
			}
		}
	}
	return nil
}

func (s *sfrState) outputsEqualGoldens() error {
	var errs []error
	for _, c := range s.cases {
		if c.got != c.golden {
			errs = append(errs, fmt.Errorf("case %s differs from its golden:\n got  %q\n want %q", c.name, c.got, c.golden))
		}
	}
	return errors.Join(errs...)
}

// sfrParse is out's single top-level node, or an error.
func sfrParse(name, out string) (*html.Node, error) {
	nodes, err := html.ParseFragment(strings.NewReader(out), &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body})
	if err != nil {
		return nil, fmt.Errorf("case %s: %w", name, err)
	}
	var roots []*html.Node
	for _, n := range nodes {
		if n.Type == html.TextNode && strings.TrimSpace(n.Data) == "" {
			continue
		}
		roots = append(roots, n)
	}
	if len(roots) != 1 || roots[0].Type != html.ElementNode {
		return nil, fmt.Errorf("case %s: output has %d top-level nodes, want the one root", name, len(roots))
	}
	return roots[0], nil
}

// sfrBelow calls f for every element below root.
func sfrBelow(root *html.Node, f func(*html.Node)) {
	for n := range root.Descendants() {
		if n.Type == html.ElementNode {
			f(n)
		}
	}
}

func (s *sfrState) rootIsTrustedWrapper(class, attr string) error {
	var errs []error
	for _, c := range s.cases {
		if !strings.HasPrefix(c.got, sfrRoot) || !strings.HasSuffix(strings.TrimRight(c.got, "\n"), "</div>") {
			errs = append(errs, fmt.Errorf("case %s: output is not wrapped in %s: %q", c.name, sfrRoot, c.got))
			continue
		}
		root, err := sfrParse(c.name, c.got)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		got := map[string]string{}
		for _, a := range root.Attr {
			got[a.Key] = a.Val
		}
		if root.Data != "div" || len(root.Attr) != 2 || got["class"] != class {
			errs = append(errs, fmt.Errorf("case %s: root is <%s %v>, want <div class=%q %s>", c.name, root.Data, root.Attr, class, attr))
		}
		if _, ok := got[attr]; !ok {
			errs = append(errs, fmt.Errorf("case %s: root lacks %s", c.name, attr))
		}
	}
	return errors.Join(errs...)
}

func (s *sfrState) noHXBelowRoot(string) error {
	var errs []error
	for _, c := range s.cases {
		root, err := sfrParse(c.name, c.got)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		sfrBelow(root, func(n *html.Node) {
			for _, a := range n.Attr {
				k := strings.ToLower(a.Key)
				if strings.HasPrefix(k, "hx-") || strings.HasPrefix(k, "data-hx-") {
					errs = append(errs, fmt.Errorf("case %s: <%s> carries %s=%q", c.name, n.Data, a.Key, a.Val))
				}
			}
		})
	}
	return errors.Join(errs...)
}

func (s *sfrState) noScriptHandlersOrURLs(script, _, id, style, js, data string) error {
	var errs []error
	for _, c := range s.cases {
		inner := strings.TrimPrefix(c.got, sfrRoot)
		if strings.Contains(strings.ToLower(inner), script) {
			errs = append(errs, fmt.Errorf("case %s: output holds %s", c.name, script))
		}
		root, err := sfrParse(c.name, c.got)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		sfrBelow(root, func(n *html.Node) {
			if n.Data == "script" {
				errs = append(errs, fmt.Errorf("case %s: a <script> element", c.name))
			}
			for _, a := range n.Attr {
				k, v := strings.ToLower(a.Key), strings.ToLower(strings.TrimSpace(a.Val))
				switch {
				case strings.HasPrefix(k, "on"), k == id, k == style:
					errs = append(errs, fmt.Errorf("case %s: <%s> carries %s=%q", c.name, n.Data, a.Key, a.Val))
				case strings.HasPrefix(v, js), strings.HasPrefix(v, data):
					errs = append(errs, fmt.Errorf("case %s: <%s> %s holds the URL %q", c.name, n.Data, a.Key, a.Val))
				}
			}
		})
	}
	return errors.Join(errs...)
}

func (s *sfrState) noDeadElements(svg, math, form, iframe string) error {
	dead := []string{svg, math, form, iframe}
	var errs []error
	for _, c := range s.cases {
		low := strings.ToLower(strings.TrimPrefix(c.got, sfrRoot))
		for _, tag := range dead {
			if strings.Contains(low, "<"+tag) {
				errs = append(errs, fmt.Errorf("case %s: output holds <%s", c.name, tag))
			}
		}
		root, err := sfrParse(c.name, c.got)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		sfrBelow(root, func(n *html.Node) {
			if slices.Contains(dead, n.Data) {
				errs = append(errs, fmt.Errorf("case %s: a <%s> element", c.name, n.Data))
			}
		})
	}
	return errors.Join(errs...)
}

// attackerHXStripped proves the corpus does carry hx-* payloads (so the
// no-hx-* check guards something) and that each case carrying one rendered with
// no hx-* attribute below the root.
func (s *sfrState) attackerHXStripped(string) error {
	seeded := 0
	for _, c := range s.cases {
		if sfrHXAttr.MatchString(c.src) {
			seeded++
		}
	}
	if seeded == 0 {
		return errors.New("no corpus source carries an hx-* attribute; the check guards nothing")
	}
	return s.noHXBelowRoot("hx-*")
}

// --- Scenario: Only the sanitizer mints SafeHTML from model text ---

func (s *sfrState) moduleTreeLoaded() error {
	mod, err := sfrModuleRoot()
	if err != nil {
		return err
	}
	s.module = mod
	out, err := sfrGoList(mod, nil, "-deps", "-json", "./...")
	if err != nil {
		return err
	}
	if s.realPkgs, err = archtest.Parse(bytes.NewReader(out)); err != nil {
		return err
	}
	out, err = sfrGoList(mod, nil, "-export", "-deps", "-json", "./...")
	if err != nil {
		return err
	}
	s.realLoaded, err = archtest.ParseLoaded(bytes.NewReader(out))
	return err
}

func (s *sfrState) rule1RunsOverTree() error {
	r, err := sfrRule1()
	if err != nil {
		return err
	}
	s.violations = r.Check(s.realPkgs)
	all, err := archtest.SafeHTMLForgeries(s.module, s.realLoaded)
	if err != nil {
		return err
	}
	s.forgeries = nil
	for _, f := range all {
		if strings.Contains(f, "FromSanitizer") {
			s.forgeries = append(s.forgeries, f)
		}
	}
	return nil
}

func (s *sfrState) onlyRenderImports(dir string) error {
	if want := archtest.HarnessModule + "/" + dir; want != archtest.RenderPackage {
		return fmt.Errorf("%s is not archtest.RenderPackage %s", want, archtest.RenderPackage)
	}
	i := slices.IndexFunc(s.realPkgs, func(p archtest.Package) bool { return p.ImportPath == archtest.RenderPackage })
	if i < 0 {
		return fmt.Errorf("%s is not listed; rule 1 guards nothing", archtest.RenderPackage)
	}
	for _, m := range []string{archtest.GoldmarkModule, archtest.BluemondayModule} {
		if !slices.ContainsFunc(s.realPkgs[i].Imports, func(imp string) bool { return imp == m || strings.HasPrefix(imp, m+"/") }) {
			return fmt.Errorf("%s does not import %s; rule 1 guards nothing", archtest.RenderPackage, m)
		}
	}
	if len(s.violations) > 0 {
		return fmt.Errorf("rule 1 violations over the real tree:\n%s", strings.Join(s.violations, "\n"))
	}
	return nil
}

func (s *sfrState) fromSanitizerOnlyIn(dir string) error {
	if dir != archtest.SanitizerOwner {
		return fmt.Errorf("%s is not archtest.SanitizerOwner %s", dir, archtest.SanitizerOwner)
	}
	if len(s.forgeries) > 0 {
		return fmt.Errorf("ui.FromSanitizer used outside %s:\n%s", dir, strings.Join(s.forgeries, "\n"))
	}
	return nil
}

func (s *sfrState) rule1OverSeededGoldmark(string) error {
	r, err := sfrRule1()
	if err != nil {
		return err
	}
	out, err := sfrGoList(filepath.Join(s.module, "internal", "archtest", "testdata", "render"), []string{"GOWORK=off"}, "-deps", "-json", "./...")
	if err != nil {
		return err
	}
	pkgs, err := archtest.Parse(bytes.NewReader(out))
	if err != nil {
		return err
	}
	s.violations = r.Check(pkgs)
	return nil
}

func (s *sfrState) ruleFailsNamingGoldmark(dir string) error {
	want := archtest.HarnessModule + "/" + dir + " imports " + archtest.GoldmarkModule + "; only " + archtest.RenderPackage + " may"
	if !slices.Contains(s.violations, want) {
		return fmt.Errorf("rule 1 over the seeded fixture did not report %q; got %q", want, s.violations)
	}
	for _, v := range s.violations {
		if strings.HasPrefix(v, archtest.RenderPackage+" ") {
			return fmt.Errorf("rule 1 flagged the sanitizer itself: %q", v)
		}
	}
	return nil
}

func (s *sfrState) sanitizerCheckOverSeeded(string) error {
	base := filepath.Join(s.module, "internal", "archtest", "testdata", "safehtml")
	out, err := sfrGoList(s.module, nil, "-export", "-deps", "-json", "./internal/archtest/testdata/safehtml/...")
	if err != nil {
		return err
	}
	loaded, err := archtest.ParseLoaded(bytes.NewReader(out))
	if err != nil {
		return err
	}
	all, err := archtest.SafeHTMLForgeries(base, loaded)
	if err != nil {
		return err
	}
	s.forgeries = nil
	for _, f := range all {
		if strings.Contains(f, "FromSanitizer") {
			s.forgeries = append(s.forgeries, f)
		}
	}
	return nil
}

func (s *sfrState) checkFailsNaming(file string) error {
	if !slices.ContainsFunc(s.forgeries, func(f string) bool { return strings.HasPrefix(f, file+":") }) {
		return fmt.Errorf("no FromSanitizer finding in %s; got %q", file, s.forgeries)
	}
	for _, f := range s.forgeries {
		if strings.HasPrefix(f, archtest.SanitizerOwner+"/") {
			return fmt.Errorf("the sanitizer's own call was flagged: %q", f)
		}
	}
	return nil
}

// --- Scenario: Oversized input is bounded ---

func (s *sfrState) defaultMaxBytes(n int) error {
	if got := render.DefaultConfig().MaxBytes; got != n {
		return fmt.Errorf("render.DefaultConfig().MaxBytes = %d, want %d", got, n)
	}
	if got := render.New(render.Config{}).Config().MaxBytes; got != n {
		return fmt.Errorf("a zero Config takes MaxBytes %d, want %d", got, n)
	}
	return nil
}

func (s *sfrState) oversizedBody(kept string, keptAt int, cut string, cutAt int) error {
	const size = 4 << 20
	body := []byte(strings.Repeat("lorem ipsum dolor sit amet\n", size/27+1)[:size])
	// Each marker word starts exactly at its offset, delimited by spaces.
	put := func(at int, word string) { copy(body[at-1:], " "+word+" ") }
	put(keptAt, kept)
	put(cutAt, cut)
	if !bytes.HasPrefix(body[cutAt:], []byte(cut)) || !bytes.HasPrefix(body[keptAt:], []byte(kept)) {
		return errors.New("the markers are not at their offsets")
	}
	if strings.Count(string(body), cut) != 1 || strings.Count(string(body), kept) != 1 {
		return errors.New("a marker is not unique in the body")
	}
	s.body = string(body)
	return nil
}

func (s *sfrState) itIsRendered() error {
	s.out = render.Markdown(sfrEN, s.body).String()
	return nil
}

func (s *sfrState) markerAbsent(m string) error {
	if strings.Contains(s.out, m) {
		return fmt.Errorf("marker %q past MaxBytes is in the output", m)
	}
	return nil
}

func (s *sfrState) markerPresent(m string) error {
	if !strings.Contains(s.out, m) {
		return fmt.Errorf("marker %q before MaxBytes is missing from the output", m)
	}
	return nil
}

func (s *sfrState) noticeOnceAtEnd(string) error {
	text := sfrEN.T(msg.RenderTruncated)
	if text == "" || text == string(msg.RenderTruncated) {
		return fmt.Errorf("the catalogue has no English text for %q", msg.RenderTruncated)
	}
	notice := `<p class="` + render.NoticeClass + `">` + html.EscapeString(text) + "</p>"
	if n := strings.Count(s.out, notice); n != 1 {
		return fmt.Errorf("the truncated notice appears %d times, want 1", n)
	}
	if n := strings.Count(s.out, render.NoticeClass); n != 1 {
		return fmt.Errorf("the notice class appears %d times, want 1", n)
	}
	if !strings.HasSuffix(s.out, notice+"\n</div>") {
		return fmt.Errorf("the output does not end with the notice: ...%q", s.out[max(0, len(s.out)-200):])
	}
	return nil
}

func InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_safe_rendering_of_model_and_tool_text(ctx *godog.ScenarioContext) {
	s := &sfrState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = sfrState{}
		return c, nil
	})

	ctx.Step(`^every case in the committed TC-11g corpus$`, s.everyCorpusCase)
	ctx.Step(`^render\.Markdown renders each case$`, s.renderEachCase)
	ctx.Step(`^every output equals its committed golden$`, s.outputsEqualGoldens)
	ctx.Step(`^every output's root element is the single trusted wrapper carrying only class "([^"]*)" and "([^"]*)"$`, s.rootIsTrustedWrapper)
	ctx.Step(`^below the root no output carries an "([^"]*)" attribute of any kind$`, s.noHXBelowRoot)
	ctx.Step(`^below the root no output contains "([^"]*)", an "([^"]*)", "([^"]*)" or "([^"]*)" attribute, or a "([^"]*)" or "([^"]*)" URL$`, s.noScriptHandlersOrURLs)
	ctx.Step(`^below the root no output contains an "([^"]*)", "([^"]*)", "([^"]*)" or "([^"]*)" element$`, s.noDeadElements)
	ctx.Step(`^every attacker-supplied "([^"]*)" attribute in the corpus sources was stripped$`, s.attackerHXStripped)

	ctx.Step(`^the harness module tree loaded by the go tool$`, s.moduleTreeLoaded)
	ctx.Step(`^archtest rule 1 runs over it$`, s.rule1RunsOverTree)
	ctx.Step(`^"([^"]*)" imports goldmark and bluemonday and no other package does$`, s.onlyRenderImports)
	ctx.Step(`^ui\.FromSanitizer is called only from "([^"]*)"$`, s.fromSanitizerOnlyIn)
	ctx.Step(`^archtest rule 1 runs over the seeded fixture where "([^"]*)" imports goldmark$`, s.rule1OverSeededGoldmark)
	ctx.Step(`^the rule fails naming "([^"]*)" importing goldmark$`, s.ruleFailsNamingGoldmark)
	ctx.Step(`^the sanitizer-call check runs over the seeded fixture where "([^"]*)" calls ui\.FromSanitizer$`, s.sanitizerCheckOverSeeded)
	ctx.Step(`^the check fails naming "([^"]*)"$`, s.checkFailsNaming)

	ctx.Step(`^the default render\.Config has MaxBytes (\d+)$`, s.defaultMaxBytes)
	ctx.Step(`^a 4 MiB Markdown body with the marker "([^"]*)" at byte offset (\d+) and the marker "([^"]*)" at byte offset (\d+)$`, s.oversizedBody)
	ctx.Step(`^it is rendered$`, s.itIsRendered)
	ctx.Step(`^the marker "([^"]*)" is absent from the output$`, s.markerAbsent)
	ctx.Step(`^the marker "([^"]*)" is present in the output$`, s.markerPresent)
	ctx.Step(`^the "([^"]*)" catalogue notice appears exactly once, at the end of the output$`, s.noticeOnceAtEnd)
}

func TestE2E_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_safe_rendering_of_model_and_tool_text(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_safe_rendering_of_model_and_tool_text,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_21_chat_transcript_approvals_and_the_assembled_web_product_safe_rendering_of_model_and_tool_text.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("safe rendering of model and tool text scenarios failed")
	}
}
