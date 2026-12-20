//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// The acceptance suite of Stage 3.2 (C176, C182). The behaviour scenarios
// reuse consented_upload_test.go's upload host, holding sink and launcher
// legs; the feedback and panel scenarios run in process; the history
// scenarios read the stage's PR (#N of the "[impl] Consented Session Upload
// and Feedback Upload (#N)" squash on origin/main) with gh and git, and run go
// in temporary worktrees of its head.

const (
	csuFeature = "senders_uploads_importer_and_updater_consented_session_upload_and_feedback_upload.feature"
	csuRepoID  = "smartpcr/agent-plugin"
	csuRuns    = "docs/stories/harness-DSH-M1/evidence/runs"
	csuNotes   = "src/harness/internal/session/store/allevents/testdata/persisted.notes"
	csuGolden  = "src/harness/internal/session/store/allevents/testdata/persisted.golden"
	csuReadme  = "src/harness/test/e2e/harness-DSH-M5/README.md"
	csuCov     = "tools/harness-gate/coverage.go"
	csuMerger  = "forge-merger@local"
	csuEng     = "forge-engineer@local"
	csuSoffice = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice/cmd/soffice"
	csuFb      = "github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
)

var csuOuterT *testing.T

// ---- Behaviour --------------------------------------------------------------

type csuState struct {
	*cuState
	fb   *feedback.Service
	rep  feedback.Report
	body string
	code int
	got  []sessionpanel.UploadConsent
	pv   sessionpanel.UploadPreview

	r      *csuRepo
	e, k1  string
	k2     string
	s9     string
	rounds []csuRound
	chain  []string // first-parent chain from (r) to the head, oldest first
}

func (s *csuState) sinkSeqs(through int) error {
	recs, err := s.sink.received()
	if err != nil {
		return err
	}
	var got []int64
	for _, r := range recs {
		got = append(got, int64(r.Seq))
	}
	var want []int64
	for i := 0; i <= through; i++ {
		want = append(want, int64(i))
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("the sink received seqs %v, want 0..%d each once in order", got, through)
	}
	return nil
}

func (s *csuState) watermark(n int) error {
	h, err := openHost(s.w.t, s.w.home().Root(), s.sink.endpoint(), false)
	if err != nil {
		return err
	}
	st, err := h.svc.Status(cuBG, cuSession)
	if err != nil {
		return err
	}
	if !st.Active() || st.Next != event.Seq(n) || st.Through != s.preview.Through {
		return fmt.Errorf("the killed upload is %+v, want authorised through %d with next %d", st, s.preview.Through, n)
	}
	return nil
}

func (s *csuState) freshLeg() error {
	if s.w.host != nil {
		if err := s.w.host.Stop(); err != nil {
			return err
		}
	}
	s.w = newM5World(csuOuterT)
	s.preview, s.state = upload.Preview{}, upload.State{}
	return s.sinkOnLoopback(true)
}

// feedbackDraft opens the temp home's store with the upload and feedback folds,
// writes n notes to session id and records a remark: the draft the user ticks
// "attach session" on.
func (s *csuState) feedbackDraft(id string, n int) error {
	if session.ID(id) != cuSession {
		return fmt.Errorf("the suite's session is %q", cuSession)
	}
	t := s.w.t
	st, err := sqlite.OpenHome(cuBG, home.New(s.w.home().Root()), sqlite.WithKind("e2e-consented-feedback"))
	if err != nil {
		return err
	}
	t.Cleanup(func() { _ = st.Close(cuBG) })
	c := cordis.New()
	t.Cleanup(c.Dispose)
	folds := views.New()
	if _, err := views.Ensure(folds, upload.Fold()); err != nil {
		return err
	}
	sessions := session.NewService(c, st, session.Config{Folder: folds})
	if s.fb, err = feedback.New(folds, sessions, feedback.Config{}); err != nil {
		return err
	}
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionUpload: {Enabled: true, Endpoint: s.sink.endpoint()}}}, nil)
	svc, err := upload.New(upload.Options{Sessions: sessions, Folds: folds, Gate: gate, Redactors: upload.NewRegistry(nil),
		Exporter: otlplog.New(egresstest.New(t, s.sink.srv.URL).Service())})
	if err != nil {
		return err
	}
	t.Cleanup(svc.Close)
	s.host = &cuHost{sessions: sessions, svc: svc}
	if s.sess, err = sessions.Create(cuBG, nil, session.CreateOptions{Header: session.Header{ID: id}, Scope: scope.Key{}}); err != nil {
		return err
	}
	t.Cleanup(func() { _ = s.sess.Close(cuBG) })
	if err := cuAppend(s.sess, 0, n); err != nil {
		return err
	}
	res, err := s.fb.Record(cuBG, cuSession, feedback.By{Principal: "alice", Channel: "tui"}, feedback.Remark{Text: "the answer was wrong"})
	if err == nil && res.Outcome != feedback.Applied {
		err = fmt.Errorf("the remark was %s", res.Outcome)
	}
	if err == nil {
		s.preview, err = s.fb.PreviewAttachment(cuBG, cuSession, event.Seq(n), s.host.svc)
	}
	if err == nil && s.preview.Count != n+1 {
		err = fmt.Errorf("the attachment's preview holds %d records, want %d", s.preview.Count, n+1)
	}
	return err
}

func (s *csuState) submit() (err error) {
	s.rep, err = s.fb.Report(cuBG, cuSession, true, s.host.svc)
	return err
}

func (s *csuState) noRecords() error {
	b, err := json.Marshal(s.rep)
	if err != nil {
		return err
	}
	if len(s.rep.Items) != 1 || strings.Contains(string(b), "note ") || strings.Contains(string(b), `"records"`) {
		return fmt.Errorf("the feedback request carries session records or not the remark: %s", b)
	}
	return nil
}

func (s *csuState) noUpload() error {
	if s.rep.Attachment != nil {
		return fmt.Errorf("the feedback request names an upload no one authorised: %+v", *s.rep.Attachment)
	}
	return s.noRecords()
}

func (s *csuState) attachAndSubmit() error {
	a, err := s.fb.AttachUpload(cuBG, s.preview, s.host.svc)
	if err != nil {
		return err
	}
	if a.Digest != s.preview.Digest {
		return fmt.Errorf("the attachment names digest %s, the preview %s", a.Digest, s.preview.Digest)
	}
	if err := s.ends("completed"); err != nil {
		return err
	}
	return s.submit()
}

func (s *csuState) carriesDigest() error {
	if a := s.rep.Attachment; a == nil || a.Digest != s.preview.Digest || a.Through != s.preview.Through {
		return fmt.Errorf("the feedback request attaches %+v, want the authorised digest %s", s.rep.Attachment, s.preview.Digest)
	}
	return s.noRecords()
}

// csuPeer is the owner, as sessionpanel's own tests draw the panel.
type csuPeer struct{ p access.Principal }

func (p csuPeer) ID() string                  { return p.p.ID }
func (p csuPeer) Principal() access.Principal { return p.p }
func (csuPeer) Context() context.Context      { return context.Background() }
func (p csuPeer) FormToken() string           { return "form-" + p.p.ID }

type csuSessions struct{}

func (csuSessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// panelPreview is the preview testdata/upload_panel.golden was drawn from.
func (s *csuState) panelPreview(n, withheld int) error {
	s.pv = sessionpanel.UploadPreview{Through: int64(n), Fingerprint: "redactors:sha256:5d41402abc4b2a76", Count: n,
		Digest: "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", Destination: "https://upload.example/v1/logs"}
	for i := 1; i <= n; i++ {
		r := sessionpanel.UploadRecord{Seq: int64(i), Type: "turn/user-message",
			Body: fmt.Sprintf(`{"seq":%d,"type":"turn/user-message","time":1700000000000,"payload":{"text":"step <%d>"}}`, i, i)}
		if i == withheld {
			r.Withheld = true
			r.Body = fmt.Sprintf(`{"seq":%d,"type":"turn/user-message","time":1700000000000,"withheld":true}`, i)
		}
		s.pv.Records = append(s.pv.Records, r)
	}
	return nil
}

func (s *csuState) renderPanel(id string) error {
	t := s.w.t
	d := sessionpanel.Deps{
		Folder: func(context.Context, session.ID) (string, error) { return "/home/ada/src/<dsh>", nil },
		World:  func() string { return "" },
		Mode:   func(context.Context, session.ID) (sandbox.Mode, error) { return sandbox.WorkspaceWrite, nil },
		Upload: func(context.Context, session.ID) (sessionpanel.UploadPreview, error) { return s.pv, nil },
		Authorise: func(_ context.Context, _ session.ID, c sessionpanel.UploadConsent) error {
			s.got = append(s.got, c)
			return nil
		},
		Page: func(context.Context, session.ID, sessionpanel.UploadConsent, int) (sessionpanel.UploadPreview, error) {
			return s.pv, nil
		},
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: csuSessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return csuPeer{access.OwnerPrincipal()}, true }})
	f, err := root.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sessionpanel.Routes(d)...)
		return err
	})
	if err != nil {
		return err
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		return err
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/sessions/"+id+"/panel", nil)
	if err != nil {
		return err
	}
	req.Header.Set("HX-Request", "true")
	req.Header.Set("Accept-Language", "en")
	resp, err := srv.Client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	s.code, s.body = resp.StatusCode, string(b)
	if err == nil && s.code != http.StatusOK {
		err = fmt.Errorf("the panel answered %d: %s", s.code, s.body)
	}
	return err
}

func (s *csuState) panelGolden() error {
	want, err := os.ReadFile(filepath.FromSlash("../../../internal/ui/sessionpanel/testdata/upload_panel.golden"))
	if err != nil {
		return err
	}
	if string(want) != s.body {
		return fmt.Errorf("the panel differs from upload_panel.golden:\n%s", golden.Diff(string(want), s.body))
	}
	return nil
}

