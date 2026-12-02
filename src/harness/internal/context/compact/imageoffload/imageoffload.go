// Package imageoffload is the stable omission of old images of DH-D-CONTEXT-6
// (component C104, DH-ADR-CONTEXT-6). image/offload is a log-only event naming
// image occurrences; its pure rewrite, bound to payload version 1
// (DH-D-SESSION-7, step 23.6), turns each into placeholder text in every later
// request. The visible image set therefore follows from the log alone: an
// offloaded image is never restored automatically, and survives a route change
// or a failed summary. The original events are never changed (INV-10).
package imageoffload

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/prune"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// Reasons an offload was appended.
const (
	// ReasonBudget is an offload planned before dispatch from the route's
	// declared image budget.
	ReasonBudget = "budget"
	// ReasonRejected is an offload after the provider refused the images.
	ReasonRejected = "rejected"
)

// Occurrence is one image on model history: the seq of the node and the
// image's position among that node's images (image blocks and tool-result
// image parts, in order).
type Occurrence struct {
	Seq   event.Seq `json:"seq"`
	Index int       `json:"index"`
}

// Offload is the image/offload payload.
type Offload struct {
	Reason      string       `json:"reason" dsh:"enum=budget|rejected"`
	Occurrences []Occurrence `json:"occurrences"`
}

// Type is image/offload, a log-only event whose version-1 rewrite replaces
// each named image with Placeholder.
var Type = event.MustDefine(event.Default(), event.Spec[Offload]{Name: "image/offload", Version: 1, Ignorable: true,
	Validate: func(p Offload) error {
		if len(p.Occurrences) == 0 {
			return fmt.Errorf("an offload names no image")
		}
		return nil
	},
	Rewrites: map[int]event.RewriteFunc{1: rewrite}})

// Placeholder is the text an offloaded image becomes; it names the image so
// the model can read it again as a new occurrence.
func Placeholder(img vocab.Image) string {
	return fmt.Sprintf("[image omitted to fit the model's image budget: %s (%s); read it again to see it]", img.Ref, img.MediaType)
}

func rewrite(ev event.Event, h event.HistoryView, emit func(event.NodeRewrite) error) error {
	var p Offload
	if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
		return err
	}
	bySeq := map[event.Seq]map[int]bool{}
	var order []event.Seq
	for _, o := range p.Occurrences {
		if bySeq[o.Seq] == nil {
			bySeq[o.Seq] = map[int]bool{}
			order = append(order, o.Seq)
		}
		bySeq[o.Seq][o.Index] = true
	}
	for _, seq := range order {
		n, ok, err := h.Find(seq)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		blocks, changed := omit(n.Message.Blocks(), bySeq[seq])
		if !changed {
			continue
		}
		m, err := prune.Restore(n.Message, blocks)
		if err != nil {
			return err
		}
		if err := emit(event.NodeRewrite{Seq: seq, Message: m}); err != nil {
			return err
		}
	}
	return nil
}

// omit is blocks with the images at the given positions replaced by text.
func omit(blocks []vocab.Block, at map[int]bool) ([]vocab.Block, bool) {
	out := make([]vocab.Block, len(blocks))
	i, changed := 0, false
	for k, b := range blocks {
		out[k] = b.Clone()
		switch {
		case b.Image != nil:
			if at[i] {
				out[k] = vocab.TextBlock(Placeholder(*b.Image))
				changed = true
			}
			i++
		case b.ToolResult != nil:
			for j, part := range out[k].ToolResult.Parts {
				if part.Image == nil {
					continue
				}
				if at[i] {
					out[k].ToolResult.Parts[j] = vocab.TextPart(Placeholder(*part.Image))
					changed = true
				}
				i++
			}
		}
	}
	return out, changed
}

// Images is every image occurrence on h, oldest first.
func Images(h event.HistoryView) ([]Occurrence, error) {
	var out []Occurrence
	for n, err := range h.All() {
		if err != nil {
			return nil, err
		}
		i := 0
		for _, b := range n.Message.Blocks() {
			if b.Image != nil {
				out = append(out, Occurrence{Seq: n.Seq, Index: i})
				i++
			}
			if b.ToolResult != nil {
				for _, p := range b.ToolResult.Parts {
					if p.Image != nil {
						out = append(out, Occurrence{Seq: n.Seq, Index: i})
						i++
					}
				}
			}
		}
	}
	return out, nil
}

// Plan is the oldest occurrences on h to offload so that at most keep remain.
func Plan(h event.HistoryView, keep int) ([]Occurrence, error) {
	all, err := Images(h)
	if err != nil || len(all) <= max(keep, 0) {
		return nil, err
	}
	return all[:len(all)-max(keep, 0)], nil
}

// Count is the number of images in msgs: image blocks and tool-result image
// parts.
func Count(msgs []vocab.Message) int {
	n := 0
	for _, m := range msgs {
		for _, b := range m.Blocks() {
			if b.Image != nil {
				n++
			}
			if b.ToolResult != nil {
				for _, p := range b.ToolResult.Parts {
					if p.Image != nil {
						n++
					}
				}
			}
		}
	}
	return n
}

// Fit is a batch not yet logged with its oldest images replaced by
// Placeholder so that at most keep remain, and how many it replaced. It is
// the pending half of a declared budget: such a batch has no seq an offload
// could name, so it enters the log already within the budget. msgs is not
// changed.
func Fit(msgs []vocab.Message, keep int) ([]vocab.Message, int, error) {
	excess := Count(msgs) - max(keep, 0)
	if excess <= 0 {
		return msgs, 0, nil
	}
	out := slices.Clone(msgs)
	left := excess
	for k, m := range out {
		if left == 0 {
			break
		}
		at := map[int]bool{}
		for i := range min(left, Count([]vocab.Message{m})) {
			at[i] = true
		}
		if len(at) == 0 {
			continue
		}
		blocks, _ := omit(m.Blocks(), at)
		r, err := prune.Restore(m, blocks)
		if err != nil {
			return nil, 0, err
		}
		out[k] = r
		left -= len(at)
	}
	return out, excess, nil
}

// Keep is how many images a request to the entry's model may carry: its
// declared budget, none when it accepts no images.
func Keep(e llm.Entry) int { return e.Images.MaxImages }

// Log is the part of a session an offload uses.
type Log interface {
	History() surface.History
	Append(ctx context.Context, d event.Draft) (event.Receipt, error)
}

// View is h as a rewrite reads it.
func View(h surface.History) (event.Nodes, error) {
	out := make(event.Nodes, h.Len())
	for i := range out {
		n := h.At(i)
		m, err := n.Message()
		if err != nil {
			return nil, err
		}
		out[i] = event.NodeView{Seq: n.Seq(), Type: n.Type(), Message: m}
	}
	return out, nil
}

// Session offloads the oldest images on log's model history so that at most
// keep remain, appending one image/offload with the reason; it returns the
// occurrences offloaded, none (and appends nothing) when the history fits.
func Session(ctx context.Context, log Log, keep int, reason string) ([]Occurrence, error) {
	h, err := View(log.History())
	if err != nil {
		return nil, err
	}
	occ, err := Plan(h, keep)
	if err != nil || len(occ) == 0 {
		return nil, err
	}
	d, err := Type.Draft(Offload{Reason: reason, Occurrences: occ})
	if err != nil {
		return nil, err
	}
	if _, err := log.Append(ctx, d); err != nil {
		return nil, err
	}
	return occ, nil
}
