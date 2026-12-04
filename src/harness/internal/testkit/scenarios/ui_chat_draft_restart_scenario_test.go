//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"html"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// What the composer fragment (GET /sessions/{sid}/composer, composer.view)
// says of the draft: its revision, request id, text and attachment ids.
var (
	draftRev  = regexp.MustCompile(`name="rev" value="(\d+)"`)
	draftReq  = regexp.MustCompile(`name="requestId" value="([^"]+)"`)
	draftText = regexp.MustCompile(`(?s)<textarea[^>]*id="composer-text"[^>]*>(.*?)</textarea>`)
	draftRefs = regexp.MustCompile(`<li data-ref="([^"]+)"`)
)

type draftSeen struct {
	rev, requestID, text string
	refs                 []string
}

func readDraft(t *testing.T, c *storageClient, sid string) draftSeen {
	t.Helper()
	code, body := c.send(http.MethodGet, "/sessions/"+sid+"/composer", nil, "text/html")
	page := string(body)
	rev, req, text := draftRev.FindStringSubmatch(page), draftReq.FindStringSubmatch(page), draftText.FindStringSubmatch(page)
	if code != http.StatusOK || rev == nil || req == nil || text == nil {
		t.Fatalf("GET composer of %s answered %d without a draft form:\n%s", sid, code, page)
	}
	d := draftSeen{rev: rev[1], requestID: req[1], text: html.UnescapeString(text[1])}
	for _, m := range draftRefs.FindAllStringSubmatch(page, -1) {
		d.refs = append(d.refs, m[1])
	}
	return d
}

// uploadFile posts one file to session.upload as the composer's form does.
func uploadFile(t *testing.T, c *storageClient, sid, name string, data []byte) (int, []byte) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, err := mw.CreateFormFile("file", name)
	if err == nil {
		_, err = fw.Write(data)
	}
	if err == nil {
		err = mw.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	path := "/sessions/" + sid + "/uploads"
	req, err := http.NewRequestWithContext(c.ctx, http.MethodPost, c.origin+path, &b)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", c.origin)
	req.Header.Set("X-DSH-Token", c.token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return c.do(req, "POST "+path, "application/json")
}

// TestDraftSurvivesHostRestart is the dsh-process half of DH-D-UICHAT-4
// (implementation-plan Stage 8.3, 41.4): the draft is the host's record.
//
// Given the built dsh web on a temporary home (modernc SQLite) and a plain HTTP
// client signed in as the owner, a session with a saved draft whose text
// carries the token of its one attachment,
// When the host is stopped and started again on the same home,
// Then the composer fragment, read by a client signed in afresh, holds the same
// text and the same attachment id.
//
// Inputs: DSH_BIN, the built dsh. Cleanup: the hosts stop and the home is
// deleted.
func TestDraftSurvivesHostRestart(t *testing.T) {
	scenario.Run(t, "DH-T-UICHAT-5", scenario.Needs{Bin: true, Deadline: 10 * time.Minute}, func(s *scenario.S) {
		// s19NoOpen: the host prints its launch link instead of handing it to
		// the system browser, which would spend the one-time token first.
		args := []string{"--home", s.Home, "--layer", writeLayer(t, s19NoOpen), "web"}
		start := func() (*dshHost, *storageClient) {
			h := startDshOnTerminal(t, []string{"DSH_HOME=" + s.Home}, s.Bin, args...)
			s.Cleanup(func() {
				_ = terminate(t, h)
				h.await(time.Minute)
			})
			return h, storageSignIn(t, s.Context(), storageLaunchLink(t, h, 2*time.Minute))
		}

		h, c := start()
		var ws storageWorkspaceView
		if code, body := c.call(http.MethodPost, "/workspaces", url.Values{"path": {s.Workspace}}, &ws); code != http.StatusOK || ws.ID == "" {
			t.Fatalf("POST /workspaces answered %d: %s", code, body)
		}
		var created struct {
			Session string `json:"session"`
		}
		if code, body := c.call(http.MethodPost, "/sessions", url.Values{"workspace": {ws.ID}, "requestId": {"draft-restart-1"}}, &created); code != http.StatusOK || created.Session == "" {
			t.Fatalf("POST /sessions answered %d: %s", code, body)
		}
		sid := created.Session

		var up struct {
			Attachments []struct{ Ref, Name string } `json:"attachments"`
		}
		code, body := uploadFile(t, c, sid, "notes.txt", []byte("kept across the restart\n"))
		if code != http.StatusOK {
			t.Fatalf("upload answered %d: %s", code, body)
		}
		if err := json.Unmarshal(body, &up); err != nil || len(up.Attachments) != 1 || up.Attachments[0].Ref == "" {
			t.Fatalf("upload answered %s (%v), want one attachment", body, err)
		}
		ref := up.Attachments[0].Ref
		text := "a half-typed answer, with [notes.txt](dsh-attachment:" + ref + ")"
		d := readDraft(t, c, sid)
		if code, body := c.call(http.MethodPut, "/sessions/"+sid+"/draft", url.Values{"text": {text}, "rev": {d.rev}, "requestId": {d.requestID}}, nil); code != http.StatusOK {
			t.Fatalf("PUT draft answered %d: %s", code, body)
		}
		before := readDraft(t, c, sid)
		if before.text != text || !slices.Equal(before.refs, []string{ref}) {
			t.Fatalf("before the restart the draft is %+v, want %q with %s", before, text, ref)
		}

		if err := terminate(t, h); err != nil {
			t.Fatalf("stopping the host: %v", err)
		}
		if !h.await(time.Minute) {
			t.Fatal("the host did not stop within a minute")
		}
		_, c = start()
		after := readDraft(t, c, sid)
		if after.text != text || !slices.Equal(after.refs, []string{ref}) || after.requestID != before.requestID {
			t.Fatalf("after the restart the draft is %+v, want %+v", after, before)
		}
		t.Logf("evidence: session %s draft rev %s text %q attachments %v, unchanged across the restart", sid, after.rev, after.text, after.refs)
	})
}
