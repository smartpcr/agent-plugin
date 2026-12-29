//go:build e2e

package e2e

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/build"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cucumber/godog"
)

// The commits of Stage 10.4 as the plan (P-206, P-221, P-247, P-256, P-262) and
// GitHub name them, and the paths its scenarios read.
const (
	ivlE       = "93772877aaf373f35ed4e87dede16d36ca0379c1"
	ivlN       = "a535c79c3bf71bf656443ae222cee5585c95204f"
	ivlSquash  = "c7ed00bc38894cdbe22d4bc94750c3c963cf611d"
	ivlID      = "7f28a12ed8e22dc71564744d10ab8a88fa0c2b3b"
	ivlBranch  = "ws/harness-DSH-M5/phase-live-sharing-translation-and-remaining-ui-stage-image-viewer-file-drag-restart-preview-and-six-languages"
	ivlUI      = "src/harness/internal/"
	ivlBrowser = ivlUI + "testkit/browser"
	ivlWebapp  = ivlUI + "testkit/scenarios/testdata/webapp/"
	ivlLaneDir = "docs/stories/harness-DSH-M1/evidence/runs/"
	ivlPlan    = "origin/main:docs/stories/harness-DSH-M5/implementation-plan.md"
	ivlAfter   = "Security review after the merge (P-206)"
	ivlCrew    = "forge-architect@local"
	// ivlFurther is the script outside P-206 (2)'s nine files that this stage
	// changed after the review: P-206 (5) lets the replacing review name it.
	ivlFurther = ivlUI + "ui/composer/composer.js"

	ivlLanes  = "Lane runs (P-1, P-38, P-218)"
	ivlOthers = "Other failures seen (P-194)"
	ivlSnaps  = "Snapshot commits (P-221)"
	ivlProof  = "Proof without a lane (P-256)"
)

var (
	ivlShared *ivlSuite
	ivlNine   = []string{
		ivlUI + "ui/settingspage/settingspage.go", ivlUI + "ui/settings/component.go", ivlUI + "host/routes/sessions/routes.go",
		ivlUI + "host/web/response.go", ivlUI + "host/web/pipeline.go", ivlUI + "ui/assets/files/upload.js",
		ivlUI + "ui/assets/files/filedrag.js", ivlUI + "ui/chat/fileactions/fileactions.go", ivlUI + "storage/attachments/clipboard.go",
	}
	ivlTen = []string{
		"TestSubagentBoundsPreviewNamesWhatRestarts", "TestRestartPreviewStaysInsideTheRealm", "TestRestartRoutesRefuseAFieldNoCardOffers",
		"TestPreviewApplyRevisionDecision", "TestApplyRefusedAtStaleRevision", "TestCatalogueKeysPerNamespace", "TestMatchFallsBack",
		"TestPreflightVersionFloorAndStartTimeout", "TestReadVersionEndsAHungBrowser", "TestAttachmentPNGVariantForCopy",
	}
)

// ivlSuite is what the record scenarios read once per run.
type ivlSuite struct {
	g       *mcrSuite
	goldens map[string]*ivlGolden
	chain   map[string][]wteCommit
	facts   map[string]wteFacts
	body    string
	head    string
	at      time.Time
	reviews []pcgReview
	pushes  []ivlPush
}

type ivlPush struct {
	Kind  string    `json:"activity_type"`
	At    time.Time `json:"timestamp"`
	After string
}

type ivlRecord struct {
	review         pcgReview
	reviewed, done string // the review ids
	head           string
	added, removed map[string]string
	further        []string
	commits        []wteCommit
	runs           map[string]*pcgRun
	h, proof       string
	facts          wteFacts
	gates          string
	rows           []ivlRow
	cutoff         time.Time
	late           []string
	tsan           []int
}

func (s *ivlState) git(args ...string) string {
	out, err := alrGit{dir: ivlShared.g.root}.out(args...)
	s.must(err)
	return out
}

func (s *ivlState) git1(args ...string) string { return strings.TrimSpace(s.git(args...)) }

func (s *ivlState) is(args ...string) bool {
	ok, err := alrGit{dir: ivlShared.g.root}.yes(args...)
	s.must(err)
	return ok
}

func (s *ivlState) holds(commit, ancestor string) bool {
	return s.is("merge-base", "--is-ancestor", ancestor, commit)
}

func (s *ivlState) gh(v any, args ...string) {
	out, err := ivlShared.g.gh(args...)
	s.must(err)
	if v != nil {
		s.must(json.NewDecoder(strings.NewReader(out)).Decode(v))
	}
}

func (s *ivlState) base(c string) string {
	return strings.TrimSpace(s.git("merge-base", "origin/main", c))
}

func (s *ivlState) checkout(c string) string {
	dir, err := ivlShared.g.checkout(c)
	s.must(err)
	// An overlay needs the name go uses, not a Windows 8.3 name of TEMP.
	dir, err = filepath.EvalSymlinks(dir)
	s.must(err)
	return dir
}

// ---- #907, its description and its push history ----

func (s *ivlState) merged() {
	u := ivlShared
	if u.body != "" {
		return
	}
	s.gh(nil, "auth", "status")
	var pr struct {
		Merged bool
		At     time.Time `json:"merged_at"`
		Body   string
		Merge  string `json:"merge_commit_sha"`
		Head   struct{ SHA string }
	}
	api := "repos/" + alrSlug + "/pulls/907"
	s.gh(&pr, "api", api)
	s.gh(&u.reviews, "api", api+"/reviews?per_page=100")
	s.fetched()
	if !pr.Merged || pr.Merge != ivlSquash || !s.holds("origin/main", ivlSquash) || !s.holds(pr.Head.SHA, ivlE) {
		s.tb.Fatalf("#907: merged %v as %s from %s; want %s, on main, from a head that holds %s", pr.Merged, pr.Merge, pr.Head.SHA, ivlSquash, ivlE)
	}
	out, err := u.g.gh("api", "--paginate", "repos/"+alrSlug+"/activity?ref=refs/heads/"+ivlBranch+"&per_page=100")
	s.must(err)
	for dec := json.NewDecoder(strings.NewReader(out)); ; {
		var page []ivlPush
		if err := dec.Decode(&page); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			s.tb.Fatal(err)
		}
		u.pushes = append(u.pushes, slices.DeleteFunc(page, func(p ivlPush) bool { return p.Kind != "push" })...)
	}
	slices.SortFunc(u.pushes, func(a, b ivlPush) int { return a.At.Compare(b.At) })
	u.head, u.at, u.body = pr.Head.SHA, pr.At, s.describe(907, pr.Body)
}

func (s *ivlState) fetched() {
	s.git("fetch", "--no-tags", "--quiet", "origin", "main", "refs/pull/907/head")
}

func (s *ivlState) describe(pr int, body string) string {
	p := &pcgState{}
	p.tb = s.tb
	return p.description(pr, body)
}

func (s *ivlState) block(title string) string {
	b := pcgSection(ivlShared.body, title)
	if b == "" {
		s.tb.Fatalf("#907 has no block %q", title)
	}
	return b
}

func (s *ivlState) says(block, text string, wants ...string) {
	for _, w := range wants {
		s.need(strings.Contains(text, w), "%s does not say %q", block, w)
	}
}

// completion is the head that passed before Forge's review crew changed it (P-202 (12)).
func (s *ivlState) completion() string {
	log := fsdLines(s.git("log", "--first-parent", "--format=%H %ae", ivlE+".."+ivlShared.head))
	for len(log) > 0 && strings.HasSuffix(log[0], " "+ivlCrew) {
		log = log[1:]
	}
	if len(log) == 0 {
		return ivlE
	}
	c, _, _ := strings.Cut(log[0], " ")
	return c
}

// ---- P-206: the review, its ids and the policy check ----

func (s *ivlState) reviewID(base, commit string, files []string) string {
	id, err := alrGit{dir: ivlShared.g.root, in: s.git(append([]string{"diff", "-U0", base, commit, "--"}, files...)...)}.line("patch-id", "--verbatim")
	s.must(err)
	id, _, _ = strings.Cut(id, " ")
	s.tb.Logf("review id of %s over %d files: %s", commit, len(files), id)
	return id
}

var ivlItem = regexp.MustCompile(`(?m)^P-206 item \((\d)\): (pass|fail)\b(.*)$`)

func ivlItems(r pcgReview, verdict string) (out []string) {
	for _, m := range ivlItem.FindAllStringSubmatch(r.Body, -1) {
		if m[2] == verdict {
			out = append(out, m[1])
		}
	}
	return out
}

func ivlPasses(r pcgReview) bool {
	return slices.Equal(ivlItems(r, "pass"), []string{"1", "2", "3", "4", "5", "6"}) && len(ivlItems(r, "fail")) == 0
}

func (s *ivlState) readIDs(squash bool) func() {
	return func() {
		for _, r := range ivlShared.reviews {
			if ivlPasses(r) && r.At.After(s.review.At) {
				s.review = r
			}
		}
		if s.review.ID == 0 {
			s.tb.Fatal("no review of #907 passes all six items")
		}
		s.tb.Logf("review %d of %s", s.review.ID, s.review.Commit)
		s.reviewed = s.reviewID(s.base(s.review.Commit), s.review.Commit, ivlNine)
		if squash {
			s.done = s.reviewID(ivlSquash+"^", ivlSquash, ivlNine)
			return
		}
		s.head = s.completion()
		s.done = s.reviewID(s.base(s.head), s.head, ivlNine)
	}
}

var (
	ivlReviewer = regexp.MustCompile(`(?i)independent\s+(?:reviewer\s+)?agent|independent reviewer`)
	ivlCite     = regexp.MustCompile(`(src/harness/[^\s:]+?\.(?:go|js|golden)):(\d+)`)
	ivlTest     = regexp.MustCompile(`\bTest\w+`)
)

