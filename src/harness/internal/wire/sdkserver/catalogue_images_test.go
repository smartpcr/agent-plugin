package sdkserver_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/sdkserver"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc/jsonrpctest"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// withCatalogue gives r's server a catalogue holding vendor/model-a and
// vendor/model-a-mini on the rig's route, and vendor/elsewhere on a route the
// runtime does not serve.
func (r *rig) withCatalogue(t *testing.T) {
	t.Helper()
	entry := func(id, rt, model string) llm.Entry {
		return llm.Entry{ID: vocab.RouteID(id), Route: vocab.RouteID(rt), Model: model, Wire: llm.WireOpenAIChat, DisplayName: id, ContextWindow: 1000}
	}
	cat := must(llm.NewCatalogue("vendor/model-a",
		entry("vendor/model-a", string(route), fakemodel.ModelName),
		entry("vendor/model-a-mini", string(route), "mini"),
		entry("vendor/elsewhere", "r/none", "x"),
	))
	r.o.Catalogue = func() *llm.Catalogue { return cat }
}

// withAttachments gives r's server an attachment store on a temp home and
// returns the store and the home's root.
func (r *rig) withAttachments(t *testing.T) (*attachments.Store, string) {
	t.Helper()
	root := t.TempDir()
	l := home.New(root)
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	st := must(attachments.New(must(blob.New(l)), attachments.Config{}))
	r.o.Attachments = func() *attachments.Store { return st }
	return st, root
}

func modelRoute(id, model string) *protocol.ModelRoute {
	return &protocol.ModelRoute{Provider: id, Model: model}
}

// H-2: a route is a catalogue id compared byte for byte; a prefix, another case
// or a model other than the entry's is llm/unknown-route and creates nothing.
func TestCatalogueValidatesTheRouteByExactID(t *testing.T) {
	r := newRig(t, fakemodel.Reply("ok"))
	r.withCatalogue(t)
	cl := connect(t, r.server())

	for _, p := range []*protocol.ModelRoute{
		modelRoute("vendor/model-", ""),
		modelRoute("VENDOR/model-a", ""),
		modelRoute("vendor/model-a", "mini"),
		modelRoute(string(route), fakemodel.ModelName), // a runtime route is not a catalogue id
	} {
		cl.refused("session/create", protocol.SessionCreateParams{SessionID: "ses_refused", Model: p}, string(llm.ReasonUnknownRoute))
	}
	cl.refused("session/create", protocol.SessionCreateParams{Model: modelRoute("vendor/elsewhere", "")}, string(vocab.CodeNoRoute))
	if _, err := r.st.Stat(context.Background(), "ses_refused"); err == nil {
		t.Fatal("a refused create left a stored session")
	}

	var created protocol.SessionCreateResult
	cl.call("session/create", protocol.SessionCreateParams{Model: modelRoute("vendor/model-a", "")}, &created)
	cl.refused("session/model/set", protocol.ModelSetParams{SessionID: created.SessionID, Model: protocol.ModelRoute{Provider: "vendor/model-a-min"}}, string(llm.ReasonUnknownRoute))
	var set protocol.ModelSetResult
	cl.call("session/model/set", protocol.ModelSetParams{SessionID: created.SessionID, Model: protocol.ModelRoute{Provider: "vendor/model-a-mini", Model: "mini"}}, &set)
	cl.call("session/model/set", protocol.ModelSetParams{SessionID: created.SessionID, Model: protocol.ModelRoute{Provider: "vendor/model-a"}}, &set)

	var sent protocol.SessionPromptResult
	cl.call("session/prompt", protocol.SessionPromptParams{SessionID: created.SessionID, Content: text("hello")}, &sent)
	var w protocol.LastSeqResult
	cl.call("session/wait", protocol.SessionRef{SessionID: created.SessionID}, &w)
	reqs := r.tr.Requests()
	if len(reqs) != 1 || !strings.Contains(string(reqs[0].Body), `"`+fakemodel.ModelName+`"`) {
		t.Fatalf("model requests = %d, want one naming the entry's model %s", len(reqs), fakemodel.ModelName)
	}
}

// pngOf is a w x h PNG of distinct pixels, small enough to be stored verbatim.
func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: uint8(x ^ y), A: 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// noisePNG is a w x h PNG of seeded noise, which PNG cannot compress.
func noisePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	rnd := rand.New(rand.NewPCG(1, 2))
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = uint8(rnd.Uint32())
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func imageBlock(data []byte, mime string) protocol.ContentBlock {
	return protocol.ContentBlock{Type: "image", Data: base64.StdEncoding.EncodeToString(data), MimeType: mime, Name: "shot.png"}
}

