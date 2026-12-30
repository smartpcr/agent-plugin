//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

// Stage 23.1 (P-273): the e2e suite of the upload resume, language and host notice repairs.
// Scenarios 1 to 6 run the product from two tests of this suite, which an overlay adds to
// the packages internal/cli and internal/session/upload. They build on those packages' own
// test fixtures and only print what they saw; the steps judge it. The browser scenarios run
// the stage's own lane tests. The command runner, the gh reads and the step trace are
// Stage 22.1's (mcr).

const (
	ulnName    = "rehearsal_finding_repair_recovery_upload_resume_language_and_host_notice_repair_on_main"
	ulnE2E     = "src/harness/test/e2e/harness-DSH-M5/" + ulnName
	ulnHeading = "## Rehearsal repairs (P-273)"

	// The PR is merged, so its head X is fixed. The live scenarios hold it to what gh reports.
	ulnPR = 1052
	ulnX  = "4beb0ba0e21a57aa14424081e18040d149c83496"

	ulnUpload  = "src/harness/internal/session/upload/"
	ulnWeb     = "src/harness/internal/testkit/web/"
	ulnStore   = "src/harness/internal/session/store/allevents/testdata/persisted."
	ulnReconf  = "needs-reconfirmation"
	ulnDone    = "completed"
	ulnRecords = 8 // of each upload that ulnUploadProbe makes; the first window has 4

	ulnA, ulnB, ulnC = "secret://uploadtest/a", "secret://uploadtest/b", "secret://uploadtest/c"
	// ulnCred has a shape that the baseline redactor masks by itself.
	ulnCred = "sk-uploadtestABCDEFGHIJKLMNOP"

	ulnSecond, ulnOwner = "TestLaneSecondBrowserFollowsTheStoredLanguage", "TestLaneOwnerChoosesTheLanguage"
	ulnStop, ulnUnload  = "TestLaneKeepsTheHostNoticeThroughAStop", "TestProductInABrowser"
	ulnKilled, ulnOld   = "TestUploadResumesAfterTheHostIsKilled", "TestUploadOfAnOldHostEndsUnsent"
)

var (
	uln *mcrSuite

	// ulnKept are the resume tests that P-273 (2) leaves as they are, by file.
	ulnKept = map[string][]string{
		"upload_test.go":    {"TestRestartResumesOnlyOnUnchangedFingerprint", "TestOffSwitchEndsCancelledNotResumed"},
		"component_test.go": {"TestOnlyOneServiceOnAHomeResumesAnUpload", "TestComponentResumesAnAuthorisedUploadAtLoad"},
	}

	// ulnImports is what the import below each of bcwLines imports, by P-280's table.
	ulnImports = map[string]string{
		"src/harness/internal/testkit/browser/browser_chromium_test.go":           "internal/testkit/procwait",
		"src/harness/internal/testkit/scenarios/xforge_browser_scenario_test.go":  "internal/testkit/browser",
		"src/harness/internal/testkit/scenarios/xforge_requests_scenario_test.go": "internal/testkit/browser",
	}
)

// ---- scenarios 1 and 2: the built dsh, killed and started again ----

// ulnProcessProbe kills a host in the middle of an upload, for each case on a home of its
// own, starts the built dsh on it again and prints what the log and the receiver have.
const ulnProcessProbe = `package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
)

func TestUlnProbe(t *testing.T) {
	const other = "wB3nYtGcHsJ6uFx1"
	for _, c := range []struct {
		name, zulu, now string
		set, old        bool
	}{
		{"same", valueZulu, "", false, false},
		{"a", valueZulu, other, true, false},
		{"b", valueZulu, "", true, false},
		{"c", valueAlpha, other, true, false},
		{"d", valueZulu, "", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newUploadRun(t, valueAlpha, c.zulu)
			exe := dshbin.Path(t)
			if c.old {
				exe = os.Getenv("DSH_TEST_LEGACY_BIN")
			}
			r.start(exe)
			r.converse()
			r.authorise()
			r.kill()
			killed, came := r.read(), r.received()
			if c.set {
				r.set(refZulu, c.now)
			}
			before := len(r.hostLog())
			l := r.restart()
			st := r.state()
			requests, bodies := r.collector.seen()
			seqs := [][]event.Seq{}
			for _, q := range requests {
				var s []event.Seq
				for _, rec := range q {
					s = append(s, rec.Seq)
				}
				seqs = append(seqs, s)
			}
			masked := func(recs []upload.Record) bool {
				b, _ := json.Marshal(recs)
				return strings.Contains(string(b), "alone [redacted] and [redacted] joined [redacted] end")
			}
			after := slices.Concat(requests[came:]...)
			leaks, log := []string{}, r.hostLog()
			for _, v := range r.had {
				for where, text := range map[string]string{"event": strings.Join(l.events, " "), "log": log, "request": bodies} {
					if strings.Contains(text, v) {
						leaks = append(leaks, where)
					} else if where == "request" && (strings.Contains(text, v[:8]) || strings.Contains(text, v[8:])) {
						leaks = append(leaks, "half in a request")
					}
				}
			}
			b, err := json.Marshal(map[string]any{
				"Case": c.name, "Program": fileSum(t, exe), "Overlap": len(valueAlpha) == len(valueZulu) && valueAlpha[8:] == valueZulu[:8] && strings.Contains(killed.raw, r.prompt),
				"KilledDelivered": killed.delivered, "KilledEnded": killed.ended, "KilledAuthorised": killed.authorised, "KilledFields": strings.Contains(strings.Join(killed.events, " "), "masked_"),
				"Came": came, "CameAfter": r.received(), "Seqs": seqs, "Through": r.confirm.Get("through"),
				"Ended": l.ended, "Authorised": l.authorised, "Refs": l.refs, "Phase": string(st.Phase), "Reason": string(st.Reason), "Next": st.Next,
				"Whole":     upload.Digest(slices.Concat(requests[0], after)) == r.confirm.Get("digest"),
				"HeldAgain": len(after) >= len(requests[1]) && upload.Digest(after[:len(requests[1])]) == upload.Digest(requests[1]),
				"Masked":    []bool{masked(slices.Concat(requests[:came]...)), masked(after)},
				"Why":       strings.Contains(log[before:], "needs to be confirmed again"), "Leaks": leaks,
			})
			if err != nil {
				t.Fatal(err)
			}
			fmt.Printf("ULN %s\n", b)
		})
	}
}
`

type ulnKill struct {
	Case, Program, Through, Phase, Reason        string
	Overlap, KilledFields, Whole, HeldAgain, Why bool
	KilledDelivered                              []int
	KilledEnded, Ended, Refs, Leaks              []string
	KilledAuthorised, Authorised                 int
	Came, CameAfter, Next                        int
	Seqs                                         [][]int
	Masked                                       []bool
}

// window is the seq of the last record of the first window.
func (k ulnKill) window() (int, error) {
	if len(k.Seqs) < 2 || len(k.Seqs[0]) != 4 || k.Came != 2 {
		return 0, fmt.Errorf("%s: %d requests before the kill with the records %v, want a window of 4 and the held one", k.Case, k.Came, k.Seqs)
	}
	return k.Seqs[0][3], nil
}

func ulnKilledRight(k ulnKill) error {
	w, err := k.window()
	if err != nil {
		return err
	}
	if !k.Overlap || k.KilledAuthorised != 1 || len(k.KilledEnded) != 0 || len(k.KilledDelivered) == 0 || k.KilledDelivered[len(k.KilledDelivered)-1] != w {
		return fmt.Errorf("%s: the kill left %+v, want the overlapping values in the raw log, one authorised, delivered through %d and no end", k.Case, k, w)
	}
	return nil
}

func ulnResumed(k ulnKill) error {
	if !slices.Equal(k.Ended, []string{ulnDone}) || k.Authorised != 1 || k.Phase != "ended" || k.Reason != ulnDone {
		return fmt.Errorf("the upload ended %q in phase %q for %q with %d authorisations, want completed with the one", k.Ended, k.Phase, k.Reason, k.Authorised)
	}
	return nil
}

// ulnRest: the requests after the restart carry every seq behind the first window.
func ulnRest(k ulnKill) error {
	w, err := k.window()
	if err != nil {
		return err
	}
	through, err := strconv.Atoi(k.Through)
	if err != nil {
		return err
	}
	var want []int
	for i := w + 1; i <= through; i++ {
		want = append(want, i)
	}
	if got := slices.Concat(k.Seqs[k.Came:]...); !slices.Equal(got, want) || !k.Whole {
		return fmt.Errorf("the records after the restart are %v, want %v once each and the confirmed digest (%v)", got, want, k.Whole)
	}
	return nil
}

func ulnTwice(k ulnKill) error {
	if _, err := k.window(); err != nil {
		return err
	}
	var both []int
	after := slices.Concat(k.Seqs[k.Came:]...)
	for _, s := range slices.Concat(k.Seqs[:k.Came]...) {
		if slices.Contains(after, s) {
			both = append(both, s)
		}
	}
	if !k.HeldAgain || !slices.Equal(both, k.Seqs[1]) {
		return fmt.Errorf("the records %v arrived twice, want those of the held request %v, unchanged (%v)", both, k.Seqs[1], k.HeldAgain)
	}
	return nil
}

func ulnUnsent(k ulnKill) error {
	w, err := k.window()
	if err != nil {
		return err
	}
	if !slices.Equal(k.Ended, []string{ulnReconf}) || k.Phase != "ended" || k.Reason != ulnReconf || k.Next != w+1 {
		return fmt.Errorf("%s: the upload ended %q and folds to %q, %q, next %d; want %s with next %d", k.Case, k.Ended, k.Phase, k.Reason, k.Next, ulnReconf, w+1)
	}
	return nil
}

// ---- scenarios 3 to 6: two services on one log ----

