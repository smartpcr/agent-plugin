package sessions

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// attachmentToken is an attachment chip in a message's text,
// "[name](dsh-attachment:<ref>)" (ui-chat.md DH-ADR-21); group 1 is the ref.
var attachmentToken = regexp.MustCompile(`\]\(dsh-attachment:([^)\s]+)\)`)

// admit is what a prompt sends: its text, and the attachments it carries
// (DH-D-UICHAT-2). They are the attachment tokens in the text and the uploads
// listed on the composer draft the send was read from (a form without script
// writes no token), each one an upload of this session. A staged upload the
// form detaches (its chip taken out before the draft saved that) is not sent;
// a token still in the text is. An image goes as an
// image of the message; any other file goes as its token, written at the end
// of the text when the text holds none. A ref the session did not upload
// refuses the send with 422 and the draft is left as it is.
func (h *handlers) admit(rq *web.Request, f *promptForm) (string, []vocab.Image, web.Response) {
	text := f.Text
	var refs []string
	for _, m := range attachmentToken.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(refs, m[1]) {
			refs = append(refs, m[1])
		}
	}
	var staged []Attachment
	if d, ok := h.drafts(); ok && f.Rev != 0 {
		var err error
		if staged, err = d.Staged(rq.Context(), rq.Principal(), sessionOf(rq), f.RequestID, f.Rev); err != nil {
			return "", nil, h.fail(rq, err)
		}
	}
	detached := strings.Fields(f.Detach)
	for _, a := range staged {
		if !slices.Contains(refs, a.Ref) && !slices.Contains(detached, a.Ref) {
			refs = append(refs, a.Ref)
		}
	}
	if len(refs) == 0 {
		return text, nil, nil
	}
	at, bad := need(h.d.Attachments, "attachment store")
	if bad != nil {
		return "", nil, bad
	}
	images, err := at.Images(rq.Context(), sessionOf(rq), refs)
	if herr.Has(err, blob.ReasonNotFound) {
		return "", nil, &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: "the message names an attachment this session did not upload"}
	}
	if err != nil {
		return "", nil, h.fail(rq, err)
	}
	for _, a := range staged {
		image := slices.ContainsFunc(images, func(i vocab.Image) bool { return i.Ref == a.Ref })
		if image || slices.Contains(detached, a.Ref) || strings.Contains(text, "](dsh-attachment:"+a.Ref+")") {
			continue
		}
		name := strings.NewReplacer("[", "", "]", "", "\n", " ").Replace(a.Name)
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += "[" + name + "](dsh-attachment:" + a.Ref + ")"
	}
	return text, images, nil
}

// refer records the uploads an admitted message carries (its images and the
// attachment tokens of its text) as referenced by the session's transcript. A
// failure is logged: the message stands, and the uploads stay the owner's only.
func (h *handlers) refer(rq *web.Request, text string, images []vocab.Image) {
	refs := referencedBy(text, images)
	if len(refs) == 0 {
		return
	}
	at, ok := h.d.Attachments()
	if !ok {
		return
	}
	if r, ok := at.(Referenced); ok {
		if err := r.Refer(rq.Context(), sessionOf(rq), refs); err != nil {
			h.log("routes/sessions: record the attachments %s sent: %v", sessionOf(rq), err)
		}
	}
}

// referencedBy is the refs a message of text and images carries: each image's, and
// each attachment token's of the text.
func referencedBy(text string, images []vocab.Image) []string {
	var refs []string
	for _, i := range images {
		refs = append(refs, i.Ref)
	}
	for _, m := range attachmentToken.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(refs, m[1]) {
			refs = append(refs, m[1])
		}
	}
	return refs
}

// messageRefs is referencedBy over a recorded message's text and image blocks.
func messageRefs(m vocab.Message) []string {
	var refs []string
	for _, b := range m.Blocks() {
		switch {
		case b.Text != nil:
			refs = append(refs, referencedBy(b.Text.Text, nil)...)
		case b.Image != nil:
			refs = append(refs, b.Image.Ref)
		}
	}
	return refs
}
