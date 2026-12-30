package upstreamimport

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The reasons a file is refused with.
const (
	// ReasonFormatUnsupported: the session's newest generation is not format 4.
	ReasonFormatUnsupported herr.Reason = "upstream/format-unsupported"
	// ReasonUnmapped: an event type, field or value the translation does not hold.
	ReasonUnmapped herr.Reason = "upstream/unmapped"
	// ReasonMissingBlob: a referenced attachment is missing or altered.
	ReasonMissingBlob herr.Reason = "upstream/missing-blob"
	// ReasonMalformed: the file does not decode, a line does not parse, or a seq
	// is out of order.
	ReasonMalformed herr.Reason = "upstream/malformed"
	// ReasonUnbalanced: the session core's bracket rules refuse the log.
	ReasonUnbalanced herr.Reason = "upstream/unbalanced"
	// ReasonTooLarge: the translated session passes the limit of the store's
	// import, so it would not be held whole to be written in one transaction.
	ReasonTooLarge herr.Reason = "upstream/too-large"
)

// Format is the one upstream format generation the importer reads.
const Format = 4

const (
	maxLine          = 64 << 20
	maxDecoderMemory = 256 << 20
	maxDecoderWindow = 128 << 20
	attachmentsDir   = "attachments"
)

var (
	zstdMagic  = []byte{0x28, 0xb5, 0x2f, 0xfd}
	generation = regexp.MustCompile(`^session(?:\.v([0-9]+))?\.jsonl(\.zstd)?$`)
)

// refusal is a file's refusal before the file name is attached.
type refusal struct {
	reason herr.Reason
	msg    string
}

func (r *refusal) Error() string { return string(r.reason) + ": " + r.msg }

func refuse(reason herr.Reason, msg string) *refusal { return &refusal{reason: reason, msg: msg} }

// sessionFile is the newest generation of one session directory.
type sessionFile struct {
	path   string
	format int
}

// sessionFiles finds every session directory under root and its newest
// generation, in path order. The root's attachments directory is not walked.
func sessionFiles(root string) ([]sessionFile, error) {
	best := map[string]sessionFile{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == attachmentsDir && filepath.Dir(p) == filepath.Clean(root) {
				return filepath.SkipDir
			}
			return nil
		}
		m := generation.FindStringSubmatch(d.Name())
		if m == nil {
			return nil
		}
		n := 0
		if m[1] != "" {
			if n, err = strconv.Atoi(m[1]); err != nil {
				return nil
			}
		}
		dir := filepath.Dir(p)
		if cur, ok := best[dir]; !ok || n > cur.format {
			best[dir] = sessionFile{path: p, format: n}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]sessionFile, 0, len(best))
	for _, f := range best {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b sessionFile) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

// lineReader reads the lines of one upstream file, decompressing a Zstandard one.
type lineReader struct {
	br    *bufio.Reader
	close func()
}

func openLines(path string) (*lineReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	br := bufio.NewReader(f)
	magic, _ := br.Peek(len(zstdMagic))
	if !bytes.Equal(magic, zstdMagic) {
		if strings.HasSuffix(path, ".zstd") {
			_ = f.Close()
			return nil, refuse(ReasonMalformed, "the file is not a Zstandard stream")
		}
		return &lineReader{br: br, close: func() { _ = f.Close() }}, nil
	}
	dec, err := zstd.NewReader(br, zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(maxDecoderMemory), zstd.WithDecoderMaxWindow(maxDecoderWindow))
	if err != nil {
		_ = f.Close()
		return nil, refuse(ReasonMalformed, "zstd: "+err.Error())
	}
	return &lineReader{br: bufio.NewReader(dec), close: func() { dec.Close(); _ = f.Close() }}, nil
}

