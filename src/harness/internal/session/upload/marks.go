package upload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// marks says where the values of one snapshot stand in a session's raw records,
// before any redactor: the sorted references that released them, and the hash
// of the sorted lines "<reference> <seq> <offset> <length> <spelling>", one for
// each occurrence. It holds no value, no part of one and no hash of one. The
// log is append-only, so equal marks of the same records mean equal values.
type marks struct {
	refs []string
	at   string
}

// marks finds each snapshot's values in the raw events 0..through of session
// id, in one reading of them.
func (s *Service) marks(ctx context.Context, id session.ID, through event.Seq, known ...secret.Snapshot) ([]marks, error) {
	out := make([]marks, len(known))
	lines := make([][]string, len(known))
	err := s.reading(ctx, id, func(r session.ReadSession) error {
		return eachEvent(ctx, r, through, func(ev event.Event) error {
			text := string(rawPayload(ev.Raw()))
			for i, k := range known {
				for _, o := range k.Occurrences(text) {
					ref := o.Ref.String()
					if !slices.Contains(out[i].refs, ref) {
						out[i].refs = append(out[i].refs, ref)
					}
					lines[i] = append(lines[i], fmt.Sprintf("%s %d %d %d %s\n", ref, ev.Seq(), o.Offset, o.Length, o.Spelling))
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	for i := range out {
		slices.Sort(out[i].refs)
		slices.Sort(lines[i])
		h := sha256.New()
		for _, line := range lines[i] {
			h.Write([]byte(line))
		}
		out[i].at = "sha256:" + hex.EncodeToString(h.Sum(nil))
	}
	return out, nil
}

// recheck decides whether the authorised upload st may go on. It resolves the
// references st names, no other, and computes the records again. why is empty
// and the records are returned when all four hold: the redactors' fingerprint
// and the digest are the recorded ones, the values just resolved stand where
// the recorded ones stood (one that changed does not, also where the digest is
// the same because something else masks the text), and so do all the values the
// store has released by now (one that came in since does not). Otherwise why
// says what does not hold, naming no value. An error means it could not decide.
func (s *Service) recheck(ctx context.Context, id session.ID, st State) (c *computed, why string, err error) {
	if st.MaskedAt == "" {
		return nil, "the authorisation is of an older host and does not say what it masked", nil
	}
	var in *secret.Store
	var resolved []secret.Released
	if len(st.MaskedRefs) > 0 {
		if in = s.o.Redactors.look().store; in == nil {
			return nil, "no secret store is mounted", nil
		}
		for _, name := range st.MaskedRefs {
			ref, err := secret.Parse(name)
			if err != nil {
				return nil, "the authorisation names a bad secret reference", nil
			}
			v, _, err := in.Resolve(ctx, ref)
			if ctx.Err() != nil {
				return nil, "", ctx.Err()
			}
			if err != nil {
				return nil, name + " cannot be resolved", nil
			}
			resolved = append(resolved, secret.Released{Ref: ref, Value: v})
		}
	}
	var at look
	err = s.reading(ctx, id, func(r session.ReadSession) error {
		var err error
		c, _, at, err = s.compute(ctx, r, st.Through)
		return err
	})
	switch {
	case herr.Kind(err) == ReasonRedactor:
		return nil, "a redactor failed", nil
	case err != nil:
		return nil, "", err
	case in != nil && at.store != in:
		return nil, "the secret store was replaced", nil
	case c.fingerprint != st.Fingerprint:
		return nil, "the redactors changed", nil
	case c.digest != st.Digest:
		return nil, "the redacted records changed", nil
	}
	m, err := s.marks(ctx, id, st.Through, secret.NewSnapshot(resolved...), s.o.Redactors.look().known)
	switch {
	case err != nil:
		return nil, "", err
	case m[0].at != st.MaskedAt:
		return nil, "a secret value in the records changed", nil
	case m[1].at != st.MaskedAt:
		return nil, "the secret values known in the records changed", nil
	}
	return c, "", nil
}
