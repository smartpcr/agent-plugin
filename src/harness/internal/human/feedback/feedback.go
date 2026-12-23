// Package feedback is human.feedback (DH-D-HUMAN-10, C141): the user's remarks
// on a session and ratings of its assistant messages, kept as log-only session
// events and folded into the current items with per-item versions.
//
// Recording is local and only local (DH-ADR-HUMAN-13, INV-14): an operation
// records one attributed event through session.Service.RecordLogOnly and
// acknowledges an applied one from the fold, or reports it pending, refused or
// expired when another process holds the session. The package holds no client
// and imports nothing that dials. A report can attach the session (C182,
// DH-D-HUMAN-10, attach.go) only through C176's Preview, Records and
// Authorise: the attachment is previewed and exported from the redacted
// records, sent by C176 under the session-upload permit, and named in the
// report by its authorised digest, never by records.
package feedback

import (
	"errors"
	"fmt"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The reasons of the package's errors.
const (
	ReasonInvalid   herr.Reason = "feedback/invalid"
	ReasonStale     herr.Reason = "feedback/stale"
	ReasonUnknown   herr.Reason = "feedback/unknown"
	ReasonWithdrawn herr.Reason = "feedback/withdrawn"
	ReasonFull      herr.Reason = "feedback/full"
	ReasonRefused   herr.Reason = "feedback/refused"
)

// FoldKey is the feedback fold's key.
const FoldKey = "feedback"

// Config is human.feedback's configuration (UP-CFG-dsh-message-feedback).
type Config struct {
	MaxNoteBytes        int `json:"maxNoteBytes,omitempty"`
	MaxTextBytes        int `json:"maxTextBytes,omitempty"`
	MaxEventsPerSession int `json:"maxEventsPerSession,omitempty"`
}

func (c Config) withDefaults() Config {
	if c.MaxNoteBytes <= 0 {
		c.MaxNoteBytes = 8192
	}
	if c.MaxTextBytes <= 0 {
		c.MaxTextBytes = 8192
	}
	if c.MaxEventsPerSession <= 0 {
		c.MaxEventsPerSession = 1000
	}
	return c
}

// Categories is the closed category list of a remark; an empty category is
// "general". An entry has no severity (DH-ADR-HUMAN-13).
var Categories = []string{"general", "bug", "idea"}

// Rating is a message rating.
type Rating string

const (
	Up   Rating = "up"
	Down Rating = "down"
)

// By attributes a change.
type By struct {
	Principal string `json:"principal"`
	Channel   string `json:"channel,omitempty"`
}

// Recorded is feedback/record: version 1 records a remark, a later one edits it.
//
// Max, on every feedback event, is the MaxEventsPerSession the submitter
// drafted it under: the fold takes the event only while the session holds
// fewer feedback events, so the bound holds where a queued change is applied,
// not only where it was filed. 0 is no bound.
type Recorded struct {
	ID       string    `json:"id"`
	Category string    `json:"category"`
	Text     string    `json:"text"`
	Ref      event.Seq `json:"ref,omitempty"`
	Version  int       `json:"version"`
	By       By        `json:"by"`
	Max      int       `json:"max,omitempty"`
}

// Withdrawn is feedback/withdrawn.
type Withdrawn struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
	By      By     `json:"by"`
	Max     int    `json:"max,omitempty"`
}

// MessagePut is feedback/message-put: a rating of the message at Seq.
type MessagePut struct {
	ID      string    `json:"id"`
	Seq     event.Seq `json:"seq"`
	Rating  Rating    `json:"rating"`
	Note    string    `json:"note,omitempty"`
	Version int       `json:"version"`
	By      By        `json:"by"`
	Max     int       `json:"max,omitempty"`
}

// MessageDelete is feedback/message-delete: the rating of the message is removed.
type MessageDelete struct {
	ID      string    `json:"id"`
	Seq     event.Seq `json:"seq"`
	Version int       `json:"version"`
	By      By        `json:"by"`
	Max     int       `json:"max,omitempty"`
}

func checkCommon(name, id string, version int, by By) error {
	if id == "" || version < 1 || by.Principal == "" {
		return fmt.Errorf("%s: id, a version from 1 and the principal are required", name)
	}
	return nil
}

// BudgetGroup is the Spec.Budget group of every feedback event: the session
// core refuses one, appended or queued, once the log holds the Max it carries.
const BudgetGroup = "feedback"

// The feedback events: log-only, Detached and Queueable, so a session another
// process drives can take them through its request table (DH-ADR-SESSION-12).
var (
	RecordType = event.MustDefine(event.Default(), event.Spec[Recorded]{Name: "feedback/record", Version: 1,
		Detached: true, Queueable: true, Budget: func(r Recorded) (string, int) { return BudgetGroup, r.Max },
		Validate: func(r Recorded) error {
			if err := checkCommon("feedback/record", r.ID, r.Version, r.By); err != nil {
				return err
			}
			if !slices.Contains(Categories, r.Category) || r.Text == "" {
				return errors.New("feedback/record: a listed category and text are required")
			}
			return nil
		}})
	WithdrawnType = event.MustDefine(event.Default(), event.Spec[Withdrawn]{Name: "feedback/withdrawn", Version: 1,
		Detached: true, Queueable: true, Budget: func(w Withdrawn) (string, int) { return BudgetGroup, w.Max },
		Validate: func(w Withdrawn) error { return checkCommon("feedback/withdrawn", w.ID, w.Version, w.By) }})
	MessagePutType = event.MustDefine(event.Default(), event.Spec[MessagePut]{Name: "feedback/message-put", Version: 1,
		Detached: true, Queueable: true, Budget: func(m MessagePut) (string, int) { return BudgetGroup, m.Max },
		Validate: func(m MessagePut) error {
			if err := checkCommon("feedback/message-put", m.ID, m.Version, m.By); err != nil {
				return err
			}
			if m.Rating != Up && m.Rating != Down {
				return errors.New("feedback/message-put: a rating of up or down is required")
			}
			return nil
		}})
	MessageDeleteType = event.MustDefine(event.Default(), event.Spec[MessageDelete]{Name: "feedback/message-delete", Version: 1,
		Detached: true, Queueable: true, Budget: func(m MessageDelete) (string, int) { return BudgetGroup, m.Max },
		Validate: func(m MessageDelete) error { return checkCommon("feedback/message-delete", m.ID, m.Version, m.By) }})
)