// files is every regular file below root.
func files(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			out = append(out, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// H-3: an inline image is admitted through storage/attachments and stored once;
// the user message references the stored object, whose bytes are the image's.
func TestInlineImageIsAdmittedAndStoredOnce(t *testing.T) {
	r := newRig(t, fakemodel.Reply("seen"))
	st, root := r.withAttachments(t)
	r.o.Limits.MaxInlineBytes = 1 << 20
	srv := r.server()
	owner, other := connect(t, srv), connect(t, srv)
	id := owner.create()
	pic := pngOf(t, 64, 48)

	// Nothing is stored for a session the connection does not drive.
	before := files(t, root)
	other.refused("session/prompt", protocol.SessionPromptParams{SessionID: id, Content: []protocol.ContentBlock{imageBlock(pic, "image/png")}}, protocol.ReasonSessionNotOwned)
	if after := files(t, root); len(after) != len(before) {
		t.Fatalf("an unowned prompt stored %d files", len(after)-len(before))
	}

	var sent protocol.SessionPromptResult
	owner.call("session/prompt", protocol.SessionPromptParams{SessionID: id, Content: []protocol.ContentBlock{
		imageBlock(pic, "image/png"), {Type: "text", Text: "what is this?"}, imageBlock(pic, ""),
	}}, &sent)
	var w protocol.LastSeqResult
	owner.call("session/wait", protocol.SessionRef{SessionID: id}, &w)

	var page protocol.SessionHistoryResult
	owner.call("session/history", protocol.SessionHistoryParams{SessionID: id, Types: []string{"user/message"}}, &page)
	if len(page.Events) != 1 {
		t.Fatalf("user messages = %d, want 1", len(page.Events))
	}
	var msg struct {
		Message struct {
			Blocks []vocab.Block `json:"blocks"`
		} `json:"message"`
	}
	if err := json.Unmarshal(page.Events[0].Data, &msg); err != nil {
		t.Fatal(err)
	}
	var texts []string
	var images []vocab.Image
	for _, b := range msg.Message.Blocks {
		switch {
		case b.Image != nil:
			images = append(images, *b.Image)
		case b.Text != nil:
			texts = append(texts, b.Text.Text)
		}
	}
	if !slices.Equal(texts, []string{"what is this?"}) || len(images) != 2 || images[0] != images[1] || images[0].MediaType != "image/png" {
		t.Fatalf("user message = %s, want the text and the one stored image twice", page.Events[0].Data)
	}
	ref, ok := attachments.ParseRef(images[0].Ref)
	if !ok {
		t.Fatalf("image ref %q does not parse", images[0].Ref)
	}
	path, ok := st.HostPath(attachments.FileRef{Ref: ref})
	if !ok {
		t.Fatalf("image ref %q names no stored object", images[0].Ref)
	}
	if ref, ok = st.LookupPath(path); !ok {
		t.Fatalf("%s is not a stored object", path)
	}
	rc := must(st.Open(context.Background(), ref))
	defer rc.Close()
	if got := must(io.ReadAll(rc)); !bytes.Equal(got, pic) {
		t.Fatalf("the stored object is %d bytes, not the %d-byte image", len(got), len(pic))
	}
}

// Admission refusals are sdk/invalid-content and append nothing.
func TestInlineImageRefusals(t *testing.T) {
	r := newRig(t)
	r.withAttachments(t)
	r.o.Limits.MaxInlineBytes = 4096
	srv := r.server()
	cl := connect(t, srv)
	id := cl.create()
	last := cl.lastSeq(id)

	pic := pngOf(t, 8, 8)
	noisy := noisePNG(t, 64, 64)
	if len(noisy) <= 4096 {
		t.Fatalf("the over-limit image is only %d bytes", len(noisy))
	}
	for name, b := range map[string]protocol.ContentBlock{
		"not base64":     {Type: "image", Data: "%%%", MimeType: "image/png"},
		"not an image":   imageBlock([]byte("plain text, not a picture"), ""),
		"bmp mime type":  imageBlock(pic, "image/bmp"),
		"over the limit": imageBlock(noisy, "image/png"),
		"truncated png":  imageBlock(pic[:len(pic)/2], "image/png"),
	} {
		t.Log(name)
		cl.refused("session/prompt", protocol.SessionPromptParams{SessionID: id, Content: []protocol.ContentBlock{b, {Type: "text", Text: "x"}}}, protocol.ReasonInvalidContent)
	}
	if got := cl.lastSeq(id); got != last {
		t.Fatalf("a refused image appended events: last seq %d, was %d", got, last)
	}
}

// initializeResult is what initialize answers a fresh connection to srv.
func initializeResult(t *testing.T, srv *sdkserver.Server) protocol.InitializeResult {
	t.Helper()
	c := must(srv.Connect())
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	_, peer := jsonrpctest.NewPeer(t, jsonrpc.Options{Methods: c.Methods()})
	cl := &client{t: t, peer: peer}
	var init protocol.InitializeResult
	cl.call("initialize", protocol.InitializeParams{ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "test"}}, &init)
	return init
}

// Images are offered exactly when an attachment store is mounted, with the
// inline limit capped by admission's.
func TestInitializeOffersImagesWithAStore(t *testing.T) {
	bare := newRig(t)
	if init := initializeResult(t, bare.server()); init.Capabilities.Images || init.Limits.MaxInlineBytes != 0 {
		t.Fatalf("without a store: capabilities %+v, limits %+v; want no images", init.Capabilities, init.Limits)
	}
	cl := connect(t, bare.server())
	id := cl.create()
	cl.refused("session/prompt", protocol.SessionPromptParams{SessionID: id, Content: []protocol.ContentBlock{imageBlock(pngOf(t, 4, 4), "image/png")}}, protocol.ReasonInvalidContent)

	r := newRig(t)
	r.withAttachments(t)
	if init := initializeResult(t, r.server()); !init.Capabilities.Images || init.Limits.MaxInlineBytes != attachments.DefaultImageLimits.MaxBytes {
		t.Fatalf("with a store: capabilities %+v, limits %+v; want images up to %d bytes", init.Capabilities, init.Limits, attachments.DefaultImageLimits.MaxBytes)
	}
	r.o.Limits.MaxInlineBytes = 1 << 40
	if init := initializeResult(t, r.server()); init.Limits.MaxInlineBytes != attachments.DefaultImageLimits.MaxBytes {
		t.Fatalf("a configured limit above admission's reports %d, want %d", init.Limits.MaxInlineBytes, attachments.DefaultImageLimits.MaxBytes)
	}
}
