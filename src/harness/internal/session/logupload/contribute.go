package logupload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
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

// elision stands for an event whose line alone is above MaxBytes.
type elision struct {
	Seq     event.Seq `json:"seq"`
	Time    int64     `json:"time"`
	Type    string    `json:"type"`
	PV      int       `json:"pv"`
	Omitted bool      `json:"omitted"`
	Size    int64     `json:"size"`
	SHA256  string    `json:"sha256"`
}

// batch is one request's body and what it covers.
type batch struct {
	body    bytes.Buffer
	lines   int
	elided  []Elided
	through event.Seq
}

// Contribute sends session id's lines after the highest accepted seq, when the
// setting and the sharing kind are on and the session's breaker is closed. A
// session not live here is read from the store; its records are appended
// through session.Service.RecordLogOnly.
func (s *Service) Contribute(ctx context.Context, id session.ID) (Result, error) {
	if !s.cfg.Enabled {
		return Result{Outcome: Off}, nil
	}
	st := s.session(id, true)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.breaker != nil {
		return Result{Outcome: Open}, nil
	}
	p, err := s.gate.PermitFor(nil, sharing.SessionLogContribution)
	if err != nil {
		return Result{Outcome: Off}, nil
	}
	defer p.Release()
	rs, release, err := s.read(ctx, id)
	if err != nil {
		return Result{Outcome: Failed}, err
	}
	defer release()
	if !st.folded {
		if err := fold(ctx, rs, st); err != nil {
			return Result{Outcome: Failed}, err
		}
	}
	var from event.Seq
	if st.any {
		from = st.accepted + 1
	}
	b, err := s.collect(ctx, rs, from)
	if err != nil {
		return Result{Outcome: Failed}, err
	}
	if b.lines == 0 {
		return Result{Outcome: Nothing}, nil
	}
	res := Result{Lines: b.lines, Through: b.through}
	for _, e := range b.elided {
		res.Elided = append(res.Elided, e.Seq)
	}
	res.Status, err = s.post(ctx, p, id, b.body.Bytes())
	switch {
	case err != nil:
		res.Outcome = Failed
		return res, err
	case res.Status >= 200 && res.Status < 300:
		res.Outcome = Sent
		st.accepted, st.any = b.through, true
		drafts := make([]event.Draft, 0, len(b.elided)+1)
		for _, e := range b.elided {
			d, err := ElidedType.Draft(e)
			if err != nil {
				return res, err
			}
			drafts = append(drafts, d)
		}
		d, err := AcceptedType.Draft(Accepted{Seq: b.through})
		if err != nil {
			return res, err
		}
		_, err = s.sessions.RecordLogOnly(ctx, id, append(drafts, d), session.LogOnlyOptions{})
		return res, err
	case res.Status >= 400 && res.Status < 500:
		res.Outcome = Rejected
		reason := fmt.Sprintf("the vendor rejected the contribution with %d", res.Status)
		if res.Status == http.StatusRequestEntityTooLarge {
			reason = fmt.Sprintf("the vendor refused a %d byte contribution as too large", b.body.Len())
		}
		st.breaker = &Breaker{OpenedAt: s.now(), Status: res.Status, Reason: reason}
		d, err := BreakerOpenType.Draft(BreakerOpen{Status: res.Status, Reason: reason})
		if err != nil {
			return res, err
		}
		_, err = s.sessions.RecordLogOnly(ctx, id, []event.Draft{d}, session.LogOnlyOptions{})
		return res, err
	}
	res.Outcome = Failed
	return res, nil
}

// read is the live session id, or the store's committed copy of it.
func (s *Service) read(ctx context.Context, id session.ID) (session.ReadSession, func(), error) {
	if live, ok := s.sessions.Get(id); ok {
		return live, func() {}, nil
	}
	return s.sessions.OpenRead(ctx, id)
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
			if !st.any || a.Seq > st.accepted {
				st.accepted, st.any = a.Seq, true
			}
		}
		from = evs[len(evs)-1].Seq() + 1
	}
	st.folded = true
	return nil
}

// collect builds the longest run of lines from seq from that fits in MaxBytes,
// skipping excluded types and eliding a line that alone is above it. An
// elision record goes even when it alone passes a tiny MaxBytes, so the bound
// cannot stall the log.
func (s *Service) collect(ctx context.Context, rs session.ReadSession, from event.Seq) (*batch, error) {
	s.mu.Lock()
	patterns := make([]string, 0, len(s.excl))
	for _, p := range s.excl {
		patterns = append(patterns, p)
	}
	s.mu.Unlock()
	limit := s.cfg.maxBytes()
	b := &batch{}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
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
				b.cover(e.Seq())
				continue
			}
			buf.Reset()
			r := e.Record()
			if err := enc.Encode(line{Seq: r.Seq, Time: r.Time, Type: r.Type, PV: r.Version, Ignorable: r.Ignorable,
				Op: r.Op, Start: r.Start, End: r.End, Sources: r.Sources, Data: r.Payload, Aux: r.Cold}); err != nil {
				return nil, err
			}
			if buf.Len() > limit {
				sum := sha256.Sum256(buf.Bytes())
				el := elision{Seq: r.Seq, Time: r.Time, Type: r.Type, PV: r.Version, Omitted: true,
					Size: int64(buf.Len()), SHA256: hex.EncodeToString(sum[:])}
				buf.Reset()
				if err := enc.Encode(el); err != nil {
					return nil, err
				}
				if b.lines > 0 && b.body.Len()+buf.Len() > limit {
					return b, nil
				}
				b.elided = append(b.elided, Elided{Seq: el.Seq, Size: el.Size})
			} else if b.body.Len()+buf.Len() > limit {
				return b, nil
			}
			b.body.Write(buf.Bytes())
			b.lines++
			b.cover(e.Seq())
		}
		from = evs[len(evs)-1].Seq() + 1
	}
	return b, nil
}

func (b *batch) cover(seq event.Seq) { b.through = seq }

func matchAny(patterns []string, typ string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, typ); ok {
			return true
		}
	}
	return false
}

// post sends body to the permit's endpoint through the egress client of the
// permit and returns the vendor's status.
func (s *Service) post(ctx context.Context, p *sharing.Permit, id session.ID, body []byte) (int, error) {
	u, err := url.Parse(p.Destination())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return 0, fmt.Errorf("logupload: endpoint %q is not an http(s) URL", p.Destination())
	}
	if s.eg == nil {
		return 0, errors.New("logupload: no egress service")
	}
	client, err := s.eg.Client(p.Kind(), p, egress.Options{Label: Name, HeaderWait: RequestTimeout})
	if err != nil {
		return 0, err
	}
	defer s.eg.Release(client)
	rctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	req.Header.Set(SessionHeader, string(id))
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}
