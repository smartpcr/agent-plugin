package settings

import (
	"encoding/json"
	"fmt"
)

// Edit is one edit of a live field made through a browser route, as the audit
// records it: who made it, through which channel, the field, its value before
// and the value asked for (nil resets it), and the outcome.
type Edit struct {
	By, Channel string
	ID, Path    string
	Before      json.RawMessage
	After       json.RawMessage
	Secret      bool
	Result      Result
}

// Audit is e's one-line audit record. A secret field's values are never named.
func (e Edit) Audit() string {
	before, after := auditValue(e.Before, e.Secret), auditValue(e.After, e.Secret)
	status := string(e.Result.Status)
	if status == "" {
		status = "error"
	}
	return fmt.Sprintf("audit: settings: %s via %s set %s %s from %s to %s: %s", e.By, e.Channel, e.ID, e.Path, before, after, status)
}

func auditValue(v json.RawMessage, secret bool) string {
	switch {
	case secret:
		return "(secret)"
	case len(v) == 0 || string(v) == "null":
		return "(unset)"
	}
	return string(v)
}

// Field is the field of entry id at path, if f has it.
func (f *Form) Field(id, path string) (Field, bool) {
	if f == nil {
		return Field{}, false
	}
	for _, e := range f.Entries {
		if e.ID != id {
			continue
		}
		for _, fd := range e.Fields {
			if fd.Path == path {
				return fd, true
			}
		}
	}
	return Field{}, false
}
