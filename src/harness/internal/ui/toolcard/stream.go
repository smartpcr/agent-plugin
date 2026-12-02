package toolcard

import (
	"encoding/json"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/jsonscan"
)

// Stream is one preparing call's live row (ui-conversation.md §6.2,
// DH-D-UTIL-12): the call's argument deltas go into one retained
// jsonscan.Reader, so each update scans only the new text and reads only the
// values that closed since the last update. Its Facts are a Preparing card
// whose arguments are the fields complete so far, never a half value. A Stream
// is not safe for concurrent use.
type Stream struct {
	Call, Name string

	r      jsonscan.Reader
	closed int      // r.Closed() when args was last built
	names  []string // the fields in args, in order
	args   []byte   // the object of names' values, without its closing brace
	raws   int      // values read through Raw, for the tests
}

// Append adds the next fragment of the call's argument text.
func (s *Stream) Append(delta string) { s.r.Append(delta) }

// Facts is the call as a Preparing card. After a structural error it keeps
// the fields it last showed.
func (s *Stream) Facts() Facts {
	if c := s.r.Closed(); c != s.closed && s.r.Err() == nil {
		fields := s.r.Fields()
		// Only new fields closed: extend. A repeated key closed again, or one is
		// reopened and missing from Fields: rebuild from what is complete now.
		if len(fields)-len(s.names) != c-s.closed || !slices.Equal(fields[:len(s.names)], s.names) {
			s.names, s.args = nil, nil
		}
		for _, k := range fields[len(s.names):] {
			s.names = append(s.names, k)
			v, ok := s.r.Raw(k)
			s.raws++
			if !ok {
				continue
			}
			if len(s.args) == 0 {
				s.args = append(s.args, '{')
			} else {
				s.args = append(s.args, ',')
			}
			name, _ := json.Marshal(k)
			s.args = append(append(append(s.args, name...), ':'), v...)
		}
		s.closed = c
	}
	f := Facts{Call: s.Call, Name: s.Name, State: Preparing}
	if len(s.args) > 0 {
		f.Args = string(s.args) + "}"
	}
	return f
}
