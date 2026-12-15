package logupload

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/transport"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// line is an event's export line, the shape of session/store/sqlite's export.
type line struct {
	Seq       event.Seq    `json:"seq"`
	Time      int64        `json:"time"`
	Type      string       `json:"type"`
	PV        int          `json:"pv"`
	Ignorable bool         `json:"ignorable,omitempty"`
	Op        event.OpKind `json:"op,omitempty"`
	Start     event.Seq    `json:"start,omitempty"`
	End       event.Seq    `json:"end,omitempty"`
	Sources   []event.Seq  `json:"sources,omitempty"`
	Data      string       `json:"data"`
	Aux       string       `json:"aux,omitempty"`
}

// elision stands for an event whose line cannot fit in MaxBytes.
type elision struct {
	Seq     event.Seq `json:"seq"`
	Time    int64     `json:"time"`
	Type    string    `json:"type"`
	PV      int       `json:"pv"`
	Omitted bool      `json:"omitted"`
	Size    int64     `json:"size"`
	SHA256  string    `json:"sha256"`
}

// batch is one field, {"session":<id>,"lines":[<line>,...]}, and what it
// covers.
type batch struct {
	field   bytes.Buffer
	lines   int
	elided  []Elided
	through event.Seq
}

const fieldEnd = "]}"

// Prepare is the transport.Contributor: the field for meta's session, or no
// field. Nothing is read or recorded unless Enabled is on, the sharing kind is
// permitted to the request's own origin and the session is live in this
// process. The field carries its permit, which the transport holds until the
// request is done and which drops the field if withdrawn first. Records a
// previous settlement could not append are appended first; while they cannot
// be, no field is attached.
func (s *Service) Prepare(ctx context.Context, _ []byte, meta transport.Meta) (transport.Contribution, error) {
	var none transport.Contribution
	if !s.cfg.Enabled || meta.Session == "" {
		return none, nil
	}
	//lint:ignore SA1012 a nil owner is PermitFor's documented way to leave the release to Permit.Release (host/sharing/sharing.go)
	p, err := s.gate.PermitFor(nil, sharing.SessionLogContribution)
	if err != nil {
		return none, nil
	}
	field, settle, err := s.prepare(ctx, meta, p)
	if field == nil || err != nil {
		p.Release()
		return none, err
	}
	return transport.Contribution{Field: field, Settle: settle, Destination: p.Destination(),
		Permit: p.Context(), Release: p.Release}, nil
}

func (s *Service) prepare(ctx context.Context, meta transport.Meta, p *sharing.Permit) (json.RawMessage, transport.Settle, error) {
	if !meta.Reaches(p.Destination()) {
		return nil, nil, nil
	}
	id := session.ID(meta.Session)
	live, ok := s.sessions.Get(id)
	if !ok {
		return nil, nil, nil
	}
	st := s.session(id, true)
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := s.flush(ctx, id, st); err != nil {
		return nil, nil, err
	}
	if st.breaker != nil {
		return nil, nil, nil
	}
	if !st.folded {
		if err := fold(ctx, live, st); err != nil {
			return nil, nil, err
		}
	}
	var from event.Seq
	if st.any {
		from = st.through + 1
	}
	b, err := s.collect(ctx, live, id, from)
	if err != nil || b.lines == 0 {
		return nil, nil, err
	}
	return json.RawMessage(b.field.Bytes()), s.settle(id, st, b), nil
}

// settle is b's settlement: accepted, it records b's elisions and its
// acceptance; rejected, it opens the breaker and records that.
func (s *Service) settle(id session.ID, st *sessionState, b *batch) transport.Settle {
	return func(accepted bool) error {
		st.mu.Lock()
		defer st.mu.Unlock()
		var drafts []event.Draft
		if !accepted {
			if st.breaker != nil {
				return nil
			}
			st.breaker = &Breaker{OpenedAt: s.now(), Reason: "the vendor rejected a request that carried the session log"}
			d, err := BreakerOpenType.Draft(BreakerOpen{Reason: st.breaker.Reason})
			if err != nil {
				return err
			}
			drafts = append(drafts, d)
		} else {
			if st.any && b.through <= st.through {
				return nil
			}
			st.through, st.any = b.through, true
			for _, e := range b.elided {
				d, err := ElidedType.Draft(e)
				if err != nil {
					return err
				}
				drafts = append(drafts, d)
			}
			d, err := AcceptedType.Draft(Accepted{Seq: b.through})
			if err != nil {
				return err
			}
			drafts = append(drafts, d)
		}
		st.pending = append(st.pending, group{req: requestID(), drafts: drafts})
		return s.flush(context.Background(), id, st)
	}
}

