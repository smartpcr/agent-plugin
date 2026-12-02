package live

import (
	"encoding/json"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/jsonscan"
)

// Call is a tool call the in-flight attempt is streaming, the preparing row
// (ui-conversation.md sec. 6.2): its id, its name, and Args, the top-level
// fields whose values have fully arrived, as a JSON object ("" before the
// first). A half value is never shown.
type Call struct {
	ID, Name, Args string
}

// call keeps one tool call's argument text in a retained jsonscan.Reader
// (DH-D-UTIL-12), so each flush scans only the new text and reads only the
// values that closed since the last view.
type call struct {
	id, name string
	r        jsonscan.Reader
	changes  int      // r's changes when args was last built
	added    int      // r's added when args was last built
	names    []string // the fields in args, in order
	args     []byte   // the object of names' values, without its closing brace
	raws     int      // values read through Raw, for the tests
}

func (c *call) append(delta string) { c.r.Append(delta) }

// view is the call as drawn. After a structural error it keeps what it last
// showed. It is the same whatever the chunks and whenever it is asked: only
// fields that closed for the first time extend args; a repeated key's value
// reopening or closing again rebuilds args from what is complete now.
func (c *call) view() Call {
	if ch, add := c.r.Progress(); ch != c.changes && c.r.Err() == nil {
		fields := c.r.Fields()
		if ch-c.changes != add-c.added || len(fields) < len(c.names) || !slices.Equal(fields[:len(c.names)], c.names) {
			c.names, c.args = nil, nil
		}
		for _, k := range fields[len(c.names):] {
			c.names = append(c.names, k)
			v, ok := c.r.Raw(k)
			c.raws++
			if !ok {
				continue
			}
			if len(c.args) == 0 {
				c.args = append(c.args, '{')
			} else {
				c.args = append(c.args, ',')
			}
			name, _ := json.Marshal(k)
			c.args = append(append(append(c.args, name...), ':'), v...)
		}
		c.changes, c.added = ch, add
	}
	v := Call{ID: c.id, Name: c.name}
	if len(c.args) > 0 {
		v.Args = string(c.args) + "}"
	}
	return v
}
