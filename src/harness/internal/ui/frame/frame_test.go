package frame_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/frame"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

func confirm() frame.Confirm {
	return frame.Confirm{
		ID:     "confirm-delete",
		Title:  kit.Verbatim("Delete this session?"),
		Body:   kit.Verbatim("Its messages are removed from this host."),
		Label:  kit.Verbatim("Delete"),
		Danger: true,
		Do:     kit.Request{Route: "session.delete", Path: "/sessions/s1/delete", Token: "tok", Target: "#main"},
		Back:   "/sessions/s1",
	}
}

// TC-08g: the confirm dialog is a labelled, described alertdialog drawn open,
// whose Cancel link has focus first and whose request is a plain POST form, so
// it works without script; pinned in dialog.golden in English and Chinese.
//
//dsh:test DH-T-UIKIT-1, DH-T-UIKIT-4
func TestConfirmDialogDegradesWithoutScript(t *testing.T) {
	var all strings.Builder
	for _, lang := range []string{"en", "zh"} {
		var w bytes.Buffer
		if err := frame.Views.Confirm.Render(&w, ui.Req{Lang: lang}, confirm()); err != nil {
			t.Fatal(err)
		}
		got := w.String()
		for _, want := range []string{
			`<dialog class="k-dialog" id="confirm-delete" data-modal open role="alertdialog" aria-labelledby="confirm-delete-title" aria-describedby="confirm-delete-desc">`,
			`<h2 class="k-dialog-title" id="confirm-delete-title">Delete this session?</h2>`,
			`<form class="k-dialog-actions" method="post" action="/sessions/s1/delete"`,
			`<input type="hidden" name="_token" value="tok">`,
			`href="/sessions/s1" autofocus>`,
			`<form class="k-dialog-close" method="dialog">`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s confirm lacks %s:\n%s", lang, want, got)
			}
		}
		if err := kit.Lint(`<div id="dialogs">` + got + `</div><main id="main"></main>`); err != nil {
			t.Errorf("%s confirm: %v", lang, err)
		}
		all.WriteString("== " + lang + " ==\n" + got + "\n")
	}
	golden.Assert(t, "dialog", all.String())
}

// A plain dialog is labelled by its heading, described by its first paragraph
// when it has one, and closes by a link back without script.
//
//dsh:test DH-T-UIKIT-4
func TestDialogAndTooltip(t *testing.T) {
	for _, body := range []kit.Text{{}, kit.Verbatim("All shortcuts.")} {
		var w bytes.Buffer
		d := frame.Dialog{ID: "keys", Title: kit.Msg(msg.KitMoreActions), Body: body, Back: "/"}
		if err := frame.Views.Dialog.Render(&w, ui.Req{Lang: "en"}, d); err != nil {
			t.Fatal(err)
		}
		got := w.String()
		if err := kit.Lint(`<div id="dialogs">` + got + `</div>`); err != nil {
			t.Errorf("dialog: %v\n%s", err, got)
		}
		if desc := strings.Contains(got, `aria-describedby="keys-desc"`); desc == body.IsZero() {
			t.Errorf("body %q: described %v:\n%s", body.Value(), desc, got)
		}
		if !strings.Contains(got, `<a class="k-button" id="keys-back" data-variant="outline" data-size="md" href="/">Close</a>`) {
			t.Errorf("dialog has no close link back:\n%s", got)
		}
	}
	var w bytes.Buffer
	if err := frame.Views.Tooltip.Render(&w, ui.Req{Lang: "en"}, frame.Tooltip{ID: "tip", Text: kit.Verbatim("<b>")}); err != nil {
		t.Fatal(err)
	}
	if want := `<k-tip data-island><span class="k-tip" id="tip" role="tooltip" popover="manual">&lt;b&gt;</span></k-tip>`; w.String() != want {
		t.Errorf("tooltip = %s, want %s", w.String(), want)
	}
}

// A dialog without a name or a way back, and a confirm of anything but a
// valid POST, are refused and write nothing.
//
//dsh:test DH-T-UIKIT-4
func TestOverlaysRefuse(t *testing.T) {
	en := ui.Req{Lang: "en"}
	bad := []frame.Confirm{}
	for _, f := range []func(*frame.Confirm){
		func(c *frame.Confirm) { c.ID = "" },
		func(c *frame.Confirm) { c.ID = "1x" },
		func(c *frame.Confirm) { c.Title = kit.Text{} },
		func(c *frame.Confirm) { c.Body = kit.Text{} },
		func(c *frame.Confirm) { c.Label = kit.Text{} },
		func(c *frame.Confirm) { c.Label = kit.Msg("kit.nope") },
		func(c *frame.Confirm) { c.Back = "https://example.com/" },
		func(c *frame.Confirm) { c.Back = "//example.com/" },
		func(c *frame.Confirm) { c.Do.Method = "GET" },
		func(c *frame.Confirm) { c.Do.Token = "" },
	} {
		c := confirm()
		f(&c)
		bad = append(bad, c)
	}
	for _, c := range bad {
		var w bytes.Buffer
		if err := frame.Views.Confirm.Render(&w, en, c); !errors.Is(err, kit.ErrInvalid) || w.Len() != 0 {
			t.Errorf("%+v rendered %q, %v; want refused", c, w.String(), err)
		}
	}
	var w bytes.Buffer
	if err := frame.Views.Dialog.Render(&w, en, frame.Dialog{ID: "d", Back: "/"}); err == nil || w.Len() != 0 {
		t.Errorf("an untitled dialog rendered %q", w.String())
	}
	if err := frame.Views.Tooltip.Render(&w, en, frame.Tooltip{ID: "tip"}); err == nil || w.Len() != 0 {
		t.Errorf("an empty tooltip rendered %q", w.String())
	}
}
