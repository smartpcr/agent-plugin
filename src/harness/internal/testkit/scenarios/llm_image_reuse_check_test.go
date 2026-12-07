//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"mime/multipart"
	"slices"
	"strings"
	"testing"
)

// llm6Multipart is a multipart/form-data upload body: a purpose field and one
// file part per entry of files, and its Content-Type.
func llm6Multipart(t *testing.T, files ...[]byte) (string, []byte) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := w.WriteField("purpose", "vision"); err != nil {
		t.Fatal(err)
	}
	for i, f := range files {
		p, err := w.CreateFormFile("file", fmt.Sprintf("image-%d.png", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Write(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return w.FormDataContentType(), b.Bytes()
}

// DH-E-LLM-6 passes only when the attached image itself is uploaded once, both
// turns reference its file id and never send it inline, and every request
// carries the route's one key and no cookie.
func TestLLM6CheckBindsTheUploadAndTheKey(t *testing.T) {
	const key = "k-1"
	img := []byte("\x89PNG\r\n\x1a\nllm6-attached-image")
	other := []byte("\x89PNG\r\n\x1a\nsome-other-file")
	inline := base64.StdEncoding.EncodeToString(img)
	upload := func(ct string, body []byte) llm6Exchange {
		return llm6Exchange{Method: "POST", Path: "/anthropic/v1/files", Key: key, ContentType: ct, Body: body, Status: 200, Response: []byte(`{"id":"file-7"}`)}
	}
	up := upload(llm6Multipart(t, img))
	model := func(body string) llm6Exchange {
		return llm6Exchange{Method: "POST", Path: "/anthropic/v1/messages", Key: key, Body: []byte(body)}
	}
	ref := model(`{"messages":[{"content":[{"type":"image","source":{"type":"file","file_id":"file-7"}}]}]}`)
	for _, c := range []struct {
		name  string
		ex    []llm6Exchange
		first int
		want  string
	}{
		{"uploaded once and reused", []llm6Exchange{up, ref, ref}, 2, ""},
		{"uploaded again in turn 2", []llm6Exchange{up, ref, up, ref}, 2, "uploaded 2 times"},
		{"never uploaded", []llm6Exchange{model(inline), model(inline)}, 1, "uploaded 0 times"},
		{"inline in turn 2", []llm6Exchange{up, ref, model(`"file-7" ` + inline)}, 2, "turn 2: model request /anthropic/v1/messages sends the image inline"},
		{"turn 2 sent nothing", []llm6Exchange{up, ref}, 2, "turn 2 sent no model request"},
		{"a different key", []llm6Exchange{up, ref, func() llm6Exchange { e := ref; e.Key = "k-2"; return e }()}, 2, "different credential"},
		{"a second credential header", []llm6Exchange{up, ref, func() llm6Exchange { e := ref; e.Authorization = "Bearer grant"; return e }()}, 2, "carries an Authorization header"},
		{"a cookie", []llm6Exchange{up, ref, func() llm6Exchange { e := ref; e.Cookie = true; return e }()}, 2, "carries a cookie"},
		{"no credential", []llm6Exchange{up, ref, func() llm6Exchange { e := ref; e.Key = ""; return e }()}, 2, "no x-api-key"},
		{"upload refused", []llm6Exchange{func() llm6Exchange { e := up; e.Status = 400; return e }(), ref, ref}, 2, "answered 400 with no file id"},
		{"id only named in text", []llm6Exchange{up, ref, model(`{"messages":[{"content":[{"type":"text","text":"see file-7"}]}]}`)}, 2, `turn 2: model request /anthropic/v1/messages has no image block whose source is file id "file-7"`},
		{"image block of another file", []llm6Exchange{up, ref, model(`{"messages":[{"content":[{"type":"text","text":"file-7"},{"type":"image","source":{"type":"file","file_id":"file-8"}}]}]}`)}, 2, "has no image block whose source is file id"},
		{"image block sent as base64", []llm6Exchange{up, model(`{"messages":[{"content":[{"type":"image","source":{"type":"file","file_id":"file-7"}},{"type":"image","source":{"type":"base64","data":"AAAA"}}]}]}`), ref}, 2, "turn 1: model request /anthropic/v1/messages sends the image inline"},
		{"upload without the image", []llm6Exchange{upload(llm6Multipart(t)), ref, ref}, 2, "is not the attached image: 0 file parts; want one"},
		{"upload of a different file", []llm6Exchange{upload(llm6Multipart(t, other)), ref, ref}, 2, "is not the attached image: its file part is"},
		{"a different file's id referenced", []llm6Exchange{upload(llm6Multipart(t, other)), ref, ref}, 2, `has no image block whose source is file id ""`},
		{"the image and another file in one upload", []llm6Exchange{upload(llm6Multipart(t, img, other)), ref, ref}, 2, "2 file parts; want one"},
		{"upload not multipart", []llm6Exchange{upload("application/octet-stream", img), ref, ref}, 2, "is not multipart/form-data"},
	} {
		id, errs := llm6Check(c.ex, c.first, img)
		got := strings.Join(errs, "\n")
		switch {
		case c.want == "" && (len(errs) > 0 || id != "file-7"):
			t.Errorf("%s: llm6Check = %q, %q; want file-7 and no error", c.name, id, errs)
		case c.want != "" && !strings.Contains(got, c.want):
			t.Errorf("%s: llm6Check errors %q; want one containing %q", c.name, errs, c.want)
		}
	}
}

// Output a step or cleanup command prints is logged without the route's key: an
// echoed fake key is replaced once a request has shown it, and withheld whole
// while none has.
func TestLLM6OutputNeverLogsAnEchoedKey(t *testing.T) {
	const key = "sk-FAKE-llm6-echoed"
	echoed := "stored key " + key + " for deepseek-official\n"
	if got := llm6Scrub(echoed, []string{key}); strings.Contains(got, key) || !strings.Contains(got, "[credential withheld]") {
		t.Errorf("llm6Scrub with the recorded key = %q; want the key replaced", got)
	}
	if got := llm6Scrub(echoed, nil); strings.Contains(got, key) || !strings.Contains(got, "withheld") {
		t.Errorf("llm6Scrub with no recorded key = %q; want the output withheld", got)
	}
	if got := llm6Withheld(echoed); strings.Contains(got, key) {
		t.Errorf("llm6Withheld = %q; holds the key", got)
	}
	if !llm6Holds(echoed, []string{"other", key}) || llm6Holds("clean", []string{key}) {
		t.Error("llm6Holds does not find exactly the recorded key")
	}
	_, errs := llm6Sweep([]string{"file-7"}, []string{key},
		func() (string, error) { return "", nil },
		func(string) (string, error) { return "curl: 401 for x-api-key " + key, errors.New("exit 1") })
	if got := strings.Join(errs, "\n"); len(errs) != 1 || strings.Contains(got, key) {
		t.Errorf("a failed deletion reported %q; want one error without the key", errs)
	}
}

// A listing that fails without output after a successful upload still deletes,
// and keeps for recovery, the id the vendor answered the upload with; ids the
// listing prints are added once.
func TestLLM6CleanupKeepsRecordedUploadIDs(t *testing.T) {
	var deleted []string
	del := func(id string) (string, error) { deleted = append(deleted, id); return "", nil }
	ids, errs := llm6Sweep([]string{"file-7"}, nil, func() (string, error) { return "", errors.New("exit 1") }, del)
	if !slices.Equal(ids, []string{"file-7"}) || !slices.Equal(deleted, []string{"file-7"}) {
		t.Errorf("after a failed listing: ids %q, deleted %q; want file-7 kept and deleted", ids, deleted)
	}
	if len(errs) != 1 || !strings.Contains(errs[0], "listing the upload index") {
		t.Errorf("after a failed listing: errors %q; want the listing failure, which keeps the id list", errs)
	}
	deleted = nil
	ids, errs = llm6Sweep([]string{"file-7"}, nil, func() (string, error) { return "file=file-7\nfile=file-9\n", nil }, del)
	if !slices.Equal(ids, []string{"file-7", "file-9"}) || !slices.Equal(deleted, ids) || len(errs) != 0 {
		t.Errorf("listed ids: %q, deleted %q, errors %q; want file-7 and file-9 once each", ids, deleted, errs)
	}

	rec := &llm6Recorder{ex: []llm6Exchange{
		{Method: "POST", Path: "/v1/files", Status: 200, Response: []byte(`{"id":"file-7"}`)},
		{Method: "POST", Path: "/v1/files", Status: 500, Response: []byte(`{"id":"file-bad"}`)},
		{Method: "POST", Path: "/v1/messages", Status: 200, Response: []byte(`{"id":"msg-1"}`)},
	}}
	if got := rec.uploaded(); !slices.Equal(got, []string{"file-7"}) {
		t.Errorf("recorded upload ids %q; want only the successful upload's file-7", got)
	}
}