// sound is why r is no passing COMMENT review by an independent agent with evidence
// at commit for each item, or which later one of all fails an item.
func (s *ivlState) sound(r pcgReview, all []pcgReview, commit string) error {
	if r.State != "COMMENTED" || !ivlReviewer.MatchString(r.Body) || !ivlPasses(r) {
		return fmt.Errorf("review %d is %s, passes %q, fails %q, or names no independent reviewer agent", r.ID, r.State, ivlItems(r, "pass"), ivlItems(r, "fail"))
	}
	for _, m := range ivlItem.FindAllStringSubmatch(r.Body, -1) {
		held := false
		for _, c := range ivlCite.FindAllStringSubmatch(m[3], -1) {
			src, err := alrGit{dir: ivlShared.g.root}.out("show", commit+":"+c[1])
			if line, _ := strconv.Atoi(c[2]); err != nil || line < 1 || line > strings.Count(src, "\n")+1 {
				return fmt.Errorf("item (%s) cites %s, which %s does not hold: %v", m[1], c[0], commit, err)
			}
			held = true
		}
		for _, name := range ivlTest.FindAllString(m[3], -1) {
			held = held || s.is("grep", "-q", "func "+name+"(", commit, "--", "src/harness")
		}
		if !held {
			return fmt.Errorf("item (%s) names no line and no test of %s: %s", m[1], commit, m[0])
		}
	}
	for _, later := range all {
		if later.At.After(r.At) && len(ivlItems(later, "fail")) > 0 {
			return fmt.Errorf("the later review %d fails items %q", later.ID, ivlItems(later, "fail"))
		}
	}
	return nil
}

// ivlGolden is P-206 (5) (a)'s run on one commit; its fields hold once done is closed.
type ivlGolden struct {
	done  chan struct{}
	log   []string
	pages map[string]string
	err   error
}

type ivlGoldenRun struct {
	commit string
	isBase bool
}

// startGoldens starts part (a) on the commits it has not been started on, one after
// the other in the background: each run builds and starts a dsh, and two at once
// starve each other. They compile without their checkouts' paths, so that the later
// ones find the packages they share in go's build cache.
func (s *ivlState) startGoldens(runs ...ivlGoldenRun) {
	// A failed checkout ends the scenario here, so all of them come before the first
	// entry: nothing would close the done of an entry whose run never starts.
	wts := map[string]string{}
	for _, r := range runs {
		if ivlShared.goldens[r.commit] == nil {
			wts[r.commit] = s.checkout(r.commit)
		}
	}
	var todo []func()
	for _, r := range runs {
		if ivlShared.goldens[r.commit] != nil {
			continue
		}
		wt, g := wts[r.commit], &ivlGolden{done: make(chan struct{})}
		ivlShared.goldens[r.commit] = g
		// The checkouts are removed after this: cleanups run last in, first out.
		ivlShared.g.t.Cleanup(func() { <-g.done })
		todo = append(todo, func() {
			defer close(g.done)
			g.run(wt, r.isBase)
		})
	}
	go func() {
		for _, run := range todo {
			run()
		}
	}()
}

// allGoldens starts the runs of both policy checks. The whole suite does so at its
// first record scenario and reads git while they run.
func (s *ivlState) allGoldens() {
	s.startGoldens(ivlGoldenRun{commit: ivlSquash}, ivlGoldenRun{commit: s.git1("rev-parse", ivlSquash+"^"), isBase: true},
		ivlGoldenRun{commit: s.completion()}, ivlGoldenRun{commit: s.base(s.completion()), isBase: true})
}

// run takes the goldens of the checkout wt. A base whose committed ones are stale
// gets the one -update run the rule allows.
func (g *ivlGolden) run(wt string, isBase bool) {
	env := slices.DeleteFunc(ldrGoEnv("GOFLAGS=-trimpath"), func(e string) bool {
		k, _, _ := strings.Cut(e, "=")
		return strings.EqualFold(k, "DSH_BIN") || strings.EqualFold(k, "CI")
	})
	golden := func(more ...string) (int, string) {
		args := append([]string{"test", "-count=1", "-v", "-tags=scenario", "-timeout", "15m", "-run", "^TestWebappShellGolden$", "./internal/testkit/scenarios"}, more...)
		start := time.Now()
		code, out, se, err := tcrGo(16*time.Minute, filepath.Join(wt, "src", "harness"), env, args...)
		g.log = append(g.log, fmt.Sprintf("go %s: exit %d after %s", strings.Join(args, " "), code, time.Since(start).Round(time.Second)))
		if err == nil && code == 0 {
			err = tcrPassed(code, out+se, 1, "TestWebappShellGolden")
		}
		g.err = err
		return code, out + se
	}
	code, out := golden()
	if g.err == nil && code != 0 && isBase && regexp.MustCompile(`golden \S+ differs`).MatchString(out) {
		code, out = golden("-update")
	}
	if g.err == nil && code != 0 {
		g.err = fmt.Errorf("exit %d\n%s", code, fsdTail(out, 40))
	}
	g.pages = map[string]string{}
	for _, n := range []string{"shell-csp.golden", "shell-home-en.html.golden", "shell-setup-en.html.golden"} {
		if g.err != nil {
			return
		}
		var b []byte
		b, g.err = os.ReadFile(filepath.Join(wt, filepath.FromSlash(ivlWebapp+n)))
		g.pages[n] = string(b)
	}
}

// golden is the goldens of part (a) on commit.
func (s *ivlState) golden(commit string, isBase bool) map[string]string {
	s.startGoldens(ivlGoldenRun{commit, isBase})
	g := ivlShared.goldens[commit]
	<-g.done
	for _, l := range g.log {
		s.tb.Logf("%s: %s", commit[:8], l)
	}
	if g.err != nil {
		s.tb.Fatalf("part (a) fails on %s: %v", commit, g.err)
	}
	for _, l := range fsdLines(s.git("-C", s.checkout(commit), "status", "--porcelain")) {
		s.need(l == "" || strings.Contains(l, ivlWebapp), "the runs on %s changed %s", commit, l)
	}
	return g.pages
}

type ivlMap struct{ Imports, Integrity map[string]string }

// ivlReadMap reads an import map and fails on any member ivlPolicy does not
// compare, such as scopes, which can repoint a module.
func ivlReadMap(text string) (m ivlMap, err error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&m); err != nil {
		return m, err
	}
	if _, err = dec.Token(); err != io.EOF {
		return m, fmt.Errorf("the import map has data after its object: %v", err)
	}
	return m, nil
}

func ivlSHA(b []byte) string {
	sum := sha512.Sum384(b)
	return "sha384-" + base64.StdEncoding.EncodeToString(sum[:])
}

var (
	ivlSource    = regexp.MustCompile(` ?'(sha384-[A-Za-z0-9+/=]+)'`)
	ivlImportMap = regexp.MustCompile(`(?s)<script type="importmap"[^>]*>(.*?)</script>`)
)

// ivlSide is one commit's policy: its text without hashes, the hashes, the import
// map of each page and the owner of each hash the stage may change.
type ivlSide struct {
	rest   string
	hashes []string
	maps   []ivlMap
	owned  map[string]string
}

