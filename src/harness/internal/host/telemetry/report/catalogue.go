// Package report is the harness's two typed reporting channels (DH-D-HOST-6,
// C174): the product channel, sent under the sharing kind analytics, and the
// operational channel, sent under telemetry.
//
// An area that wants to count something declares its events with Declare, once,
// from the package that owns them. A field is a boolean, an integer, a duration
// bucket or a string from a closed set; there is no free-text field and no
// field named for an identity, so declaring one fails start-up. Record refuses
// an event that is not declared, a field that is not declared, a missing field
// and a value outside its field's kind, and queues nothing when it refuses.
//
// Record sends nothing while its channel's kind has no permit (the off-switch,
// the kind's setting off, or no endpoint): the event is dropped and counted. At
// the first permitted record of a channel the reporter creates the installation
// identifier (identity.Ensure) and opens an otlplog channel to the permit's
// endpoint; the sent resource is exactly service.name, service.version, os.type,
// host.arch and dsh.installation.id. When consent is withdrawn the permit's
// context ends with sharing/withdrawn, which closes the channel at once.
package report

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Reasons Declare and Record fail with.
const (
	// ReasonDeclaration is a declaration that breaks a rule (Declare panics with it).
	ReasonDeclaration herr.Reason = "report/declaration"
	// ReasonUndeclaredEvent is a Record of a key no catalogue declares.
	ReasonUndeclaredEvent herr.Reason = "report/undeclared-event"
	// ReasonUndeclaredField is a Record carrying a field its event does not declare.
	ReasonUndeclaredField herr.Reason = "report/undeclared-field"
	// ReasonMissingField is a Record without one of its event's fields.
	ReasonMissingField herr.Reason = "report/missing-field"
	// ReasonFieldValue is a value that is not of its field's kind or not in its set.
	ReasonFieldValue herr.Reason = "report/field-value"
)

// Channel is one of the two reporting channels.
type Channel string

const (
	// Product is product usage, sent under the sharing kind analytics.
	Product Channel = "product"
	// Operational is operational events, sent under the sharing kind telemetry.
	Operational Channel = "operational"
)

// Kind is the sharing kind the channel is sent under.
func (c Channel) Kind() sharing.Kind {
	switch c {
	case Product:
		return sharing.Analytics
	case Operational:
		return sharing.Telemetry
	}
	return ""
}

// FieldKind is what a field may hold.
type FieldKind uint8

const (
	// Bool holds a bool.
	Bool FieldKind = iota + 1
	// Int holds an integer of any Go integer type.
	Int
	// Bucket holds a time.Duration, sent as the label of its bucket.
	Bucket
	// Enum holds a string from the field's closed set.
	Enum
)

// Field is one declared field.
type Field struct {
	Name string
	Kind FieldKind
	// Values is an Enum's closed set.
	Values []string
	// Bounds are a Bucket's ascending upper bounds; a duration above the last
	// falls in the open bucket.
	Bounds []time.Duration
}

// BoolField declares a boolean field.
func BoolField(name string) Field { return Field{Name: name, Kind: Bool} }

// IntField declares an integer field.
func IntField(name string) Field { return Field{Name: name, Kind: Int} }

// BucketField declares a duration field sent as one of len(bounds)+1 labels:
// "le_<bound>" for the first bound the duration does not exceed, else
// "gt_<last bound>".
func BucketField(name string, bounds ...time.Duration) Field {
	return Field{Name: name, Kind: Bucket, Bounds: bounds}
}

// EnumField declares a string field whose value must be one of values.
func EnumField(name string, values ...string) Field {
	return Field{Name: name, Kind: Enum, Values: values}
}

// Entry is one declared event: its catalogue key and its fields.
type Entry struct {
	Key    string
	Fields []Field
}

// Event declares an event key with fields.
func Event(key string, fields ...Field) Entry { return Entry{Key: key, Fields: fields} }

// Fields are a recorded event's values by field name.
type Fields map[string]any

// Catalogue is what one Declare declared.
type Catalogue struct {
	channel Channel
	keys    []string
}

// Channel is the catalogue's channel.
func (c Catalogue) Channel() Channel { return c.channel }

// Keys are the catalogue's event keys, in declaration order.
func (c Catalogue) Keys() []string { return slices.Clone(c.keys) }

// Declared is one declared event as the registry holds it.
type Declared struct {
	Channel Channel
	Entry   Entry
}

var (
	keyRE   = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
	fieldRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	valueRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	// identityNames are field names that would carry who or where: refused
	// whatever their kind (DH-D-HOST-6: no identity).
	identityNames = map[string]bool{
		"id": true, "user": true, "username": true, "account": true, "email": true, "device": true,
		"machine": true, "host": true, "hostname": true, "ip": true, "address": true, "installation": true,
		"session": true, "workspace": true, "path": true, "file": true, "url": true, "name": true,
		"text": true, "message": true, "title": true, "prompt": true,
	}
)