// ulnUploadProbe makes the upload of each case it is given and prints what came of it.
const ulnUploadProbe = `package upload

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

type ulnCase struct {
	Name, First, Second, Wrote, Ensure string
	Texts                              map[int]string
	Values, Change                     map[string]string
	Use, Later                         []string
	Same                               bool
	Do                                 map[string]map[int]string
}

type ulnFact struct {
	Case, Reason, Refused, Why, At   string
	Left                             []int
	First, FirstRecords, More, Masks int
	Changes                          int
	Whole, Confirmed                 bool // all of the confirmed records, or the first of them
	SameDigest, SameRules            bool
	Asked, Refs, Got                 []string
	Leaks                            [][2]string
}

func TestUlnProbe(t *testing.T) {
	b, err := os.ReadFile(os.Getenv("ULN_CASES"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []ulnCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) { ulnOne(t, c) })
	}
}

func ulnOne(t *testing.T, c ulnCase) {
	r := newRig(t)
	r.texts(t, c.Texts)
	r.secrets(t, c.Values)
	f, places := ulnFact{Case: c.Name}, map[string]string{}
	during := func(h *host, pass string) {
		h.atRecord = func(seq event.Seq) {
			switch do := c.Do[pass][int(seq)]; do {
			case "":
				return
			case "none":
				h.mount(nil)
			case "empty":
				h.mount(secret.NewStore())
			case "back":
				h.mount(h.st)
			default:
				h.use(do)
			}
			f.Changes++
		}
	}
	var shown []Record
	preview := func(h *host, name string) Preview {
		p := h.preview()
		shown = slices.Clone(h.svc.cache.records)
		f.Masks = p.Masked[BaselineID]
		for _, rec := range h.svc.cache.records {
			places[name] += string(rec.Payload)
		}
		return p
	}
	h := r.host(t, c.First)
	h.use(c.Use...)
	during(h, "preview")
	p := preview(h, "preview")
	during(h, "consent")
	if c.Ensure != "" {
		h.atEnsure = func() { h.use(c.Ensure) }
	}
	hosts, last := []*host{h}, h
	if c.Second == "" {
		if _, err := h.svc.Authorise(bg, p); err != nil {
			f.Why = err.Error()
			if herr.Has(err, ReasonChanged) {
				f.Refused = string(ReasonChanged)
			}
			f.Left = []int{len(r.uploadEvents(t)), r.sink.Count(), h.ensured}
			h.atRecord = nil
			h.mount(h.st)
			p = preview(h, "new preview")
			if _, err := h.svc.Authorise(bg, p); err != nil {
				t.Fatal(err)
			}
		}
	} else {
		switch c.Wrote {
		case "":
			h.stopped(p)
		case "older":
			h.wrote(p, func(*Authorised) {})
		default:
			h.wrote(p, func(a *Authorised) { a.MaskedAt = c.Wrote })
		}
		f.First, f.FirstRecords = r.sink.Count(), len(received(t, r.sink))
		last = r.host(t, c.Second)
		hosts = append(hosts, last)
		if c.Same {
			last.mount(h.st)
		}
		last.use(c.Later...)
		r.secrets(t, c.Change)
		during(last, "resume")
		if _, err := last.svc.Resume(bg, r.sess.ID()); err != nil {
			t.Fatal(err)
		}
	}
	f.Reason = string(waitEnded(t, last.svc, r.sess.ID()).Reason)
	f.Asked = last.asked
	got := received(t, r.sink)
	f.More, f.Whole = r.sink.Count()-f.First, Digest(got) == p.Digest
	f.Confirmed = Digest(shown) == p.Digest && len(got) <= len(shown) && Digest(got) == Digest(shown[:len(got)])
	for _, rec := range got {
		var n note
		if err := json.Unmarshal(rec.Payload, &n); err != nil {
			t.Fatal(err)
		}
		f.Got = append(f.Got, n.Text)
	}
	a := r.authorised(t)
	f.Refs, f.At = a.MaskedRefs, a.MaskedAt
	last.atRecord = nil
	again := last.preview()
	f.SameDigest, f.SameRules = again.Digest == a.Digest, again.Fingerprint == a.Fingerprint

	places["event"] = strings.Join(r.uploadEvents(t), " ")
	for _, q := range r.sink.Requests() {
		places["request"] += string(q.Body)
	}
	for _, h := range hosts {
		places["log"] += h.log.String()
	}
	for _, values := range []map[string]string{c.Values, c.Change} {
		for _, v := range values {
			for where, text := range places {
				if v != "" && strings.Contains(text, v) {
					f.Leaks = append(f.Leaks, [2]string{where, v})
				}
			}
		}
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("ULN %s\n", b)
}
`

// ulnCase is one upload of ulnUploadProbe. First and Second name what the two services'
// roots have for the secret store; without Second the one service goes on to the end.
type ulnCase struct {
	Name, First, Second string
	Wrote               string            // "older", or the masked_at of a written event
	Ensure              string            // a reference used by Identity.Ensure
	Texts               map[int]string    // by record
	Values, Change      map[string]string // by reference: at consent, and before the resume; "" removes one
	Use, Later          []string          // used through the first store before the preview, and through the second
	Same                bool              // the second service has the first one's store
	Do                  map[string]map[int]string
}

type ulnFact struct {
	Case, Reason, Refused, Why, At   string
	Left                             []int // upload events, requests and identifiers after a refusal
	First, FirstRecords, More, Masks int
	Changes                          int
	Whole, Confirmed                 bool // all of the confirmed records, or the first of them
	SameDigest, SameRules            bool
	Asked, Refs, Got                 []string
	Leaks                            [][2]string // place and value
}

const ulnStoreIn, ulnNoStore, ulnNoReg = "a store", "no store mounted", "NewRegistry(nil)"

// ulnMarks is P-273 (2)'s masked_refs and masked_at over the notes of c, from every
// reference that was released by the consent's cut-off.
func ulnMarks(c ulnCase) (refs []string, at string) {
	released := slices.Clone(c.Use)
	for _, do := range slices.Collect(maps.Values(c.Do["consent"])) {
		if strings.HasPrefix(do, "secret://") {
			released = append(released, do)
		}
	}
	slices.Sort(released)
	var lines []string
	for _, ref := range slices.Compact(released) {
		found := false
		for i := range ulnRecords {
			payload := fmt.Sprintf(`{"text":"note %d %s"}`, i, c.Texts[i])
			for from := 0; from < len(payload); from++ {
				if strings.HasPrefix(payload[from:], c.Values[ref]) {
					lines, found = append(lines, fmt.Sprintf("%s %d %d %d value\n", ref, i, from, len(c.Values[ref]))), true
				}
			}
		}
		if found {
			refs = append(refs, ref)
		}
	}
	slices.Sort(lines)
	return refs, ulnHash(lines...)
}

func ulnHash(lines ...string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(strings.Join(lines, ""))))
}

// ulnEnds judges what every case of scenarios 3 to 6 has in common: the end, the requests
// after the first window, what authorised says, and that the case really happened.
func ulnEnds(c ulnCase, f ulnFact, reason string) error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(c.Name+": "+format, a...)) }
	if f.Reason != reason {
		bad("the upload ended %q, want %q", f.Reason, reason)
	}
	if done := len(f.Got) == ulnRecords && f.Whole; done != (reason == ulnDone) {
		bad("%d records received with the confirmed digest %v, and the upload %s", len(f.Got), f.Whole, reason)
	}
	if !f.Confirmed {
		bad("the records received are not the first %d of the confirmed preview: %q", len(f.Got), f.Got)
	}
	if reason != ulnDone && f.More != 0 {
		bad("%d requests after the first window", f.More)
	}
	if c.Second != "" && c.Wrote == "" && (f.First != 1 || f.FirstRecords != 4) {
		bad("the first window is %d requests with %d records, want 1 with 4", f.First, f.FirstRecords)
	}
	if refs, at := ulnMarks(c); c.Wrote == "" && (!slices.Equal(f.Refs, refs) || f.At != at) {
		bad("authorised has masked_refs %v and masked_at %s, want %v and %s", f.Refs, f.At, refs, at)
	} else if c.Wrote == "older" && (f.Refs != nil || f.At != "") || strings.HasPrefix(c.Wrote, "sha256:") && (f.Refs != nil || f.At != c.Wrote) {
		bad("the written event has masked_refs %v and masked_at %q", f.Refs, f.At)
	}
	want := 0
	for _, do := range c.Do {
		want += len(do)
	}
	if f.Changes != want {
		bad("the redactor acted %d times, want %d", f.Changes, want)
	}
	return errors.Join(errs...)
}

// ulnHides: no event and no log line holds a value, and nothing at all holds one that was
// released at consent, that the baseline masks by its shape, or, after a refusal, one that
// is not the refused preview's own.
func ulnHides(c ulnCase, f ulnFact) error {
	var errs []error
	for _, l := range f.Leaks {
		where, v := l[0], l[1]
		released := slices.ContainsFunc(c.Use, func(ref string) bool { return c.Values[ref] == v })
		if where == "event" || where == "log" || released || v == ulnCred || f.Refused != "" && where != "preview" {
			errs = append(errs, fmt.Errorf("%s: the %s holds %q", c.Name, where, v))
		}
	}
	return errors.Join(errs...)
}

// ulnRefused: the consent was refused by the cut-off. Authorise compares the digest first
// and says so in other words, so this answer means that the digest of its pass was equal.
func ulnRefused(c ulnCase, f ulnFact) error {
	if f.Refused != "upload/"+ulnReconf || !strings.Contains(f.Why, "changed while they were redacted") || !slices.Equal(f.Left, []int{0, 0, 0}) {
		return fmt.Errorf("%s: Authorise answered %q %q and left %v events, requests and identifiers; want a refusal for the values and nothing", c.Name, f.Refused, f.Why, f.Left)
	}
	return nil
}

