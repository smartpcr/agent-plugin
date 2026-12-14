package winacl

import "context"

// SetAlive replaces the liveness check of preparing processes.
func SetAlive(j *Journal, alive func(pid int) bool) {
	j.alive = func(pid int, _ string) bool { return alive(pid) }
}

// SetHolder makes j prepare as the process pid that started at start.
func SetHolder(j *Journal, pid int, start string) { j.holder = holderOf(pid, "test", start) }

// Undo reverts rows as read earlier (a cleanup's snapshot) and returns the rows
// it undid and those it left.
func Undo(j *Journal, rows []Grant) ([]Grant, []string) {
	undone, left, _ := j.undo(context.Background(), rows, nil)
	return undone, left
}