var registry = struct {
	mu    sync.RWMutex
	byKey map[string]Declared
}{byKey: map[string]Declared{}}

// Declare declares entries on channel and returns their catalogue. It panics
// with report/declaration when a key is malformed or already declared, a field
// is malformed, named for an identity, repeated, or of no known kind, an Enum
// has no values or a malformed or repeated one, or a Bucket's bounds are not
// positive and ascending: a bad declaration fails start-up.
func Declare(channel Channel, entries ...Entry) Catalogue {
	c, err := declare(channel, entries)
	if err != nil {
		panic(err)
	}
	return c
}

func declare(channel Channel, entries []Entry) (Catalogue, error) {
	bad := func(format string, args ...any) (Catalogue, error) {
		return Catalogue{}, herr.Newf(ReasonDeclaration, format, args...)
	}
	if channel.Kind() == "" {
		return bad("unknown channel %q", channel)
	}
	if len(entries) == 0 {
		return bad("a %s catalogue declares no event", channel)
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		if !keyRE.MatchString(e.Key) {
			return bad("event key %q is not dotted lower-case words", e.Key)
		}
		if _, dup := registry.byKey[e.Key]; dup || slices.Contains(keys, e.Key) {
			return bad("event %s is already declared", e.Key)
		}
		if err := checkFields(e); err != nil {
			return Catalogue{}, err
		}
		keys = append(keys, e.Key)
	}
	for _, e := range entries {
		e.Fields = cloneFields(e.Fields)
		registry.byKey[e.Key] = Declared{Channel: channel, Entry: e}
	}
	return Catalogue{channel: channel, keys: keys}, nil
}

func checkFields(e Entry) error {
	bad := func(f Field, why string) error {
		return herr.Newf(ReasonDeclaration, "event %s field %q: %s", e.Key, f.Name, why)
	}
	seen := map[string]bool{}
	for _, f := range e.Fields {
		switch {
		case !fieldRE.MatchString(f.Name):
			return bad(f, "not a lower-case word")
		case identityNames[f.Name] || strings.HasSuffix(f.Name, "_id"):
			return bad(f, "names an identity, which no event may carry")
		case seen[f.Name]:
			return bad(f, "declared twice")
		}
		seen[f.Name] = true
		switch f.Kind {
		case Bool, Int:
		case Enum:
			if len(f.Values) == 0 {
				return bad(f, "an enum with no values is free text")
			}
			set := map[string]bool{}
			for _, v := range f.Values {
				if !valueRE.MatchString(v) || set[v] {
					return bad(f, fmt.Sprintf("value %q is malformed or repeated", v))
				}
				set[v] = true
			}
		case Bucket:
			if len(f.Bounds) == 0 {
				return bad(f, "a bucket needs at least one bound")
			}
			for i, b := range f.Bounds {
				if b <= 0 || (i > 0 && b <= f.Bounds[i-1]) {
					return bad(f, "bounds must be positive and ascending")
				}
			}
		default:
			return bad(f, "not a boolean, an integer, a duration bucket or a closed set: free text is not reportable")
		}
	}
	return nil
}

func cloneFields(fs []Field) []Field {
	out := make([]Field, len(fs))
	for i, f := range fs {
		f.Values = slices.Clone(f.Values)
		f.Bounds = slices.Clone(f.Bounds)
		out[i] = f
	}
	return out
}

func (d Declared) clone() Declared {
	d.Entry.Fields = cloneFields(d.Entry.Fields)
	return d
}

// lookup is the registry's own declaration of key, for Record to read only.
func lookup(key string) (Declared, bool) {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	d, ok := registry.byKey[key]
	return d, ok
}

// Lookup is the declared event key, if any catalogue declares it: a copy, so
// changing it changes nothing Record accepts.
func Lookup(key string) (Declared, bool) {
	d, ok := lookup(key)
	return d.clone(), ok
}

// Catalog is every declared event, sorted by channel then key: the generated
// list of what may be sent, copied like Lookup's.
func Catalog() []Declared {
	registry.mu.RLock()
	out := make([]Declared, 0, len(registry.byKey))
	for _, d := range registry.byKey {
		out = append(out, d.clone())
	}
	registry.mu.RUnlock()
	slices.SortFunc(out, func(a, b Declared) int {
		if c := strings.Compare(string(a.Channel), string(b.Channel)); c != 0 {
			return c
		}
		return strings.Compare(a.Entry.Key, b.Entry.Key)
	})
	return out
}
