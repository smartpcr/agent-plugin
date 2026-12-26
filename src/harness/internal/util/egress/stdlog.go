package egress

import (
	"bytes"
	"io"
)

// unsolicited starts the one line net/http's transport logs itself. It quotes what
// an endpoint sent on a connection with no request in flight, which may be private:
// a broken endpoint can send an earlier call's credential or answer there.
var unsolicited = []byte("Unsolicited response received on idle HTTP channel")

// StdLog is w for the standard logger, which writes one line per call: net/http's
// line about an unsolicited response is written without the bytes it quotes, and
// every other line as it is.
func StdLog(w io.Writer) io.Writer { return stdLog{w} }

type stdLog struct{ w io.Writer }

func (l stdLog) Write(p []byte) (int, error) {
	i := bytes.Index(p, unsolicited)
	if i < 0 {
		return l.w.Write(p)
	}
	line := append(bytes.Clone(p[:i+len(unsolicited)]), '\n')
	if _, err := l.w.Write(line); err != nil {
		return 0, err
	}
	return len(p), nil
}
