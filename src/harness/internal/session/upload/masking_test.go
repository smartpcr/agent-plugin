package upload

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// storeMount is a cordis root whose mounted secret store a test changes, with
// the component's own masker over it.
type storeMount struct {
	t      *testing.T
	root   *cordis.Context
	handle *cordis.EffectHandle
}

func newStoreMount(t *testing.T, st *secret.Store) *storeMount {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	m := &storeMount{t: t, root: root}
	m.mount(st)
	return m
}

func (m *storeMount) masker() Masker { return secretMasker{ctx: m.root} }

// mount withdraws the store that is mounted, if any, and provides st unless it
// is nil.
func (m *storeMount) mount(st *secret.Store) {
	m.t.Helper()
	if m.handle != nil {
		m.handle.Dispose()
		m.handle = nil
	}
	if got, ok := secret.Key.Lookup(m.root); ok {
		m.t.Fatalf("a withdrawn secret store is still mounted: %p", got)
	}
	if st == nil {
		return
	}
	h, err := secret.Key.Provide(m.root, st)
	if err != nil {
		m.t.Fatal(err)
	}
	m.handle = h
}

// atRecords is a redactor that leaves each record as it is and runs do when it
// is given a record.
func atRecords(do func(seq event.Seq)) Redactor {
	return Redactor{ID: "at-records", Version: 1, Apply: func(rec Record) (Record, error) {
		do(rec.Seq)
		return rec, nil
	}}
}

// appendTexts appends one note for each text.
func (r *rig) appendTexts(t *testing.T, texts ...string) {
	t.Helper()
	for _, text := range texts {
		d, err := noteType.Draft(note{Text: text})
		if err == nil {
			_, err = r.sess.Append(bg, d)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.sess.Flush(bg); err != nil {
		t.Fatal(err)
	}
}

// used is a store over values, by reference, that has released each of them.
func used(t *testing.T, values map[string]string) *secret.Store {
	t.Helper()
	byName := map[string]string{}
	for ref, v := range values {
		byName[secret.MustParse(ref).EnvName()] = v
	}
	st := secret.NewStore(secret.EnvSource(func(name string) (string, bool) { v, ok := byName[name]; return v, ok }))
	for ref := range values {
		if _, _, err := st.Resolve(bg, secret.MustParse(ref)); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// One pass masks every record with the snapshot it took before the first one:
// with the store withdrawn while records 3 and 4 are redacted and back at
// record 5, the pass of a preview, of Records and of a consent each mask the
// released value in records 1 and 4.
func TestAPassMasksWithOneSnapshot(t *testing.T) {
	const value = "one-snapshot-value"
	r := newRig(t)
	r.appendTexts(t, "note 0", "note 1 "+value, "note 2", "note 3", "note 4 "+value, "note 5", "note 6")
	st := used(t, map[string]string{"secret://uploadtest/a": value})
	m := newStoreMount(t, st)
	reds := NewRegistry(m.masker())
	passes := 0
	if err := reds.Add(atRecords(func(seq event.Seq) {
		switch seq {
		case 3:
			m.mount(nil)
		case 5:
			m.mount(st)
			passes++
		}
	})); err != nil {
		t.Fatal(err)
	}
	svc := r.service(t, reds, Config{})
	masked := func(pass string, records []Record) {
		t.Helper()
		if len(records) != 7 {
			t.Fatalf("%s: %d records, want 7", pass, len(records))
		}
		for _, rec := range records {
			var n note
			if err := json.Unmarshal(rec.Payload, &n); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(n.Text, value) {
				t.Errorf("%s: record %d shows the value", pass, rec.Seq)
			}
			if want := rec.Seq == 1 || rec.Seq == 4; strings.HasSuffix(n.Text, " "+Mask) != want {
				t.Errorf("%s: record %d is %q, masked want %v", pass, rec.Seq, n.Text, want)
			}
		}
	}

	p, err := svc.Preview(bg, r.sess.ID(), 6)
	if err != nil {
		t.Fatal(err)
	}
	masked("preview", svc.cache.records)
	if p.Masked[BaselineID] != 2 {
		t.Errorf("the preview says the baseline masked %d records, want 2", p.Masked[BaselineID])
	}

	svc.cache = nil // Records then makes a pass of its own.
	records, err := svc.Records(bg, p, Page{})
	if err != nil {
		t.Fatal(err)
	}
	masked("Records", records)

	if _, err := svc.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	if st := waitEnded(t, svc, r.sess.ID()); st.Reason != Completed {
		t.Fatalf("state %+v, want completed", st)
	}
	masked("consent", received(t, r.sink))
	if passes != 3 {
		t.Fatalf("the store was withdrawn and back in %d passes, want 3", passes)
	}
}