func ulnResumes() []ulnCase {
	const shared, long = "shared-value-1", "AAAA-bbbb-CCCC"
	type m = map[string]string
	at := func(v string) map[int]string { return map[int]string{1: v, 6: v} }
	both, one := []string{ulnA, ulnB}, []string{ulnA}
	list := []ulnCase{
		{Name: "a", Texts: at(shared), Values: m{ulnA: shared, ulnB: shared}, Use: both, Change: m{ulnB: "another-value"}},
		{Name: "b", Texts: map[int]string{1: "first-value", 5: "other-value"}, Values: m{ulnA: "first-value", ulnB: "other-value"}, Use: both, Change: m{ulnA: "other-value", ulnB: "first-value"}},
		{Name: "c", Texts: at(long), Values: m{ulnA: long, ulnB: "bbbb"}, Use: both, Change: m{ulnB: "CCCC"}},
		{Name: "d", Texts: at(long), Values: m{ulnA: long, ulnB: "bbbb"}, Use: both, Change: m{ulnA: "XXXX-bbbb-YYYY"}},
		{Name: "e", Texts: at(shared), Values: m{ulnA: shared}, Use: one, Change: m{ulnA: "another-value"}},
		{Name: "f", Texts: at(ulnCred), Values: m{ulnA: ulnCred}, Use: one, Change: m{ulnA: "another-value"}},
		{Name: "g", Texts: at(ulnCred), Values: m{ulnA: ulnCred}, Use: one, Wrote: "older", Change: m{ulnA: "another-value"}},
		{Name: "h", Wrote: "older"},
		{Name: "i", Texts: at(shared), Values: m{ulnA: shared, ulnC: shared}, Use: one, Later: []string{ulnC}},
		{Name: "j", Texts: at(ulnCred), Values: m{ulnC: ulnCred}, Later: []string{ulnC}},
		{Name: "k", Texts: at(shared), Values: m{ulnA: shared, ulnB: shared}, Use: both, Later: []string{ulnB}, Change: m{ulnB: "another-value"}},
		{Name: "a unchanged", Texts: at(shared), Values: m{ulnA: shared, ulnB: shared}, Use: both},
		{Name: "c unchanged", Texts: at(long), Values: m{ulnA: long, ulnB: "bbbb"}, Use: both},
		{Name: "i not used", Texts: at(shared), Values: m{ulnA: shared, ulnC: shared}, Use: one},
		{Name: "j not used", Texts: at(ulnCred), Values: m{ulnC: ulnCred}},
		{Name: "in no record, changed", Texts: at(shared), Values: m{ulnA: shared, ulnC: "nowhere"}, Use: []string{ulnA, ulnC}, Change: m{ulnC: "nowhere else"}},
		{Name: "in no record, used", Texts: at(shared), Values: m{ulnA: shared, ulnC: "nowhere"}, Use: one, Later: []string{ulnC}},
		{Name: "overlap", Texts: map[int]string{5: "abcXYZdef"}, Values: m{ulnA: "abcXYZ", ulnB: "XYZdef"}, Use: []string{ulnB, ulnA}},
	}
	for i := range list {
		list[i].First, list[i].Second = ulnStoreIn, ulnStoreIn
	}
	return list
}

func ulnConsents() []ulnCase {
	const v = "released-late"
	use := map[string]map[int]string{"consent": {3: ulnB}}
	list := []ulnCase{
		{Name: "a", Texts: map[int]string{1: v}, Do: use},
		{Name: "b", Texts: map[int]string{1: v, 5: v}, Do: use},
		{Name: "c", Texts: map[int]string{1: v}, Use: []string{ulnA}, Do: use},
		{Name: "d", Do: use},
		{Name: "e", Texts: map[int]string{1: v}, Ensure: ulnB, Second: ulnStoreIn, Same: true},
	}
	for i := range list {
		list[i].First, list[i].Values = ulnStoreIn, map[string]string{ulnA: v, ulnB: v}
	}
	return list
}

func ulnPasses() []ulnCase {
	const v = "store-goes-away"
	type do = map[string]map[int]string
	back, other := map[int]string{3: "none", 5: "back"}, map[int]string{3: "empty", 5: "back"}
	list := []ulnCase{
		{Name: "a", Do: do{"preview": back, "consent": back}},
		{Name: "b", Do: do{"consent": back}},
		{Name: "c", Do: do{"preview": other, "consent": other}},
		{Name: "d", Do: do{"consent": {3: "none"}}},
		{Name: "e", Do: do{"consent": {3: "empty"}}},
		{Name: "f", Do: do{"resume": back}, Second: ulnStoreIn},
		{Name: "g", Do: do{"resume": {3: "none"}}, Second: ulnStoreIn},
	}
	for i := range list {
		list[i].First, list[i].Use = ulnStoreIn, []string{ulnA}
		list[i].Texts, list[i].Values = map[int]string{1: v, 4: v}, map[string]string{ulnA: v}
	}
	return list
}

func ulnMissing() []ulnCase {
	const v = "stands-in-a-record"
	in := []string{ulnA}
	list := []ulnCase{
		{Name: "a", First: ulnNoReg, Second: ulnNoReg},
		{Name: "b", First: ulnNoStore, Second: ulnNoStore},
		{Name: "c", First: ulnStoreIn, Use: []string{ulnC}, Second: ulnNoStore},
		{Name: "d", First: ulnNoStore, Second: ulnStoreIn},
		{Name: "e", First: ulnNoStore, Second: ulnStoreIn, Later: in},
		{Name: "f", First: ulnStoreIn, Use: in, Second: ulnNoStore},
		{Name: "g", First: ulnStoreIn, Use: in, Second: ulnStoreIn, Change: map[string]string{ulnA: ""}},
		{Name: "h", First: ulnNoStore, Wrote: ulnHash(ulnA + " 1 16 18 value\n"), Second: ulnNoStore},
	}
	for i := range list {
		list[i].Texts, list[i].Values = map[int]string{1: v}, map[string]string{ulnA: v, ulnC: "stands-in-none"}
	}
	return list
}

// ---- the PR's block ----

type ulnQuote struct {
	tree string // the directory of the checkout, as the command names it
	args string
	out  string
	exit int
}

type ulnBlock struct {
	b, c, text string
	replacedC  string
	runs       []ulnQuote
}

var (
	ulnBRe      = regexp.MustCompile("(?m)^- B = `([0-9a-f]{40})`")
	ulnCRe      = regexp.MustCompile("(?m)^- C = `([0-9a-f]{40})`")
	ulnFenceRe  = regexp.MustCompile("(?s)```\n(go -C (\\S+) [^\n]*)\n(.*?)\nexit (\\d+)[^\n]*\n```")
	ulnHostedRe = regexp.MustCompile("(?m)^`harness-browser-lane.yml`, run \\[(\\d+)\\]")
	ulnPointRe  = regexp.MustCompile("`([\\w./-]+\\.go)?:(\\d+)(?:-(\\d+))?`")
)

