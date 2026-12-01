package local

import (
	"bytes"
	"unicode/utf8"
)

// chunk is one retained append, at absolute offset off.
type chunk struct {
	off int64
	b   []byte
}

// ring is one job's bounded output (DH-ADR-JOBS-2): whole chunks addressed by
// absolute byte offsets that never move, trimmed from the head so that at most
// budget bytes are held.
type ring struct {
	chunks []chunk
	start  int64 // offset of the first retained byte
	end    int64 // every byte ever appended
	held   int
	budget int
}

func newRing(budget int) *ring { return &ring{budget: budget} }

// append copies p in. A chunk larger than the budget keeps only its tail,
// cut forward to a rune start so the kept text stays valid UTF-8.
func (r *ring) append(p []byte) {
	if len(p) == 0 {
		return
	}
	off := r.end
	r.end += int64(len(p))
	if len(p) > r.budget {
		cut := len(p) - r.budget
		for cut < len(p) && !utf8.RuneStart(p[cut]) {
			cut++
		}
		off += int64(cut)
		p = p[cut:]
		// The kept tail does not start where the held chunks end: drop them
		// all, so the retained chunks stay contiguous and the cut range is a
		// gap below start, never a hole inside the window.
		clear(r.chunks)
		r.chunks, r.held = r.chunks[:0], 0
	}
	if len(p) > 0 {
		r.chunks = append(r.chunks, chunk{off: off, b: bytes.Clone(p)})
		r.held += len(p)
	}
	r.trim(r.budget, r.end)
	if len(r.chunks) == 0 {
		r.start = r.end
	} else {
		r.start = r.chunks[0].off
	}
}

// trim drops whole head chunks while more than budget bytes are held, but
// never a chunk that ends after keepFrom.
func (r *ring) trim(budget int, keepFrom int64) {
	for len(r.chunks) > 0 && r.held > budget {
		c := r.chunks[0]
		if c.off+int64(len(c.b)) > keepFrom {
			break
		}
		r.held -= len(c.b)
		r.chunks[0] = chunk{}
		r.chunks = r.chunks[1:]
	}
	if len(r.chunks) > 0 {
		r.start = r.chunks[0].off
	}
}

// read returns the retained bytes from offset from, at most limit of them (0:
// no limit) cut back to a rune start. at is where the text starts; lossy says
// from lay below the retained window.
func (r *ring) read(from int64, limit int) (text []byte, at int64, lossy bool) {
	lossy = from < r.start
	from = max(from, r.start)
	from = min(from, r.end)
	for _, c := range r.chunks {
		if c.off+int64(len(c.b)) <= from {
			continue
		}
		text = append(text, c.b[max(0, int(from-c.off)):]...)
		if limit > 0 && len(text) >= limit {
			break
		}
	}
	if limit > 0 && len(text) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		if cut == 0 {
			cut = limit
		}
		text = text[:cut]
	}
	return text, from, lossy
}
