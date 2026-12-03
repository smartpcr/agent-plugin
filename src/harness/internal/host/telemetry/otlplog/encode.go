package otlplog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ReasonRecord refuses a record Emit cannot encode: a value of kind Any, a
// group nested in a group, a non-finite float or a uint64 above the int64 range.
const ReasonRecord herr.Reason = "otlplog/record"

// severity maps a slog.Level to the OTLP severity number and text: 5 debug,
// 9 info, 13 warn, 17 error (docs/harness/libs/opentelemetry.md §6).
func severity(l slog.Level) (int, string) {
	switch {
	case l < slog.LevelInfo:
		return 5, "DEBUG"
	case l < slog.LevelWarn:
		return 9, "INFO"
	case l < slog.LevelError:
		return 13, "WARN"
	default:
		return 17, "ERROR"
	}
}

// encodeRecord returns r as one OTLP JSON logRecord, encoded once so its size is
// exact and the caller's values may change afterwards. observed is the time Emit
// took it.
func encodeRecord(r Record, observed time.Time) ([]byte, error) {
	var b bytes.Buffer
	when := r.Time
	if when.IsZero() {
		when = observed
	}
	num, text := severity(r.Level)
	b.WriteString(`{"timeUnixNano":"`)
	b.WriteString(strconv.FormatInt(when.UnixNano(), 10))
	b.WriteString(`","observedTimeUnixNano":"`)
	b.WriteString(strconv.FormatInt(observed.UnixNano(), 10))
	b.WriteString(`","severityNumber":`)
	b.WriteString(strconv.Itoa(num))
	b.WriteString(`,"severityText":`)
	writeString(&b, text)
	if r.EventName != "" {
		b.WriteString(`,"eventName":`)
		writeString(&b, r.EventName)
	}
	b.WriteString(`,"body":{"stringValue":`)
	writeString(&b, r.Body)
	b.WriteString(`}`)
	if len(r.Attrs) > 0 {
		b.WriteString(`,"attributes":`)
		if err := writeAttrs(&b, r.Attrs, true); err != nil {
			return nil, err
		}
	}
	b.WriteString(`}`)
	return b.Bytes(), nil
}

// envelope returns the request body's text before and after the comma-separated
// records: one resource, one scope.
func envelope(resource []slog.Attr, scope Scope) (prefix, suffix []byte, err error) {
	var b bytes.Buffer
	b.WriteString(`{"resourceLogs":[{"resource":{"attributes":`)
	if err := writeAttrs(&b, resource, true); err != nil {
		return nil, nil, err
	}
	b.WriteString(`},"scopeLogs":[{"scope":{"name":`)
	writeString(&b, scope.Name)
	if scope.Version != "" {
		b.WriteString(`,"version":`)
		writeString(&b, scope.Version)
	}
	b.WriteString(`},"logRecords":[`)
	return bytes.Clone(b.Bytes()), []byte(`]}]}]}`), nil
}

// writeAttrs writes attrs as an OTLP KeyValue array; a group is allowed only
// when nested is true (one level).
func writeAttrs(b *bytes.Buffer, attrs []slog.Attr, nested bool) error {
	b.WriteByte('[')
	n := 0
	for _, a := range attrs {
		v := a.Value.Resolve()
		if a.Key == "" && v.Kind() != slog.KindGroup {
			continue
		}
		if n > 0 {
			b.WriteByte(',')
		}
		n++
		b.WriteString(`{"key":`)
		writeString(b, a.Key)
		b.WriteString(`,"value":`)
		if err := writeValue(b, a.Key, v, nested); err != nil {
			return err
		}
		b.WriteByte('}')
	}
	b.WriteByte(']')
	return nil
}

func writeValue(b *bytes.Buffer, key string, v slog.Value, nested bool) error {
	switch v.Kind() {
	case slog.KindString:
		b.WriteString(`{"stringValue":`)
		writeString(b, v.String())
	case slog.KindInt64:
		fmt.Fprintf(b, `{"intValue":"%d"`, v.Int64())
	case slog.KindUint64:
		if v.Uint64() > math.MaxInt64 {
			return herr.Newf(ReasonRecord, "attribute %q: unsigned value above the int64 range", key)
		}
		fmt.Fprintf(b, `{"intValue":"%d"`, v.Uint64())
	case slog.KindDuration:
		fmt.Fprintf(b, `{"intValue":"%d"`, v.Duration().Nanoseconds())
	case slog.KindFloat64:
		f := v.Float64()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return herr.Newf(ReasonRecord, "attribute %q: non-finite float", key)
		}
		b.WriteString(`{"doubleValue":`)
		b.WriteString(strconv.FormatFloat(f, 'g', -1, 64))
	case slog.KindBool:
		fmt.Fprintf(b, `{"boolValue":%t`, v.Bool())
	case slog.KindTime:
		b.WriteString(`{"stringValue":`)
		writeString(b, v.Time().UTC().Format(time.RFC3339Nano))
	case slog.KindGroup:
		if !nested {
			return herr.Newf(ReasonRecord, "attribute %q: a group nested in a group", key)
		}
		b.WriteString(`{"kvlistValue":{"values":`)
		if err := writeAttrs(b, v.Group(), false); err != nil {
			return err
		}
		b.WriteByte('}')
	default:
		// KindAny (and KindLogValuer left unresolved): a struct is never
		// serialised by accident.
		return herr.Newf(ReasonRecord, "attribute %q: value of kind %s", key, v.Kind())
	}
	b.WriteByte('}')
	return nil
}

func writeString(b *bytes.Buffer, s string) {
	enc, _ := json.Marshal(s) // a string always marshals
	b.Write(enc)
}