func (s *csuState) panelShows() error {
	if n := strings.Count(s.body, "<li data-seq="); n != s.pv.Count {
		return fmt.Errorf("the panel lists %d records, want %d", n, s.pv.Count)
	}
	for _, want := range []string{`id="sp-upload"`, "<dd>" + strconv.Itoa(s.pv.Count) + "</dd>", "<code>" + s.pv.Digest + "</code>",
		"Send exactly this", `name="digest" value="` + s.pv.Digest + `"`, `name="through" value="30"`,
		`name="fingerprint" value="` + s.pv.Fingerprint + `"`, `action="/sessions/s1/panel/upload"`, "data-withheld"} {
		if !strings.Contains(s.body, want) {
			return fmt.Errorf("the upload section lacks %q", want)
		}
	}
	return nil
}

func (s *csuState) panelAuthorisedNothing() error {
	if len(s.got) != 0 {
		return fmt.Errorf("drawing the panel authorised %+v", s.got)
	}
	return nil
}

// ---- Git and the PR description -----------------------------------------------

type csuRepo struct {
	root, head, body string
	pr               int
}

var (
	csuOnce    sync.Once
	csuRepoV   *csuRepo
	csuRepoErr error
)

func (r *csuRepo) run(args ...string) (out string, code int, err error) {
	cmd := exec.Command("git", append([]string{"-C", r.root, "-c", "core.longpaths=true"}, args...)...)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return strings.TrimRight(o.String(), "\n"), ee.ExitCode(), nil
	}
	if err != nil {
		return "", -1, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, e.String())
	}
	return strings.TrimRight(o.String(), "\n"), 0, nil
}

func (r *csuRepo) git(args ...string) (string, error) {
	out, code, err := r.run(args...)
	if err == nil && code != 0 {
		err = fmt.Errorf("git %s: exit %d", strings.Join(args, " "), code)
	}
	return out, err
}

func (r *csuRepo) lines(args ...string) ([]string, error) {
	out, err := r.git(args...)
	if out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), err
}

func (r *csuRepo) full(rev string) (string, error) {
	return r.git("rev-parse", "--verify", rev+"^{commit}")
}

func (r *csuRepo) ancestor(a, b string) (bool, error) {
	_, code, err := r.run("merge-base", "--is-ancestor", a, b)
	if err == nil && code > 1 {
		err = fmt.Errorf("git merge-base --is-ancestor %s %s: exit %d", a, b, code)
	}
	return code == 0, err
}

// commit is c's author email and parents.
func (r *csuRepo) commit(c string) (string, []string, error) {
	out, err := r.git("log", "-1", "--format=%ae %P", c)
	f := strings.Fields(out)
	if err == nil && len(f) < 2 {
		err = fmt.Errorf("commit %s has no parent", c)
	}
	if err != nil {
		return "", nil, err
	}
	return f[0], f[1:], nil
}

func (r *csuRepo) file(rev, p string) (string, error) {
	out, _, err := r.run("cat-file", "blob", rev+":"+p)
	return strings.ReplaceAll(out, "\r\n", "\n"), err
}

// cleanMerge is P-57's clean Forge merge: forge-merger@local, parent 1 prev
// (when set), parent 2 in origin/main, merge-tree of its parents exiting 0 with
// the merge's own tree.
func (r *csuRepo) cleanMerge(c, prev string) error {
	ae, ps, err := r.commit(c)
	if err != nil {
		return err
	}
	if len(ps) != 2 || ae != csuMerger || (prev != "" && ps[0] != prev) {
		return fmt.Errorf("%.8s: author %s, parents %v, want %s with parent 1 %.8s", c, ae, ps, csuMerger, prev)
	}
	if v, ok := csuMergeChecked.Load(c); ok {
		err, _ := v.(error)
		return err
	}
	err = r.mergeOfMain(c, ps)
	csuMergeChecked.Store(c, err)
	return err
}

// csuMergeChecked memoizes mergeOfMain per merge: scenarios 5, 7 and 8 and the
// crew checks read the same merges, and a commit's parents and trees and the
// once-fetched origin/main do not change during the run.
var csuMergeChecked sync.Map

func (r *csuRepo) mergeOfMain(c string, ps []string) error {
	if in, err := r.ancestor(ps[1], "origin/main"); err != nil || !in {
		return errors.Join(err, fmt.Errorf("%.8s: parent 2 %.8s is not in origin/main", c, ps[1]))
	}
	out, code, err := r.run("merge-tree", "--write-tree", ps[0], ps[1])
	tree, terr := r.git("rev-parse", c+"^{tree}")
	if err != nil || terr != nil || code != 0 || strings.SplitN(out, "\n", 2)[0] != tree {
		return errors.Join(err, terr, fmt.Errorf("%.8s: merge-tree of its parents exits %d with %.12s, its tree is %.12s", c, code, out, tree))
	}
	return nil
}

func (r *csuRepo) worktree(t *testing.T, rev string) (string, error) {
	dir, err := os.MkdirTemp("", "csu-wt-")
	if err == nil {
		err = os.Remove(dir)
	}
	if err == nil {
		_, err = r.git("worktree", "add", "--detach", dir, rev)
	}
	t.Cleanup(func() {
		_, _ = r.git("worktree", "remove", "--force", dir)
		_ = os.RemoveAll(dir)
		_, _ = r.git("worktree", "prune")
	})
	return dir, err
}

