package transcript_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

func lines(text string) func(context.Context, io.Writer) error {
	return func(_ context.Context, w io.Writer) error {
		_, err := io.WriteString(w, text)
		return err
	}
}

func object(text string) func(context.Context) (io.ReadCloser, error) {
	return func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(text)), nil }
}

var errGone = errors.New("object is gone")

func gone(context.Context) (io.ReadCloser, error) { return nil, errGone }

// archive is session s with a visible and a hidden descendant, an attachment
// of each, and one attachment whose object is gone.
func archive() transcript.Archive {
	return transcript.Archive{
		Sessions: []transcript.ArchiveSession{
			{ID: "s", Export: lines(`{"dsh_export":1,"session":{"id":"s"},"inherited":0}` + "\n" + `{"dsh_export_end":{"events":0,"sha256":"00"}}` + "\n")},
			{ID: "s.child", Parent: "s", Export: lines(`{"dsh_export":1,"session":{"id":"s.child"},"inherited":0}` + "\n")},
			{ID: "s.hidden", Parent: "s", Export: lines("secret lines\n")},
		},
		Attachments: []transcript.Attachment{
			{Session: "s", Name: "notes.md", Open: object("# Notes\n")},
			{Session: "s", Name: "img/missing.png", Open: gone},
			{Session: "s.child", Name: "out.txt", Open: object("child output\n")},
			{Session: "s.hidden", Name: "secret.txt", Open: object("secret\n")},
		},
	}
}

func TestWriteArchiveGolden(t *testing.T) {
	var buf bytes.Buffer
	m, err := transcript.WriteArchive(bg, &buf, archive(), transcript.ArchiveOptions{Visible: except("s.hidden")})
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "transcript/archive", buf.Bytes())

	var again bytes.Buffer
	if _, err := transcript.WriteArchive(bg, &again, archive(), transcript.ArchiveOptions{Visible: except("s.hidden")}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), again.Bytes()) {
		t.Fatal("the same input wrote different bytes")
	}
	if len(m.Omitted) != 1 || m.Omitted[0] != (transcript.Omission{Session: "s", Name: "img/missing.png", Reason: errGone.Error()}) {
		t.Fatalf("omitted = %+v, want the missing image only", m.Omitted)
	}
	if strings.Contains(buf.String(), "secret") {
		t.Fatal("the archive holds a session the caller does not see")
	}
}

func TestWriteArchiveReadsBack(t *testing.T) {
	var buf bytes.Buffer
	o := transcript.ArchiveOptions{Visible: except("s.hidden"), Config: transcript.DefaultConfig()}
	m, err := transcript.WriteArchive(bg, &buf, archive(), o)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
		if f.Method != zip.Deflate {
			t.Errorf("%s is not deflated", f.Name)
		}
	}
	want := []string{"sessions/s.jsonl", "sessions/s.child.jsonl", "attachments/s/notes.md", "attachments/s.child/out.txt", "manifest.json"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("entries = %q, want %q", names, want)
	}
	rc, err := zr.File[len(zr.File)-1].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	var got transcript.Manifest
	if err := json.NewDecoder(rc).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, m) {
		t.Fatalf("manifest entry %+v differs from the returned %+v", got, m)
	}
	if got.Sessions[1].Parent != "s" || got.Attachments[0].Bytes != int64(len("# Notes\n")) {
		t.Fatalf("manifest = %+v", got)
	}
}

func TestWriteArchiveRefusesUnsafeNames(t *testing.T) {
	for _, name := range []string{"", "../escape", "a/../../b", "/abs", `a\b`, "c:x", "a//b", "./a", "a/", "bell\a"} {
		a := archive()
		a.Attachments = append(a.Attachments, transcript.Attachment{Session: "s", Name: name, Open: object("x")})
		var buf bytes.Buffer
		if _, err := transcript.WriteArchive(bg, &buf, a, transcript.ArchiveOptions{Visible: except()}); err == nil || buf.Len() != 0 {
			t.Errorf("attachment %q: err %v, %d bytes written; want a refusal and nothing", name, err, buf.Len())
		}
	}
	a := archive()
	a.Sessions = append(a.Sessions, transcript.ArchiveSession{ID: "..", Export: lines("")})
	var buf bytes.Buffer
	if _, err := transcript.WriteArchive(bg, &buf, a, transcript.ArchiveOptions{Visible: except()}); err == nil || buf.Len() != 0 {
		t.Errorf("session \"..\": err %v, %d bytes; want a refusal and nothing", err, buf.Len())
	}
	a = archive()
	a.Attachments = append(a.Attachments, a.Attachments[0])
	if _, err := transcript.WriteArchive(bg, &bytes.Buffer{}, a, transcript.ArchiveOptions{Visible: except()}); err == nil {
		t.Error("a duplicate entry was accepted")
	}
}

func TestWriteArchiveSeesNothingWithoutVisibility(t *testing.T) {
	var buf bytes.Buffer
	m, err := transcript.WriteArchive(bg, &buf, archive(), transcript.ArchiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Sessions)+len(m.Attachments)+len(m.Omitted) != 0 {
		t.Fatalf("manifest = %+v, want empty", m)
	}
	if _, err := transcript.WriteArchive(bg, &buf, archive(), transcript.ArchiveOptions{Config: transcript.Config{CompressionLevel: 10}}); err == nil {
		t.Fatal("level 10 was accepted")
	}
}
