package bind

// Idle waits for the lookups and jobs being read.
func (s *Service) Idle() { s.running.Wait() }

// Parse is parse; it gives each command's words after its assignments.
func Parse(line string, powershell bool) (words [][]string, done []bool, ok bool) {
	cmds, ok := parse(line, powershell)
	for _, c := range cmds {
		w := c.words
		for k, v := range c.env {
			w = append([]string{k + "=" + v}, w...)
		}
		words, done = append(words, w), append(done, c.done)
	}
	return words, done, ok
}