func (s *ivlState) side(commit string, isBase bool, changed []string) ivlSide {
	g := s.golden(commit, isBase)
	csp := g["shell-csp.golden"]
	p := ivlSide{rest: ivlSource.ReplaceAllString(csp, ""), owned: map[string]string{}}
	for _, m := range ivlSource.FindAllStringSubmatch(csp, -1) {
		p.hashes = append(p.hashes, m[1])
	}
	for _, f := range changed {
		b, err := os.ReadFile(filepath.Join(s.checkout(commit), filepath.FromSlash(f)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		s.must(err)
		p.owned[ivlSHA(b)] = f
	}
	for _, n := range []string{"shell-home-en.html.golden", "shell-setup-en.html.golden"} {
		m := ivlImportMap.FindStringSubmatch(g[n])
		if m == nil {
			s.tb.Fatalf("%s at %s has no import map", n, commit)
		}
		im, err := ivlReadMap(m[1])
		if err != nil {
			s.tb.Fatalf("the import map of %s at %s: %v", n, commit, err)
		}
		p.maps, p.owned[ivlSHA([]byte(m[1]))] = append(p.maps, im), "import map"
	}
	return p
}

// ivlPolicy is parts (b) to (d) of P-206 (5): what of x's policy and import maps
// differs from b's that no file of the stage owns.
func ivlPolicy(x, b ivlSide) (added, removed map[string]string, err error) {
	var errs []error
	if x.rest != b.rest {
		errs = append(errs, fmt.Errorf("without its hashes the policy is %q, the base's %q", x.rest, b.rest))
	}
	only := func(a, b ivlSide, name string) map[string]string {
		out := map[string]string{}
		for _, h := range a.hashes {
			if slices.Contains(b.hashes, h) {
				continue
			}
			if out[h] = a.owned[h]; out[h] == "" {
				errs = append(errs, fmt.Errorf("the %s hash %s has no owner among the stage's files", name, h))
			}
		}
		for i, m := range a.maps {
			for u, h := range m.Integrity {
				if b.maps[i].Integrity[u] != h && a.owned[h] == "" {
					errs = append(errs, fmt.Errorf("%s: the integrity of %s changed and no file of the stage owns it", name, u))
				}
			}
			for n, u := range m.Imports {
				if b.maps[i].Imports[n] != u && a.owned[m.Integrity[u]] == "" {
					errs = append(errs, fmt.Errorf("%s: the import %s to %s changed and no file of the stage owns it", name, n, u))
				}
			}
		}
		return out
	}
	return only(x, b, "added"), only(b, x, "removed"), errors.Join(errs...)
}

func (s *ivlState) policyCheck(x, b string, files []string) error {
	changed := slices.DeleteFunc(fsdLines(s.git("diff", "--name-only", b, x)), func(f string) bool {
		return !slices.Contains(files, f) || path.Ext(f) != ".js"
	})
	xs, bs := s.side(x, false, changed), s.side(b, true, changed)
	var err error
	s.added, s.removed, err = ivlPolicy(xs, bs)
	return err
}

func (s *ivlState) policyOnHead() {
	b := s.base(s.head)
	s.must(s.policyCheck(s.head, b, ivlNine))
	s.tb.Logf("the policy check passes on %s against %s: added %v, removed %v", s.head, b, s.added, s.removed)
}

func (s *ivlState) policyOnSquash() {
	b := strings.TrimSpace(s.git("rev-parse", ivlSquash+"^"))
	if err := s.policyCheck(ivlSquash, b, ivlNine); err != nil {
		s.tb.Logf("over the nine files alone it fails, so a replacing review has to name the further script: %v", err)
		s.further = []string{ivlFurther}
		s.must(s.policyCheck(ivlSquash, b, append(slices.Clone(ivlNine), s.further...)))
	}
	s.tb.Logf("the policy check passes on %s: added %v, removed %v", ivlSquash, s.added, s.removed)
}

var ivlOwnerRow = regexp.MustCompile("(?m)^\\| (added|removed) \\| `(sha384-[^`]+)` \\| `?([^`|]+?)`? \\|$")

func (s *ivlState) ownersIn(block string) {
	got := map[string]map[string]string{"added": {}, "removed": {}}
	for _, m := range ivlOwnerRow.FindAllStringSubmatch(block, -1) {
		got[m[1]][m[2]] = m[3]
	}
	s.need(maps.Equal(got["added"], s.added) && maps.Equal(got["removed"], s.removed), "the block's owners are %v, want added %v and removed %v", got, s.added, s.removed)
}

func ivlSame(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func (s *ivlState) headBlock() {
	b := s.block("Security review (P-206)")
	var files []string
	for _, m := range regexp.MustCompile("(?m)^- `([a-z]+/[^`]+)`$").FindAllStringSubmatch(b, -1) {
		files = append(files, ivlUI+m[1])
	}
	s.need(ivlSame(files, ivlNine), "the block names the files %q", files)
	s.says("the block", b, "Items (P-206 (3)):", fmt.Sprint(s.review.ID), s.done)
	for i := 1; i <= 6; i++ {
		s.says("the block", b, fmt.Sprintf("\n%d. ", i))
	}
	s.ownersIn(b)
	s.need(!strings.Contains(ivlShared.body, "Needs a person's security review"), "#907 still asks for a person's security review")
}

// ownPR is the live pull request of this stage and its reviews. Nothing on this host
// stands in for it (P-87 (3) (e)).
func (s *ivlState) ownPR() (string, []pcgReview) {
	var prs []struct {
		Number int
		Body   string
	}
	s.gh(&prs, "pr", "list", "--repo", alrSlug, "--head", ivlBranch+"-e2e", "--state", "all", "--json", "number,body")
	if len(prs) == 0 {
		s.tb.Fatalf("this stage has no pull request on GitHub, so nothing of it is recorded there")
	}
	n := prs[0].Number
	var reviews []pcgReview
	s.gh(&reviews, "api", fmt.Sprintf("repos/%s/pulls/%d/reviews?per_page=100", alrSlug, n))
	s.git("fetch", "--no-tags", "--quiet", "origin", fmt.Sprintf("refs/pull/%d/head", n))
	s.tb.Logf("this stage's pull request is #%d, with %d reviews", n, len(reviews))
	return s.describe(n, prs[0].Body), reviews
}

// coversMerge is why neither case of P-206 (1) holds for the merged code.
func (s *ivlState) coversMerge(desc string, reviews []pcgReview) error {
	if s.reviewed == "" || s.done == "" {
		return fmt.Errorf("not approved: a review id is empty: %q and %q", s.reviewed, s.done)
	}
	want := fmt.Sprintf("covered by review %d", s.review.ID)
	if s.reviewed != s.done || len(s.further) > 0 {
		first := "P-206 review of " + ivlSquash
		var r pcgReview
		for _, v := range reviews {
			line, _, _ := strings.Cut(strings.ReplaceAll(v.Body, "\r\n", "\n"), "\n")
			if line == first && v.At.After(ivlShared.at) && v.At.After(r.At) {
				r = v
			}
		}
		if r.ID == 0 {
			return fmt.Errorf("not approved: the merged code has review id %s and not %s, and no review after the merge begins %q", s.done, s.reviewed, first)
		}
		if !s.holds(r.Commit, ivlSquash) {
			return fmt.Errorf("not approved: the commit %s of review %d does not hold the squash commit", r.Commit, r.ID)
		}
		if err := s.sound(r, reviews, ivlSquash); err != nil {
			return fmt.Errorf("not approved: %w", err)
		}
		for _, f := range s.further {
			if !strings.Contains(r.Body, f) {
				return fmt.Errorf("not approved: review %d does not name the further script %s", r.ID, f)
			}
		}
		want = fmt.Sprintf("replaced by review %d", r.ID)
	}
	said := regexp.MustCompile(`(?:covered|replaced) by review \d+|not approved`).FindAllString(pcgSection(desc, ivlAfter), -1)
	if !slices.Equal(said, []string{want}) {
		return fmt.Errorf("the *%s* block says %q, want %q", ivlAfter, said, want)
	}
	return nil
}

// mergeBlock checks what the block has to name before its verdict, so a missing
// review hides no other fault of it.
func (s *ivlState) mergeBlock() {
	desc, _ := s.ownPR()
	b := pcgSection(desc, ivlAfter)
	s.says("the block", b, ivlSquash, s.reviewed, s.done)
	if len(s.further) > 0 {
		all := append(slices.Clone(ivlNine), s.further...)
		s.says("the block", b, s.further[0], s.reviewID(s.base(s.review.Commit), s.review.Commit, all), s.reviewID(ivlSquash+"^", ivlSquash, all))
	}
	s.ownersIn(b)
}

// ---- P-221: the catalogue keys ----

// after is the first-parent commits of h..head, newest first; head is the merged
// head of #907 or one of its ancestors.
func (s *ivlState) after(h, head string) []wteCommit {
	all, ok := ivlShared.chain[h]
	if !ok {
		var err error
		all, err = wteAfter(ivlShared.g, "origin/main", h, ivlShared.head)
		s.must(err)
		ivlShared.chain[h] = all
	}
	i := slices.IndexFunc(all, func(c wteCommit) bool { return c.sha == head })
	if i < 0 {
		s.need(s.holds(h, head), "%s is neither before nor after %s on the branch", head, h)
		return nil
	}
	for _, c := range all[i:] {
		s.tb.Logf("%s: %s", c.sha, c.allowed)
	}
	return slices.Clone(all[i:])
}

// crewFixes judges the commits after the completion head on their own: P-202 (12)
// ends the stage's own work there, so only Forge's review crew may have added to
// them, and P-202 (13)'s look at the merged code and P-262's last table settle those.
func (s *ivlState) crewFixes() {
	head := s.completion()
	cs := s.after(head, ivlShared.head)
	s.need(len(cs) > 0 || head == ivlShared.head, "no commit of %s..%s was read", head, ivlShared.head)
	for _, c := range cs {
		s.crewFix(c)
	}
}

func (s *ivlState) crewFix(c wteCommit) {
	by := s.git1("log", "-1", "--format=%ae", c.sha)
	s.need(c.allowed != "" || by == ivlCrew && len(strings.Fields(s.git("rev-list", "--parents", "-n1", c.sha))) == 2,
		"%s by %s is no clean merge of main and no one-parent fix of Forge's review crew", c.sha, by)
	s.tb.Logf("%s by %s", c.sha, by)
}

var ivlRefresh = regexp.MustCompile("(?m)^\\*\\*The \\w+ refresh: `([0-9a-f]{40})`\\*\\*")

func (s *ivlState) eachAllowed() {
	b := s.block(ivlSnaps)
	for i, c := range s.commits {
		if c.allowed == "" && strings.Contains(b, "refresh: `"+c.sha+"`") {
			s.commits[i].allowed = "snapshot commit the block names"
			s.refresh(c.sha, b)
		}
	}
	s.must(wteAfterOK(s.commits))
}

// catalogueChanges wants the msg test to pass on a merge that changes a catalogue
// and has no refresh after it: its keys are current (P-221).
func (s *ivlState) catalogueChanges() {
	for i, c := range s.commits {
		changed := s.git("diff", "--name-only", c.sha+"^1", c.sha, "--", ivlUI+"ui/msg/catalogue/en.json", ivlUI+"ui/msg/catalogue/zh.json")
		later := slices.ContainsFunc(s.commits[:i], func(n wteCommit) bool { return strings.HasPrefix(n.allowed, "snapshot") })
		if strings.TrimSpace(changed) != "" && !later {
			s.msgTest(c.sha)
		}
	}
}

func (s *ivlState) msgTest(c string) {
	r, err := ivlShared.g.goRun(s.checkout(c), "go -C src/harness test -count=1 -v ./internal/ui/msg/")
	s.must(err)
	s.must(tcrPassed(r.code, r.out, 1, "TestCatalogueKeysPerNamespace"))
	s.tb.Logf("./internal/ui/msg/ passes on %s", c)
}

// keys is P-221 (1a)'s key set of lang's catalogue or snapshot at commit.
func (s *ivlState) keys(commit, lang string, snapshot bool) []string {
	if !snapshot {
		var m map[string]string
		s.must(json.Unmarshal([]byte(s.git("show", commit+":"+ivlUI+"ui/msg/catalogue/"+lang+".json")), &m))
		return slices.Sorted(maps.Keys(m))
	}
	out := slices.DeleteFunc(fsdLines(s.git("show", commit+":"+ivlUI+"ui/msg/testdata/keys/"+lang+".golden")), func(l string) bool {
		return l == "" || l[0] == '#' || l[0] == '['
	})
	return slices.Sorted(slices.Values(out))
}

func ivlMinus(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(k string) bool { return slices.Contains(b, k) })
}

// refresh checks case 1 of P-221 (1a) for the snapshot commit c, whose b the block names.
func (s *ivlState) refresh(c, block string) {
	_, para, _ := strings.Cut(block, "refresh: `"+c+"`")
	para, _, _ = strings.Cut(para, "\n**")
	m := regexp.MustCompile("with b = `([0-9a-f]{8,40})`").FindStringSubmatch(para)
	if m == nil {
		s.tb.Fatalf("the block names no b for the refresh %s", c)
	}
	b := m[1]
	golden := func(l string) string { return "M\t" + ivlUI + "ui/msg/testdata/keys/" + l + ".golden" }
	s.need(slices.Equal(fsdLines(s.git("diff", "--name-status", c+"~1", c)), []string{golden("en"), golden("zh")}) &&
		len(strings.Fields(s.git("rev-list", "--parents", "-n1", c))) == 2, "%s is no snapshot commit", c)
	for _, x := range fsdLines(s.git("rev-list", "--first-parent", "--parents", b+".."+c)) {
		f := strings.Fields(x)
		if strings.TrimSpace(s.git("diff", "--name-only", f[1], f[0], "--", ivlUI+"ui/msg/catalogue")) != "" {
			s.need(len(f) == 3 && strings.Contains(block, f[0]), "%s changes a catalogue between %s and %s and is no merge the block names", f[0], b, c)
		}
	}
	for _, l := range []string{"en", "zh"} {
		snap, cat, snap0, cat0 := s.keys(c, l, true), s.keys(c, l, false), s.keys(b, l, true), s.keys(b, l, false)
		s.need(slices.Equal(snap, cat), "%s: the %s snapshot has %d keys and the catalogue %d", c, l, len(snap), len(cat))
		s.need(slices.Equal(ivlMinus(snap, snap0), ivlMinus(cat, cat0)) && slices.Equal(ivlMinus(snap0, snap), ivlMinus(cat0, cat)), "%s: the %s snapshot changed by other keys than the catalogue", c, l)
		s.need(len(snap) > len(snap0), "%s adds no %s key", c, l)
		s.says("the block", para, fmt.Sprintf("%d keys become %d", len(snap0), len(snap)))
		s.tb.Logf("%s, %s: %d keys at b %s become %d", c, l, len(snap0), b, len(snap))
	}
}

func (s *ivlState) snapshotBlock() {
	s.says("the block", s.block(ivlSnaps), "**After H, the replacement final evidence commit `"+ivlE+"`: none.**")
	s.says("the proof block", s.block(ivlProof), "| `"+ivlE+"` |")
}

func (s *ivlState) refreshes() {
	b := s.block(ivlSnaps)
	all := ivlRefresh.FindAllStringSubmatch(b, -1)
	s.need(len(all) > 0, "the block lists no refresh")
	for _, m := range all {
		s.refresh(m[1], b)
	}
}

// ---- P-228 and P-229: the browser tests with another stub ----

const (
	ivlHangEnv   = "DSH_STUBBROWSER_VERSION_HANG"
	ivlFloorTest = "TestPreflightVersionFloorAndStartTimeout"
	ivlHungTest  = "TestReadVersionEndsAHungBrowser"
)

func ivlEditOnce(src, old, text string) (string, error) {
	if n := strings.Count(src, old); n != 1 {
		return "", fmt.Errorf("the stub browser holds %q %d times", old, n)
	}
	return strings.Replace(src, old, old+"\n"+text, 1), nil
}

func (s *ivlState) checkouts(c string) error {
	return s.tb.run(func() {
		s.fetched()
		s.head, s.runs = c, map[string]*pcgRun{}
		s.checkout(ivlE)
		s.checkout(c)
	})
}

// ivlBrowserRun is one run of test at commit with E's stub browser, changed by edit.
type ivlBrowserRun struct {
	name, commit, test string
	edit               func(string) (string, error)
	env                []string
}

// browserTests makes the runs side by side, so that they fit the suite's deadline
// with their own limits as they are. No golden run is left beside them, because the
// tests measure seconds.
func (s *ivlState) browserTests(runs ...ivlBrowserRun) {
	for _, g := range ivlShared.goldens {
		<-g.done
	}
	type result struct {
		key  string
		run  *pcgRun
		err  error
		took time.Duration
	}
	results := make(chan result, len(runs))
	var starts []func()
	for _, r := range runs {
		mod := filepath.Join(s.checkout(r.commit), "src", "harness")
		env := slices.Clone(r.env)
		if r.edit != nil {
			src, err := r.edit(s.git("show", ivlE+":"+ivlBrowser+"/testdata/stubbrowser/main.go"))
			s.must(err)
			pkg := "./internal/testkit/browser/testdata/stubbrowser"
			overlay, err := tcrOverlay(mod, pkg, filepath.Join(mod, filepath.FromSlash(pkg), "main.go"), src+"\n", s.tb.TempDir())
			s.must(err)
			env = append(env, "GOFLAGS=-trimpath -overlay="+overlay)
		}
		starts = append(starts, func() {
			start := time.Now()
			code, out, se, err := tcrGo(11*time.Minute, mod, ldrGoEnv(env...), "test", "-tags=", "-count=1", "-v", "-timeout", "10m", "-run", "^"+r.test+"$", "./internal/testkit/browser")
			results <- result{key: r.name + " " + r.commit[:8], run: &pcgRun{code: code, out: out + se}, err: err, took: time.Since(start)}
		})
	}
	for _, start := range starts {
		go start()
	}
	var errs []error
	for range starts {
		r := <-results
		s.tb.Logf("%s exits %d after %s", r.key, r.run.code, r.took.Round(time.Second))
		s.runs[r.key] = r.run
		errs = append(errs, r.err)
	}
	s.must(errors.Join(errs...))
}

// onBoth is the run r on E and on the old commit.
func (s *ivlState) onBoth(r ivlBrowserRun) []ivlBrowserRun {
	old := r
	r.commit, old.commit = ivlE, s.head
	return []ivlBrowserRun{r, old}
}

func (s *ivlState) hungRead() {
	runs := s.onBoth(ivlBrowserRun{name: "hung", test: ivlFloorTest, edit: func(src string) (string, error) { return src, nil }})
	for i := range runs {
		runs[i].env = []string{ivlHangEnv + "=" + filepath.Join(s.tb.TempDir(), "hung")}
	}
	s.browserTests(runs...)
}

func (s *ivlState) slowRead() {
	s.browserTests(s.onBoth(ivlBrowserRun{name: "slow", test: ivlFloorTest, edit: func(src string) (string, error) {
		return ivlEditOnce(src, `if slices.Contains(os.Args[1:], "--version") {`, "time.Sleep(2 * time.Second)")
	}})...)
}

func (s *ivlState) lateMarker() {
	s.browserTests(s.onBoth(ivlBrowserRun{name: "late", test: ivlHungTest, edit: func(src string) (string, error) {
		return ivlEditOnce(src, `if path := os.Getenv("`+ivlHangEnv+`"); path != "" {`, `for i := range 3 {
	if f, err := os.OpenFile(fmt.Sprintf("%s.%d", path, i+1), os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		_ = f.Close()
		time.Sleep(time.Hour)
	}
}`)
	}})...)
}

func (s *ivlState) bothPassOnE() {
	n := 0
	for name, r := range s.runs {
		if strings.HasSuffix(name, " "+ivlE[:8]) {
			test := ivlFloorTest
			if strings.HasPrefix(name, "late") || strings.HasPrefix(name, "own") {
				test = ivlHungTest
			}
			s.must(tcrPassed(r.code, r.out, 1, test))
			n++
		}
	}
	s.need(n == 2, "%d runs were made on E, want 2", n)
}

func (s *ivlState) oldFails(reason string) error {
	return s.tb.run(func() {
		for name, want := range map[string]string{"hung": `browser_test\.go:119: .*`, "slow": `browser_test\.go:(?:131: .*want within 11s|119: ).*`} {
			r := s.runs[name+" "+s.head[:8]]
			line := regexp.MustCompile(want).FindString(r.out)
			s.need(r.code == 1 && line != "", "%s: exit %d\n%s", name, r.code, fsdTail(r.out, 30))
			s.need(name != "hung" || strings.Contains(r.out, reason), "the hung read does not fail with %s:\n%s", reason, fsdTail(r.out, 30))
			s.tb.Logf("%s: %s", name, line)
		}
	})
}

func (s *ivlState) oldNeverHung(want string) error {
	return s.tb.run(func() {
		r := s.runs["late "+s.head[:8]]
		s.need(r.code == 1 && strings.Contains(r.out, want), "exit %d\n%s", r.code, fsdTail(r.out, 30))
	})
}

func (s *ivlState) fourFiles() {
	four := []string{"browser_test.go", "preflight.go", "preflight_reread_test.go", "testdata/stubbrowser/main.go"}
	got := fsdLines(strings.TrimSpace(s.git("diff", "--name-only", s.base(ivlE), ivlE, "--", ivlBrowser)))
	s.tb.Logf("testkit/browser against the merge base: %q", got)
	for _, f := range got {
		s.need(f == "" || slices.Contains(four, strings.TrimPrefix(f, ivlBrowser+"/")), "%s is none of P-228's four files", f)
	}
}

func (s *ivlState) twoLines() {
	var got []string
	for _, l := range fsdLines(s.git("diff", "-U0", s.head, ivlE, "--", ivlBrowser)) {
		if strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---") {
			got = append(got, l[:1]+strings.TrimSpace(l[1:]))
		}
	}
	s.need(len(got) == 5 && got[0] == "+++ b/"+ivlBrowser+"/preflight_reread_test.go" && slices.Contains(got, "-for range 3 {") &&
		slices.Contains(got, "+for end := time.Now().Add(time.Minute); time.Now().Before(end); {"), "the diff is %q", got)
}

// ---- P-247, P-251 and P-256: the commit, the lanes and the proof ----

func (s *ivlState) proofBlock() {
	s.proof = s.block(ivlProof)
	m := regexp.MustCompile("(?m)^- H: `([0-9a-f]{40})`").FindAllStringSubmatch(s.proof, -1)
	if len(m) != 1 {
		s.tb.Fatalf("the proof block has %d H: lines", len(m))
	}
	s.h = m[0][1]
}

func (s *ivlState) holdsRepair(repair string) error {
	return s.tb.run(func() {
		s.need(s.holds(ivlN, repair), "N does not hold %s", repair)
		s.git("cat-file", "-e", ivlN+":"+ivlLaneDir+"alone-win-f6a7862-20261227T0026Z.txt")
	})
}

// heads is the rows of the block's chain of H: the head and what became of its proof.
func (s *ivlState) heads() [][2]string {
	_, table, ok := strings.Cut(s.proof, "**Which head is H (P-256 (5)):**\n\n")
	s.need(ok, "the block has no chain of H by P-256 (5)")
	table, _, _ = strings.Cut(table, "\n\n")
	var out [][2]string
	for _, m := range regexp.MustCompile("(?m)^\\| `([0-9a-f]{40})` \\| [^|]+ \\| ([^|]+) \\|$").FindAllStringSubmatch(table, -1) {
		out = append(out, [2]string{m[1], m[2]})
	}
	return out
}

func (s *ivlState) chain() {
	s.proofBlock()
	rows := s.heads()
	for i := 1; i < len(rows); i++ {
		s.need(s.holds(rows[i][0], rows[i-1][0]), "%s does not follow %s", rows[i][0], rows[i-1][0])
	}
	s.need(len(rows) > 1 && rows[0][0] == ivlN && rows[len(rows)-1][0] == s.h, "the chain is %q, want it from %s to %s", rows, ivlN, s.h)
	// A code commit of the stage after the last of the chain would have replaced it (P-256 (5)).
	s.must(wteAfterOK(s.after(s.h, s.completion())))
}

// ivlRun is one run section of the proof block, whatever its result.
type ivlRun struct {
	title, text, h string
	n              int
	passed         bool
}

var (
	ivlRunTitle = regexp.MustCompile(`(?i)\brun (\d+) on `)
	ivlRunHead  = regexp.MustCompile("(?m)^(?:The )?H(?: of that run)?: `([0-9a-f]{40})`")
)

// allRuns is every run the block records, by H and number. A section that is no run,
// or names no H of the chain, fails: a run may not leave the count by its heading.
func (s *ivlState) allRuns() (out []ivlRun) {
	heads := s.heads()
	for _, text := range strings.Split(s.proof, "\n#### ")[1:] {
		title, _, _ := strings.Cut(text, "\n")
		no, h := ivlRunTitle.FindStringSubmatch(title), ivlRunHead.FindAllStringSubmatch(text, -1)
		if no == nil || len(h) != 1 {
			s.tb.Fatalf("%q is no numbered run on one H (%q)", title, h)
		}
		r := ivlRun{title: title, text: text, h: h[0][1], passed: strings.HasPrefix(title, "Run ") && strings.HasSuffix(title, ": passed")}
		r.n, _ = strconv.Atoi(no[1])
		s.need(slices.ContainsFunc(heads, func(x [2]string) bool { return x[0] == r.h }), "%q ran on %s, which is not in the chain of H", title, r.h)
		s.need(strings.Contains(title, r.h[:8]), "%q does not name its H %s", title, r.h)
		s.need(!r.passed || r.h == s.h && !strings.Contains(text, "f6a7862a"), "%q counts for a pass and does not name %s alone", title, s.h)
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b ivlRun) int { return a.n - b.n })
	return out
}

