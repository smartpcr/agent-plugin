package timeline

import "fmt"

// Config is x.timeline.tree's config (x-inspector-timeline.md sec. 6.1).
type Config struct {
	// ReplaceTodo takes todo_write from the agents that have the tree; nil is true.
	ReplaceTodo *bool `json:"replaceTodo,omitempty"`
	// ReminderSteps is how many steps without a tree write remind the model of an
	// unfinished tree; 0 is 24, negative is never.
	ReminderSteps  int `json:"reminderSteps,omitempty"`
	MaxTasks       int `json:"maxTasks,omitempty"`
	MaxTrees       int `json:"maxTrees,omitempty"`
	MaxDiscussions int `json:"maxDiscussions,omitempty"`
	// TaskGuidance replaces the tools' prompt section.
	TaskGuidance string `json:"taskGuidance,omitempty"`
}

func (c Config) replaceTodo() bool { return c.ReplaceTodo == nil || *c.ReplaceTodo }

func (c Config) withDefaults() (Config, error) {
	if c.MaxTasks < 0 || c.MaxTrees < 0 || c.MaxDiscussions < 0 {
		return c, fmt.Errorf("%s: a limit is negative", Name)
	}
	or := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	or(&c.ReminderSteps, 24)
	or(&c.MaxTasks, 500)
	or(&c.MaxTrees, 30)
	or(&c.MaxDiscussions, 512)
	if c.TaskGuidance == "" {
		c.TaskGuidance = defaultGuidance
	}
	return c, nil
}
