// Package timeline is the weighted task tree of a session (DH-D-XINSPECT-4,
// C225): the model plans with it, and a person follows, discusses and steers it.
// Every write is a durable log-only event that holds the whole value, so the
// tree survives a restart, a fork and a host kill, and the timeline fold is the
// state. Package report adds the timed reports (DH-D-XINSPECT-5).
package timeline

import (
	"errors"
	"fmt"
)

// TreeID names a tree within its session.
type TreeID string

// Status is the state of a task.
type Status string

// The task states.
const (
	Pending Status = "pending"
	Active  Status = "active"
	Paused  Status = "paused"
	Blocked Status = "blocked"
	Done    Status = "done"
)

// Priority is what a person asked of a task. The model cannot set it.
type Priority string

// The priorities; Normal is the zero value.
const (
	Normal Priority = ""
	High   Priority = "high"
	Top    Priority = "top"
)

// The bounds of one task.
const (
	MaxWeight    = 1000
	maxIDBytes   = 128
	maxTextBytes = 8 << 10
)

// Task is one node of a tree. Parent is the id of an earlier task, "" for a root.
type Task struct {
	ID       string   `json:"id"`
	Parent   string   `json:"parent,omitempty"`
	Title    string   `json:"title"`
	Weight   int      `json:"weight"`
	Status   Status   `json:"status"`
	Note     string   `json:"note,omitempty"`
	Priority Priority `json:"priority,omitempty"`
}

// Tree is one plan: its tasks in document order, each parent before its children.
type Tree struct {
	ID    TreeID `json:"id"`
	Title string `json:"title"`
	Tasks []Task `json:"tasks"`
}

func (t Tree) task(id string) int {
	for i, k := range t.Tasks {
		if k.ID == id {
			return i
		}
	}
	return -1
}

func validID(what, id string) error {
	if id == "" || len(id) > maxIDBytes {
		return fmt.Errorf("%s: an id is 1 to %d bytes", what, maxIDBytes)
	}
	return nil
}

func validText(what, s string) error {
	if len(s) > maxTextBytes {
		return fmt.Errorf("%s is %d bytes, above %d", what, len(s), maxTextBytes)
	}
	return nil
}

// Validate refuses a tree whose tasks do not form a forest in document order, or
// whose weights, states or texts are out of range.
func (t Tree) Validate() error {
	if err := errors.Join(validID("tree", string(t.ID)), validText("the tree's title", t.Title)); err != nil {
		return err
	}
	if t.Title == "" || len(t.Tasks) == 0 {
		return errors.New("a tree has a title and at least one task")
	}
	seen := make(map[string]bool, len(t.Tasks))
	for i, k := range t.Tasks {
		what := fmt.Sprintf("task %d (%q)", i, k.ID)
		if err := errors.Join(validID(what, k.ID), validText(what+" title", k.Title), validText(what+" note", k.Note)); err != nil {
			return err
		}
		switch {
		case seen[k.ID]:
			return fmt.Errorf("%s: the id is used twice", what)
		case k.Parent != "" && !seen[k.Parent]:
			return fmt.Errorf("%s: parent %q is not an earlier task", what, k.Parent)
		case k.Title == "":
			return fmt.Errorf("%s has no title", what)
		case k.Weight < 1 || k.Weight > MaxWeight:
			return fmt.Errorf("%s: weight %d is not 1 to %d", what, k.Weight, MaxWeight)
		case !k.Status.valid():
			return fmt.Errorf("%s: status %q is unknown", what, k.Status)
		case !k.Priority.valid():
			return fmt.Errorf("%s: priority %q is unknown", what, k.Priority)
		}
		seen[k.ID] = true
	}
	return nil
}

func (s Status) valid() bool {
	return s == Pending || s == Active || s == Paused || s == Blocked || s == Done
}

func (p Priority) valid() bool { return p == Normal || p == High || p == Top }

// Progress is the share of t that is done, 0 to 1, and that of each task.
// Siblings divide their parent's share by weight, so splitting a task leaves the
// share of every other task as it was. A done task counts whole, whatever its
// children say.
func (t Tree) Progress() (total float64, byTask map[string]float64) {
	done, weight := map[string]float64{}, map[string]int{}
	byTask = make(map[string]float64, len(t.Tasks))
	// Children follow their parents, so backwards every child is summed first.
	for i := len(t.Tasks) - 1; i >= 0; i-- {
		k := t.Tasks[i]
		p := 0.0
		if k.Status == Done {
			p = 1
		} else if w := weight[k.ID]; w > 0 {
			p = done[k.ID] / float64(w)
		}
		byTask[k.ID] = p
		done[k.Parent] += p * float64(k.Weight)
		weight[k.Parent] += k.Weight
	}
	if weight[""] > 0 {
		total = done[""] / float64(weight[""])
	}
	return total, byTask
}

// Finished reports whether every root task is done.
func (t Tree) Finished() bool {
	for _, k := range t.Tasks {
		if k.Parent == "" && k.Status != Done {
			return false
		}
	}
	return true
}