// runsOnH is every run on the current H in order, the last of which has to have passed.
func (s *ivlState) runsOnH() []ivlRun {
	out := slices.DeleteFunc(s.allRuns(), func(r ivlRun) bool { return r.h != s.h })
	if len(out) == 0 || !out[len(out)-1].passed {
		s.tb.Fatalf("the last of the %d runs on %s has not passed", len(out), s.h)
	}
	return out
}

func ivlNewHost(i int) *ivlHost {
	return &ivlHost{wteHostProof{name: []string{"Windows", "WSL"}[i], goos: []string{"windows", "linux"}[i],
		ownTests: map[string]wteRun{}, pins: map[string]wteCount{}, bases: map[string]wteCount{}}}
}

// ivlOwnFailures is what fails the stage in h by P-224 (3b), worked out from the
// quoted output and counts and not from what the block says of them.
func ivlOwnFailures(f wteFacts, h wteHostProof) (out []string) {
	for _, r := range h.tests {
		one := wteHostProof{tests: []wteRun{r}}
		if err := f.testsOK(one); err != nil {
			out = append(out, "Tests: "+err.Error())
		}
	}
	for _, r := range h.coverage {
		out = append(out, f.failures(r.out)...)
		if _, under := f.missing(h.goos, r.out); under != nil {
			out = append(out, "Coverage: "+under.Error())
		}
	}
	for _, p := range f.packages {
		pin, pinned := f.pin(p, h.goos)
		c, b := h.pins[wteShort(p)], h.bases[wteShort(p)]
		if pinned && !c.atLeast(pin, 100) && !c.atLeast(b.covered, b.total) {
			out = append(out, fmt.Sprintf("Pins: %s has %d/%d, under the pin %d and the merge base's %d/%d", p, c.covered, c.total, pin, b.covered, b.total))
		}
	}
	return out
}