// next is the next whole line; io.EOF ends the file. A last line without its
// newline is a torn tail and is discarded, as upstream reads it.
func (l *lineReader) next() ([]byte, error) {
	var line []byte
	for {
		chunk, err := l.br.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > maxLine {
			return nil, refuse(ReasonMalformed, "a line passes "+strconv.Itoa(maxLine)+" bytes")
		}
		switch {
		case err == nil:
			return line, nil
		case errors.Is(err, bufio.ErrBufferFull):
		case errors.Is(err, io.EOF):
			return nil, io.EOF
		default:
			return nil, refuse(ReasonMalformed, "read: "+err.Error())
		}
	}
}

// FirstLine is the first line of the session file at path without its newline,
// uninterpreted: its header. A file with no whole line is io.EOF.
func FirstLine(path string) ([]byte, error) {
	l, err := openLines(path)
	if err != nil {
		return nil, err
	}
	defer l.close()
	line, err := l.next()
	return bytes.TrimRight(line, "\r\n"), err
}

// header is upstream's physical header line.
type header struct {
	Type            string `json:"type"`
	Version         int    `json:"version"`
	ID              string `json:"id"`
	CreatedAt       string `json:"createdAt"`
	IsSeeded        bool   `json:"isSeeded"`
	DelegationDepth int    `json:"delegationDepth"`
	Cwd             string `json:"cwd,omitempty"`
	ParentSession   string `json:"parentSession,omitempty"`
	Origin          string `json:"origin,omitempty"`
	AgentPreset     string `json:"agentPreset,omitempty"`
}

// upEvent is one upstream event line.
type upEvent struct {
	Type      string            `json:"type"`
	Seq       *int64            `json:"seq"`
	Time      *int64            `json:"time"`
	Data      json.RawMessage   `json:"data"`
	Ignorable bool              `json:"ignorable,omitempty"`
	SurfaceOp *surfaceOp        `json:"surfaceOp,omitempty"`
	Sources   []json.RawMessage `json:"sourceEventSeqs,omitempty"`
}

type surfaceOp struct {
	Kind  string `json:"kind"`
	Start *int64 `json:"start,omitempty"`
	End   *int64 `json:"end,omitempty"`
}

// strict decodes data into v refusing unknown fields: an unknown field is one
// the translation cannot map (upstream/unmapped), anything else is malformed.
func strict(data []byte, v any, what string) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		// Decoder.More reports only whether an array or object goes on, so a
		// stray "]" or "}" after the value passes it; only io.EOF proves the
		// line holds nothing else.
		var rest json.RawMessage
		if dec.Decode(&rest) != io.EOF {
			err = errors.New("text after the value")
		}
	}
	switch {
	case err == nil:
		return nil
	case strings.HasPrefix(err.Error(), "json: unknown field"):
		return refuse(ReasonUnmapped, what+": "+strings.TrimPrefix(err.Error(), "json: "))
	default:
		return refuse(ReasonMalformed, what+": "+err.Error())
	}
}

// sourceRange reads one entry of a range-encoded source list: a number, or a
// [start, end] pair standing for every seq from start to end. It only parses;
// the caller checks the endpoints against the citing seq before expanding.
func sourceRange(r json.RawMessage) (lo, hi int64, err error) {
	// json.Unmarshal leaves an int64 at 0 for null, so a null entry or endpoint
	// would cite seq 0; only number tokens are read.
	bad := refuse(ReasonMalformed, "sourceEventSeqs: "+string(r)+" is neither a seq nor a [start, end] range")
	var one int64
	if isNumber(r) {
		if json.Unmarshal(r, &one) != nil {
			return 0, 0, bad
		}
		return one, one, nil
	}
	var pair []json.RawMessage
	if json.Unmarshal(r, &pair) != nil || len(pair) != 2 || !isNumber(pair[0]) || !isNumber(pair[1]) {
		return 0, 0, bad
	}
	if json.Unmarshal(pair[0], &lo) != nil || json.Unmarshal(pair[1], &hi) != nil || lo > hi {
		return 0, 0, bad
	}
	return lo, hi, nil
}

// isNumber reports whether r is a JSON number token, not null or another kind.
func isNumber(r json.RawMessage) bool {
	r = bytes.TrimSpace(r)
	return len(r) > 0 && (r[0] == '-' || (r[0] >= '0' && r[0] <= '9'))
}