// ulnParse reads the one live block of the PR's text and the C of the proof it replaced.
func ulnParse(desc string) (b ulnBlock, err error) {
	desc = strings.ReplaceAll(desc, "\r\n", "\n")
	if n := strings.Count("\n"+desc, "\n"+ulnHeading+"\n"); n != 1 {
		return b, fmt.Errorf("the description has %d blocks %q, want one", n, ulnHeading)
	}
	_, text, _ := strings.Cut("\n"+desc, "\n"+ulnHeading+"\n")
	text, _, _ = strings.Cut(text, "\n## ")
	text, old, _ := strings.Cut(text, "\n### Replaced proof on ")
	c, m := ulnCRe.FindStringSubmatch(text), ulnBRe.FindStringSubmatch(text)
	if c == nil || m == nil {
		return b, errors.New("the block does not name C and B")
	}
	b = ulnBlock{b: m[1], c: c[1], text: text}
	if o := ulnCRe.FindStringSubmatch(old); o != nil {
		b.replacedC = o[1]
	}
	for _, q := range ulnFenceRe.FindAllStringSubmatch(text, -1) {
		code, _ := strconv.Atoi(q[4])
		b.runs = append(b.runs, ulnQuote{tree: strings.ReplaceAll(q[2], `\`, "/"), args: q[1], out: q[3], exit: code})
	}
	return b, nil
}

// at are the quoted runs made in the checkout dir, "c" or "b", of the proof.
func (b ulnBlock) at(dir string) (out []ulnQuote) {
	for _, q := range b.runs {
		if strings.Contains(q.tree+"/", "/"+dir+"/") {
			out = append(out, q)
		}
	}
	return out
}

func (b ulnBlock) passesAtC() error {
	want := map[string]int{"TestInventory": 2, ulnKilled: 1, "TestChangedSecretEndsTheUploadAfterAKill": 1, ulnOld: 1, ulnSecond: 1, ulnOwner: 1, ulnStop: 20, ulnUnload: 1,
		"TestAResumeNeedsTheSecretsOfTheConsent": 1, "TestAConsentIsRefusedWhenAValueIsReleasedDuringIt": 1, "TestAStoreThatChangesDuringAPassNeverUnmasks": 1, "TestAMissingStoreEndsOnlyAMaskedUpload": 1}
	for _, names := range ulnKept {
		for _, n := range names {
			want[n] = 1
		}
	}
	all, vet := "\n", false
	for _, q := range b.at("c") {
		if q.exit != 0 || strings.Contains(q.out, "--- FAIL") || strings.Contains(q.out, "--- SKIP") {
			return fmt.Errorf("a run at C exits %d or has a test that did not pass: %s", q.exit, q.args)
		}
		all += q.out + "\n"
		vet = vet || strings.HasSuffix(q.args, "--through vet") && strings.Contains(q.out, "PASSED all")
	}
	for name, n := range want {
		if got := strings.Count(all, "\n--- PASS: "+name+" ("); got != n {
			return fmt.Errorf("the block quotes %d passes of %s at C, want %d", got, name, n)
		}
	}
	if !vet {
		return errors.New("the block quotes no passing vet gate at C")
	}
	return nil
}

func (b ulnBlock) failsAtB() error {
	all := "\n"
	for _, q := range b.at("b") {
		if q.exit != 1 {
			return fmt.Errorf("a run at B exits %d: %s", q.exit, q.args)
		}
		all += q.out + "\n"
	}
	return errors.Join(ulnFailsOnce(all, ulnKilled, `session-upload/ended {\"reason\":\"`+ulnReconf+`\"}`),
		ulnFailsOnce(all, ulnSecond, `the page of the browser that asks for de has <html lang="de">`),
		ulnFailsOnce(all, ulnStop, "#product-gone after the stop is missing"))
}

func ulnFailsOnce(out, test, cause string) error {
	if n := strings.Count("\n"+out, "\n--- FAIL: "+test+" ("); n != 1 || strings.Contains(out, "--- PASS: "+test+" (") || !strings.Contains(out, cause) {
		return fmt.Errorf("%s failed %d times at B, want once for %q", test, n, cause)
	}
	return nil
}

func (b ulnBlock) namesOldProgram() error {
	said := regexp.MustCompile("built at B, SHA-256 `([0-9a-f]{64})`").FindStringSubmatch(b.text)
	for _, q := range b.at("c") {
		if said != nil && strings.Contains(q.out, "--- PASS: "+ulnOld+" (") && strings.Contains(q.out, "of DSH_TEST_LEGACY_BIN, SHA-256 "+said[1]) {
			return nil
		}
	}
	return fmt.Errorf("the block does not name the program built at B with the SHA-256 that %s printed", ulnOld)
}

// points are the file:line places of the Stopping() check and of the four review points;
// a place without a file is in the one before it.
func (b ulnBlock) points() (map[string]int, error) {
	out, last := map[string]int{}, ""
	for title, prefix := range map[string]string{"### Check of `Stopping()`\n": "", "### Review points of P-273 (8), lines at C\n": "src/harness/internal/"} {
		_, part, ok := strings.Cut(b.text, title)
		part, _, _ = strings.Cut(part, "\n### ")
		if !ok {
			return nil, fmt.Errorf("the block has no part %q", strings.TrimSpace(title))
		}
		items := []string{part}
		if prefix != "" {
			if items = regexp.MustCompile(`(?m)^\d\. `).Split(part, -1)[1:]; len(items) != 4 {
				return nil, fmt.Errorf("%d review points, want 4", len(items))
			}
		}
		for _, item := range items {
			places := ulnPointRe.FindAllStringSubmatch(item, -1)
			if len(places) == 0 {
				return nil, fmt.Errorf("no file and line in %q", item)
			}
			for _, p := range places {
				if p[1] != "" {
					last = prefix + p[1]
				}
				n, _ := strconv.Atoi(p[2])
				if p[3] != "" {
					n, _ = strconv.Atoi(p[3])
				}
				out[last] = max(out[last], n)
			}
		}
	}
	return out, nil
}

type ulnHosted struct {
	Attempt                      int
	HeadSha, Status, Conclusion  string
	WorkflowName, Event, HTMLURL string
	Jobs                         []struct{ Name, Conclusion string }
}

func (h ulnHosted) green() error {
	names := map[string]bool{}
	for _, j := range h.Jobs {
		names[j.Name] = j.Conclusion == "success"
	}
	want := map[string]bool{"browser lane (ubuntu-latest)": true, "browser lane (windows-latest)": true}
	if h.Status != "completed" || h.Conclusion != "success" || h.Attempt < 1 || h.Attempt > 3 || !reflect.DeepEqual(names, want) {
		return fmt.Errorf("the hosted run is %+v, want both jobs successful in at most 3 attempts", h)
	}
	return nil
}

// ---- the steps ----

type ulnWorld struct {
	pts      *ptsWorld
	b        string // the merge base of X and origin/main, M too
	dir      string // the checkout of X
	legacy   string
	kills    map[string]ulnKill
	cases    []ulnCase
	facts    map[string]ulnFact
	run, atB mcrRun
	unload   mcrRun
	files    map[string][2]string // golden and notes at M and in the checkout
	block    ulnBlock
	hosted   ulnHosted
	base     string
	ancestor mcrRun
	later    []string
	moved    []string
}

func (w *ulnWorld) fetched() error {
	s := w.pts.s
	has, err := s.run(s.root, nil, "git", "cat-file", "-e", ulnX+"^{commit}")
	if err != nil {
		return err
	}
	if has.code != 0 {
		if _, err := s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", ulnPR)); err != nil {
			return err
		}
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	s.pr, s.head = ulnPR, ulnX
	if err := (&mcrRepair{s: s}).fetched(); err != nil {
		return err
	}
	b, err := s.git("merge-base", ulnX, "origin/main")
	w.b = strings.TrimSpace(b)
	return err
}

func (w *ulnWorld) checkoutX() (err error) {
	if err := w.fetched(); err != nil {
		return err
	}
	w.dir, err = w.pts.checkout(ulnX)
	return err
}

// probe runs TestUlnProbe, which src adds to pkg in this checkout, and gives its facts.
func (w *ulnWorld) probe(src, pkg string, env ...string) ([]string, error) {
	r, err := w.over(w.pts.s.root, "src/harness/"+pkg+"/zz_uln_probe_test.go", src,
		"GOWORK=off go -C src/harness test -v -count=1 -timeout 10m -overlay=<file> -run ^TestUlnProbe$ ./"+pkg, env...)
	if err != nil {
		return nil, err
	}
	var facts []string
	for _, l := range ptsLines(r) {
		if f, ok := strings.CutPrefix(l, "ULN "); ok {
			facts = append(facts, f)
		}
	}
	return facts, errors.Join(ptsZero(r), ulnNoSkip(r))
}

// over runs line in the checkout dir with src standing at the path at.
func (w *ulnWorld) over(dir, at, src, line string, env ...string) (mcrRun, error) {
	// go ignores an overlay entry under a Windows 8.3 name.
	tmp, err := filepath.EvalSymlinks(w.pts.s.t.TempDir())
	if err != nil {
		return mcrRun{}, err
	}
	file, overlay := filepath.Join(tmp, "added_test.go"), filepath.Join(tmp, "overlay.json")
	b, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(dir, filepath.FromSlash(at)): file}})
	if err := errors.Join(err, os.WriteFile(file, []byte(src), 0o600), os.WriteFile(overlay, b, 0o600)); err != nil {
		return mcrRun{}, err
	}
	return w.pts.run(dir, line, overlay, env...)
}

func ulnNoSkip(r mcrRun) error {
	if strings.Contains(r.out, "--- SKIP") {
		return fmt.Errorf("%s skips a test:\n%s", r.line, r.out)
	}
	return nil
}

// buildLegacy builds dsh at B, whose authorised event has neither new field.
func (w *ulnWorld) buildLegacy() error {
	if err := w.fetched(); err != nil {
		return err
	}
	dir, err := w.pts.checkout(w.b)
	if err != nil {
		return err
	}
	w.legacy = filepath.Join(w.pts.s.t.TempDir(), "dsh.exe")
	r, err := w.pts.run(dir, "GOWORK=off go -C src/harness build -o <file> ./cmd/dsh", w.legacy)
	return errors.Join(err, ptsZero(r))
}

// killAll makes the uploads of scenarios 1 and 2 in one run.
func (w *ulnWorld) killAll() error {
	if w.kills != nil {
		return nil
	}
	facts, err := w.probe(ulnProcessProbe, "internal/cli", "DSH_TEST_LEGACY_BIN="+w.legacy)
	if err != nil {
		return err
	}
	kills := map[string]ulnKill{}
	for _, f := range facts {
		fmt.Printf("    | %s\n", f)
		var k ulnKill
		if err := json.Unmarshal([]byte(f), &k); err != nil {
			return err
		}
		kills[k.Case] = k
	}
	if got := slices.Sorted(maps.Keys(kills)); !slices.Equal(got, []string{"a", "b", "c", "d", "same"}) {
		return fmt.Errorf("the probe made the uploads %v", got)
	}
	w.kills = kills
	return nil
}

func (w *ulnWorld) same(judges ...func(ulnKill) error) func() error {
	return func() error {
		var errs []error
		for _, j := range judges {
			errs = append(errs, j(w.kills["same"]))
		}
		return errors.Join(errs...)
	}
}

func (w *ulnWorld) changed(judge func(ulnKill) error) func() error {
	return func() error {
		var errs []error
		for _, c := range []string{"a", "b", "c", "d"} {
			errs = append(errs, judge(w.kills[c]))
		}
		return errors.Join(errs...)
	}
}

func (w *ulnWorld) given(cases []ulnCase) func() error {
	return func() error { w.cases, w.facts = cases, nil; return nil }
}

func (w *ulnWorld) makeUploads() error {
	b, err := json.Marshal(w.cases)
	if err != nil {
		return err
	}
	file := filepath.Join(w.pts.s.t.TempDir(), "cases.json")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		return err
	}
	facts, err := w.probe(ulnUploadProbe, "internal/session/upload", "ULN_CASES="+file)
	if err != nil {
		return err
	}
	w.facts = map[string]ulnFact{}
	for _, l := range facts {
		var f ulnFact
		if err := json.Unmarshal([]byte(l), &f); err != nil {
			return err
		}
		fmt.Printf("    | %s: %s, %d requests behind the first window, digest and fingerprint again %v %v, looked up %v\n", f.Case, f.Reason, f.More, f.SameDigest, f.SameRules, f.Asked)
		w.facts[f.Case] = f
	}
	if len(facts) != len(w.cases) {
		return fmt.Errorf("the probe made %d uploads, want %d", len(facts), len(w.cases))
	}
	return nil
}

