package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html/template"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Topic is a previewed file's interest (api.md, Workspace files; DH-D-API-9):
// key InterestKey(sid, path). A change of the file replaces its preview region
// with the first page read again through the bounded reader; a file no watch
// or poll can observe any more is marked stale.
const Topic = "file"

// InterestKey is the key of the preview of p in session sid.
func InterestKey(sid session.ID, p string) string { return string(sid) + "/" + p }

func splitKey(key string) (session.ID, string, bool) {
	sid, p, ok := strings.Cut(key, "/")
	return session.ID(sid), p, ok && sid != "" && p != ""
}

// PreviewRegion is the element id of the live preview with key.
func PreviewRegion(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "file-preview-" + hex.EncodeToString(sum[:8])
}

type previewData struct {
	ID, Path, Version, Problem string
	Lines                      []wsfiles.Line
	More, Stale, Changed       bool
}

var liveViews = template.Must(ui.Template("files.live").Parse(
	`{{define "files.preview"}}<pre id="{{.ID}}" hx-swap-oob="true" data-topic="file" data-path="{{.Path}}" data-version="{{.Version}}"` +
		`{{if .Problem}} data-problem="{{.Problem}}"{{end}}{{if .More}} data-more="true"{{end}}{{if .Stale}} data-stale="true"{{end}}{{if .Changed}} data-changed="true"{{end}}>` +
		`{{range $i, $l := .Lines}}{{if $i}}{{"\n"}}{{end}}<span data-line="{{$l.N}}">{{$l.Text}}</span>{{end}}</pre>{{end}}`))

var previewView = ui.Register[previewData]("files.preview", liveViews)

var errBadKey = errors.New("routes/files: a file interest is keyed <session>/<path>")

// Live serves the file topic over the same reader and directories as the routes.
type Live struct{ d Deps }

// NewLive is the file topic over d's reader and working directories.
func NewLive(d Deps) *Live { return &Live{d: d} }

// Source is the file topic, decided on the key's session as the routes are.
func (l *Live) Source() stream.Source {
	return stream.Source{Topic: Topic, Class: stream.State, Access: access.On(access.Session("sid")),
		Resources: func(_ context.Context, key string) ([]access.Resource, error) {
			sid, _, ok := splitKey(key)
			if !ok {
				return nil, errBadKey
			}
			return []access.Resource{{Kind: access.ResourceSession, ID: string(sid)}}, nil
		},
		Open: func(sub stream.Subscription) error {
			if sub.Key() == "" {
				return nil
			}
			go l.follow(sub)
			return nil
		}}
}

func (l *Live) follow(sub stream.Subscription) {
	ctx := sub.Context()
	sid, p, _ := splitKey(sub.Key())
	base := previewData{ID: PreviewRegion(sub.Key()), Path: p}
	draw := func(d previewData) {
		sub.Replace("#"+d.ID, func() (ui.SafeHTML, error) { return previewView.HTML(sub.Env(), d) })
	}
	var svc *wsfiles.Service
	if l.d.Files != nil {
		svc, _ = l.d.Files()
	}
	var root string
	var err error
	if svc != nil && l.d.Dir != nil {
		root, err = l.d.Dir(sid)
	}
	var changes <-chan struct{}
	if svc != nil && err == nil && root != "" {
		// A watch that fails leaves changes nil: the preview is drawn stale.
		if c, werr := svc.Watch(ctx, root, p); werr == nil {
			changes = c
		}
	}
	if changes == nil {
		base.Stale = true
		draw(base)
		return
	}
	var last previewData
	drawn := false
	for {
		d := base
		if t, err := svc.Text(ctx, root, p, 1, 0); err != nil {
			d.Problem = string(herr.Kind(err))
			if d.Problem == "" {
				d.Problem = "unreadable"
			}
		} else {
			d.Version, d.Lines, d.More, d.Changed = t.Version, t.Lines, t.More, t.Changed
		}
		if !drawn || !reflect.DeepEqual(last, d) {
			last, drawn = d, true
			draw(d)
		}
		select {
		case <-ctx.Done():
			return
		case _, ok := <-changes:
			if !ok {
				if ctx.Err() == nil {
					last.Stale = true
					draw(last)
				}
				return
			}
		}
	}
}

// watchable reports whether a preview of p can be followed: watching stays
// inside the session's directory.
func watchable(p string) bool {
	return p != "" && !filepath.IsAbs(p) && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "\\")
}