// everyRunJudged judges each run on its own H. One with an own failure replaced that
// H (P-242 (4), P-256 (5)), and the block has to say so of the package that failed.
func (s *ivlState) everyRunJudged() {
	heads := s.heads()
	for _, r := range s.allRuns() {
		f := s.factsOf(r.h)
		s.need(strings.Contains(r.text, "merge base `"+f.base+"`"), "%q does not name the merge base %s", r.title, f.base)
		failed := 0
		for i := range 2 {
			h := ivlNewHost(i)
			s.must(h.read(r.text, i))
			s.must(s.commandsCover(r, f, h.wteHostProof))
			for _, own := range ivlOwnFailures(f, h.wteHostProof) {
				failed++
				s.tb.Logf("%s, %s: own failure: %s", r.title, h.name, own)
				said := false
				for _, p := range f.packages {
					line := regexp.MustCompile("(?m)^.*`" + regexp.QuoteMeta(wteShort(p)) + "`.*(?:\\*\\*miss|own failure).*$")
					said = said || strings.Contains(own, p+" ") && line.MatchString(r.text)
				}
				s.need(said, "%s, %s: the block does not declare the own failure %q", r.title, h.name, own)
			}
			none, _ := f.missing(h.goos, h.lastCoverage().out)
			s.tb.Logf("%s, %s: %d own failures so far, no figure for %q", r.title, h.name, failed, none)
		}
		row := heads[slices.IndexFunc(heads, func(x [2]string) bool { return x[0] == r.h })][1]
		replaced := strings.Contains(row, "an own failure, so replaced")
		s.need(replaced == (failed > 0), "%q has %d own failures and the chain says %q", r.title, failed, row)
		s.need(failed == 0 || r.h != s.h, "%q failed on the current H, so P-256 (5) wants another", r.title)
	}
}

var (
	ivlTestsCmd  = regexp.MustCompile("(?m)^- \\*Tests:\\* `go test -tags= -race -shuffle=on -count=1 -p=1 -v -timeout 30m ([^`]+)`")
	ivlCovCmd    = regexp.MustCompile("(?m)^- \\*Coverage:\\* `harness-gate changed-coverage --root \\.\\./\\.\\. --limit (?:90|180)m`")
	ivlPinsCmd   = regexp.MustCompile("(?m)^- \\*Pins:\\* `go test -tags= -count=1 -p=1 -covermode=set -coverprofile=<file> -timeout 30m <package>`")
	ivlTestsLine = regexp.MustCompile(`^(?:ok|FAIL|\?)\s+(github\.com/\S+)`)
	ivlCovLine   = regexp.MustCompile(`^changed-coverage: (github\.com/\S+) `)
)

// commandsCover compares what the three commands ran, by the packages in their
// output, with the diff of the run's H.
func (s *ivlState) commandsCover(r ivlRun, f wteFacts, h wteHostProof) error {
	want, named := slices.Clone(f.packages), fmt.Sprintf("<the %d packages>", len(f.packages))
	if browser := wteModule + ivlBrowser; !slices.Contains(want, browser) {
		want, named = append(want, browser), fmt.Sprintf("<the %d packages and ./internal/testkit/browser>", len(f.packages))
	}
	cmd := ivlTestsCmd.FindStringSubmatch(r.text)
	if cmd == nil || !ivlCovCmd.MatchString(r.text) || !ivlPinsCmd.MatchString(r.text) {
		return fmt.Errorf("%q does not give P-256 (3)'s Tests, Coverage and Pins commands", r.title)
	}
	var errs []error
	if cmd[1] != named {
		var got []string
		for _, a := range strings.Fields(cmd[1]) {
			got = append(got, wteModule+"src/harness/"+strings.TrimPrefix(a, "./"))
		}
		if !ivlSame(got, want) {
			errs = append(errs, fmt.Errorf("the Tests command names %q, want %q or the packages", cmd[1], named))
		}
	}
	ran := func(what string, line *regexp.Regexp, runs []wteRun, want []string) {
		for _, run := range runs {
			var got []string
			for _, l := range run.out {
				if m := line.FindStringSubmatch(l); m != nil {
					got = append(got, m[1])
				}
			}
			if !ivlSame(got, want) {
				errs = append(errs, fmt.Errorf("%s, %s: %s ran on %q, want %q", r.title, h.name, what, got, want))
			}
		}
	}
	ran("Tests", ivlTestsLine, h.tests, want)
	ran("Coverage", ivlCovLine, h.coverage, f.packages)
	var pinned []string
	for _, p := range f.packages {
		if _, ok := f.pin(p, h.goos); ok {
			pinned = append(pinned, wteShort(p))
		}
	}
	if got := slices.Collect(maps.Keys(h.pins)); !ivlSame(got, pinned) {
		errs = append(errs, fmt.Errorf("%s, %s: Pins ran on %q, want %q", r.title, h.name, got, pinned))
	}
	return errors.Join(errs...)
}