// each judges the cases named, one letter each, or every case for "".
func (w *ulnWorld) each(letters string, judge func(ulnCase, ulnFact) error) error {
	var errs []error
	n := 0
	for _, c := range w.cases {
		if letters == "" || len(c.Name) == 1 && strings.Contains(letters, c.Name) {
			n++
			errs = append(errs, judge(c, w.facts[c.Name]))
		}
	}
	if letters != "" && n != len(letters) {
		return fmt.Errorf("%d cases for %q", n, letters)
	}
	return errors.Join(errs...)
}

func (w *ulnWorld) end(letters, reason string) func() error {
	return func() error {
		return w.each(letters, func(c ulnCase, f ulnFact) error { return errors.Join(ulnEnds(c, f, reason), ulnHides(c, f)) })
	}
}

func (w *ulnWorld) lookedUp() error {
	return w.each("", func(c ulnCase, f ulnFact) error {
		if !slices.Equal(f.Asked, f.Refs) || c.Wrote == "older" && f.Asked != nil {
			return fmt.Errorf("%s: the resume looked up %v, want %v", c.Name, f.Asked, f.Refs)
		}
		return nil
	})
}

func (w *ulnWorld) unchangedOnes() error {
	return w.each("", func(c ulnCase, f ulnFact) error {
		if len(c.Name) == 1 {
			return nil
		}
		return errors.Join(ulnEnds(c, f, ulnDone), ulnHides(c, f))
	})
}

func (w *ulnWorld) digestAlone() error {
	return w.each("abcfghijk", func(c ulnCase, f ulnFact) error {
		if !f.SameDigest || !f.SameRules {
			return fmt.Errorf("%s: computed again the digest is equal %v and the fingerprint %v", c.Name, f.SameDigest, f.SameRules)
		}
		return nil
	})
}

func (w *ulnWorld) newPreviews(letters string, masks ...int) func() error {
	return func() error {
		i := 0
		return w.each(letters, func(c ulnCase, f ulnFact) error {
			want := masks[i]
			i++
			if f.Masks != want {
				return fmt.Errorf("%s: the preview masks %d records, want %d", c.Name, f.Masks, want)
			}
			return errors.Join(ulnEnds(c, f, ulnDone), ulnHides(c, f))
		})
	}
}

func (w *ulnWorld) lateValue() error {
	return w.each("e", func(c ulnCase, f ulnFact) error {
		var want []string
		for i := range 4 {
			want = append(want, fmt.Sprintf("note %d %s", i, c.Texts[i]))
		}
		if !slices.Equal(f.Got, want) {
			return fmt.Errorf("e: the records sent are %q, want the first four confirmed ones %q", f.Got, want)
		}
		return errors.Join(ulnEnds(c, f, ulnReconf), ulnHides(c, f))
	})
}

func (w *ulnWorld) noLookup() error {
	return w.each("abcd", func(c ulnCase, f ulnFact) error {
		if len(f.Asked) != 0 || f.Refs != nil || f.At != ulnHash() {
			return fmt.Errorf("%s: looked up %v, masked_refs %v, masked_at %s; want none, none and the hash of no lines", c.Name, f.Asked, f.Refs, f.At)
		}
		return ulnEnds(c, f, ulnDone)
	})
}

// ulnFunc is the source of the function name in src.
func ulnFunc(src, name string) (string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x_test.go", src, 0)
	if err != nil {
		return "", err
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return src[fset.Position(fn.Pos()).Offset:fset.Position(fn.End()).Offset], nil
		}
	}
	return "", fmt.Errorf("no function %s", name)
}

func (w *ulnWorld) keptTests() error {
	if err := w.fetched(); err != nil {
		return err
	}
	all := slices.Sorted(slices.Values(slices.Concat(slices.Collect(maps.Values(ulnKept))...)))
	r, err := w.pts.run(w.pts.s.root, "GOWORK=off go -C src/harness test -v -count=1 -timeout 10m -run ^("+strings.Join(all, "|")+")$ ./internal/session/upload", "")
	if err := errors.Join(err, ptsZero(r), ulnNoSkip(r)); err != nil {
		return err
	}
	for file, names := range ulnKept {
		var src [2]string
		for i, rev := range []string{w.b, ulnX} {
			if src[i], err = w.pts.s.git("show", rev+":"+ulnUpload+file); err != nil {
				return err
			}
		}
		for _, n := range names {
			was, err1 := ulnFunc(src[0], n)
			is, err2 := ulnFunc(src[1], n)
			if err := errors.Join(err1, err2, ptsHas(r.out, "--- PASS: "+n+" (")); err != nil {
				return err
			}
			if was != is {
				return fmt.Errorf("%s is another function at X than at M", n)
			}
		}
	}
	return nil
}

func (w *ulnWorld) inventory() (err error) {
	if w.run, err = w.pts.run(w.dir, "GOWORK=off go -C src/harness test -count=1 -v -run '^TestInventory$' ./internal/session/store/allevents", ""); err != nil {
		return err
	}
	w.files = map[string][2]string{}
	for _, f := range []string{"golden", "notes"} {
		was, err := w.pts.s.git("show", w.b+":"+ulnStore+f)
		if err != nil {
			return err
		}
		is, err := os.ReadFile(filepath.Join(w.dir, filepath.FromSlash(ulnStore+f)))
		if err != nil {
			return err
		}
		w.files[f] = [2]string{was, strings.ReplaceAll(string(is), "\r\n", "\n")}
	}
	return nil
}

// ulnGained is the one line that is only in the second of was and is, which keeps every
// line of the first.
func ulnGained(files [2]string) (string, error) {
	is := strings.Split(files[1], "\n")
	for _, l := range strings.Split(files[0], "\n") {
		i := slices.Index(is, l)
		if i < 0 {
			return "", fmt.Errorf("the line %q of M is gone", l)
		}
		is = slices.Delete(is, i, i+1)
	}
	if len(is) != 1 {
		return "", fmt.Errorf("the lines %q are new, want one", is)
	}
	return is[0], nil
}

var ulnShapeRe = regexp.MustCompile(`(?m)^session-upload/authorised 1 (sha256:[0-9a-f]{64})$`)

func ulnShape(files [2]string) (string, error) {
	was, is := ulnShapeRe.FindStringSubmatch(files[0]), ulnShapeRe.FindStringSubmatch(files[1])
	if was == nil || is == nil || was[1] == is[1] {
		return "", fmt.Errorf("persisted.golden has %v at M and %v at X, want two fingerprints", was, is)
	}
	return is[1], nil
}

func (w *ulnWorld) newShape() error { _, err := ulnShape(w.files["golden"]); return err }

func (w *ulnWorld) newNote() error {
	shape, err := ulnShape(w.files["golden"])
	if err != nil {
		return err
	}
	l, err := ulnGained(w.files["notes"])
	if err != nil {
		return err
	}
	if !strings.HasPrefix(l, "session-upload/authorised 1->1 "+shape+" compatible: ") || !strings.Contains(w.files["notes"][1], "\nsession-upload/authorised 0->1 ") {
		return fmt.Errorf("persisted.notes gained %q", l)
	}
	return nil
}

func (w *ulnWorld) noteNeeded() error {
	was, err1 := store.ParseInventory(w.files["golden"][0])
	is, err2 := store.ParseInventory(w.files["golden"][1])
	l, err3 := ulnGained(w.files["notes"])
	with, err4 := store.ParseNotes(w.files["notes"][1])
	without, err5 := store.ParseNotes(strings.Replace(w.files["notes"][1], l+"\n", "", 1))
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		return err
	}
	if got := store.CheckInventory(is, was, with); len(got) != 0 {
		return fmt.Errorf("with the line CheckInventory says %q", got)
	}
	got := store.CheckInventory(is, was, without)
	fmt.Printf("    | %q\n", got)
	if len(got) != 1 || !strings.HasPrefix(got[0], "session-upload/authorised: ") {
		return fmt.Errorf("without the line CheckInventory says %q", got)
	}
	return nil
}

// lane runs tests of the browser lane in this checkout.
func (w *ulnWorld) lane(test, pkg string, count int, r *mcrRun) (err error) {
	*r, err = w.pts.run(w.pts.s.root, fmt.Sprintf("GOWORK=off go -C src/harness test -tags=scenario -v -count=%d -timeout 15m -run ^%s$ ./%s", count, test, pkg), "")
	return err
}

func ulnPassed(r mcrRun, test string, n int) error {
	if err := errors.Join(ptsZero(r), ulnNoSkip(r)); err != nil {
		return err
	}
	if got := strings.Count("\n"+r.out, "\n--- PASS: "+test+" ("); got != n {
		return fmt.Errorf("%s passed %d times, want %d:\n%s", test, got, n, r.out)
	}
	return nil
}

func (w *ulnWorld) bothBrowsers() error {
	if err := w.lane(ulnSecond, "internal/testkit/web", 1, &w.run); err != nil {
		return err
	}
	if err := w.fetched(); err != nil {
		return err
	}
	dir, err := w.pts.checkout(w.b)
	if err != nil {
		return err
	}
	src, err := w.pts.s.git("show", ulnX+":"+ulnWeb+"lane_second_language_test.go")
	if err != nil {
		return err
	}
	w.atB, err = w.over(dir, ulnWeb+"lane_second_language_test.go", src,
		"GOWORK=off go -C src/harness test -tags=scenario -v -count=1 -timeout 15m -overlay=<file> -run ^"+ulnSecond+"$ ./internal/testkit/web")
	return err
}

func (w *ulnWorld) stops() error {
	return errors.Join(w.lane(ulnStop, "internal/testkit/web", 20, &w.run), w.lane(ulnUnload, "internal/ui/product", 1, &w.unload))
}

