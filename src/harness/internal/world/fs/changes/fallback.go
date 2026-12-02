package changes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/textdiff"
)

// Source labels say who changed a file in the turn.
const (
	// SourceTool is a path a file tool of the turn's own session mutated.
	SourceTool = "tool"
	// SourceOther is any other writer: a shell, an outside program, a child
	// agent's tools.
	SourceOther = "other"
)

// label sets each file's Source from the paths the turn's file tools mutated.
func label(files []File, tools map[string]bool) {
	for i := range files {
		files[i].Source = SourceOther
		if tools[files[i].Path] {
			files[i].Source = SourceTool
		}
	}
}

func (r *Recorder) budget() int {
	if r.DiffBytes > 0 {
		return r.DiffBytes
	}
	return TurnDiffBytes
}

// withCaptures completes p, a manifest list, from t's captures (a Git failure
// or no Git). A capture whose metadata matches the turn-start manifest (both
// absent, or the same size, modification time and executable bit) is the
// path's turn-start state: its status comes from that copy and its bytes and
// executable bit now (a change reverted within the turn is dropped; a change
// of the executable bit alone stays M with Git's old/new mode lines), and a text file's hunks,
// computed in process, go to the hunks blob within the turn's budget, each
// file's whole patch counted. Any other capture was taken after another writer
// changed the path in the turn, so the manifest's status stands and the file
// is not compared. A file listed without a comparison is Uncompared.
func (r *Recorder) withCaptures(ctx context.Context, t *turn, p *Payload) {
	at := map[string]int{}
	for i := range p.Files {
		p.Files[i].Uncompared = true
		at[p.Files[i].Path] = i
	}
	drop := map[string]bool{}
	budget := r.budget()
	var out []byte
	over := false
	for _, rel := range slices.Sorted(maps.Keys(t.caps)) {
		if !turnStart(t.caps[rel], t.manifest, rel) {
			continue
		}
		before, had, err := readCopy(t.caps[rel].copy)
		if err != nil {
			continue
		}
		after, has, exec, err := readCurrent(filepath.Join(t.dir, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		// A change of the executable bit alone is a change, as on the manifest.
		mode := ""
		if had && has && t.caps[rel].exec != exec {
			mode = "old mode " + modeOf(t.caps[rel].exec) + "\nnew mode " + modeOf(exec) + "\n"
		}
		if had == has && (!had || bytes.Equal(before, after) && mode == "") {
			drop[rel] = true
			continue
		}
		f := File{Path: rel, Status: "M", Uncompared: true}
		switch {
		case !had:
			f.Status = "A"
		case !has:
			f.Status = "D"
		}
		if bytes.IndexByte(before, 0) >= 0 || bytes.IndexByte(after, 0) >= 0 {
			f.Binary = true
		} else {
			d := textdiff.Lines(string(before), string(after), textdiff.DefaultContext, textdiff.Limits{})
			f.Added, f.Deleted = d.Added, d.Deleted
			from, to := "a/"+rel, "b/"+rel
			if !had {
				from = "/dev/null"
			}
			if !has {
				to = "/dev/null"
			}
			patch := "diff --git a/" + rel + " b/" + rel + "\n" + mode + d.Unified(from, to)
			switch {
			case d.CountsOnly:
			case len(out)+len(patch) > budget:
				over = true
			default:
				out = append(out, patch...)
				f.Uncompared = false
			}
		}
		if i, ok := at[rel]; ok {
			p.Files[i] = f
		} else {
			at[rel] = len(p.Files)
			p.Files = append(p.Files, f)
		}
	}
	kept := p.Files[:0]
	for _, f := range p.Files {
		if !drop[f.Path] {
			kept = append(kept, f)
		}
	}
	p.Files = kept
	slices.SortFunc(p.Files, func(x, y File) int { return strings.Compare(x.Path, y.Path) })
	if over {
		p.HunksReason = fmt.Sprintf("the turn's hunks pass %d bytes; the files beyond are listed without them", budget)
	}
	r.store(ctx, p, out)
}

// turnStart says whether c, the capture of rel, holds rel's turn-start state
// as the start manifest m saw it.
func turnStart(c captured, m Manifest, rel string) bool {
	s, ok := m[rel]
	if !ok || !c.exists {
		return ok == c.exists
	}
	return !s.link && s.size == c.size && s.mod.Equal(c.mod) && (s.mode != 0) == c.exec
}

// store puts the hunks out as one data object and cites it from p. Without a
// blob store only the reason is kept (as on git coverage); on a failed put
// every file is Uncompared and the reason kept.
func (r *Recorder) store(ctx context.Context, p *Payload, out []byte) {
	if len(out) == 0 {
		return
	}
	if r.Blobs == nil {
		p.HunksReason = "no blob store is mounted; the files are listed without hunks"
		return
	}
	ref, err := r.Blobs.Put(ctx, blob.KindData, bytes.NewReader(out), int64(r.budget()))
	if err != nil {
		for i := range p.Files {
			p.Files[i].Uncompared = true
		}
		p.HunksReason = "the hunks were not stored: " + err.Error()
		return
	}
	p.Hunks, p.HunksBytes = ref.String(), ref.Size
}

// readCopy is a capture's bytes; an empty copy is a path absent at turn start.
func readCopy(copy string) ([]byte, bool, error) {
	if copy == "" {
		return nil, false, nil
	}
	b, err := os.ReadFile(copy)
	return b, err == nil, err
}

// readCurrent is a path's bytes and executable bit now: absent, or a regular
// file of at most MaxCapture bytes; anything else is left to the manifest.
func readCurrent(path string) ([]byte, bool, bool, error) {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, false, false, nil
	case err != nil:
		return nil, false, false, err
	case !fi.Mode().IsRegular() || fi.Size() > MaxCapture:
		return nil, false, false, errors.New("not a comparable file")
	}
	b, err := os.ReadFile(path)
	return b, err == nil, fi.Mode()&0o111 != 0, err
}

// modeOf is Git's mode of a regular file with or without the executable bit.
func modeOf(exec bool) string {
	if exec {
		return "100755"
	}
	return "100644"
}