// flush appends st's pending groups in order; a group that fails stays
// pending, with its request id, together with every group after it.
func (s *Service) flush(ctx context.Context, id session.ID, st *sessionState) error {
	for len(st.pending) > 0 {
		g := st.pending[0]
		out, err := s.sessions.RecordLogOnly(ctx, id, g.drafts, session.LogOnlyOptions{Request: g.req})
		if err == nil && out.Route != session.LogOnlyApplied && out.Route != session.LogOnlyQueued {
			err = fmt.Errorf("the change was %s", out.Route)
		}
		if err != nil {
			return fmt.Errorf("logupload: %d record groups of session %s are not recorded yet: %w", len(st.pending), id, err)
		}
		st.pending = st.pending[1:]
	}
	st.pending = nil
	return nil
}

func requestID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "logupload_" + hex.EncodeToString(b[:])
}

// fold sets st's position from the session's logupload/accepted events.
func fold(ctx context.Context, rs session.ReadSession, st *sessionState) error {
	const page = 512
	for from, end := event.Seq(0), rs.Len(); from < end; {
		evs, err := rs.Read(ctx, from, page)
		if err != nil {
			return err
		}
		if len(evs) == 0 {
			break
		}
		for _, e := range evs {
			if e.Type() != AcceptedType.Name() {
				continue
			}
			a, err := AcceptedType.As(e)
			if err != nil {
				return err
			}
			if !st.any || a.Seq > st.through {
				st.through, st.any = a.Seq, true
			}
		}
		from = evs[len(evs)-1].Seq() + 1
	}
	st.folded = true
	return nil
}

// collect builds the field holding the longest run of lines from seq from
// that fits in MaxBytes, envelope included, skipping excluded types and
// eliding a line that cannot fit even alone. An elision record that does not
// fit in an empty field is an error: nothing is attached rather than more
// than MaxBytes.
func (s *Service) collect(ctx context.Context, rs session.ReadSession, id session.ID, from event.Seq) (*batch, error) {
	patterns := s.patterns()
	limit := s.cfg.maxBytes()
	b := &batch{}
	sid, err := json.Marshal(string(id))
	if err != nil {
		return nil, err
	}
	b.field.WriteString(`{"session":`)
	b.field.Write(sid)
	b.field.WriteString(`,"lines":[`)
	empty := b.field.Len() + len(fieldEnd)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	encode := func(v any) ([]byte, error) {
		buf.Reset()
		if err := enc.Encode(v); err != nil {
			return nil, err
		}
		return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
	}
	// A page holds every event's cold part; a small one bounds what is held
	// at once when events are near MaxEventBytes.
	const page = 8
	for end := rs.Len(); from < end; {
		evs, err := rs.Read(ctx, from, page, session.WithCold())
		if err != nil {
			return nil, err
		}
		if len(evs) == 0 {
			break
		}
		for _, e := range evs {
			if matchAny(patterns, e.Type()) {
				b.through = e.Seq()
				continue
			}
			r := e.Record()
			l, err := encode(line{Seq: r.Seq, Time: r.Time, Type: r.Type, PV: r.Version, Ignorable: r.Ignorable,
				Op: r.Op, Start: r.Start, End: r.End, Sources: r.Sources, Data: r.Payload, Aux: r.Cold})
			if err != nil {
				return nil, err
			}
			var el *Elided
			if empty+len(l) > limit {
				sum := sha256.Sum256(l)
				size := int64(len(l))
				if l, err = encode(elision{Seq: r.Seq, Time: r.Time, Type: r.Type, PV: r.Version, Omitted: true,
					Size: size, SHA256: hex.EncodeToString(sum[:])}); err != nil {
					return nil, err
				}
				if b.lines == 0 && empty+len(l) > limit {
					return nil, fmt.Errorf("logupload: the elision record of seq %d is %d bytes, above maxBytes %d", r.Seq, len(l), limit)
				}
				el = &Elided{Seq: r.Seq, Size: size}
			}
			sep := 0
			if b.lines > 0 {
				sep = 1
			}
			if b.field.Len()+sep+len(l)+len(fieldEnd) > limit {
				return b.close(), nil
			}
			if sep == 1 {
				b.field.WriteByte(',')
			}
			b.field.Write(l)
			b.lines++
			b.through = e.Seq()
			if el != nil {
				b.elided = append(b.elided, *el)
			}
		}
		from = evs[len(evs)-1].Seq() + 1
	}
	return b.close(), nil
}

func (b *batch) close() *batch {
	b.field.WriteString(fieldEnd)
	return b
}

func matchAny(patterns []string, typ string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, typ); ok {
			return true
		}
	}
	return false
}