// ulnIgnored: line stands once in src, directly above the import of the package pkg.
func ulnIgnored(src, line, pkg string) error {
	want := "\n\t" + line + "\n\t\"github.com/smartpcr/agent-plugin/src/harness/" + pkg + "\"\n"
	if pkg == "" || strings.Count(src, line) != 1 || !strings.Contains(src, want) {
		return fmt.Errorf("%q is not directly above the import of %q", line, pkg)
	}
	return nil
}

func (w *ulnWorld) ignores() error {
	for file, line := range bcwLines {
		src, err := w.pts.s.git("show", ulnX+":"+file)
		if err != nil {
			return err
		}
		if err := ulnIgnored(src, line, ulnImports[file]); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		diff, err := w.pts.s.git("diff", "--no-ext-diff", "--no-color", w.b, ulnX, "--", file)
		if err != nil {
			return err
		}
		if del, add := mcrDiffLines(diff); len(del) != 0 || len(add) != 0 && !slices.Equal(add, []string{"\t" + line}) {
			return fmt.Errorf("%s: the diff removes %q and adds %q", file, del, add)
		}
	}
	return nil
}

func (w *ulnWorld) gateUntouched() error {
	diff, err := w.pts.s.git("diff", "--name-only", w.b, ulnX, "--", "tools/harness-gate/vet-baseline.txt", "tools/harness-gate/analyzers")
	if err == nil && diff != "" {
		err = fmt.Errorf("the branch changes %s", diff)
	}
	return err
}

// live finds the stage's one PR on GitHub, holds X to it and reads its block.
func (w *ulnWorld) live() error {
	s := w.pts.s
	if _, err := s.gh("auth", "status"); err != nil {
		return err
	}
	branch := "ws/harness-DSH-M5/phase-rehearsal-finding-repair-recovery-stage-upload-resume-language-and-host-notice-repair-on-main"
	prs, err := s.gh("pr", "list", "--repo", mcrSlug, "--head", branch, "--state", "all", "--json", "number,headRefOid", "-q", `.[] | "#\(.number) \(.headRefOid)"`)
	if err != nil {
		return err
	}
	if want := fmt.Sprintf("#%d %s", ulnPR, ulnX); strings.TrimSpace(prs) != want {
		return fmt.Errorf("the PRs of %s are %q, want alone %q", branch, prs, want)
	}
	if err := w.fetched(); err != nil {
		return err
	}
	desc, err := s.description()
	if err != nil {
		return err
	}
	if w.block, err = ulnParse(desc); err != nil {
		return err
	}
	fmt.Printf("    | C %s, B %s, replaced C %s\n", w.block.c, w.block.b, w.block.replacedC)
	return nil
}

// after lists the commits behind c up to X that change src/harness outside this suite.
func (w *ulnWorld) after(c string) ([]string, error) {
	out, err := w.pts.s.git("log", "--first-parent", "--no-merges", "--format=%H", c+".."+ulnX, "--", "src/harness", ":(exclude)"+ulnE2E+"*")
	return strings.Fields(out), err
}

func (w *ulnWorld) readHistory() (err error) {
	s := w.pts.s
	base, err := s.git("merge-base", w.block.c, "origin/main")
	if err != nil {
		return err
	}
	w.base = strings.TrimSpace(base)
	if w.ancestor, err = s.run(s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, ulnX); err != nil {
		return err
	}
	if w.later, err = w.after(w.block.c); err != nil {
		return err
	}
	m := ulnHostedRe.FindStringSubmatch(w.block.text)
	if m == nil {
		return errors.New("the block names no hosted run")
	}
	raw, err := s.gh("run", "view", m[1], "--repo", mcrSlug, "--json", "attempt,headSha,status,conclusion,workflowName,event,jobs")
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), &w.hosted)
}

func (w *ulnWorld) historyRight() error {
	if w.base != w.block.b || len(w.later) != 0 {
		return fmt.Errorf("the merge base is %s, the block's B %s, and after C come %v", w.base, w.block.b, w.later)
	}
	return ptsZero(w.ancestor)
}

func (w *ulnWorld) pointsRight() error {
	points, err := w.block.points()
	if err != nil {
		return err
	}
	for file, line := range points {
		src, err := w.pts.s.git("show", w.block.c+":"+file)
		if err != nil {
			return err
		}
		if n := strings.Count(src, "\n"); n < line {
			return fmt.Errorf("%s has %d lines at C, the block names line %d", file, n, line)
		}
	}
	src, err := w.pts.s.git("show", w.block.c+":src/harness/internal/boot/shutdown.go")
	if err != nil {
		return err
	}
	lines := strings.Split(src, "\n")
	for n, call := range map[int]string{47: "s.App.Stop(", 59: "s.Host.Unload()"} {
		if !strings.Contains(lines[n-1], call) || !strings.Contains(w.block.text, fmt.Sprintf("boot/shutdown.go:%d`", n)) {
			return fmt.Errorf("shutdown.go:%d is %q at C, want %s there and in the block", n, lines[n-1], call)
		}
	}
	return nil
}

// hostedRight: the run is on C, or on a merge of a commit of main on C that git makes too.
func (w *ulnWorld) hostedRight() error {
	h := w.hosted
	fmt.Printf("    | %s, %s, attempt %d, %+v\n", h.HeadSha, h.Event, h.Attempt, h.Jobs)
	if err := h.green(); err != nil || h.HeadSha == w.block.c {
		return err
	}
	s := w.pts.s
	if _, err := s.git("fetch", "--quiet", "--no-tags", "origin", h.HeadSha); err != nil {
		return err
	}
	parents, err := s.git("rev-parse", h.HeadSha+"^@")
	if err != nil {
		return err
	}
	p := strings.Fields(parents)
	if len(p) != 2 || p[0] != w.block.c {
		return fmt.Errorf("the hosted run's head %s has the parents %v, want C and a commit of main", h.HeadSha, p)
	}
	onMain, err := s.run(s.root, nil, "git", "merge-base", "--is-ancestor", p[1], "origin/main")
	if err := errors.Join(err, ptsZero(onMain)); err != nil {
		return err
	}
	clean, err1 := s.git("merge-tree", "--write-tree", p[0], p[1])
	tree, err2 := s.git("rev-parse", h.HeadSha+"^{tree}")
	if err := errors.Join(err1, err2); err != nil || clean != tree {
		return fmt.Errorf("the hosted run's head is no clean merge: %w", errors.Join(err, errors.New(clean+tree)))
	}
	return nil
}

func (w *ulnWorld) readMoved() (err error) {
	if w.block.replacedC == "" {
		return errors.New("the PR keeps no replaced proof with its C")
	}
	w.moved, err = w.after(w.block.replacedC)
	return err
}

func (w *ulnWorld) newestIsC() error {
	if len(w.moved) == 0 || w.moved[0] != w.block.c {
		return fmt.Errorf("after the replaced C come %v, and the block's C is %s", w.moved, w.block.c)
	}
	return nil
}

func (b ulnBlock) onlyNewTrees() error {
	if len(b.runs) == 0 {
		return errors.New("the block quotes no run")
	}
	for _, q := range b.runs {
		if !regexp.MustCompile(`/p273-proof-` + b.c[:8] + `/(c|b|nc)/`).MatchString(q.tree + "/") {
			return fmt.Errorf("a run was made in %s, no tree of the proof on %s", q.tree, b.c[:8])
		}
	}
	return nil
}

