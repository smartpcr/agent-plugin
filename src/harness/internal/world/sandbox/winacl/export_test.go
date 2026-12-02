package winacl

// SetAlive replaces the liveness check of preparing processes.
func SetAlive(j *Journal, alive func(pid int) bool) { j.alive = alive }
