package event

import "slices"

// Detachable refuses a log-only append of typ unless it is declared Detached
// (DH-ADR-SESSION-12), and reports whether another process's holder may apply
// it (Queueable).
func (r *Registry) Detachable(typ string) (queueable bool, err error) {
	info, ok := r.Lookup(typ)
	switch {
	case !ok:
		return false, errorf(CodeNotDetachable, "type %q is not declared", typ)
	case !info.Detached || info.Surface || info.Reserved:
		return false, errorf(CodeNotDetachable, "type %q is not a detached log-only type", typ)
	}
	return info.Queueable, nil
}

// Redraft rebuilds the draft a queued log-only record was filed from, so the
// holder appends it at its own position and time. The record must be of a
// Detached, Queueable type at its current version, and its payload must decode.
func (r *Registry) Redraft(rec Record) (Draft, error) {
	queueable, err := r.Detachable(rec.Type)
	if err != nil {
		return Draft{}, err
	}
	if !queueable {
		return Draft{}, errorf(CodeNotDetachable, "type %q may not be handed to another process", rec.Type)
	}
	r.mu.RLock()
	e := r.types[rec.Type]
	r.mu.RUnlock()
	if rec.Version != e.info.Version {
		return Draft{}, errorf(CodeInvalidEvent, "queued %q is version %d, not the current %d", rec.Type, rec.Version, e.info.Version)
	}
	if _, err := e.decode(rec); err != nil {
		return Draft{}, err
	}
	return Draft{typ: rec.Type, version: rec.Version, ignorable: e.info.Ignorable,
		sources: slices.Clone(rec.Sources), payload: rec.Payload, cold: rec.Cold}, nil
}

// Queued is d as a request-table record: unpositioned (seq 0, time 0) with its
// sources as given. Nothing position-dependent is checked here; the holder
// checks it when Redraft's draft is stamped at its real position.
func (d Draft) Queued() (Record, error) {
	if d.IsZero() {
		return Record{}, errorf(CodeInvalidEvent, "the draft was not built by a declared type")
	}
	return Record{Type: d.typ, Version: d.version, Ignorable: d.ignorable, Op: d.op.Kind, Start: d.op.Start, End: d.op.End,
		Sources: slices.Clone(d.sources), Payload: d.payload, Cold: d.cold}, nil
}