func InitializeScenario_rehearsal_finding_repair_recovery_upload_resume_language_and_host_notice_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, uln.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := ulnShared
	w.run, w.atB, w.unload = mcrRun{}, mcrRun{}, mcrRun{}

	step(`the built "dsh" on a temporary home with two stored secrets of equal length, used in the reverse order of their names and overlapping in the session's raw log`, w.buildLegacy)
	step(`the preview is confirmed, the process is killed while the receiver holds its answer behind the first window of 4 records, and "dsh" is started again on that home`, w.killAll)
	step(`the log read after the kill has its last "session-upload/delivered" at the seq of the first window's last record and no "ended"`, w.same(ulnKilledRight))
	step(`after the restart the upload ends "completed" without a new confirmation or a model request`, w.same(ulnResumed))
	step("the requests after the restart carry exactly the previewed records behind the watermark, each once and in order", w.same(ulnRest))
	step("the records of the held request are the only ones that arrive both before and after the kill", w.same(ulnTwice))
	step(`both values are masked before and after the restart, the overlap as one "[redacted]"`, w.same(func(k ulnKill) error {
		if !slices.Equal(k.Masked, []bool{true, true}) {
			return fmt.Errorf("the prompt is masked before and after the restart: %v", k.Masked)
		}
		return nil
	}))
	step(`"authorised" names both references in "masked_refs", and no upload event, host log line or request holds a value`, w.same(func(k ulnKill) error {
		if !slices.Equal(k.Refs, []string{"secret://uploadkill/alpha", "secret://uploadkill/zulu"}) || len(k.Leaks) != 0 {
			return fmt.Errorf("masked_refs %q, a value in %q", k.Refs, k.Leaks)
		}
		return nil
	}))

	step(`a "dsh" built at B in a detached worktree and named in "DSH_TEST_LEGACY_BIN"`, w.buildLegacy)
	step("uploads killed as above are started again after (a) one secret changed, (b) one was removed, (c) one of two that held the same value changed, and (d) B's program was the one killed", w.killAll)
	step(`each upload ends "needs-reconfirmation" and its state folds`, w.changed(ulnUnsent))
	step("the receiver's count of requests, read after the host has stopped, is the one at the kill", w.changed(func(k ulnKill) error {
		if k.Came != 2 || k.CameAfter != k.Came {
			return fmt.Errorf("%s: %d requests at the kill and %d after the restart", k.Case, k.Came, k.CameAfter)
		}
		return nil
	}))
	step(`only the event of (d) has neither "masked_refs" nor "masked_at"`, w.changed(func(k ulnKill) error {
		if k.KilledFields != (k.Case != "d") || (k.Program == w.kills["same"].Program) != (k.Case != "d") {
			return fmt.Errorf("%s: the killed host %s wrote the new fields: %v", k.Case, k.Program, k.KilledFields)
		}
		return ulnKilledRight(k)
	}))
	step("the host log gives a reason and holds no value", w.changed(func(k ulnKill) error {
		// Half a value beside the overlap is scenario 1's to judge: where both references
		// hold one value, and on the older host, the overlap is masked in another way.
		k.Leaks = slices.DeleteFunc(slices.Clone(k.Leaks), func(l string) bool { return l == "half in a request" })
		if !k.Why || len(k.Leaks) != 0 {
			return fmt.Errorf("%s: a reason in the host log %v, a value in %q", k.Case, k.Why, k.Leaks)
		}
		return nil
	}))

	step("uploads stopped after their first window, and for each a second service whose store has released nothing and lists its lookups", w.given(ulnResumes()))
	step("each is resumed after the change of its case, (a) to (k) and the unchanged ones", w.makeUploads)
	step(`in (a) to (k) the upload ends "needs-reconfirmation" and the receiver gets no further request`, w.end("abcdefghijk", ulnReconf))
	step("in (a), (b), (c) and (f) to (k) the digest and the fingerprint, computed again, equal the recorded ones", w.digestAlone)
	step(`in (g) and (h) no reference was looked up, and in every other case the ones in "masked_refs" and no other`, w.lookedUp)
	step(`the unchanged ones, and those where only a value in no record changed or was used, end "completed" with the confirmed digest`, w.unchangedOnes)
	step(`"abcXYZdef" is sent as one "[redacted]" when its two values were released in the other order`, func() error {
		if got := w.facts["overlap"].Got; len(got) != ulnRecords || got[5] != "note 5 [redacted]" {
			return fmt.Errorf("the records are %q", got)
		}
		return nil
	})

	step("previewed sessions and a redactor that uses one more reference when the consent's pass hands it record 3", w.given(ulnConsents()))
	step("each preview is confirmed with that value placed as in (a) to (e)", w.makeUploads)
	step(`in (a), (b) and (c) "Authorise" returns "upload/needs-reconfirmation" for the values and not for the digest, with no "authorised", no request and no installation identifier`, func() error { return w.each("abc", ulnRefused) })
	step(`their new preview masks the value in every record, and once confirmed it ends "completed", names the reference and sends no value`, w.newPreviews("abc", 1, 2, 1))
	step(`in (d) the first confirmation ends "completed" and the event has no "masked_refs"`, func() error {
		if f := w.facts["d"]; f.Why != "" || f.Refs != nil {
			return fmt.Errorf("d: Authorise answered %q and masked_refs is %v", f.Why, f.Refs)
		}
		return w.end("d", ulnDone)()
	})
	step(`in (e) the event has no "masked_refs" and the hash of no lines, the confirmed records are sent, and a resume on the same store ends "needs-reconfirmation" with no further request`, w.lateValue)

	step("sessions with a released value in records 1 and 4 and a redactor that changes the mounted store at records 3 and 5", w.given(ulnPasses()))
	step("the store changes in the passes of (a) to (g)", w.makeUploads)
	step(`in (a), (b), (c) and (f) the upload ends "completed" with the confirmed digest`, func() error {
		for _, c := range []string{"a", "b", "c", "f"} {
			if why := w.facts[c].Why; why != "" {
				return fmt.Errorf("%s: the consent was refused: %s", c, why)
			}
		}
		return w.newPreviews("abcf", 2, 2, 2, 2)()
	})
	step(`in (d) and (e) "Authorise" returns "upload/needs-reconfirmation" for the values and not for the digest and leaves nothing behind, and a new preview is confirmed and ends "completed"`, func() error {
		return errors.Join(w.each("de", ulnRefused), w.newPreviews("de", 2, 2)())
	})
	step(`(g) ends "needs-reconfirmation" and the receiver gets no further request`, w.end("g", ulnReconf))
	step("in all seven the event names the reference and the hash of both records' lines, and no preview, event or request holds the value", func() error {
		return w.each("abcdefg", func(c ulnCase, f ulnFact) error {
			if len(f.Leaks) != 0 || !slices.Equal(f.Refs, []string{ulnA}) || f.At != ulnHash(ulnA+" 1 16 15 value\n", ulnA+" 4 16 15 value\n") {
				return fmt.Errorf("%s: a value in %q, masked_refs %v, masked_at %s", c.Name, f.Leaks, f.Refs, f.At)
			}
			return nil
		})
	})

	step("uploads stopped after their first window, with the stores of (a) to (h) at consent and at the resume", w.given(ulnMissing()))
	step("a second service on the same log and home resumes each", w.makeUploads)
	step(`in (a) to (d) the event has no "masked_refs" and the hash of no lines, nothing is looked up, and the upload ends "completed" with the confirmed digest`, w.noLookup)
	step(`in (e) to (h) it ends "needs-reconfirmation" and the receiver gets no request after the first window's`, w.end("efgh", ulnReconf))
	step("no request holds a value that was released at consent", func() error { return w.each("", ulnHides) })
	step("the four existing resume tests pass, and their functions are the ones at M", w.keptTests)

	step(`a clean checkout of X with "origin/main" fetched, and M`, w.checkoutX)
	step(`"TestInventory" runs there without "-update" and "persisted.golden" and "persisted.notes" are compared with those at M`, w.inventory)
	step(`it exits 0 with one "--- PASS" line`, func() error { return ulnPassed(w.run, "TestInventory", 1) })
	step(`"persisted.golden" has "session-upload/authorised 1" with another fingerprint than at M`, w.newShape)
	step(`"persisted.notes" keeps every line of M and gains one "session-upload/authorised 1->1" line with that fingerprint and "compatible:"`, w.newNote)
	step(`without that line "store.CheckInventory" names "session-upload/authorised"`, w.noteNeeded)

	none := func() error { return nil }
	step(`a home whose owner stored "zh" before the host started, and profiles that ask for "en" and "de"`, none)
	step("both sign in, here and on a host built at B", w.bothBrowsers)
	step(`here both pages have <html lang="zh"> and a Chinese fragment arrives on the second's stream`, func() error { return ulnPassed(w.run, ulnSecond, 1) })
	step(`at B the second page has <html lang="de">`, func() error {
		return ulnFailsOnce(w.atB.out, ulnSecond, `the page of the browser that asks for de has <html lang="de">, want "zh"`)
	})

	step(`a running host with no stored language and profiles that ask for "en" and "de"`, none)
	step("the owner chooses Chinese in Settings, General, signs in with the second, restarts the host, tries a language that is not offered and returns to the browser's language",
		func() error { return w.lane(ulnOwner, "internal/testkit/web", 1, &w.run) })
	step("each page has the language and the card label that P-273 (3) gives it", func() error { return ulnPassed(w.run, ulnOwner, 1) })

	step("a page that is connected to a running host", none)
	step(`the host is stopped normally 20 times, and "ui.product" is unloaded in a host that keeps running`, w.stops)
	step(`in 20 runs of 20 "#product-gone" is visible and "#nav", "#shell-header" and "#aside" are unchanged`, func() error { return ulnPassed(w.run, ulnStop, 20) })
	step(`the unload removes "#product-gone" from the open page`, func() error { return ulnPassed(w.unload, ulnUnload, 1) })

	step(`the harness gate runs there through "vet"`, func() (err error) {
		w.run, err = w.pts.run(w.dir, "GOWORK=off go -C tools/harness-gate run . --root ../.. --through vet", "")
		return err
	})
	step("it exits 0", func() error { return errors.Join(ptsZero(w.run), ptsHas(w.run.out, "harness-gate: PASSED all")) })
	step("each of P-280's three files has its line directly above the import it names, and its diff from M adds only that line or is empty", w.ignores)
	step("the vet baseline and the analyzers have no diff", w.gateUntouched)

	step("the PR's Rehearsal repairs (P-273) block with B and C, read live, and X the PR's head", w.live)
	step(`git compares C with "origin/main" and X, and the hosted run that the block names is read`, w.readHistory)
	step(`the merge base of C and "origin/main" is B, C is an ancestor of X, and only this stage's e2e commits under "src/harness" follow it`, w.historyRight)
	step("the block quotes exit code 0 for every run at C", func() error { return w.block.passesAtC() })
	step("it quotes one failure each at B for the resume, the second browser and the stopped host", func() error { return w.block.failsAtB() })
	step(`it names the program built at B with its SHA-256 for "`+ulnOld+`"`, func() error { return w.block.namesOldProgram() })
	step(`it has the check of "Stopping()" and the four review points with lines that exist at C`, w.pointsRight)
	step(`the hosted run's head is C or a clean merge of main on it, with both jobs "success" in at most 3 attempts`, w.hostedRight)

	step("the replaced proof below it is read, and git lists the commits after that proof's commit", w.readMoved)
	step(`a commit after the replaced C changes "src/harness", and the newest such commit is C`, w.newestIsC)
	step("every run that the block quotes was made in a tree of the new C or B", func() error { return w.block.onlyNewTrees() })
}

// ulnShared outlives a scenario: scenarios 1 and 2 share the killed uploads.
var ulnShared *ulnWorld

func TestE2E_rehearsal_finding_repair_recovery_upload_resume_language_and_host_notice_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(ulnName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	uln = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	ulnShared = &ulnWorld{pts: &ptsWorld{s: uln}}
	suite := godog.TestSuite{
		Name:                ulnName,
		ScenarioInitializer: InitializeScenario_rehearsal_finding_repair_recovery_upload_resume_language_and_host_notice_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{ulnName + ".feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the upload resume, language and host notice scenarios failed")
	}
}

// ---- the judges refuse what they must ----