func (s *ivlState) replaced() {
	lanes := s.block(ivlLanes)
	s.says("the lanes block", lanes, "- Windows, attempt 1: `win-a535c79-20261227T1533Z.txt`")
	_, old, _ := strings.Cut(lanes, "**Superseded: `f6a7862affa362868ff2a9e28f68549abe298ed4`**")
	s.says("the paragraph of f6a7862a", old, "replaced by P-247", "Nothing is accepted on it")
	s.says("*"+ivlOthers+"*", s.block(ivlOthers), "`TestBudgetStoreAppend`", "`not set aside: failed alone (P-194 (6))`", "`repaired by bed9b2e6 (S226, P-244)`")
	s.need(regexp.MustCompile(`(?m)^#{2,3} Settled plan gap: settled by P-247`).MatchString(ivlShared.body), "no heading settles the plan gap by P-247")
}

const ivlTSan = "ThreadSanitizer failed to allocate"

func (s *ivlState) countStarts() {
	for _, f := range []string{"win-a535c79-20261227T1533Z.txt", "interrupted/win-a535c79-20261228T0159Z.txt"} {
		n := 0
		for _, l := range fsdLines(s.git("show", ivlShared.head+":"+ivlLaneDir+f)) {
			if strings.Contains(l, ivlTSan) && strings.Contains(l, "error code: 87") {
				n++
			}
		}
		s.tsan = append(s.tsan, n)
	}
}

func (s *ivlState) interruptions() {
	s.says("the lanes block", s.block(ivlLanes), "`interruption, attempt 1: race toolchain (P-251)`", "`interruption, attempt 2: hold ended`", "both interruptions", "not judged")
	s.says("*"+ivlOthers+"*", s.block(ivlOthers), "win-a535c79-20261227T1533Z.txt: not judged (P-251 (3))")
}

func (s *ivlState) raceQuoted() {
	_, second, _ := strings.Cut(s.block(ivlLanes), "- Windows, attempt 2:")
	second, _, _ = strings.Cut(second, "\n- WSL:")
	s.raceIn("the second launch", second)
}

func (s *ivlState) raceIn(what, text string) {
	s.need(regexp.MustCompile("(?s)gcc C:\\\\msys64\\\\ucrt64\\\\bin\\\\gcc\\.exe\n\\s*ok\\s+racecheck\\s.*?race check: exit 0\n").MatchString(text), "%s quotes no passed race check", what)
	s.says(what, text, `path-first: C:\msys64\ucrt64\bin`)
}

func ivlPkgDir(file string) string {
	dir, _, _ := strings.Cut(path.Dir(file), "/testdata")
	if !strings.HasPrefix(dir, "src/harness/") || strings.HasPrefix(dir, "src/harness/test/e2e/") {
		// changed-coverage judges the product module only, and P-256 (2) leaves the
		// e2e packages out; docs holds no package.
		return "docs"
	}
	return strings.TrimSuffix(dir, "/catalogue")
}

// untaggedTests reports whether pkg has a test file at h that a build with -tags=
// takes; without one, go test prints [no test files] and no ok line.
func (s *ivlState) untaggedTests(h, pkg string) bool {
	// Every file has a package clause; a constraint counts only above it.
	head := map[string]string{}
	for _, l := range fsdLines(s.git("grep", "-e", "^package ", "--or", "-e", "^//go:build ", h, "--", ":(glob)"+strings.TrimPrefix(pkg, wteModule)+"/*_test.go")) {
		if f := strings.SplitN(l, ":", 3); len(f) == 3 && !strings.Contains(head[f[1]], "package ") {
			head[f[1]] += f[2] + "\n\n"
		}
	}
	for file, src := range head {
		for _, goos := range []string{"windows", "linux"} {
			ctx := build.Default
			ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled, ctx.BuildTags = goos, "amd64", true, nil
			ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(src)), nil }
			in, err := ctx.MatchFile(".", path.Base(file))
			s.must(err)
			if in {
				return true
			}
		}
	}
	return false
}

func (s *ivlState) factsOf(h string) wteFacts {
	f, ok := ivlShared.facts[h]
	if !ok {
		var err error
		f, err = wteFactsOf(ivlShared.g, h, ivlPkgDir)
		s.must(err)
		for p := range f.tested {
			f.tested[p] = f.tested[p] && s.untaggedTests(h, p)
		}
		ivlShared.facts[h] = f
	}
	return f
}

func (s *ivlState) readProof() {
	s.proofBlock()
	s.facts = s.factsOf(s.h)
	s.tb.Logf("H is %s, its merge base %s, with %d changed packages", s.h, s.facts.base, len(s.facts.packages))
}

func (s *ivlState) packagesListed() {
	s.says("the block", s.proof, "- Merge base: `"+s.facts.base+"`")
	old := map[string]int{}
	for _, m := range wteDebtRow.FindAllStringSubmatch(s.git("show", s.facts.base+":tools/harness-gate/coverage.go"), -1) {
		old[m[1]], _ = strconv.Atoi(m[2])
	}
	want := map[string][]string{}
	for _, p := range s.facts.packages {
		kind, entry := "no pin (floor 85)", "`"+wteShort(p)+"`"
		if pin, ok := s.facts.pin(p, "windows"); ok {
			kind, entry = "pinned", fmt.Sprintf("%s %d", entry, pin)
			was, had := old[p]
			s.need(had && was >= pin, "the pin %d of %s is new or higher than the merge base's %d", pin, p, was)
		} else if !s.facts.code[p+"@windows"] && !s.facts.code[p+"@linux"] {
			kind = "no statements"
		}
		want[kind] = append(want[kind], entry)
	}
	for kind, entries := range want {
		m := regexp.MustCompile("(?m)^- " + regexp.QuoteMeta(kind) + ": (.*?)[;.]?$").FindStringSubmatch(s.proof)
		s.need(m != nil && ivlSame(strings.Split(m[1], ", "), entries), "%s: the block lists %q, the diff gives %q", kind, m, entries)
	}
}

func (s *ivlState) gatesOnH() {
	if s.h == ivlShared.head {
		s.tb.Logf("H is the merged head: Forge merged it after its own gate, for which P-262 (4) asks no log")
		return
	}
	s.readGates()
	for _, kind := range []string{"build-", "test-"} {
		s.need(slices.ContainsFunc(s.rows, func(r ivlRow) bool { return r.head == s.h && strings.HasPrefix(r.name, kind) }), "the gates block has no %sgate of %s", kind, s.h)
	}
}

var (
	ivlCommand = regexp.MustCompile("^\\| (?:\\*(Tests|Coverage)\\*|\\*Pins\\* `([^`]+)`|Merge base, `([^`]+)`) \\| ([^|]*) \\| ([^|]*) \\|$")
	ivlCell    = regexp.MustCompile(`^(\S+) to (\S+), exit (\d+)`)
	ivlPins    = regexp.MustCompile("^\\| `([^`]+)` \\| \\d+ \\| ([^|]*) \\| ([^|]*) \\| ([^|]*) \\| ([^|]*) \\| [^|]* \\|$")
	ivlOwnLine = regexp.MustCompile("- Windows: `own failures: ([^`]*)`\\. WSL: `own failures: ([^`]*)`")
)

// read adds the run sec of host column i, Windows before WSL, to h.
func (h *ivlHost) read(sec string, i int) error {
	_, quote, ok := strings.Cut(sec, "<details><summary>"+h.name+": the lines of")
	_, quote, fence := strings.Cut(quote, "\n```\n")
	quote, _, end := strings.Cut(quote, "\n```")
	lines := strings.Split(quote, "\n")
	cov := slices.IndexFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, "changed-coverage:") || strings.HasPrefix(l, "FAIL src/")
	})
	own := ivlOwnLine.FindStringSubmatch(sec)
	if !ok || !fence || !end || own == nil || cov < 0 {
		return errors.New("a run lacks the output of Tests and Coverage or the own failures")
	}
	h.own = own[i+1]
	for _, l := range strings.Split(sec, "\n") {
		if m := ivlCommand.FindStringSubmatch(l); m != nil {
			c := ivlCell.FindStringSubmatch(m[4+i])
			if c == nil {
				return fmt.Errorf("no result in %q", l)
			}
			r := wteRun{start: c[1], end: c[2], exit: c[3], quoted: true}
			switch {
			case m[1] == "Tests":
				r.out = lines[:cov]
				h.tests = append(h.tests, r)
			case m[1] == "Coverage":
				r.out = lines[cov:]
				h.coverage = append(h.coverage, r)
			case m[2] != "":
				h.ownTests[m[2]] = r
			default:
				h.ownTests[m[3]+" on the merge base"] = r
			}
		}
		if m := ivlPins.FindStringSubmatch(l); m != nil {
			var c, b wteCount
			_, _ = fmt.Sscanf(m[2+2*i], "%d/%d", &c.covered, &c.total)
			_, _ = fmt.Sscanf(m[3+2*i], "%d/%d", &b.covered, &b.total) // or "not needed"
			h.pins[m[1]], h.bases[m[1]] = c, b
		}
	}
	return nil
}

