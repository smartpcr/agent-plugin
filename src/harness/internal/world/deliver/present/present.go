// Package present is tool.present (DH-D-FS-10): the model hands the user a
// finished file. present refuses a missing path, a directory and a final
// symbolic link, reads each file once through the operation service to hash it
// and store a copy in the attachment store, and answers one "Presented <path>"
// line a file. deliver/present is appended only when the call's settled result
// is not an error (tools.Settled), so a refused, blocked or failed call records
// nothing. The file-reference guidance (prompt.SectionFileReferences) is
// registered when the carrier declares that it shows file links.
package present

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// Name is the component's catalogue name.
const Name = "tool.present"

// ToolName is the model-facing name.
const ToolName = "present"

// DefaultMaxFiles is the most files one call presents when Config.MaxFiles is 0.
const DefaultMaxFiles = 20

// Config configures tool.present. ShowsLinks and ShowsCards are what the
// carrier (the UI or client the session is shown in) declares.
type Config struct {
	MaxFiles   int  `json:"maxFiles,omitempty"`
	ShowsLinks bool `json:"showsLinks,omitempty"`
	ShowsCards bool `json:"showsCards,omitempty"`
}

func (c Config) maxFiles() int {
	if c.MaxFiles <= 0 {
		return DefaultMaxFiles
	}
	return c.MaxFiles
}

// File is one presented file: the path as given, the SHA-256 and size of the
// bytes read, and the stored copy.
type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Copy   string `json:"copy"`
	Name   string `json:"name"`
}

// Payload is deliver/present: the files of one successful present call.
type Payload struct {
	CallID string `json:"call_id"`
	Files  []File `json:"files"`
}

// Type is the durable event of one present call.
var Type = event.MustDefine(event.Default(), event.Spec[Payload]{Name: "deliver/present", Version: 1,
	Validate: func(p Payload) error {
		if p.CallID == "" || len(p.Files) == 0 {
			return fmt.Errorf("deliver/present: a call id and at least one file are required")
		}
		return nil
	}})

// inputSchema is written out: a Go slice derives a nullable array, which the
// model-facing schema refuses.
const inputSchema = `{"type":"object","additionalProperties":false,"required":["paths"],"properties":{"paths":{"type":"array",` +
	`"minItems":1,"items":{"type":"string","minLength":1}}}}`

// Sessions finds the live session of a call; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Presenter is the tool's state: the files each call read, held until its
// result settles.
type Presenter struct {
	ops      *ops.Service
	store    *attachments.Store
	sessions Sessions
	cfg      Config

	mu      sync.Mutex
	pending map[string][]File
}

// New is a presenter over o, store and sessions.
func New(o *ops.Service, store *attachments.Store, sessions Sessions, cfg Config) *Presenter {
	return &Presenter{ops: o, store: store, sessions: sessions, cfg: cfg, pending: map[string][]File{}}
}

func key(id session.ID, callID string) string { return string(id) + "\x00" + callID }

