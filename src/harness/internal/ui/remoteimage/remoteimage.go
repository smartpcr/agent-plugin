// Package remoteimage loads a model message's remote images only after a click
// (DH-D-UICONV-5, DH-ADR-UICONV-5). The sanitizer never draws an <img> for
// them: it leaves the alt text and a numbered marker, and Slots draws, after
// the message, one slot per remote image showing its full address and a "Load
// image" button. The button posts the message's seq and the image's number; the
// host reads the address back from the committed event (never from the form),
// fetches it through Fetch, keeps raster bytes in a bounded per-session cache
// and answers the slot with an <img> whose src is on the host's own origin, so
// the page's img-src 'self' holds and the remote host never sees the browser.
package remoteimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
)

// The routes: the click that loads one image, and the cached bytes it shows.
const (
	RouteLoad  = "remoteimage.load"
	RouteImage = "remoteimage.image"
)

// Bounds of the fetch and the cache.
const (
	// MaxBytes is the largest image loaded; a larger answer is refused.
	MaxBytes = 4 << 20
	// CacheBytes bounds the cache; the oldest images leave first.
	CacheBytes = 32 << 20
)

// Fetch gets addr's answer: its status and at most limit bytes of its body. It
// is the routes' only path to the network.
type Fetch func(ctx context.Context, addr string, limit int64) (status int, body []byte, err error)

// Message is the text of the assistant message committed at seq in sid. It
// returns an error wrapping ErrNoMessage when there is none; any other error is
// a failed read.
type Message func(ctx context.Context, sid session.ID, seq event.Seq) (string, error)

// ErrNoMessage is no assistant message at the seq a form names: a 404, not a
// failure.
var ErrNoMessage = errors.New("remoteimage: no assistant message there")

// Deps are what the routes read. Fetch answers false while no fetcher is
// available (no egress service or sharing gate); a load then fails.
type Deps struct {
	Message Message
	Fetch   func() (Fetch, bool)
	Cache   *Cache
	Log     func(string, ...any)
}

type (
	slotData struct {
		ID, Session, Address, Token string
		Seq                         int64
		N                           int
		CanLoad                     bool
		Error                       msg.Key
	}
	loadedData struct{ ID, Address, Src string }
)

var views = template.Must(kit.Template("remoteimage").Parse(
	`{{define "remoteimage/slot"}}<figure id="{{.ID}}" class="ri-slot"><code class="ri-address">{{.Address}}</code>` +
		`{{with .Error}}<p class="ri-error" role="alert">{{t .}}</p>{{end}}` +
		`{{if .CanLoad}}<form method="post" action="/sessions/{{.Session}}/images" hx-post="/sessions/{{.Session}}/images" hx-target="#{{.ID}}" hx-swap="outerHTML">` +
		`<input type="hidden" name="_token" value="{{.Token}}"><input type="hidden" name="seq" value="{{.Seq}}"><input type="hidden" name="n" value="{{.N}}">` +
		`<button type="submit">[{{.N}}] {{t "remoteimage.load"}}</button></form>{{end}}</figure>{{end}}` +
		`{{define "remoteimage/slots"}}<div class="ri-slots">{{range .}}{{template "remoteimage/slot" .}}{{end}}</div>{{end}}` +
		`{{define "remoteimage/loaded"}}<figure id="{{.ID}}" class="ri-slot ri-loaded"><img src="{{.Src}}" alt="{{.Address}}" referrerpolicy="no-referrer"><figcaption><code class="ri-address">{{.Address}}</code></figcaption></figure>{{end}}`))

var (
	slotView   = ui.Register[slotData]("remoteimage/slot", views)
	slotsView  = ui.Register[[]slotData]("remoteimage/slots", views)
	loadedView = ui.Register[loadedData]("remoteimage/loaded", views)
)

// Slots are the slots of the remote images addrs of the message at seq in
// sid, in marker order; none for none. No slot holds an <img>; without canLoad,
// the principal's decision on RouteLoad, a slot is its address alone.
func Slots(env ui.Req, sid string, seq int64, addrs []string, canLoad bool) (ui.SafeHTML, error) {
	if len(addrs) == 0 {
		return ui.SafeHTML{}, nil
	}
	out := make([]slotData, len(addrs))
	for i, a := range addrs {
		out[i] = slot(env.FormToken, sid, seq, i+1, a)
		out[i].CanLoad = canLoad
	}
	return slotsView.HTML(env, out)
}

func slot(token, sid string, seq int64, n int, addr string) slotData {
	return slotData{ID: "ri-" + strconv.FormatInt(seq, 10) + "-" + strconv.Itoa(n), Session: sid, Address: addr, Token: token, Seq: seq, N: n, CanLoad: true}
}