// ulnPage is a PR text with a whole block, its proof made in the trees of C cccc....
func ulnPage() string {
	run := func(dir, args, out string, exit int) string {
		return fmt.Sprintf("```\ngo -C E:\\tmp\\p273-proof-cccccccc\\%s\\src\\harness %s\n%s\nexit %d\n```\n", dir, args, out, exit)
	}
	pass := func(n int, names ...string) (s string) {
		for _, name := range names {
			s += strings.Repeat("--- PASS: "+name+" (1.00s)\n", n)
		}
		return s + "ok"
	}
	c, b, sum := strings.Repeat("c", 40), strings.Repeat("b", 40), strings.Repeat("5", 64)
	return "intro\n\n" + ulnHeading + "\n- C = `" + c + "`, the head\n- B = `" + b + "`, its merge base\n" +
		"built at B, SHA-256 `" + sum + "`\n" +
		run("c", "test ./internal/cli", "of DSH_TEST_LEGACY_BIN, SHA-256 "+sum+"\n"+pass(1, ulnKilled, "TestChangedSecretEndsTheUploadAfterAKill", ulnOld), 0) +
		run("c", "test ./internal/session/upload", pass(1, slices.Concat(ulnKept["upload_test.go"], ulnKept["component_test.go"], []string{"TestAResumeNeedsTheSecretsOfTheConsent", "TestAConsentIsRefusedWhenAValueIsReleasedDuringIt", "TestAStoreThatChangesDuringAPassNeverUnmasks", "TestAMissingStoreEndsOnlyAMaskedUpload"})...), 0) +
		run("c", "test ./internal/session/store/allevents", pass(2, "TestInventory"), 0) +
		run("c", "test ./internal/testkit/web", pass(1, ulnSecond, ulnOwner, ulnUnload), 0) + run("c", "test -count=20", pass(20, ulnStop), 0) +
		run("c", "run . --through vet", "harness-gate: PASSED all 2 gates", 0) +
		run("b", "test ./internal/cli", "session-upload/ended {\\\"reason\\\":\\\""+ulnReconf+"\\\"}\n--- FAIL: "+ulnKilled+" (1.00s)", 1) +
		run("b", "test ./internal/testkit/web", "the page of the browser that asks for de has <html lang=\"de\">\n--- FAIL: "+ulnSecond+" (1.00s)\n#product-gone after the stop is missing\n--- FAIL: "+ulnStop+" (1.00s)", 1) +
		"### Check of `Stopping()`\n`src/harness/internal/boot/shutdown.go:47` and `:59`\n" +
		"### Review points of P-273 (8), lines at C\n\n1. `a/x.go:3-9`\n2. `a/y.go:4`, `:8`\n3. `a/x.go:7`\n4. `a/x.go:1`\n" +
		"### Replaced proof on dddddddd (P-276)\n- C = `" + strings.Repeat("d", 40) + "`\n\n## Notes\n"
}

func ulnJudge(page string) error {
	b, err := ulnParse(page)
	if err != nil {
		return err
	}
	_, points := b.points()
	return errors.Join(b.passesAtC(), b.failsAtB(), b.namesOldProgram(), b.onlyNewTrees(), points)
}

func TestUlnJudgesThePRBlock(t *testing.T) {
	page := ulnPage()
	if err := ulnJudge(page); err != nil {
		t.Fatalf("a whole block is refused: %v", err)
	}
	b, _ := ulnParse(page)
	points, _ := b.points()
	if want := map[string]int{"src/harness/internal/boot/shutdown.go": 59, "src/harness/internal/a/x.go": 9, "src/harness/internal/a/y.go": 8}; !maps.Equal(points, want) || b.replacedC != strings.Repeat("d", 40) {
		t.Errorf("points %v, replaced C %q", points, b.replacedC)
	}
	for name, swap := range map[string][]string{
		"two blocks":               {"intro\n", ulnHeading + "\n"},
		"no B":                     {"- B = ", "- "},
		"a skipped test":           {"--- PASS: " + ulnOwner, "--- SKIP: " + ulnOwner},
		"19 stops of 20":           {"--- PASS: " + ulnStop + " (1.00s)\n", ""},
		"a failed run at C":        {"PASSED all 2 gates\nexit 0", "PASSED all 2 gates\nexit 1"},
		"a baseline that passes":   {"--- FAIL: " + ulnSecond, "--- PASS: " + ulnSecond},
		"another baseline failure": {"#product-gone after the stop is missing", "timeout"},
		"another old program":      {"SHA-256 `5", "SHA-256 `6"},
		"a run in another tree":    {"p273-proof-cccccccc", "p273-proof-dddddddd"},
		"three review points":      {"4. `a/x.go:1`\n", ""},
		"a point without a line":   {"`a/x.go:7`", "`a/x.go`"},
	} {
		if err := ulnJudge(sabSwap(page, swap...)); err == nil {
			t.Errorf("%s: the block is accepted", name)
		}
	}
}

func TestUlnJudgesAnUpload(t *testing.T) {
	c := ulnCase{Name: "x", Second: ulnStoreIn, Texts: map[int]string{1: "value-1", 6: "value-1"}, Values: map[string]string{ulnA: "value-1"}, Use: []string{ulnA}}
	refs, at := ulnMarks(c)
	if want := ulnHash(ulnA+" 1 16 7 value\n", ulnA+" 6 16 7 value\n"); !slices.Equal(refs, []string{ulnA}) || at != want {
		t.Fatalf("marks %v %s, want %s", refs, at, want)
	}
	good := ulnFact{Reason: ulnReconf, First: 1, FirstRecords: 4, Refs: refs, At: at, Got: make([]string, 4), Confirmed: true}
	if err := errors.Join(ulnEnds(c, good, ulnReconf), ulnHides(c, good)); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*ulnFact){
		"completed":         func(f *ulnFact) { f.Reason = ulnDone },
		"one more request":  func(f *ulnFact) { f.More = 1 },
		"no masked_refs":    func(f *ulnFact) { f.Refs = nil },
		"another masked_at": func(f *ulnFact) { f.At = ulnHash() },
		"all records":       func(f *ulnFact) { f.Got, f.Whole = make([]string, ulnRecords), true },
		"another record":    func(f *ulnFact) { f.Confirmed = false },
		"a value sent":      func(f *ulnFact) { f.Leaks = [][2]string{{"request", "value-1"}} },
		"an idle redactor":  func(f *ulnFact) { f.Changes = -1 },
	} {
		f := good
		edit(&f)
		if errors.Join(ulnEnds(c, f, ulnReconf), ulnHides(c, f)) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	if ulnRefused(c, ulnFact{Refused: "upload/" + ulnReconf, Why: "the records changed since the preview", Left: []int{0, 0, 0}}) == nil {
		t.Error("a refusal for the digest is accepted")
	}
}

func TestUlnJudgesTheLateValue(t *testing.T) {
	w := &ulnWorld{cases: ulnConsents()}
	good := ulnFact{Reason: ulnReconf, First: 1, FirstRecords: 4, At: ulnHash(), Confirmed: true, Got: []string{"note 0 ", "note 1 released-late", "note 2 ", "note 3 "}}
	judge := func(f ulnFact) error {
		w.facts = map[string]ulnFact{"e": f}
		return w.lateValue()
	}
	if err := judge(good); err != nil {
		t.Fatal(err)
	}
	for i := range good.Got {
		f := good
		f.Got = slices.Clone(good.Got)
		f.Got[i] = "note 7 "
		if judge(f) == nil {
			t.Errorf("another record %d is accepted", i)
		}
	}
}

func TestUlnJudgesAnIgnoredImport(t *testing.T) {
	const line, kit = "//lint:ignore scenarioimport why", "\t\"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/"
	for src, ok := range map[string]bool{
		"import (\n\t" + line + "\n" + kit + "browser\"\n)":                        true,
		"import (\n\t" + line + "\n" + kit + "browserless\"\n)":                    false,
		"import (\n\t" + line + "\n" + kit + "procwait\"\n" + kit + "browser\"\n)": false,
		"import (\n" + kit + "browser\"\n\t" + line + "\n" + kit + "procwait\"\n)": false,
		"import (\n\t" + line + "\n\t" + line + "\n" + kit + "browser\"\n)":        false,
	} {
		if err := ulnIgnored(src, line, "internal/testkit/browser"); (err == nil) != ok {
			t.Errorf("%s\nis judged %v", src, err)
		}
	}
}

func TestUlnJudgesAKill(t *testing.T) {
	good := ulnKill{Case: "same", Through: "9", Overlap: true, KilledAuthorised: 1, KilledDelivered: []int{4}, Came: 2, Whole: true, HeldAgain: true,
		Seqs: [][]int{{1, 2, 3, 4}, {5, 6, 7, 8}, {5, 6, 7, 8}, {9}}, Ended: []string{ulnDone}, Authorised: 1, Phase: "ended", Reason: ulnDone}
	judge := func(k ulnKill) error {
		return errors.Join(ulnKilledRight(k), ulnResumed(k), ulnRest(k), ulnTwice(k))
	}
	if err := judge(good); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*ulnKill){
		"an end before the kill":     func(k *ulnKill) { k.KilledEnded = []string{ulnReconf} },
		"the held window delivered":  func(k *ulnKill) { k.KilledDelivered = []int{4, 8} },
		"a second consent":           func(k *ulnKill) { k.Authorised = 2 },
		"a record sent a third time": func(k *ulnKill) { k.Seqs = [][]int{{1, 2, 3, 4}, {5, 6, 7, 8}, {5, 6, 7, 8}, {8, 9}} },
		"a record missing":           func(k *ulnKill) { k.Seqs = k.Seqs[:3] },
		"one from the first window":  func(k *ulnKill) { k.Seqs = [][]int{{1, 2, 3, 4}, {5, 6, 7, 8}, {4, 5, 6, 7}, {8, 9}} },
		"needs-reconfirmation":       func(k *ulnKill) { k.Ended = []string{ulnReconf} },
	} {
		k := good
		edit(&k)
		if judge(k) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}
