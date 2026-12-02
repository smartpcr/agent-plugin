package winacl

import "context"

// SetAlive replaces the liveness check of preparing processes.
func SetAlive(j *Journal, alive func(pid int) bool) { j.alive = alive }

// Undo reverts rows as read earlier (a cleanup's snapshot) and returns the rows
// it undid and those it left.
func Undo(j *Journal, rows []Grant) ([]Grant, []string) {
	undone, left, _ := j.undo(context.Background(), rows, nil)
	return undone, left
}
