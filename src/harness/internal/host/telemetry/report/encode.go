package report

import (
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The built-in operational catalogue (host-telemetry.md §6.1): process start,
// process fatal and component failure, each with codes only.
var Builtin = Declare(Operational,
	Event("process.start", EnumField("os", "windows", "linux", "darwin", "other")),
	Event("process.fatal", IntField("status"), EnumField("source", "required-entry", "panic", "runtime")),
	Event("component.failed", EnumField("phase", "load", "reload", "unload"), BoolField("required")),
)

// encode checks fields against d and returns them as attributes sorted by name.
func (d Declared) encode(fields Fields) ([]slog.Attr, error) {
	byName := make(map[string]Field, len(d.Entry.Fields))
	for _, f := range d.Entry.Fields {
		byName[f.Name] = f
	}
	names := make([]string, 0, len(fields))
	for n := range fields {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if _, ok := byName[n]; !ok {
			return nil, herr.Newf(ReasonUndeclaredField, "event %s declares no field %q", d.Entry.Key, n)
		}
	}
	attrs := make([]slog.Attr, 0, len(d.Entry.Fields))
	for _, f := range d.Entry.Fields {
		v, ok := fields[f.Name]
		if !ok {
			return nil, herr.Newf(ReasonMissingField, "event %s needs field %q", d.Entry.Key, f.Name)
		}
		a, ok := f.attr(v)
		if !ok {
			return nil, herr.Newf(ReasonFieldValue, "event %s field %q: a %T is not a %s", d.Entry.Key, f.Name, v, f.describe())
		}
		attrs = append(attrs, a)
	}
	slices.SortFunc(attrs, func(a, b slog.Attr) int { return strings.Compare(a.Key, b.Key) })
	return attrs, nil
}

func (f Field) attr(v any) (slog.Attr, bool) {
	switch f.Kind {
	case Bool:
		b, ok := v.(bool)
		return slog.Bool(f.Name, b), ok
	case Int:
		n, ok := integer(v)
		return slog.Int64(f.Name, n), ok
	case Bucket:
		d, ok := v.(time.Duration)
		if !ok || d < 0 {
			return slog.Attr{}, false
		}
		return slog.String(f.Name, f.bucket(d)), true
	case Enum:
		s, ok := v.(string)
		if !ok || !slices.Contains(f.Values, s) {
			return slog.Attr{}, false
		}
		return slog.String(f.Name, s), true
	}
	return slog.Attr{}, false
}

func (f Field) bucket(d time.Duration) string {
	for _, b := range f.Bounds {
		if d <= b {
			return "le_" + b.String()
		}
	}
	return "gt_" + f.Bounds[len(f.Bounds)-1].String()
}

func (f Field) describe() string {
	switch f.Kind {
	case Bool:
		return "bool"
	case Int:
		return "integer"
	case Bucket:
		return "non-negative time.Duration"
	case Enum:
		return "string in {" + strings.Join(f.Values, ", ") + "}"
	}
	return "known kind"
}

func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint8:
		return int64(n), true
	case uint16:
		return int64(n), true
	case uint32:
		return int64(n), true
	}
	return 0, false
}