type ivlHost struct{ wteHostProof }

func (s *ivlState) eachHost(judge func(wteHostProof) error) func() {
	return func() {
		runs := s.runsOnH()
		for i := range 2 {
			h := ivlNewHost(i)
			var err error
			for _, r := range runs {
				err = errors.Join(err, h.read(r.text, i))
			}
			if err == nil && (len(h.tests) == 0 || len(h.coverage) == 0) {
				err = fmt.Errorf("%d Tests and %d Coverage runs", len(h.tests), len(h.coverage))
			}
			if err == nil {
				err = judge(h.wteHostProof)
			}
			if err != nil {
				s.tb.Errorf("%s: %v", h.name, err)
				continue
			}
			s.tb.Logf("%s: Tests from %s exit %s, Coverage from %s exit %s, own failures: %s", h.name, h.lastTests().start, h.lastTests().exit, h.lastCoverage().start, h.lastCoverage().exit, h.own)
		}
	}
}

func (s *ivlState) testsJudged(h wteHostProof) error {
	ok := slices.ContainsFunc(h.lastTests().out, func(l string) bool {
		f := strings.Fields(l)
		return len(f) > 2 && f[0] == "ok" && f[1] == wteModule+ivlBrowser
	})
	if !ok {
		return errors.New("no ok line for testkit/browser")
	}
	return errors.Join(s.facts.testsOK(h), s.facts.testPasses(h, ivlTen))
}

func (s *ivlState) coverageJudged(h wteHostProof) error {
	return errors.Join(s.facts.figuresOK(h), s.facts.pinsOK(h), s.facts.coverageClean(h))
}

func (s *ivlState) windowsStarts() {
	for _, r := range s.runsOnH() {
		s.raceIn(r.title, r.text)
		s.need(!strings.Contains(r.text, ivlTSan) && !strings.Contains(r.text, "win-a535c79-"), "the run holds a failed start or counts a lane")
	}
}

// ---- P-262: Forge's gates ----

type ivlRow struct{ name, ended, sha, head, result, failing string }

var ivlGateRow = regexp.MustCompile("(?m)^\\| `((?:build|test|test-retry)-\\d+-\\d+\\.log)` \\| (\\S+) \\| \\d+ \\| `([0-9a-f]{64})` \\| `([0-9a-f]{40})` \\| (passed|failed) \\| (.*) \\|$")

// readGates reads the block and the push history, and nothing of this host.
func (s *ivlState) readGates() {
	s.gates = s.block("Forge gates since H (P-262)")
	for _, m := range ivlGateRow.FindAllStringSubmatch(s.gates, -1) {
		s.rows = append(s.rows, ivlRow{name: m[1], ended: m[2], sha: m[3], head: m[4], result: m[5], failing: m[6]})
	}
	m := regexp.MustCompile(`Read until: (\S+);`).FindStringSubmatch(s.gates)
	if m == nil {
		s.tb.Fatal("the gates block has no cutoff")
	}
	var err error
	s.cutoff, err = time.Parse(time.RFC3339, m[1])
	s.must(err)
	for _, p := range ivlShared.pushes {
		if p.At.After(s.cutoff) {
			s.late = append(s.late, p.After)
		}
	}
}

// readLogs compares the block's rows with the logs, whose files P-263 lets this host
// have lost with the implementation stage's worktree. No post-merge scenario calls it.
func (s *ivlState) readLogs() {
	root := ivlShared.g.root
	logs := filepath.Join(filepath.Dir(root), strings.TrimSuffix(filepath.Base(root), "-e2e"), ".forge", "logs")
	for _, r := range s.rows {
		b, err := os.ReadFile(filepath.Join(logs, r.name))
		if errors.Is(err, fs.ErrNotExist) {
			s.tb.Logf("%s is gone from this host, so its row stands by the plan's (P-263)", r.name)
			continue
		}
		s.must(err)
		sum := sha256.Sum256(b)
		s.need(hex.EncodeToString(sum[:]) == r.sha, "%s on this host is not the file of the row", r.name)
	}
}

func (s *ivlState) sixRows() {
	plan := regexp.MustCompile("(?m)^\\s+\\| `((?:build|test|test-retry)-\\d+-\\d+\\.log)` \\| (\\S+) \\| (passed|failed) \\| `([0-9a-f]{64})` \\|").
		FindAllStringSubmatch(s.git("show", ivlPlan), -1)
	if len(plan) != 6 || len(s.rows) != 6 {
		s.tb.Fatalf("the plan has %d rows and the block %d, want 6", len(plan), len(s.rows))
	}
	for i, r := range s.rows {
		p := plan[i]
		s.need(r.name == p[1] && strings.Contains(r.ended, "T"+p[2]+"Z") && r.result == p[3] && r.sha == p[4] && (r.result == "failed") == ivlTest.MatchString(r.failing), "the row %+v is not the plan's %q", r, p[1:])
		s.need(s.holds(ivlShared.head, r.head), "the gated head %s is not of this branch", r.head)
	}
	s.says("the gates block", s.gates, "last ended gate log: "+s.rows[5].name)
}

func (s *ivlState) pushesListed() {
	start := slices.IndexFunc(ivlShared.pushes, func(p ivlPush) bool { return p.After == ivlE })
	s.need(start >= 0, "GitHub has no push of %s", ivlE)
	n := 0
	for _, p := range ivlShared.pushes[start+1:] {
		if !p.At.After(s.cutoff) {
			n++
			s.need(regexp.MustCompile("(?m)^- `"+p.After+"`: (?:iteration \\d+|not gated \\(.+\\))$").MatchString(s.gates), "the push %s at %s has no line", p.After, p.At)
		}
	}
	s.need(n > 0, "no push between %s and the cutoff", ivlE)
	for i := 11; i <= 11+n; i++ {
		row := slices.ContainsFunc(s.rows, func(r ivlRow) bool { return strings.Contains(r.name, fmt.Sprintf("-%d-", i)) })
		s.need(row || strings.Contains(s.gates, fmt.Sprintf("`absent: iteration %d (", i)), "iteration %d has neither a log nor an absent: line", i)
	}
}

type ivlEntry struct{ test, x, text, file string }

var ivlEntryText = regexp.MustCompile("(?s)`(Test\\w+)`\\*\\*[^\n]*class `outside`\\. x `([0-9a-f]{40})`.*\nf is `([^`]+)`")

func (s *ivlState) entries() (out []ivlEntry) {
	for _, text := range regexp.MustCompile(`(?m)^\*\*\d+\. `).Split(s.gates, -1)[1:] {
		m := ivlEntryText.FindStringSubmatch(text)
		if m == nil {
			s.tb.Fatalf("an entry names no test, no class outside, no head or no file:\n%s", text)
		}
		out = append(out, ivlEntry{test: m[1], x: m[2], file: m[3], text: text})
	}
	return out
}

func (s *ivlState) entriesHold() {
	var want, got []string
	for _, r := range s.rows {
		if r.result == "failed" {
			for _, t := range ivlTest.FindAllString(r.failing, -1) {
				want = append(want, t+" "+r.head)
			}
		}
	}
	for _, e := range s.entries() {
		got = append(got, e.test+" "+e.x)
		fences := regexp.MustCompile("(?s)\n```\n(.*?)\n```").FindAllStringSubmatch(e.text, -1)
		if len(fences) != 2 {
			s.tb.Errorf("%s has %d quotes, want its failing line and its alone run", e.test, len(fences))
			continue
		}
		alone := fences[1][1]
		line := regexp.MustCompile(`\w+\.go:\d+: .+|running tests: ` + e.test).FindString(fences[0][1])
		s.need(line != "" && lptCounts(alone, e.test)[0] == 3 && !strings.Contains(alone, "--- FAIL") && strings.HasSuffix(alone, "\nexit: 0"), "%s: failing line %q, alone run\n%s", e.test, line, alone)
		on := regexp.MustCompile("Alone run on `([0-9a-f]{40})`").FindStringSubmatch(e.text)
		s.need(on != nil && s.holds(on[1], e.x), "%s: the commit of the alone run %q does not hold the head that failed", e.test, on)
	}
	s.need(ivlSame(got, want), "the entries are %q, want one of each of %q", got, want)
}

func (s *ivlState) outside() {
	for _, e := range s.entries() {
		diff := strings.TrimSpace(s.git("diff", "--name-only", s.base(e.x), e.x, "--", e.file))
		s.need(diff == "" && strings.Contains(e.text, "-- "+e.file+"`: empty"), "%s: the diff of %s holds %q, or the entry does not say it is empty", e.test, e.x, diff)
		s.git("cat-file", "-e", e.x+":"+e.file)
		s.tb.Logf("%s: %s is not in the diff of %s", e.test, e.file, e.x[:8])
	}
}

func (s *ivlState) latePushes() {
	cs := s.after(ivlE, ivlShared.head)
	s.need(len(s.late) > 0 && s.late[len(s.late)-1] == ivlShared.head, "the pushes after the cutoff are %q, want them to end at %s", s.late, ivlShared.head)
	for _, p := range s.late {
		i := slices.IndexFunc(cs, func(c wteCommit) bool { return c.sha == p })
		if i < 0 {
			s.tb.Errorf("the push %s is not of the merged head", p)
			continue
		}
		s.crewFix(cs[i])
	}
	s.must(wteAfterOK(s.after(ivlE, s.completion())))
}