// Raster is the type of body when it is a PNG, JPEG, GIF or WebP picture, by
// its leading bytes; anything else, SVG among them, is refused.
func Raster(body []byte) (string, bool) {
	switch t := http.DetectContentType(body); t {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return t, true
	}
	return "", false
}

// Cache keeps loaded images by session and address, bounded by bytes.
type Cache struct {
	mu    sync.Mutex
	max   int
	size  int
	order []string
	m     map[string]entry
}

type entry struct {
	sid, ctype string
	body       []byte
}

// NewCache is a cache of at most max bytes.
func NewCache(max int) *Cache { return &Cache{max: max, m: map[string]entry{}} }

// ID is the cache key of addr in sid: the image's path segment.
func ID(sid, addr string) string {
	h := sha256.Sum256([]byte(sid + "\x00" + addr))
	return hex.EncodeToString(h[:16])
}

func (c *Cache) put(sid, addr, ctype string, body []byte) string {
	id := ID(sid, addr)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[id]; ok {
		return id
	}
	for c.size+len(body) > c.max && len(c.order) > 0 {
		old := c.order[0]
		c.order = c.order[1:]
		c.size -= len(c.m[old].body)
		delete(c.m, old)
	}
	c.m[id] = entry{sid: sid, ctype: ctype, body: body}
	c.order = append(c.order, id)
	c.size += len(body)
	return id
}

func (c *Cache) get(sid, id string) (entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[id]
	return e, ok && e.sid == sid
}

type loadForm struct {
	Seq int64 `json:"seq" dsh:"min=0"`
	N   int   `json:"n" dsh:"min=1"`
}

// Routes are remoteimage.load and remoteimage.image, both on the session.
func Routes(d Deps) []web.Route {
	if d.Log == nil {
		d.Log = func(string, ...any) {}
	}
	if d.Cache == nil {
		d.Cache = NewCache(CacheBytes)
	}
	return []web.Route{
		{Name: RouteLoad, Method: http.MethodPost, Pattern: "/sessions/{sid}/images", Kind: web.Action,
			Access: access.On(access.Session("sid")), Form: &loadForm{}, Handle: d.load},
		{Name: RouteImage, Method: http.MethodGet, Pattern: "/sessions/{sid}/images/{id}", Kind: web.Download,
			Access: access.On(access.Session("sid"), access.Opaque("id")), Handle: d.image},
	}
}

var errNoFetch = errors.New("remoteimage: no fetcher")

// load fetches the image the form names and answers its slot drawn with it,
// or with why it was not loaded.
func (d Deps) load(rq *web.Request) web.Response {
	f, bad := web.FormAs[*loadForm](rq)
	if bad != nil {
		return bad
	}
	ctx, sid := rq.Context(), rq.Session("sid")
	text, err := d.Message(ctx, session.ID(sid), event.Seq(f.Seq))
	switch {
	case errors.Is(err, ErrNoMessage):
		return &web.Problem{Status: http.StatusNotFound}
	case err != nil:
		d.Log("remoteimage: reading %s at %d: %v", sid, f.Seq, err)
		return &web.Problem{Status: http.StatusInternalServerError, Code: web.CodeInternal}
	}
	addrs := render.RemoteImages(text)
	if f.N > len(addrs) {
		return &web.Problem{Status: http.StatusNotFound}
	}
	s := slot(rq.Env().FormToken, sid, f.Seq, f.N, addrs[f.N-1])
	id := ID(sid, s.Address)
	if _, ok := d.Cache.get(sid, id); !ok {
		var status int
		var body []byte
		fetch, ok := d.Fetch()
		if !ok {
			err = errNoFetch
		} else {
			status, body, err = fetch(ctx, s.Address, MaxBytes+1)
		}
		ctype, raster := Raster(body)
		switch {
		case err != nil || status != http.StatusOK:
			d.Log("remoteimage: %s: status %d: %v", s.Address, status, err)
			s.Error = msg.RemoteimageFailed
		case len(body) > MaxBytes || !raster:
			s.Error = msg.RemoteimageRefused
		}
		if s.Error != "" {
			return web.View(slotView, s)
		}
		d.Cache.put(sid, s.Address, ctype, body)
	}
	return web.View(loadedView, loadedData{ID: s.ID, Address: s.Address, Src: "/sessions/" + sid + "/images/" + id})
}

// image serves a loaded image's bytes from the session's cache.
func (d Deps) image(rq *web.Request) web.Response {
	e, ok := d.Cache.get(rq.Session("sid"), rq.Param("id"))
	if !ok {
		return &web.Problem{Status: http.StatusNotFound}
	}
	return web.Bytes(e.ctype, bytes.NewReader(e.body), web.CacheControl("private, max-age=3600"))
}