// Kind is what an item is.
type Kind string

const (
	KindRemark Kind = "remark"
	KindRating Kind = "rating"
)

// State is an item's state.
type State string

const (
	Active         State = "active"
	StateWithdrawn State = "withdrawn" // a remark withdrawn, or a rating removed
)

// Version is one stored version of an item: the event that made it.
type Version struct {
	Version  int       `json:"version"`
	Seq      event.Seq `json:"seq"`
	State    State     `json:"state"`
	Category string    `json:"category,omitempty"`
	Text     string    `json:"text,omitempty"`
	Rating   Rating    `json:"rating,omitempty"`
	Note     string    `json:"note,omitempty"`
	By       By        `json:"by"`
}

// Item is one remark or rating as it stands, with every version.
type Item struct {
	ID       string    `json:"id"`
	Kind     Kind      `json:"kind"`
	Ref      event.Seq `json:"ref,omitempty"` // the cited event, or the rated message
	Current  Version   `json:"current"`
	Versions []Version `json:"versions"`
}

// clone is a copy of i that shares no slice with it.
func (i Item) clone() Item {
	i.Versions = slices.Clone(i.Versions)
	return i
}

// State is the item's current state.
func (i Item) State() State { return i.Current.State }

// Items is the feedback fold's state: the session's items in the order they
// were first recorded, and how many feedback events the session holds.
type Items struct {
	Items  []Item `json:"items,omitempty"`
	Events int    `json:"events"`
}

func (s Items) find(id string) (Item, int) {
	for i, it := range s.Items {
		if it.ID == id {
			return it, i
		}
	}
	return Item{}, -1
}

// next reports whether the fold takes a change making version of item id: the
// version is the next one (1 for a new item), and the session holds fewer than
// max feedback events. A change queued behind another edit of the same
// version, or past the bound, is dropped.
func (s Items) next(id string, version, max int) bool {
	cur, _ := s.find(id)
	return version == cur.Current.Version+1 && (max <= 0 || s.Events < max)
}

// before is how many feedback events the fold took before seq.
func (s Items) before(seq event.Seq) int {
	n := 0
	for _, it := range s.Items {
		for _, v := range it.Versions {
			if v.Seq < seq {
				n++
			}
		}
	}
	return n
}

// put returns s with v applied to item id (made of kind and ref when new); the
// slices are copied, never shared with an earlier state.
func (s Items) put(id string, kind Kind, ref event.Seq, v Version) Items {
	it, i := s.find(id)
	if i < 0 {
		it = Item{ID: id, Kind: kind, Ref: ref}
	}
	it.Current = v
	it.Versions = append(slices.Clone(it.Versions), v)
	out := Items{Items: slices.Clone(s.Items), Events: s.Events + 1}
	if i < 0 {
		out.Items = append(out.Items, it)
	} else {
		out.Items[i] = it
	}
	return out
}

// Fold is the feedback fold: the current items with per-item versions.
func Fold() views.Definition[Items] {
	return views.Definition[Items]{
		Key: FoldKey, Version: 1, Stored: true,
		Types: []string{RecordType.Name(), WithdrawnType.Name(), MessagePutType.Name(), MessageDeleteType.Name()},
		Init:  func(session.Header) Items { return Items{} },
		Apply: func(s Items, ev event.Event) (Items, bool) {
			switch ev.Type() {
			case RecordType.Name():
				p, err := RecordType.As(ev)
				if err != nil || !s.next(p.ID, p.Version, p.Max) {
					return s, false
				}
				return s.put(p.ID, KindRemark, p.Ref, Version{Version: p.Version, Seq: ev.Seq(), State: Active,
					Category: p.Category, Text: p.Text, By: p.By}), true
			case WithdrawnType.Name():
				p, err := WithdrawnType.As(ev)
				if err != nil || !s.next(p.ID, p.Version, p.Max) {
					return s, false
				}
				cur, i := s.find(p.ID)
				if i < 0 || cur.Kind != KindRemark {
					return s, false
				}
				v := cur.Current
				v.Version, v.Seq, v.State, v.By = p.Version, ev.Seq(), StateWithdrawn, p.By
				return s.put(p.ID, KindRemark, cur.Ref, v), true
			case MessagePutType.Name():
				p, err := MessagePutType.As(ev)
				if err != nil || !s.next(p.ID, p.Version, p.Max) {
					return s, false
				}
				return s.put(p.ID, KindRating, p.Seq, Version{Version: p.Version, Seq: ev.Seq(), State: Active,
					Rating: p.Rating, Note: p.Note, By: p.By}), true
			case MessageDeleteType.Name():
				p, err := MessageDeleteType.As(ev)
				if err != nil || !s.next(p.ID, p.Version, p.Max) {
					return s, false
				}
				return s.put(p.ID, KindRating, p.Seq, Version{Version: p.Version, Seq: ev.Seq(), State: StateWithdrawn, By: p.By}), true
			}
			return s, false
		},
	}
}