func (s *ivlState) lateLine() {
	desc, _ := s.ownPR()
	want := fmt.Sprintf("Late gates (P-262): cutoff %s; pushes after it: %s; #907 merged at %s as %s, after Forge's post-pass gate",
		s.cutoff.Format(time.RFC3339), strings.Join(s.late, ", "), ivlShared.at.UTC().Format(time.RFC3339), ivlSquash)
	got := regexp.MustCompile(`(?m)^Late gates \(P-262\): .*$`).FindAllString(desc, -1)
	s.need(len(got) == 1 && strings.TrimSuffix(got[0], ".") == want, "the Late gates lines are %q, want %q", got, want)
}

// ---- P-256 (1), (6): the filed runs ----

func (s *ivlState) headOnly() {
	s.git("fetch", "--no-tags", "--quiet", "origin", "main")
	s.git("fetch", "--no-tags", "--quiet", "origin", "refs/pull/907/head")
	s.head = strings.TrimSpace(s.git("rev-parse", "FETCH_HEAD"))
}

func (s *ivlState) filed() {
	for f, want := range map[string]string{
		"win-a535c79-20261227T1533Z.txt":                     "f2efab7b53252b28a61c10d06c2474ea7748f649",
		"interrupted/win-a535c79-20261228T0159Z.txt":         "4f2f5135ec0f2d0ff3712f44e217c18caa8a6bb0",
		"interrupted/lanerun-win-a535c79-20261228T0158Z.txt": "575fac2976a22e1c2af8e74b5d779da4cb617041",
	} {
		got := strings.TrimSpace(s.git("rev-parse", s.head+":"+ivlLaneDir+f))
		s.need(got == want, "%s is the blob %s", f, got)
	}
}

func (s *ivlState) noLaneFile() {
	cs := fsdLines(s.git("log", "--first-parent", "--no-merges", "--format=%H", "1d53658904af8f1a7462295d0b72581833ffc825.."+s.head))
	s.need(len(cs) > 1, "the log lists %d commits", len(cs))
	for _, c := range cs {
		got := strings.TrimSpace(s.git("diff", "--name-only", c+"~1", c, "--", ivlLaneDir))
		s.need(got == "", "%s changes %s", c, got)
	}
}

func (s *ivlState) commitCells() {
	rec := s.git("show", s.head+":docs/stories/harness-DSH-M5/evidence/DH-S-57.md")
	s.says("DH-S-57.md", rec, "| Step | Deliverable | Commit | Notes |")
	for _, n := range []string{"57.10", "57.11", "57.12"} {
		m := regexp.MustCompile(`(?m)^\| ` + regexp.QuoteMeta(n) + ` \| [^|]+ \|([^|]*)\|`).FindStringSubmatch(rec)
		s.need(m != nil && strings.TrimSpace(m[1]) == "", "row %s has the Commit cell %q", n, m)
	}
}

func (s *ivlState) registerRecord(ctx *godog.ScenarioContext) {
	step := func(text string, f func()) { ctx.Step("^"+text+"$", s.step(f)) }
	step(`gh is signed in and #907 is merged with its history fetched`, func() {
		s.merged()
		if run := flag.Lookup("test.run"); !strings.Contains(run.Value.String(), "/") {
			s.allGoldens() // no scenario is filtered out
		}
	})
	step(`the review ids of the reviewed commit and of the completion head are taken over P-206's nine files`, s.readIDs(false))
	step(`the review ids of the reviewed commit and of the squash commit are taken over P-206's nine files`, s.readIDs(true))
	step(`one COMMENT review by an independent reviewer agent passes items 1 to 6 with evidence and no later review fails one`, func() {
		s.must(s.sound(s.review, ivlShared.reviews, s.review.Commit))
	})
	step(`both review ids are equal and not empty`, func() {
		s.need(s.done != "" && s.reviewed == s.done, "the review ids are %q and %q", s.reviewed, s.done)
	})
	step(`the policy check passes on the completion head against its merge base over the nine files`, s.policyOnHead)
	step(`the PR's security review block names every owner of a changed hash and asks for no person's review`, s.headBlock)
	step(`the policy check passes on the squash commit against its parent over the nine files and the replacing review's further scripts`, s.policyOnSquash)
	step(`this stage's own PR names in its block both review ids and every owner of a changed hash`, s.mergeBlock)
	step(`the block says covered by the passing review, or replaced by a sound review of the squash commit`, func() { s.must(s.coversMerge(s.ownPR())) })

	step(`every first-parent commit from the final evidence commit to the completion head is read`, func() { s.commits = s.after(ivlE, s.completion()) })
	step(`each is a clean merge of main, a docs-only commit or a snapshot commit the PR names`, s.eachAllowed)
	step(`the snapshots are current on each such merge that changes a catalogue without a refresh after it`, s.catalogueChanges)
	step(`the PR's snapshot block says none after the final evidence commit`, s.snapshotBlock)
	step(`each refresh the block lists before it adds to the snapshots exactly the catalogue's new keys`, s.refreshes)
	step(`the msg package tests pass on the completion head`, func() { s.msgTest(s.completion()) })

	ctx.Step(`^checkouts of the final evidence commit and of "([0-9a-f]{40})"$`, s.checkouts)
	step(`the preflight floor test runs in each with a stub browser whose version read hangs once`, s.hungRead)
	step(`the preflight floor test runs in each with a stub browser whose version read takes 2 s`, s.slowRead)
	step(`both runs on the final evidence commit pass once without a skip`, s.bothPassOnE)
	ctx.Step(`^on the old commit the hung read fails at browser_test.go:119 with "([^"]+)" and the slow one at line 131 or 119$`, s.oldFails)
	step(`the final evidence commit changes no other file of testkit/browser than P-228's four`, s.fourFiles)
	step(`the hung-browser test runs in each with a stub that three times never reaches its marker`, s.lateMarker)
	step(`the hung-browser test runs on the final evidence commit with its own stub`, func() { s.browserTests(ivlBrowserRun{name: "own", commit: ivlE, test: ivlHungTest}) })
	ctx.Step(`^the old commit fails with "([^"]+)"$`, s.oldNeverHung)
	step(`between them testkit/browser changes only by P-229's two lines`, s.twoLines)

	ctx.Step(`^the review id of "([0-9a-f]{40})" is taken over P-206's nine files$`, func(c string) error {
		return s.tb.run(func() { s.done = s.reviewID(s.base(c), c, ivlNine) })
	})
	step(`it is the reviewed id, so that commit is N`, func() { s.need(s.done == ivlID, "the id is %s", s.done) })
	ctx.Step(`^N holds S226's repair "([0-9a-f]{40})" and the alone record of f6a7862a$`, s.holdsRepair)
	step(`the PR's chain of H starts at N, gives P-256 \(5\) for each replacement and ends at the block's current H`, s.chain)
	step(`every run the block counts for a pass names that H in full and none names f6a7862a`, func() { s.runsOnH() })
	step(`the PR replaces f6a7862a with nothing accepted and settles the plan gap by P-247`, s.replaced)

	step(`the race detector's allocation failures are counted in both interrupted records`, s.countStarts)
	ctx.Step(`^the first record holds (\d+) and the second (\d+)$`, func(a, b int) error {
		return s.tb.run(func() { s.need(slices.Equal(s.tsan, []int{a, b}), "the records hold %v", s.tsan) })
	})
	step(`no alone file of the first run is committed`, func() {
		s.need(s.git("ls-tree", "--name-only", ivlShared.head, ivlLaneDir+"alone-win-a535c79-20261227T1533Z.txt") == "", "the alone file is committed")
	})
	step(`the PR marks both runs as interruptions and judges no failure of either`, s.interruptions)
	step(`beside the second launch it quotes the passed race check and the compiler's path`, s.raceQuoted)

	step(`the proof block's current H, its diff and the coverage pins there and on its merge base are read`, s.readProof)
	step(`every commit after that H up to the completion head is a clean merge of main or changes only docs`, func() { s.must(wteAfterOK(s.after(s.h, s.completion()))) })
	step(`every commit after the completion head is a clean merge of main or a fix of Forge's review crew`, s.crewFixes)
	step(`the block's packages and pins are those of the diff and no pin was added or raised`, s.packagesListed)
	step(`the PR gives Forge's gates on that H, or that H is the head Forge merged after its gate`, s.gatesOnH)
	step(`every run the block records, a superseded one too, covers the packages of its own H with P-256's three commands and declares each own failure, which replaced that H`, s.everyRunJudged)
	step(`on each host the last Tests run passes every changed package and the ten named tests`, s.eachHost(s.testsJudged))
	step(`on each host the last Coverage run and the Pins runs meet every floor and no run has an own failure`, s.eachHost(s.coverageJudged))
	step(`the Windows runs quote the passed race check and hold no failed start`, s.windowsStarts)

	step(`Forge's gate history up to the block's cutoff is read from the plan on main, the push history and any log still on this host`, func() { s.readGates(); s.readLogs() })
	step(`the block has the plan's six rows with name, end time, result, digest and failing items`, s.sixRows)
	step(`every push up to the cutoff has its line and no iteration from 11 on is missing`, s.pushesListed)
	step(`each failing item has one entry of class outside with its failing line and a passing alone run`, s.entriesHold)
	step(`git shows for each entry that its file is not in the diff of the head that failed`, s.outside)
	step(`the pushes after the block's cutoff are read`, s.readGates)
	step(`each is a clean merge of main or a fix of Forge's review crew that the merged head holds`, s.latePushes)
	step(`the block still has the plan's six rows and each entry's diff list`, func() { s.sixRows(); s.outside() })
	step(`this stage's own PR holds the one Late gates line with the cutoff, those pushes, the merge time and the squash commit`, s.lateLine)

	step(`#907's merged head and main are fetched`, s.headOnly)
	step(`the three filed records at the merged head are the blobs the plan names`, s.filed)
	step(`no later non-merge commit of the branch changes the lane records`, s.noLaneFile)
	step(`rows 57.10 to 57.12 of DH-S-57.md have a blank Commit cell at the merged head`, s.commitCells)
}