// Declaration is present's declaration.
func (p *Presenter) Declaration() *tools.Declaration {
	return tools.Dynamic(tools.DynamicSpec{
		Name: ToolName, Origin: Name, Schema: json.RawMessage(inputSchema),
		Description: fmt.Sprintf("Show the user finished files you produced, as cards they can open or download. "+
			"Give 1 to %d paths of regular files.", p.cfg.maxFiles()),
		Run: func(ctx context.Context, args json.RawMessage, run tools.Run) (json.RawMessage, error) {
			var in struct {
				Paths []string `json:"paths"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf("present: %w", err)
			}
			files, err := p.present(ctx, run, in.Paths)
			if err != nil {
				return nil, err
			}
			p.mu.Lock()
			p.pending[key(run.Agent.Session, run.CallID)] = files
			p.mu.Unlock()
			lines := make([]string, len(files))
			for i, f := range files {
				lines[i] = "Presented " + f.Path
			}
			return json.Marshal(strings.Join(lines, "\n"))
		},
		Effects: []tools.Effect{tools.EffectSession},
	})
}

func (p *Presenter) present(ctx context.Context, run tools.Run, paths []string) ([]File, error) {
	if n := len(paths); n == 0 || n > p.cfg.maxFiles() {
		return nil, herr.Newf(herr.Reason(tools.CodeInvalidArguments), "present takes 1 to %d paths, not %d", p.cfg.maxFiles(), n)
	}
	c := ops.Call{Session: run.Agent.Session, CallID: run.CallID}
	max := attachments.DefaultConfig.MaxFileBytes
	files := make([]File, 0, len(paths))
	for _, path := range paths {
		ref := fs.Ref{Path: path, NoFollowFinal: true}
		info, err := p.ops.Stat(ctx, c, ref)
		if err != nil {
			return nil, err
		}
		switch {
		case !info.Exists:
			return nil, herr.Newf(fs.CodeNotFound, "present: %s does not exist", path)
		case info.Type != fs.TypeFile:
			return nil, herr.Newf(fs.CodeInvalidPath, "present: %s is a %s, not a regular file", path, info.Type)
		case info.Size > max:
			return nil, herr.Newf(blob.ReasonTooLarge, "present: %s is %d bytes, more than %d", path, info.Size, max)
		}
		rc, in, err := p.ops.Open(ctx, c, ref)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, max+1))
		_ = rc.Close()
		if err != nil {
			return nil, herr.Wrap(fs.CodeIO, err, "present: read "+path)
		}
		sum := sha256.Sum256(data)
		fr, err := p.store.SaveFile(ctx, filepath.Base(in.Target.Display), bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		files = append(files, File{Path: path, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), Copy: fr.Ref.String(), Name: fr.Name})
	}
	return files, nil
}

// settled appends deliver/present for a present call whose settled result is
// not an error; any other settled present call drops what it read.
func (p *Presenter) settled(ctx *cordis.Context, s tools.Settlement) error {
	c := s.Call()
	if c.Name() != ToolName {
		return nil
	}
	k := key(c.Agent().Session, c.ID())
	p.mu.Lock()
	files, ok := p.pending[k]
	delete(p.pending, k)
	p.mu.Unlock()
	if !ok || s.Result().IsError {
		return nil
	}
	sess, ok := p.sessions.Get(c.Agent().Session)
	if !ok {
		return fmt.Errorf("present: session %s is not live", c.Agent().Session)
	}
	d, err := Type.Draft(Payload{CallID: c.ID(), Files: files})
	if err != nil {
		return err
	}
	_, err = sess.Append(ctx.Lifetime(), d)
	return err
}

// Section is the file-reference guidance for cfg: the card sentences only when
// the carrier shows cards and present is visible in the step.
func Section(cfg Config) prompt.Section {
	return prompt.Section{Name: prompt.SectionFileReferences, Order: prompt.OrderTools, Literal: true,
		Func: func(in prompt.Input) (string, error) {
			cards := false
			if cfg.ShowsCards && in.View != nil {
				_, cards = in.View.Lookup(ToolName)
			}
			return prompt.FileReferences(cfg.ShowsLinks, cards), nil
		}}
}

// Component is tool.present: it registers present over the operation service
// and the attachment store, appends deliver/present on tools.Settled, and
// registers the file-reference guidance when a prompt service is mounted and
// the carrier shows file links.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	o, err := ops.Key.Get(ctx)
	if err != nil {
		return err
	}
	store, err := attachments.Key.Get(ctx)
	if err != nil {
		return err
	}
	ss, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := tools.Key.Get(ctx)
	if err != nil {
		return err
	}
	p := New(o, store, ss, cfg)
	if _, err := tools.Settled.On(ctx, p.settled); err != nil {
		return err
	}
	if _, err := svc.Register(ctx, p.Declaration()); err != nil {
		return err
	}
	if ps, ok := prompt.Key.Lookup(ctx); ok && cfg.ShowsLinks {
		_, err = ps.Section(ctx, Section(cfg))
	}
	return err
}, cordis.WithInject(ops.Key.Name(), attachments.Key.Name(), session.Key.Name(), tools.Key.Name()))

// CatalogItem is the tool.present catalogue item.
func CatalogItem() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}
