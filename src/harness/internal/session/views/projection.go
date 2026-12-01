package views

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// Message projections (DH-D-SESSION-6, step 23.5): pure, versioned functions
// from derived history to what the model is shown. Features change what the
// model sees by a new projection version, never by rewriting the log; the
// session records the version on each request (session.Config.Projection,
// session.Request.Projection). Every version stays here, so a request built by
// an older one can still be rebuilt from its log.

// MessagesProjection is the name of the message projection.
const MessagesProjection = "messages"

// The versions of the message projection.
const (
	// MessagesV1 sends derived history as it is.
	MessagesV1 = 1
	// MessagesV2 elides every image before the last user message: an image
	// block, or an image part of a tool result, becomes a text naming the
	// image, so old screenshots stop costing the context window while the log
	// keeps them.
	MessagesV2 = 2
	// MessagesLatest is the version new sessions use.
	MessagesLatest = MessagesV2
)

type messages struct {
	version int
	fn      func([]vocab.Message) ([]vocab.Message, error)
}

func (m messages) ID() surface.ProjectionID {
	return surface.ProjectionID{Name: MessagesProjection, Version: m.version}
}

func (m messages) Project(h surface.History) ([]vocab.Message, error) {
	in, err := h.Messages()
	if err != nil {
		return nil, err
	}
	return m.fn(in)
}

func init() {
	for v := MessagesV1; v <= MessagesLatest; v++ {
		if err := surface.RegisterProjection(must(MessageProjection(v))); err != nil {
			panic(err)
		}
	}
}

// MessageProjection is version v of the message projection.
func MessageProjection(v int) (surface.Projection, error) {
	switch v {
	case MessagesV1:
		return messages{version: v, fn: func(in []vocab.Message) ([]vocab.Message, error) { return in, nil }}, nil
	case MessagesV2:
		return messages{version: v, fn: elideOldImages}, nil
	}
	return nil, fmt.Errorf("views: the %s projection has no version %d (1..%d)", MessagesProjection, v, MessagesLatest)
}

// ElidedImage is the text an elided image becomes.
func ElidedImage(img vocab.Image) string {
	return fmt.Sprintf("[image %s (%s) elided from context; it stays in the session log]", img.Ref, img.MediaType)
}

func elideOldImages(in []vocab.Message) ([]vocab.Message, error) {
	last := -1
	for i, m := range in {
		if m.Role() == vocab.RoleUser {
			last = i
		}
	}
	out := make([]vocab.Message, len(in))
	for i, m := range in {
		out[i] = m
		if i >= last {
			continue
		}
		blocks, changed := m.Blocks(), false
		for j, b := range blocks {
			switch {
			case b.Kind == vocab.KindImage && b.Image != nil:
				blocks[j], changed = vocab.TextBlock(ElidedImage(*b.Image)), true
			case b.Kind == vocab.KindToolResult && b.ToolResult != nil:
				for k, p := range b.ToolResult.Parts {
					if p.Image != nil {
						b.ToolResult.Parts[k], changed = vocab.TextPart(ElidedImage(*p.Image)), true
					}
				}
			}
		}
		if !changed {
			continue
		}
		var src *vocab.Source
		if s, ok := m.Source(); ok {
			src = &s
		}
		nm, err := vocab.RestoreMessage(m.ID(), m.Role(), src, blocks...)
		if err != nil {
			return nil, err
		}
		out[i] = nm
	}
	return out, nil
}

// Project is what a loop request built with p as of through would carry: the
// log prefix 0..through, read by read, folded and projected. It only reads.
func Project(ctx context.Context, reg *event.Registry, read surface.ReadFunc, through event.Seq, p surface.Projection) ([]json.RawMessage, error) {
	s, _, err := surface.ReplayPrefix(ctx, reg, read, through)
	if err != nil {
		return nil, err
	}
	raw, err := surface.Project(p, s.History())
	if err != nil {
		return nil, err
	}
	out := make([]json.RawMessage, len(raw))
	for i, r := range raw {
		out[i] = json.RawMessage(r)
	}
	return out, nil
}
