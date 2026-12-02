package toolcard

import (
	"encoding/json"
	"fmt"
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// TodoKind is the transcript node kind of a task list; one node per
// todo/write, by its seq.
const TodoKind = "todo"

type (
	todoItem struct {
		Status  string
		Content kit.Data
	}
	todoData struct {
		Title kit.Text
		Items []todoItem
	}
)

var todoViews = template.Must(kit.Template("toolcard-todo").Parse(
	`{{define "toolcard/todo"}}<section class="tc-todo"><header>{{template "kit/text" .Title}}</header><ul>` +
		`{{range .Items}}<li data-status="{{.Status}}">{{template "kit/data" .Content}}</li>{{end}}</ul></section>{{end}}`))

var todoView = ui.Register[todoData]("toolcard/todo", todoViews)

// TodoDef is the "todo" node definition: each todo/write is drawn as the list
// it wrote, with how many items are done.
func TodoDef() transcript.NodeDef {
	return transcript.NodeDef{
		Kind:    TodoKind,
		Version: 1,
		Types:   []string{todo.WriteType.Name()},
		Match: func(ev event.Event) (string, transcript.Role, bool, bool) {
			return fmt.Sprint(ev.Seq()), transcript.Start, false, true
		},
		Fold: func(_ transcript.State, ev event.Event) transcript.State {
			p, err := todo.WriteType.As(ev)
			if err != nil {
				panic(err)
			}
			b, err := json.Marshal(todo.List{Todos: p.Todos})
			if err != nil {
				panic(err)
			}
			return b
		},
		View: func(s transcript.State, env ui.Req) transcript.Node {
			var l todo.List
			if err := json.Unmarshal(s, &l); err != nil {
				panic(fmt.Sprintf("toolcard: todo state: %v", err))
			}
			var d todoData
			done := 0
			for _, it := range l.Todos {
				if it.Status == todo.Completed {
					done++
				}
				d.Items = append(d.Items, todoItem{Status: it.Status, Content: kit.Data{Value: it.Content}})
			}
			d.Title = kit.Msg(msg.ToolcardTodo, done, len(l.Todos))
			h, err := todoView.HTML(env, d)
			if err != nil {
				panic(err)
			}
			return transcript.Node{Shell: h}
		},
	}
}