func csuOpen() (*csuRepo, error) {
	root, err := filepath.Abs(filepath.FromSlash("../../../../.."))
	if err != nil {
		return nil, err
	}
	r := &csuRepo{root: root}
	if out, err := r.git("rev-parse", "--is-shallow-repository"); err != nil || out != "false" {
		return nil, errors.Join(err, fmt.Errorf("the checkout must hold full history (shallow: %s)", out))
	}
	if _, err := r.git("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return nil, err
	}
	subjects, err := r.lines("log", "origin/main", "--format=%s", "--fixed-strings", "--grep", "[impl] Consented Session Upload and Feedback Upload")
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile(`^\[impl\] Consented Session Upload and Feedback Upload \(#(\d+)\)$`)
	for _, s := range subjects {
		if m := re.FindStringSubmatch(s); m != nil {
			if r.pr != 0 {
				return nil, fmt.Errorf("origin/main holds more than one squash of the stage: %v", subjects)
			}
			r.pr, _ = strconv.Atoi(m[1])
		}
	}
	if r.pr == 0 {
		return nil, fmt.Errorf("origin/main holds no squash of the stage's PR: %v", subjects)
	}
	cmd := exec.Command("gh", "pr", "view", strconv.Itoa(r.pr), "--repo", csuRepoID, "--json", "body,headRefOid")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh pr view %d: %w", r.pr, err)
	}
	var pr struct {
		Body       string `json:"body"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal(out, &pr); err != nil {
		return nil, err
	}
	r.body, r.head = strings.ReplaceAll(pr.Body, "\r\n", "\n"), pr.HeadRefOid
	if _, err := r.git("fetch", "-q", "origin", fmt.Sprintf("refs/pull/%d/head", r.pr)); err != nil {
		return nil, err
	}
	if _, err := r.full(r.head); err != nil {
		return nil, err
	}
	return r, nil
}

// block is the description's "### name" section or "**name.**" paragraph.
func csuBlock(body, name string) string {
	ls := strings.Split(body, "\n")
	for i, l := range ls {
		heading := strings.HasPrefix(l, "### "+name)
		if !heading && !strings.HasPrefix(l, "**"+name+".**") {
			continue
		}
		end := len(ls)
		for j := i + 1; j < len(ls); j++ {
			if strings.HasPrefix(ls[j], "### ") || (!heading && strings.HasPrefix(ls[j], "**")) {
				end = j
				break
			}
		}
		return strings.Join(ls[i:end], "\n")
	}
	return ""
}

// entries is every top-level "- " item of blk (with its indented lines) that
// mentions sha's first eight characters.
func csuEntries(blk, sha string) string {
	var out, cur []string
	flush := func() {
		if j := strings.Join(cur, "\n"); strings.Contains(j, sha[:8]) {
			out = append(out, j)
		}
		cur = nil
	}
	for _, l := range strings.Split(blk, "\n") {
		if strings.HasPrefix(l, "- ") || (l != "" && l[0] != ' ') {
			flush()
		}
		cur = append(cur, l)
	}
	flush()
	return strings.Join(out, "\n")
}

func csuSha(text, pattern string) string {
	if m := regexp.MustCompile(pattern).FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

func (s *csuState) prRead() error {
	csuOnce.Do(func() { csuRepoV, csuRepoErr = csuOpen() })
	if csuRepoErr != nil {
		return csuRepoErr
	}
	s.r = csuRepoV
	e := csuSha(csuBlock(s.r.body, "Lanes (P-1)"), "\\bE = (?:[A-Z][A-Z0-9]* = )*(?:[A-Z][A-Z0-9]* )?`([0-9a-f]{7,40})`")
	if e == "" {
		return errors.New("the Lanes (P-1) block names no E")
	}
	var err error
	if s.e, err = s.r.full(e); err != nil {
		return err
	}
	return nil
}

type csuRound struct {
	reorders []string
	p, m     string
	files    []string
}

func (s *csuState) readIntegration() error {
	blk := csuBlock(s.r.body, "Integration (P-82)")
	reRound := regexp.MustCompile(`^Round \d+:`)
	reR := regexp.MustCompile("^- \\(r\\d*\\) `([0-9a-f]{7,40})`")
	reP := regexp.MustCompile("^- <p(?:_\\d+)?> = `([0-9a-f]{7,40})`")
	reM := regexp.MustCompile("^- M(?:_\\d+)? = `([0-9a-f]{7,40})`")
	reF := regexp.MustCompile("^\\s+- `([^`]+)`")
	inM := false
	for _, l := range strings.Split(blk, "\n") {
		if reRound.MatchString(l) {
			s.rounds, inM = append(s.rounds, csuRound{}), false
			continue
		}
		if len(s.rounds) == 0 {
			continue
		}
		cur := &s.rounds[len(s.rounds)-1]
		if inM {
			if m := reF.FindStringSubmatch(l); m != nil {
				cur.files = append(cur.files, m[1])
				continue
			}
			inM = !strings.HasPrefix(l, "- ")
		}
		var err error
		if m := reR.FindStringSubmatch(l); m != nil {
			var c string
			c, err = s.r.full(m[1])
			cur.reorders = append(cur.reorders, c)
		} else if m := reP.FindStringSubmatch(l); m != nil {
			cur.p, err = s.r.full(m[1])
		} else if m := reM.FindStringSubmatch(l); m != nil {
			cur.m, err = s.r.full(m[1])
			inM = true
		}
		if err != nil {
			return err
		}
	}
	if len(s.rounds) == 0 || len(s.rounds[0].reorders) == 0 {
		return errors.New("the Integration (P-82) block names no round with a reorder commit (r)")
	}
	ls, err := s.r.lines("rev-list", "--first-parent", "--reverse", s.rounds[0].reorders[0]+"~1.."+s.r.head)
	if err != nil {
		return err
	}
	if s.chain = ls; len(ls) == 0 || ls[0] != s.rounds[0].reorders[0] {
		return fmt.Errorf("(r) %.8s is not on the head's first-parent chain", s.rounds[0].reorders[0])
	}
	return nil
}

func (s *csuState) idx(c string) int { return slices.Index(s.chain, c) }

// splitOut removes the lines pick selects from ls, returning the rest and them.
func splitOut(ls []string, pick func(i int) int) (rest, picked []string) {
	for i := 0; i < len(ls); i++ {
		if n := pick(i); n > 0 {
			picked = append(picked, ls[i:i+n]...)
			i += n - 1
			continue
		}
		rest = append(rest, ls[i])
	}
	return rest, picked
}

func (s *csuState) movesOnly(rev, p string, pick func(ls []string) func(int) int, want int) error {
	before, err := s.r.file(rev+"~1", p)
	after, err2 := s.r.file(rev, p)
	if err = errors.Join(err, err2); err != nil {
		return err
	}
	b, a := strings.Split(before, "\n"), strings.Split(after, "\n")
	br, bp := splitOut(b, pick(b))
	ar, ap := splitOut(a, pick(a))
	if !slices.Equal(br, ar) || !slices.Equal(bp, ap) || len(ap) < want {
		return fmt.Errorf("%s: (r) changes more than moving %d unchanged lines (moved before %q, after %q)", p, want, bp, ap)
	}
	return nil
}

func (s *csuState) rMoves() error {
	r := s.rounds[0].reorders[0]
	out, err := s.r.git("diff", "-M", "--color-moved=plain", r+"~1", r)
	if err != nil {
		return err
	}
	files := regexp.MustCompile(`(?m)^diff --git a/(\S+) b/(\S+)$`).FindAllStringSubmatch(out, -1)
	for _, f := range files {
		if f[1] != f[2] || (f[2] != csuNotes && f[2] != csuReadme) {
			return fmt.Errorf("(r) touches %s", f[2])
		}
	}
	upload := func(ls []string) func(int) int {
		return func(i int) int {
			if strings.HasPrefix(ls[i], "session-upload/") {
				return 1
			}
			return 0
		}
	}
	bullet := func(ls []string) func(int) int {
		return func(i int) int {
			if !strings.HasPrefix(ls[i], "- ") || !strings.Contains(ls[i], "`consented_upload.feature`") {
				return 0
			}
			n := 1
			for i+n < len(ls) && strings.HasPrefix(ls[i+n], "  ") {
				n++
			}
			return n
		}
	}
	return errors.Join(s.movesOnly(r, csuNotes, upload, 3), s.movesOnly(r, csuReadme, bullet, 1))
}

func (s *csuState) afterWithdrawn() error {
	for _, rev := range []string{s.rounds[0].reorders[0], s.r.head} {
		notes, err := s.r.file(rev, csuNotes)
		if err != nil {
			return err
		}
		ls := strings.Split(notes, "\n")
		i := slices.IndexFunc(ls, func(l string) bool { return strings.HasPrefix(l, "feedback/withdrawn 0->1") })
		n := 0
		for _, l := range ls {
			if strings.HasPrefix(l, "session-upload/") {
				n++
			}
		}
		if i < 0 || n != 3 || i+3 >= len(ls) || !strings.HasPrefix(ls[i+1], "session-upload/") ||
			!strings.HasPrefix(ls[i+2], "session-upload/") || !strings.HasPrefix(ls[i+3], "session-upload/") {
			return fmt.Errorf("at %.8s the three session-upload lines do not directly follow feedback/withdrawn 0->1", rev)
		}
	}
	return nil
}

var (
	csuKeyOld   = regexp.MustCompile(`"feedback\.open"`)
	csuConstOld = regexp.MustCompile(`\bFeedbackOpen\b`)
	csuSpace    = regexp.MustCompile(`[ \t]+`)
)

func csuNorm(l string) string {
	l = csuConstOld.ReplaceAllString(csuKeyOld.ReplaceAllString(l, `"feedback.session.open"`), "FeedbackSessionOpen")
	return csuSpace.ReplaceAllString(strings.TrimSpace(l), " ")
}

func csuCount(ls []string) map[string]int {
	m := map[string]int{}
	for _, l := range ls {
		m[l]++
	}
	return m
}

// renameOnly checks reorder-kind commit c: its removed lines, renamed, are its
// added lines, no line it renames is a base line, and every base line still
// present before it is present after it.
func (s *csuState) renameOnly(c string) error {
	base, err := s.r.git("merge-base", c, "origin/main")
	files, err2 := s.r.lines("diff", "--name-only", c+"~1", c)
	if err = errors.Join(err, err2); err != nil {
		return err
	}
	for _, f := range files {
		d, err := s.r.git("diff", "-U0", c+"~1", c, "--", f)
		if err != nil {
			return err
		}
		var rm, add []string
		hunk := false
		for _, l := range strings.Split(d, "\n") {
			switch {
			case strings.HasPrefix(l, "@@"):
				hunk = true
			case strings.HasPrefix(l, "diff --git"):
				hunk = false
			case hunk && strings.HasPrefix(l, "-"):
				rm = append(rm, l[1:])
			case hunk && strings.HasPrefix(l, "+"):
				add = append(add, l[1:])
			}
		}
		var nrm, nadd []string
		for _, l := range rm {
			nrm = append(nrm, csuNorm(l))
		}
		for _, l := range add {
			nadd = append(nadd, csuSpace.ReplaceAllString(strings.TrimSpace(l), " "))
		}
		if !csuMapsEqual(csuCount(nrm), csuCount(nadd)) {
			return fmt.Errorf("%.8s %s: its lines are not this stage's renamed or moved lines (removed %q, added %q)", c, f, rm, add)
		}
		bs, _ := s.r.file(base, f)
		before, _ := s.r.file(c+"~1", f)
		after, _ := s.r.file(c, f)
		bc, pc, ac := csuCount(strings.Split(bs, "\n")), csuCount(strings.Split(before, "\n")), csuCount(strings.Split(after, "\n"))
		for l, n := range bc {
			if min(n, pc[l]) > ac[l] {
				return fmt.Errorf("%.8s %s removes the base line %q", c, f, l)
			}
		}
		for _, l := range rm {
			if csuNorm(l) != csuSpace.ReplaceAllString(strings.TrimSpace(l), " ") && bc[l] > 0 {
				return fmt.Errorf("%.8s %s renames the base line %q", c, f, l)
			}
		}
	}
	return nil
}

func csuMapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (s *csuState) reorderKind() error {
	lo := s.idx(s.rounds[0].reorders[0])
	for k, rd := range s.rounds {
		if k > 0 {
			lo = s.idx(s.rounds[k-1].m)
		}
		hi := len(s.chain) - 1
		if rd.p != "" {
			hi = s.idx(rd.p)
		}
		for i, c := range rd.reorders {
			if k == 0 && i == 0 {
				continue
			}
			_, ps, err := s.r.commit(c)
			if err != nil {
				return err
			}
			if at := s.idx(c); at <= lo || at > hi || len(ps) != 1 {
				return fmt.Errorf("round %d's reorder-kind commit %.8s lies at %d of the chain (want %d < at <= %d) with %d parents", k+1, c, at, lo, hi, len(ps))
			}
			if err := s.renameOnly(c); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *csuState) roundMerges() error {
	for k, rd := range s.rounds {
		if rd.m == "" {
			continue
		}
		ae, ps, err := s.r.commit(rd.m)
		if err != nil {
			return err
		}
		if len(ps) != 2 || ps[0] != rd.p || s.idx(rd.m) < 0 || ae == csuMerger {
			return fmt.Errorf("round %d's merge %.8s: author %s, parents %v, want parent 1 <p> %.8s on the chain", k+1, rd.m, ae, ps, rd.p)
		}
		if in, err := s.r.ancestor(ps[1], "origin/main"); err != nil || !in {
			return errors.Join(err, fmt.Errorf("round %d's merge parent 2 %.8s is not in origin/main", k+1, ps[1]))
		}
		out, _, err := s.r.run("merge-tree", "--write-tree", "--name-only", ps[0], ps[1])
		if err != nil {
			return err
		}
		ls := strings.Split(out, "\n")
		var named []string
		for _, l := range ls[1:] {
			if l == "" {
				break
			}
			named = append(named, l)
		}
		want := slices.Sorted(slices.Values(rd.files))
		if slices.Sort(named); !slices.Equal(named, want) {
			return fmt.Errorf("merge-tree of %.8s's parents names %v, the block %v", rd.m, named, want)
		}
		for _, f := range named {
			if b := path.Base(f); b == "msg.go" || b == "en.json" || b == "zh.json" {
				return fmt.Errorf("round %d's merge resolves %s", k+1, f)
			}
		}
		diff, err := s.r.lines("diff", "--name-only", ls[0], rd.m)
		if err != nil {
			return err
		}
		for _, f := range diff {
			if !slices.Contains(want, f) {
				return fmt.Errorf("%.8s differs from merge-tree's tree in %s, which the block does not name", rd.m, f)
			}
		}
	}
	return nil
}

func (s *csuState) otherMerges() error {
	ms := map[string]bool{}
	for _, rd := range s.rounds {
		ms[rd.m] = true
	}
	s9, err := s.r.lines("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Harness Gate Tests Within the Per Iteration Limit")
	if err != nil || len(s9) != 1 {
		return errors.Join(err, fmt.Errorf("S9 is %v, want one hash", s9))
	}
	gates := csuBlock(s.r.body, "Forge gates")
	for i, c := range s.chain[1:] {
		_, ps, err := s.r.commit(c)
		if err != nil {
			return err
		}
		if len(ps) < 2 || ms[c] {
			continue
		}
		if err := s.r.cleanMerge(c, s.chain[i]); err != nil {
			return err
		}
		had, err := s.r.ancestor(s9[0], ps[0])
		brought, err2 := s.r.ancestor(s9[0], c)
		if err = errors.Join(err, err2); err != nil {
			return err
		}
		if !had && brought && !regexp.MustCompile("(?m)^- `"+c[:8]+"[0-9a-f]*`: `ungated \\(P-57\\)`").MatchString(gates) {
			return fmt.Errorf("the clean merge %.8s that brought S9 is not listed as ungated (P-57) in the Forge gates block", c)
		}
	}
	return nil
}

func (s *csuState) lockbusyNamed() error {
	refusals := csuBlock(s.r.body, "Lock refusals (P-64)")
	re := regexp.MustCompile(`^lockbusy-[a-z]+-([0-9a-f]{7})-`)
	at := s.idx(s.e)
	if at < 0 {
		return fmt.Errorf("E %.8s is not on the PR head's first-parent chain", s.e)
	}
	for _, c := range s.chain[:at] {
		added, err := s.r.lines("diff", "--name-only", "--diff-filter=A", "--no-renames", c+"^1", c, "--", csuRuns)
		if err != nil {
			return err
		}
		if _, ps, _ := s.r.commit(c); len(ps) != 1 {
			continue
		}
		for _, f := range added {
			m := re.FindStringSubmatch(path.Base(f))
			if m == nil {
				continue
			}
			ok := false
			for _, l := range strings.Split(refusals, "\n") {
				ok = ok || (strings.Contains(l, path.Base(f)) && strings.Contains(l, "| `"+m[1]))
			}
			if !ok {
				return fmt.Errorf("%s, committed in %.8s, is not named in Lock refusals (P-64) under %s", path.Base(f), c, m[1])
			}
		}
	}
	return nil
}

func (s *csuState) goldenSorted() error {
	g, err := s.r.file(s.r.head, csuGolden)
	mg, err2 := s.r.file("origin/main", csuGolden)
	if err = errors.Join(err, err2); err != nil {
		return err
	}
	var want []string
	for _, l := range strings.Split(mg, "\n") {
		if strings.HasPrefix(l, "search/request ") {
			want = append(want, l)
		}
	}
	var have []string
	ls := strings.Split(strings.TrimRight(g, "\n"), "\n")
	for _, l := range ls {
		if strings.HasPrefix(l, "search/request ") || strings.HasPrefix(l, "session-upload/") {
			have = append(have, l)
		}
	}
	if len(want) != 1 || len(have) != 4 || !slices.Contains(have, want[0]) || !sort.StringsAreSorted(ls) {
		return fmt.Errorf("persisted.golden holds %q (sorted %v), want main's %q and three session-upload lines, sorted", have, sort.StringsAreSorted(ls), want)
	}
	return nil
}

// csuPkgs is the head's five-package run. It starts once, when the suite
// starts and its row is selected, and the crew checks' go commands wait for
// it to end, so none of them competes with it. Its command is P-146 (1)'s: it
// skips exactly Stage 5.6's TestReleaseResumeDoesNotRestoreAnAttachedPlugin
// (Stage 15.1 repairs it), with no retry, -timeout or -p, and every package,
// boot/builtin included, must print ok.
var csuPkgs struct {
	once sync.Once
	done chan struct{}
	err  error
}

func csuStartPackages(t *testing.T) {
	csuPkgs.once.Do(func() {
		csuPkgs.done = make(chan struct{})
		env := append(os.Environ(), "GOWORK=off")
		done := csuPkgs.done
		go func() {
			defer close(done)
			csuPkgs.err = csuRunPackages(t, env)
		}()
		t.Cleanup(func() { <-done })
	})
}

func csuRunPackages(t *testing.T, env []string) error {
	csuOnce.Do(func() { csuRepoV, csuRepoErr = csuOpen() })
	if csuRepoErr != nil {
		return csuRepoErr
	}
	r := csuRepoV
	dir, err := r.worktree(t, r.head)
	if err != nil {
		return err
	}
	pkgs := []string{"./internal/session/store/allevents/", "./internal/session/upload/", "./internal/ui/msg/", "./internal/ui/feedbackui/", "./internal/boot/builtin/"}
	cmd := exec.Command("go", append([]string{"-C", "src/harness", "test", "-count=1", "-skip", "^TestReleaseResumeDoesNotRestoreAnAttachedPlugin$"}, pkgs...)...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	if err != nil || len(regexp.MustCompile(`(?m)^ok\s`).FindAll(out, -1)) != len(pkgs) {
		return errors.Join(err, fmt.Errorf("the five packages on %.8s:\n%s", r.head, out))
	}
	return nil
}

func (s *csuState) packagesOK() error {
	csuStartPackages(csuOuterT)
	<-csuPkgs.done
	return csuPkgs.err
}

const csuPackagesRow = "The branch merges `main` after moving only its own lines and merging the rest under P-66 (3)"

// csuSelected reports whether -test.run selects the suite's row name.
func csuSelected(name string) bool {
	f := flag.Lookup("test.run")
	if f == nil {
		return true
	}
	parts := strings.SplitN(f.Value.String(), "/", 2)
	if len(parts) < 2 {
		return true
	}
	re, err := regexp.Compile(parts[1])
	return err != nil || re.MatchString(strings.ReplaceAll(name, " ", "_"))
}

// logOnly reports whether name-status lines only add files under runs/ (or
// move them to runs/interrupted/), each name carrying -<one of shas>-.
func csuLogOnly(ns []string, shas ...string) bool {
	carries := func(p string) bool {
		return slices.ContainsFunc(shas, func(x string) bool { return strings.Contains(path.Base(p), "-"+x[:7]+"-") })
	}
	for _, l := range ns {
		f := strings.Split(l, "\t")
		switch {
		case len(f) == 2 && f[0] == "A" && (path.Dir(f[1]) == csuRuns || path.Dir(f[1]) == csuRuns+"/interrupted") && carries(f[1]):
		case len(f) == 3 && f[0] == "R100" && path.Dir(f[1]) == csuRuns && f[2] == csuRuns+"/interrupted/"+path.Base(f[1]) && carries(f[1]):
		default:
			return false
		}
	}
	return len(ns) > 0
}

// fixShape is P-143 (1a): one parent, forge-engineer@local, only M or A lines
// of paths E's diff names or of new _test.go files in their directories, none
// under tools/harness-gate/ or runs/.
func (s *csuState) fixShape(c string) error {
	ae, ps, err := s.r.commit(c)
	if err != nil {
		return err
	}
	base, err := s.r.git("merge-base", s.e, "origin/main")
	if err != nil {
		return err
	}
	ediff, _ := s.r.lines("diff", "--name-only", base, s.e)
	ns, err := s.r.lines("diff", "--name-status", c+"^", c)
	if err != nil || len(ps) != 1 || ae != csuEng {
		return errors.Join(err, fmt.Errorf("%.8s: author %s, %d parents", c, ae, len(ps)))
	}
	for _, l := range ns {
		f := strings.Split(l, "\t")
		p := f[len(f)-1]
		inE := slices.Contains(ediff, p)
		newTest := f[0] == "A" && strings.HasSuffix(p, "_test.go") && slices.ContainsFunc(ediff, func(e string) bool { return path.Dir(e) == path.Dir(p) })
		if (f[0] != "M" && f[0] != "A") || !(inE || newTest) || strings.HasPrefix(p, "tools/harness-gate/") || strings.HasPrefix(p, csuRuns+"/") {
			return fmt.Errorf("%.8s: %q is outside P-143 (1a)'s shape", c, l)
		}
	}
	return nil
}

func (s *csuState) afterE() error {
	cs, err := s.r.lines("rev-list", "--first-parent", "--no-merges", "--reverse", s.e+".."+s.r.head)
	if err != nil {
		return err
	}
	fixes := csuBlock(s.r.body, "Lanes-end fixes (P-143)")
	records := ""
	if rr := csuSha(csuBlock(s.r.body, "Lanes end (P-143)"), "records commit `<R>` = `([0-9a-f]{7,40})`"); rr != "" {
		records, _ = s.r.full(rr)
	}
	var bad []string
	for _, c := range cs {
		ns, err := s.r.lines("diff", "--name-status", c+"^", c)
		if err != nil {
			return err
		}
		if csuLogOnly(ns, s.e) {
			continue
		}
		after, _ := s.r.ancestor(records, c)
		if ae, _, _ := s.r.commit(c); ae == csuArchitect && after && records != "" {
			// P-145 (1): a crew-fix suffix commit, in its shape and named
			// once in the published Crew fixes (P-145) block.
			if err := s.crewNamed(c); err != nil {
				bad = append(bad, err.Error())
			}
			continue
		}
		if records == "" || !after || c == records || !strings.Contains(fixes, c[:8]) {
			ae, _, _ := s.r.commit(c)
			bad = append(bad, fmt.Sprintf("%.8s (%s) is neither a records or refusal commit of E nor a listed lanes-end fix", c, ae))
		} else if err := s.fixShape(c); err != nil {
			bad = append(bad, err.Error())
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

// ---- E, (m) and the Windows record --------------------------------------------

func (s *csuState) record() (string, []string, error) {
	p := csuSha(csuBlock(s.r.body, "Lanes end (P-143)"), "Record: `([^`]+)`")
	if p == "" {
		return "", nil, errors.New("the Lanes end (P-143) block names no record")
	}
	text, err := s.r.file(s.r.head, p)
	return p, strings.Split(strings.TrimRight(text, "\n"), "\n"), err
}

func (s *csuState) grepEmpty(rev, pattern string) error {
	out, code, err := s.r.run("grep", "-F", pattern, rev, "--", csuCov)
	if err != nil || code != 1 || out != "" {
		return errors.Join(err, fmt.Errorf("git grep -F %q %.8s exits %d: %s", pattern, rev, code, out))
	}
	return nil
}

func (s *csuState) sofficeGone() error { return s.grepEmpty(s.e, "testkit/fakesoffice/cmd/soffice") }

func (s *csuState) repairShape() error {
	blk := csuBlock(s.r.body, "Main repairs (P-94)")
	if m := csuSha(blk, "\\(m\\) = `([0-9a-f]{7,40})`"); m != "" {
		m, err := s.r.full(m)
		if err != nil {
			return err
		}
		_, ps, err := s.r.commit(m)
		in, err2 := s.r.ancestor(m, s.e)
		ns, err3 := s.r.git("diff", "--numstat", m+"^", m)
		if err = errors.Join(err, err2, err3); err != nil {
			return err
		}
		pass := len(regexp.MustCompile(`(?m)^\s*--- PASS: Test`).FindAllString(blk, -1))
		if len(ps) != 1 || !in || ns != "0\t1\t"+csuCov || pass != 6 || !strings.Contains(blk, "exit 0") {
			return fmt.Errorf("(m) %.8s: %d parents, ancestor of E %v, numstat %q, %d --- PASS lines", m, len(ps), in, ns, pass)
		}
		return nil
	}
	mr := csuSha(blk, "MR = `([0-9a-f]{7,40})`")
	if mr == "" {
		return errors.New("the Main repairs (P-94) block names neither (m) nor a merge MR")
	}
	mr, err := s.r.full(mr)
	if err != nil {
		return err
	}
	ae, ps, err := s.r.commit(mr)
	in, _ := s.r.ancestor(mr, s.e)
	if err != nil || len(ps) != 2 || !in {
		return errors.Join(err, fmt.Errorf("MR %.8s is no two-parent ancestor of E", mr))
	}
	if out, _, _ := s.r.run("grep", "-F", "testkit/fakesoffice/cmd/soffice", ps[0], "--", csuCov); out == "" {
		return fmt.Errorf("MR's parent 1 lacks the entry")
	}
	if err := s.grepEmpty(mr, "testkit/fakesoffice/cmd/soffice"); err != nil {
		return err
	}
	if ae == csuMerger {
		return s.r.cleanMerge(mr, ps[0])
	}
	if !slices.ContainsFunc(s.rounds, func(r csuRound) bool { return r.m == mr }) {
		if err := s.readIntegration(); err != nil {
			return err
		}
	}
	for _, rd := range s.rounds {
		if rd.m == mr && ae == csuEng && !slices.Contains(rd.files, csuCov) {
			names, _, _ := s.r.run("merge-tree", "--write-tree", "--name-only", ps[0], ps[1])
			if strings.Contains(names, csuCov) {
				return fmt.Errorf("merge-tree of MR's parents names %s", csuCov)
			}
			return s.grepEmpty(ps[1], "testkit/fakesoffice/cmd/soffice")
		}
	}
	return fmt.Errorf("MR %.8s is neither a clean Forge merge nor an Integration (P-82) merge that leaves %s alone", mr, csuCov)
}

var csuFigure = regexp.MustCompile(`^coverage: (\S+) (\d+(?:\.\d+)?)%$`)

func (s *csuState) recordMeasures(pkg string, line int) error {
	_, ls, err := s.record()
	if err != nil {
		return err
	}
	at := -1
	for i, l := range ls {
		if !strings.Contains(l, pkg+" ") && !strings.HasSuffix(l, pkg) {
			continue
		}
		if strings.HasPrefix(l, "coverage: DEBT") || strings.HasSuffix(l, "remove its CoverageDebt entry") || strings.Contains(l, "%  <") || strings.Contains(l, "% <") {
			return fmt.Errorf("record line %d fails %s: %s", i+1, pkg, l)
		}
		if m := csuFigure.FindStringSubmatch(l); m != nil && m[1] == pkg {
			f, _ := strconv.ParseFloat(m[2], 64)
			if f < 85 {
				return fmt.Errorf("record line %d measures %s at %s%%", i+1, pkg, m[2])
			}
			at = i + 1
		}
	}
	if at < 0 || (line > 0 && at != line) {
		return fmt.Errorf("the record measures %s on line %d, want %d", pkg, at, line)
	}
	return nil
}

// ---- P-103 / P-104 ------------------------------------------------------------

func (s *csuState) readGates() error {
	gates := csuBlock(s.r.body, "Forge gates")
	s9, err := s.r.lines("log", "origin/main", "--format=%H", "--fixed-strings", "--grep", "[impl] Harness Gate Tests Within the Per Iteration Limit")
	if err != nil || len(s9) != 1 {
		return errors.Join(err, fmt.Errorf("S9 is %v, want exactly one hash", s9))
	}
	s.s9 = s9[0]
	if s.k1, err = s.r.full(csuSha(gates, "K1 `([0-9a-f]{7,40})`")); err != nil {
		return fmt.Errorf("K1: %w", err)
	}
	var k2 []string
	for _, m := range regexp.MustCompile("K2 `([0-9a-f]{7,40})`([^\n]*)").FindAllStringSubmatch(gates, -1) {
		if strings.Contains(m[2], "superseded by") {
			continue
		}
		c, err := s.r.full(m[1])
		if err != nil {
			return fmt.Errorf("K2: %w", err)
		}
		if !slices.Contains(k2, c) {
			k2 = append(k2, c)
		}
	}
	if len(k2) != 1 {
		return fmt.Errorf("the Forge gates block selects K2 %v, want one", k2)
	}
	s.k2 = k2[0]
	return nil
}

func (s *csuState) ancestors() error {
	for _, c := range []string{s.s9, "3c1706b6", "ee77882f", s.k1, s.k2} {
		if in, err := s.r.ancestor(c, s.e); err != nil || !in {
			return errors.Join(err, fmt.Errorf("%.8s is not an ancestor of E %.8s", c, s.e))
		}
	}
	return nil
}

func (s *csuState) k1k2() error {
	ns, err := s.r.lines("diff", "--name-status", s.k1+"^", s.k1)
	if err != nil {
		return err
	}
	want := map[string]bool{"lanerun-win-a825f82-20261216T1944Z.txt": true, "win-a825f82-20261216T1944Z.txt": true}
	for _, l := range ns {
		f := strings.Split(l, "\t")
		if len(f) != 2 || f[0] != "A" || !want[path.Base(f[1])] || (path.Dir(f[1]) != csuRuns && path.Dir(f[1]) != csuRuns+"/interrupted") {
			return fmt.Errorf("K1 %.8s: %q", s.k1, l)
		}
		delete(want, path.Base(f[1]))
	}
	if len(want) != 0 {
		return fmt.Errorf("K1 %.8s does not add %v", s.k1, want)
	}
	files, err := s.r.lines("diff", "--name-only", s.k2+"^", s.k2)
	if err != nil {
		return err
	}
	for _, f := range files {
		if f == csuCov {
			d, _ := s.r.git("diff", "-U0", s.k2+"^", s.k2, "--", csuCov)
			for _, l := range strings.Split(d, "\n") {
				if (strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-")) && !strings.HasPrefix(l, "+++") && !strings.HasPrefix(l, "---") &&
					!strings.Contains(l, `internal/human/feedback"`) {
					return fmt.Errorf("K2 changes coverage.go's line %q", l)
				}
			}
		} else if !strings.HasPrefix(f, "src/harness/internal/human/feedback/") {
			return fmt.Errorf("K2 %.8s touches %s", s.k2, f)
		}
	}
	return nil
}

func (s *csuState) k2Proof() error {
	out, _, err := s.r.run("grep", "-F", `internal/human/feedback"`, s.k2, "--", csuCov)
	if err != nil {
		return err
	}
	e := csuEntries(csuBlock(s.r.body, "Forge gates"), s.k2)
	if out != "" {
		if !strings.Contains(e, "floor 84 complete") || !strings.Contains(e, "exit 0") {
			return fmt.Errorf("K2's grep prints %q, and its entry records no changed-coverage pass at floor 84 complete", out)
		}
		return nil
	}
	own := regexp.MustCompile(`coverage: (\d+(?:\.\d+)?)% of statements` + "`" + `, exit 0`).FindStringSubmatch(e)
	cc := regexp.MustCompile(`human/feedback >= (\d+(?:\.\d+)?)% floor 85 (?:partial|complete)`).FindStringSubmatch(e)
	ok := false
	for _, m := range [][]string{own, cc} {
		if m != nil {
			f, _ := strconv.ParseFloat(m[1], 64)
			ok = ok || f >= 85
		}
	}
	if !strings.Contains(e, "prints nothing") || !ok {
		return errors.New("the Forge gates block's K2 entry records neither the empty grep nor a passing proof at 85")
	}
	return nil
}

func (s *csuState) eShape() error {
	ae, ps, err := s.r.commit(s.e)
	if err != nil {
		return err
	}
	_, code, err := s.r.run("diff", "--quiet", s.e+"^1", s.e)
	if err != nil {
		return err
	}
	holds, err := s.r.ancestor(s.s9, s.e+"^1")
	if strings.HasPrefix(s.e, "ee77882f") || strings.HasPrefix(s.e, "a825f821") || ae != csuEng || len(ps) != 1 || code != 1 || !holds {
		return errors.Join(err, fmt.Errorf("E %.8s: author %s, parents %v, diff exit %d, parent holds S9 %v", s.e, ae, ps, code, holds))
	}
	return nil
}

func (s *csuState) classified() error {
	gates := csuBlock(s.r.body, "Forge gates")
	cs, err := s.r.lines("rev-list", "--first-parent", "--reverse", "ee77882f.."+s.e)
	if err != nil {
		return err
	}
	earlier := []string{"ee77882f"}
	for _, c := range cs {
		ae, ps, err := s.r.commit(c)
		if err != nil {
			return err
		}
		e := csuEntries(gates, c)
		switch {
		case len(ps) == 2 && ae == csuMerger && s.r.cleanMerge(c, "") == nil:
			if !regexp.MustCompile("(?m)" + c[:8] + "[0-9a-f]*`: `ungated \\(P-57\\)`").MatchString(e) {
				return fmt.Errorf("the clean Forge merge %.8s is not listed as ungated (P-57)", c)
			}
		case len(ps) == 1:
			ns, err := s.r.lines("diff", "--name-status", c+"^", c)
			if err != nil {
				return err
			}
			if csuLogOnly(ns, earlier...) {
				if !strings.Contains(e, "log commit (P-104 (5))") {
					return fmt.Errorf("the log commit %.8s is not listed as log commit (P-104 (5))", c)
				}
				for _, l := range ns {
					if !strings.Contains(e, strings.Split(l, "\t")[1]) {
						return fmt.Errorf("the log commit %.8s's entry lacks %q", c, l)
					}
				}
			} else if !regexp.MustCompile(`(?i)\bgreen\b|\bpassed\b`).MatchString(e) {
				return fmt.Errorf("%.8s is listed with no Forge result", c)
			}
		default:
			return fmt.Errorf("%.8s (%s, %d parents) is neither a clean Forge merge nor an iteration commit", c, ae, len(ps))
		}
		earlier = append(earlier, c)
	}
	return nil
}

func (s *csuState) gatesPassed() error {
	gates := csuBlock(s.r.body, "Forge gates")
	e := csuEntries(gates, s.e)
	if !strings.Contains(csuEntries(gates, s.e), "test green on Forge's normal retry") ||
		!regexp.MustCompile("P-52's run of `tools/harness-gate` `ok").MatchString(gates) {
		return fmt.Errorf("the Forge gates block records no passing gates on E:\n%s", e)
	}
	m := csuEntries(gates, "ee77882f")
	for _, want := range []string{"go test", "lanediag_test.go:1148", "ackprobe_test.go:157", "retry", "Neither is a lane attempt or accepted"} {
		if !strings.Contains(m, want) {
			return fmt.Errorf("the Forge gates block's (m) entry lacks %q", want)
		}
	}
	for _, l := range strings.Split(gates, "\n") {
		if strings.Contains(l, "TestAckProbeJoinsTheSender") && !strings.Contains(m, l) {
			return fmt.Errorf("a later TestAckProbeJoinsTheSender failure is listed outside (m)'s entry: %s", l)
		}
	}
	return nil
}

func (s *csuState) superseded() error {
	lanes := csuBlock(s.r.body, "Lanes (P-1)")
	if !strings.Contains(lanes, "**Superseded run under `a825f821`") {
		return errors.New("the Lanes block lists no superseded run under a825f821")
	}
	for _, n := range []string{"lanerun-win-a825f82-20261216T1944Z.txt", "win-a825f82-20261216T1944Z.txt"} {
		if !strings.Contains(lanes, n) {
			return fmt.Errorf("the Lanes block does not list %s", n)
		}
		at, err := s.r.git("rev-parse", s.r.head+":"+csuRuns+"/"+n)
		if err != nil {
			at, err = s.r.git("rev-parse", s.r.head+":"+csuRuns+"/interrupted/"+n)
		}
		k1, err2 := s.r.git("rev-parse", s.k1+":"+csuRuns+"/"+n)
		if err = errors.Join(err, err2); err != nil || at != k1 {
			return errors.Join(err, fmt.Errorf("%s at the head is not K1's bytes", n))
		}
	}
	names, err := s.r.lines("ls-tree", "--name-only", "-r", s.r.head, csuRuns+"/")
	if err != nil {
		return err
	}
	for _, n := range names {
		if b := path.Base(n); strings.HasPrefix(b, "win-"+s.e[:7]+"-") || strings.HasPrefix(b, "wsl-"+s.e[:7]+"-") {
			text, err := s.r.file(s.r.head, n)
			if ls := strings.SplitN(text, "\n", 3); err != nil || len(ls) < 2 || ls[1] != "commit: "+s.e {
				return errors.Join(err, fmt.Errorf("%s names another commit than E", b))
			}
		}
	}
	return nil
}

func (s *csuState) testsUntouched() error {
	cs, err := s.r.lines("rev-list", "--first-parent", "--no-merges", "ee77882f.."+s.e)
	if err != nil {
		return err
	}
	for _, c := range cs {
		out, err := s.r.git("diff", "--name-only", c+"~1", c, "--", "tools/harness-gate/lanediag.go", "tools/harness-gate/lanediag_test.go",
			"tools/harness-gate/testdata/lanediag", "tools/harness-gate/ackprobe.go", "tools/harness-gate/ackprobe_test.go")
		if err != nil || out != "" {
			return errors.Join(err, fmt.Errorf("%.8s edits %s", c, out))
		}
	}
	return nil
}

// ---- P-143 ------------------------------------------------------------------

var csuSix = []string{"lanerun-win-0440c33-20261220T0101Z.txt", "win-0440c33-20261220T0101Z.txt", "lockbusy-win-0440c33-20261219T0940Z.txt",
	"lockturn-win-0440c33-20261219T0948Z.txt", "lockbusy-win-0440c33-20261219T1227Z.txt", "lockbusy-win-0440c33-20261219T2316Z.txt"}

func (s *csuState) sixNames() error {
	names, err := s.r.lines("ls-tree", "--name-only", s.r.head, csuRuns+"/")
	if err != nil {
		return err
	}
	var got []string
	for _, n := range names {
		if b := path.Base(n); strings.Contains(b, "-0440c33-") {
			got = append(got, b)
			at, err := s.r.git("rev-parse", s.r.head+":"+n)
			was, err2 := s.r.git("rev-parse", "cae99e9b:"+n)
			if err = errors.Join(err, err2); err != nil || at != was {
				return errors.Join(err, fmt.Errorf("%s changed since cae99e9b", b))
			}
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(csuSix))) {
		return fmt.Errorf("the head lists %v, want %v", got, csuSix)
	}
	return nil
}

func (s *csuState) recordLines() error {
	_, ls, err := s.record()
	if err != nil {
		return err
	}
	want := map[int]string{2: "commit: 0440c33f3433f2adf382cc00fe118e77462f5568", 1637: "harness-gate: PASS coverage (1h44m37.815s)",
		1725:    "harness-gate: --keep-going: ran 14 of 14 gates, failed 1: budget",
		len(ls): "sha256: bbbe90590f7dc59f8ec135c9bc2abd84aa04499836dbf726949f768120573afa"}
	for n, w := range want {
		if n > len(ls) || ls[n-1] != w {
			return fmt.Errorf("the record's line %d is not %q", n, w)
		}
	}
	return nil
}

func (s *csuState) noAddsAfterRecords() error {
	out, err := s.r.git("log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", "cae99e9b.."+s.r.head, "--", csuRuns+"/")
	if err != nil || out != "" {
		return errors.Join(err, fmt.Errorf("commits after cae99e9b add files under runs/: %s", out))
	}
	return nil
}

func (s *csuState) lanesEnd() error {
	blk := csuBlock(s.r.body, "Lanes end (P-143)")
	for _, w := range []string{s.e, "win-0440c33-20261220T0101Z.txt", "cae99e9b", "Windows 1 of 3, WSL 0 of 3, held refusals 4 of 6",
		"Stage 3.2's lanes end on E under P-143 (1); no lane record of E qualifies; the two-lane proof of Stage 3.2's integrated code is Stage 3.8's records."} {
		if !strings.Contains(blk, w) {
			return fmt.Errorf("the Lanes end (P-143) block lacks %q", w)
		}
	}
	return nil
}

type csuRun struct{ n, host, head, text string }

func (s *csuState) ccRuns() []csuRun {
	var runs []csuRun
	re := regexp.MustCompile("^- \\*\\*Run (\\d+), (\\w+), on H `([0-9a-f]{40})`")
	for _, l := range strings.Split(csuBlock(s.r.body, "Changed coverage (P-143)"), "\n") {
		if m := re.FindStringSubmatch(l); m != nil {
			runs = append(runs, csuRun{n: m[1], host: m[2], head: m[3]})
		}
		if len(runs) > 0 {
			runs[len(runs)-1].text += l + "\n"
		}
	}
	return runs
}

// passRun is the block's passing run on host and the run whose X and F it
// lists ("as in run N" on the same head).
func (s *csuState) passRun(host string) (pass, list csuRun, err error) {
	runs := s.ccRuns()
	for _, r := range runs {
		if r.host == host && strings.Contains(r.text, "Outcome: **(i) pass**") {
			pass, list = r, r
		}
	}
	if pass.head == "" {
		return pass, list, fmt.Errorf("the Changed coverage (P-143) block lists no passing %s run", host)
	}
	if n := csuSha(pass.text, `F\(p\): as in run (\d+)`); n != "" && !strings.Contains(pass.text, ": F ") {
		for _, r := range runs {
			if r.n == n && r.head == pass.head {
				list = r
			}
		}
	}
	return pass, list, nil
}

// csuListing is what X(H') reads at one head h: B, the diff B..h, h's
// coverage.go, and go list's module paths and packages in a fresh worktree of h.
type csuListing struct {
	done   chan struct{}
	b, cov string
	diff   []string
	listed map[string]string // module dir -> module path
	pkgs   map[string]bool
	err    error
}

// csuListings memoizes csuListing per head: every input is fixed by h and the
// once-fetched origin/main, so the suite computes it once, starting at suite
// start (csuStartListing) beside the five-package run instead of after it.
var csuListings sync.Map

func csuListingOf(r *csuRepo, t *testing.T, h string) *csuListing {
	v, loaded := csuListings.LoadOrStore(h, &csuListing{done: make(chan struct{})})
	l := v.(*csuListing)
	if loaded {
		<-l.done
		return l
	}
	defer close(l.done)
	l.err = l.read(r, t, h)
	return l
}

func (l *csuListing) read(r *csuRepo, t *testing.T, h string) error {
	b, err := r.git("merge-base", "origin/main", h)
	diff, err2 := r.lines("diff", "--name-only", "--no-renames", b, h)
	cov, err3 := r.file(h, csuCov)
	if err = errors.Join(err, err2, err3); err != nil {
		return err
	}
	l.b, l.diff, l.cov = b, diff, cov
	wt, err := r.worktree(t, h)
	if err != nil {
		return err
	}
	l.listed, l.pkgs = map[string]string{}, map[string]bool{}
	for _, mod := range []string{"src/go", "src/sdk", "src/harness"} {
		run := func(args ...string) ([]string, error) {
			cmd := exec.Command("go", args...)
			cmd.Dir, cmd.Env = filepath.Join(wt, filepath.FromSlash(mod)), append(os.Environ(), "GOWORK=off")
			out, err := cmd.Output()
			return strings.Fields(string(out)), err
		}
		mp, err := run("list", "-m")
		ps, err2 := run("list", "-tags=", "./...")
		if err = errors.Join(err, err2); err != nil || len(mp) != 1 {
			return errors.Join(err, fmt.Errorf("go list in %s", mod))
		}
		l.listed[mod] = mp[0]
		for _, p := range ps {
			l.pkgs[p] = true
		}
	}
	return nil
}

// csuStartListing starts the listing of the block's passing WSL run's H' when
// the suite starts. TestE2E waits on csuListingBg before it returns, so the
// worktree's t.Cleanup is registered in time and runs only after go list ends.
var csuListingBg chan struct{}

func csuStartListing(t *testing.T) {
	csuListingBg = make(chan struct{})
	done := csuListingBg
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		csuOnce.Do(func() { csuRepoV, csuRepoErr = csuOpen() })
		if csuRepoErr != nil {
			return
		}
		if pass, _, err := (&csuState{r: csuRepoV}).passRun("WSL"); err == nil {
			csuListingOf(csuRepoV, t, pass.head)
		}
	}()
}

// expected is P-143 (3b)'s X(H') with F(p) on goos, from git and go list.
func (s *csuState) expected(h, goos string) (string, map[string]int, error) {
	l := csuListingOf(s.r, csuOuterT, h)
	if l.err != nil {
		return "", nil, l.err
	}
	b, diff, cov, listed, pkgs := l.b, l.diff, l.cov, l.listed, l.pkgs
	x := map[string]int{}
	for _, p := range diff {
		dir := path.Dir(p)
		if i := strings.Index(dir+"/", "/testdata/"); i >= 0 {
			dir = dir[:i]
		}
		for mod, mp := range listed {
			if dir != mod && !strings.HasPrefix(dir, mod+"/") {
				continue
			}
			if ip := mp + strings.TrimPrefix(dir, mod); pkgs[ip] {
				x[ip] = csuFloor(cov, ip, goos)
			}
		}
	}
	return b, x, nil
}

// ccProve is P-143 (3)'s whole proof by host's passing run, for goos: B, X(H')
// and F(p) recomputed, the run's output lines, and the clean chain after H'.
func (s *csuState) ccProve(host, goos string) error {
	if err := s.ccRecomputed(host, goos); err != nil {
		return err
	}
	if err := s.ccLines(host); err != nil {
		return err
	}
	return s.chainClean(host)
}

func (s *csuState) ccRecomputed(host, goos string) error {
	pass, list, err := s.passRun(host)
	if err != nil {
		return err
	}
	b, x, err := s.expected(pass.head, goos)
	if err != nil {
		return err
	}
	if !strings.Contains(list.text, "`"+b+"`") || !strings.Contains(pass.text, b) {
		return fmt.Errorf("the run on %.8s does not list B %s", pass.head, b)
	}
	listed := map[string]int{}
	for _, m := range regexp.MustCompile("(?m)^\\s+- `(github\\.com/[^`]+)`: F (\\d+)$").FindAllStringSubmatch(list.text, -1) {
		listed[m[1]], _ = strconv.Atoi(m[2])
	}
	if !csuMapsEqual(listed, x) {
		return fmt.Errorf("the run lists X and F %v, recomputed %v", listed, x)
	}
	return nil
}

func (s *csuState) ccLines(host string) error {
	pass, list, err := s.passRun(host)
	if err != nil {
		return err
	}
	x := map[string]int{}
	for _, m := range regexp.MustCompile("(?m)^\\s+- `(github\\.com/[^`]+)`: F (\\d+)$").FindAllStringSubmatch(list.text, -1) {
		x[m[1]], _ = strconv.Atoi(m[2])
	}
	re := regexp.MustCompile(`^changed-coverage: (\S+) (?:>= )?(\d+(?:\.\d+)?)% floor (\d+) (?:complete|partial\b.*)$`)
	seen := map[string]int{}
	for _, l := range strings.Split(pass.text, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "changed-coverage: ") {
			continue
		}
		m := re.FindStringSubmatch(l)
		if m == nil {
			return fmt.Errorf("the run printed %q", l)
		}
		f, _ := strconv.ParseFloat(m[2], 64)
		floor, _ := strconv.Atoi(m[3])
		if want, ok := x[m[1]]; !ok || floor != want || f < float64(want) {
			return fmt.Errorf("the run printed %q, want floor %d and at least it for a package of X", l, want)
		}
		seen[m[1]]++
	}
	for p := range x {
		if seen[p] != 1 {
			return fmt.Errorf("the run printed %d lines for %s", seen[p], p)
		}
	}
	if !strings.Contains(pass.text, "`exit: 0`") {
		return errors.New("the passing run does not record exit 0")
	}
	return nil
}

// fixesListed reads only forge-engineer commits (P-145 (5)); the crew-fix
// suffix is scenario 5's.
func (s *csuState) fixesListed() error {
	cs, err := s.r.lines("log", "--first-parent", "--no-merges", "--author="+csuEng, "--format=%H", "cae99e9b.."+s.r.head)
	if err != nil {
		return err
	}
	blk := csuBlock(s.r.body, "Lanes-end fixes (P-143)")
	if len(cs) == 0 {
		if !strings.HasPrefix(blk, "**Lanes-end fixes (P-143).** none") {
			return errors.New("no lanes-end fix exists and the block does not read none")
		}
		return nil
	}
	var bad []string
	for _, c := range cs {
		if n := strings.Count(blk, c[:8]); n != 1 {
			ae, _, _ := s.r.commit(c)
			bad = append(bad, fmt.Sprintf("%.8s (%s) is listed %d times in the Lanes-end fixes (P-143) block", c, ae, n))
		} else if err := s.fixShape(c); err != nil {
			bad = append(bad, err.Error())
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	if line := csuEntries(blk, cs[0]); !strings.Contains(line, "passed") {
		return fmt.Errorf("the newest lanes-end fix %.8s is not listed as passed", cs[0])
	}
	return nil
}

func (s *csuState) chainClean(host string) error {
	pass, _, err := s.passRun(host)
	if err != nil {
		return err
	}
	fp, err := s.r.lines("rev-list", "--first-parent", s.r.head)
	if err != nil || !slices.Contains(fp, pass.head) {
		return errors.Join(err, fmt.Errorf("H' %.8s is not on the head's first-parent chain", pass.head))
	}
	h0, suffix, err := s.h0()
	if err != nil {
		return err
	}
	tail, err := s.r.lines("rev-list", "--first-parent", "--reverse", h0+".."+s.r.head)
	if err != nil || !slices.Equal(tail, suffix) {
		return errors.Join(err, fmt.Errorf("first-parent H0 %.8s..H prints %v, the crew-fix suffix is %v", h0, tail, suffix))
	}
	cs, err := s.r.lines("rev-list", "--first-parent", "--reverse", pass.head+".."+h0)
	if err != nil {
		return err
	}
	fmt.Printf("    H' %.8s, H0 %.8s: %d clean merges, then %d crew fixes\n", pass.head, h0, len(cs), len(suffix))
	var bad []string
	prev := pass.head
	for _, c := range cs {
		if err := s.r.cleanMerge(c, prev); err != nil {
			bad = append(bad, err.Error())
		}
		prev = c
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

// windowsCC applies P-143 (3a): when a lanes-end fix after cae99e9b changes a
// .go file, the Windows lane host needs the same passing proof as WSL. The
// crew-fix suffix is no lanes-end fix; its coverage is P-145 (3)'s.
func (s *csuState) windowsCC() error {
	cs, err := s.r.lines("log", "--first-parent", "--no-merges", "--author="+csuEng, "--format=%H", "cae99e9b.."+s.r.head)
	if err != nil {
		return err
	}
	var goFix []string
	for _, c := range cs {
		names, err := s.r.lines("diff", "--name-only", c+"^", c)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(names, func(n string) bool { return strings.HasSuffix(n, ".go") }) {
			goFix = append(goFix, c[:8])
		}
	}
	if len(goFix) == 0 {
		return nil
	}
	if err := s.ccProve("Windows", "windows"); err != nil {
		return fmt.Errorf("lanes-end fixes %v change .go files, so the Windows lane host needs a passing changed-coverage run: %w", goFix, err)
	}
	return nil
}

// ---- Wiring -------------------------------------------------------------------

func csuKeywords() error {
	b, err := os.ReadFile(csuFeature)
	if err != nil {
		return err
	}
	if pfoKW == nil {
		pfoKW = map[string][]string{}
	}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			pfoKW[cur] = nil
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				pfoKW[cur] = append(pfoKW[cur], strings.TrimSpace(k))
			}
		}
	}
	return nil
}

func InitializeScenario_senders_uploads_importer_and_updater_consented_session_upload_and_feedback_upload(ctx *godog.ScenarioContext) {
	s := &csuState{cuState: &cuState{w: newM5World(csuOuterT)}}
	(&pfoTrace{}).register(ctx)
	m5SharedSteps(ctx, s.w)
	step := ctx.Step

	step(`^an upload sink on loopback$`, func() error { return s.sinkOnLoopback(false) })
	step(`^an upload sink on loopback that holds every request after the first$`, func() error { return s.sinkOnLoopback(true) })
	step(`^the temp home's session "([^"]*)" holds (\d+) events in its modernc store$`, func(id string, n int) error { return s.sessionHolds(id, n) })
	step(`^the upload of events 0\.\.(\d+) is previewed$`, func(n int) error { return s.previewed(n) })
	step(`^(\d+) more events are appended to "([^"]*)"$`, func(n int, id string) error { return s.appended(n, id) })
	step(`^the upload sink has received (\d+) requests$`, func(n int) error { return s.requests(n) })
	step(`^the preview is authorised$`, func() error { return s.authorised() })
	step(`^the upload ends "([^"]*)"$`, func(why string) error { return s.ends(why) })
	step(`^the upload sink received the records of events 0\.\.(\d+), each once and in order$`, s.sinkSeqs)
	step(`^the digest of what the upload sink received equals the preview digest$`, func() error { return s.digestMatches() })

	step(`^an upload host process authorised the upload of events 0\.\.30 of 40 in batches of 10$`, func() error { return s.hostAuthorised() })
	step(`^the launcher kills the upload host once the second batch is held$`, func() error { return s.killedAfterFirstBatch() })
	step(`^the killed upload is still authorised with its watermark after the first batch of (\d+)$`, s.watermark)
	step(`^the shipped dsh web starts on the same home with session-upload on toward the upload sink$`, func() error { return s.dshRestarted() })
	step(`^dsh's upload ends "([^"]*)"$`, func(why string) error { return s.dshEnds(why) })
	step(`^instead a fresh temporary dsh home and an upload sink on loopback that holds every request after the first$`, s.freshLeg)
	step(`^the upload host restarts with a redactor added on the same home$`, func() error { return s.restarted("resume-redactor-added") })
	step(`^the restarted upload ends "([^"]*)"$`, func(why string) error { return s.endedAs(why) })

	step(`^a feedback draft on the temp home's session "([^"]*)" of (\d+) events with "attach session" ticked$`, s.feedbackDraft)
	step(`^the feedback is submitted without Authorise$`, s.submit)
	step(`^the feedback request carries no session records and no upload$`, s.noUpload)
	step(`^the attachment's preview is authorised and the feedback is submitted again$`, s.attachAndSubmit)
	step(`^the feedback request carries the authorised digest and no session records$`, s.carriesDigest)

	step(`^a preview of (\d+) records whose record (\d+) a redactor withheld$`, s.panelPreview)
	step(`^the session panel of "([^"]*)" is rendered for its owner$`, s.renderPanel)
	step(`^the HTML equals testdata/upload_panel\.golden$`, s.panelGolden)
	step(`^the panel shows the 30 records, their count, the digest and the confirm button carrying that preview$`, s.panelShows)
	step(`^rendering the panel authorised nothing$`, s.panelAuthorisedNothing)

	step(`^this stage's PR head with full history and origin/main fetched, and its description read with gh pr view$`, s.prRead)
	step(`^the Integration \(P-82\) block's rounds are read against git$`, s.readIntegration)
	step(`^\(r\)'s diff touches only persisted\.notes and the e2e README\.md and only moves`, s.rMoves)
	step(`^the three session-upload lines sit directly after feedback/withdrawn 0->1 at \(r\) and at the head$`, s.afterWithdrawn)
	step(`^each reorder-kind commit lies within its round`, s.reorderKind)
	step(`^each round's merge has <p> as parent 1`, s.roundMerges)
	step(`^every other merge after \(r\) on the first-parent chain is a clean Forge merge`, s.otherMerges)
	step(`^every lockbusy- log committed before E is named`, s.lockbusyNamed)
	step(`^persisted\.golden holds main's search/request line`, s.goldenSorted)
	step(`^the five packages' tests, skipping only Stage 5\.6's TestReleaseResumeDoesNotRestoreAnAttachedPlugin \(P-146 \(1\)\), report ok on the head$`, s.packagesOK)
	step(`^every non-merge commit after E is a listed lanes-end fix, a crew-fix suffix commit of P-145 \(1\) or a records or refusal commit of E$`, s.afterE)
	step(`^#762's comments are read with gh api, and the one Crew fixes index \(P-145\) comment points to the Crew fixes \(P-145\) comment and its output parts$`, s.crewIndexed)
	step(`^that comment lists each commit after cae99e9b once, oldest first, as a clean Forge merge or as a suffix commit with its name-status and its P-135 \(3c\) finding$`, s.crewListed)
	step(`^its P-134 \(5e\) checks on the squash commit exited 0, each output rebuilds to its sha256sum and count, and the selections and verdicts follow from those outputs$`, s.crewChecks)
	step(`^it records P-145 \(3\)'s coverage pass for internal/session/upload and internal/ui/feedbackui, and a rerun on the squash commit passes too$`, s.crewCoverage)

	step(`^E, the Main repairs \(P-94\) block and E's Windows record are read against git$`, func() error { _, _, err := s.record(); return err })
	step(`^the grep of the soffice CoverageDebt entry on E prints nothing$`, s.sofficeGone)
	step(`^the Main repairs \(P-94\) block names a repair of that entry`, s.repairShape)
	step(`^the Windows record prints the soffice package at 85% or more on line (\d+)`, func(n int) error { return s.recordMeasures(csuSoffice, n) })

	step(`^S9, K1, K2 and E are read from git and the Forge gates and Lanes blocks$`, s.readGates)
	step(`^S9 is exactly one hash and S9, 3c1706b6, ee77882f, K1 and K2 are ancestors of E$`, s.ancestors)
	step(`^K1 adds only the a825f821 run's outer log and record`, s.k1k2)
	step(`^the Forge gates block records K2's grep`, s.k2Proof)
	step(`^E is a single-parent forge-engineer commit`, s.eShape)
	step(`^each commit of ee77882f\.\.E is listed as`, s.classified)
	step(`^Forge's gates on E passed and both red runs on ee77882f are listed`, s.gatesPassed)
	step(`^the Lanes block lists the a825f821 run as superseded`, s.superseded)
	step(`^the Windows record prints no failing coverage line for human/feedback$`, func() error { return s.recordMeasures(csuFb, 0) })
	step(`^no commit of ee77882f\.\.E edits the lanediag or ackprobe tests$`, s.testsUntouched)

	step(`^the -0440c33- files, the commits after cae99e9b and the P-143 blocks are read against git$`, func() error {
		if len(s.ccRuns()) == 0 || csuBlock(s.r.body, "Lanes-end fixes (P-143)") == "" {
			return errors.New("the description lacks the Changed coverage (P-143) or Lanes-end fixes (P-143) block")
		}
		return nil
	})
	step(`^the head lists exactly the six -0440c33- names under runs/`, s.sixNames)
	step(`^the Windows record's lines 2, 1637 and 1725 and its last line are`, s.recordLines)
	step(`^no first-parent non-merge commit after cae99e9b adds a file under runs/$`, s.noAddsAfterRecords)
	step(`^the Lanes end \(P-143\) block names E, the record, cae99e9b`, s.lanesEnd)
	step(`^the Changed coverage \(P-143\) block's passing WSL run lists B`, func() error { return s.ccRecomputed("WSL", "linux") })
	step(`^that run exited 0 with exactly one changed-coverage line per package`, func() error { return s.ccLines("WSL") })
	step(`^that run's H' is on the head's first-parent chain, every commit of H'\.\.H0 is a clean Forge merge and H0\.\.H is exactly the crew-fix suffix$`, func() error { return s.chainClean("WSL") })
	step(`^when a lanes-end fix after cae99e9b changes a \.go file, the block's passing Windows run passes the same`, s.windowsCC)
	step(`^every forge-engineer non-merge commit after cae99e9b is listed once in the Lanes-end fixes`, s.fixesListed)
	step(`^when the crew-fix suffix is on the chain, the Crew fixes \(P-145\) comment on #762 records P-145 \(3\)'s coverage pass for internal/session/upload and internal/ui/feedbackui$`, s.crewCoverage)
}

func TestE2E_senders_uploads_importer_and_updater_consented_session_upload_and_feedback_upload(t *testing.T) {
	csuOuterT = t
	if err := csuKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_consented_session_upload_and_feedback_upload",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_consented_session_upload_and_feedback_upload,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{csuFeature},
			TestingT: t,
			Strict:   true,
			Output:   io.Discard,
		},
	}
	if csuSelected(csuPackagesRow) {
		csuStartPackages(t)
	}
	if csuSelected(csuPackagesRow) || csuSelected(csuCrewRow) || os.Getenv("CSU_CREW_FIXES_OUT") != "" {
		csuStartCrew(t)
	}
	if csuSelected(csuCrewRow) {
		csuStartListing(t)
	}
	code := suite.Run()
	if csuListingBg != nil {
		<-csuListingBg
	}
	if csuPkgs.done != nil {
		<-csuPkgs.done
	}
	if csuCrewBg.done != nil {
		<-csuCrewBg.done
		if csuCrewBg.err != nil && os.Getenv("CSU_CREW_FIXES_OUT") != "" {
			t.Errorf("the crew-fix checks on the squash commit: %v", csuCrewBg.err)
		}
	}
	if code != 0 {
		t.Fatal("the consented session upload and feedback upload scenarios failed")
	}
}
