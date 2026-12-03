package raster

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
)

// Size is one page's size in points (1/72 inch), as it is displayed: a page
// rotated by 90 or 270 degrees has its MediaBox sides swapped.
type Size struct {
	Width, Height float64
}

// maxPages and maxDepth bound the page-tree walk of a hostile PDF;
// maxUnpacked bounds the inflated bytes of all its object streams together.
const (
	maxPages    = 100_000
	maxDepth    = 64
	maxUnpacked = 64 << 20
)

var (
	objHeader = regexp.MustCompile(`(?:^|[\s>\]])(\d+)\s+\d+\s+obj\b`)
	streamKw  = regexp.MustCompile(`\bstream\b`)
	endobjKw  = regexp.MustCompile(`\bendobj\b`)
	rootRef   = regexp.MustCompile(`/Root\s+(\d+)\s+\d+\s+R`)
)

// PageSizes reads the page sizes of the PDF b from its page tree: /Root, then
// /Pages and its /Kids, with /MediaBox and /Rotate inherited. Objects packed in
// object streams (PDF 1.5) are read when the stream is unfiltered or
// FlateDecode without a predictor; anything else fails rather than being
// guessed at.
func PageSizes(b []byte) ([]Size, error) {
	if !bytes.HasPrefix(b, []byte("%PDF-")) {
		return nil, errors.New("not a PDF")
	}
	objs, err := objects(b)
	if err != nil {
		return nil, err
	}
	m := rootRef.FindAllSubmatch(b, -1)
	if len(m) == 0 {
		return nil, errors.New("no document catalog")
	}
	root, err := dictOf(objs, ref(atoi(m[len(m)-1][1])))
	if err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	pr, ok := root["Pages"].(ref)
	if !ok {
		return nil, errors.New("catalog names no page tree")
	}
	w := walker{objs: objs, seen: map[ref]bool{}}
	if err := w.walk(pr, inherited{}, 0); err != nil {
		return nil, err
	}
	if len(w.sizes) == 0 {
		return nil, errors.New("no pages")
	}
	return w.sizes, nil
}

// objects maps each object number to its dictionary text; stream data is
// skipped except an object stream's, whose objects are unpacked where it
// stands, and a later definition (an incremental update) wins.
func objects(b []byte) (map[ref][]byte, error) {
	objs := map[ref][]byte{}
	budget := maxUnpacked
	pos := 0
	for pos < len(b) {
		loc := objHeader.FindSubmatchIndex(b[pos:])
		if loc == nil {
			break
		}
		num := ref(atoi(b[pos+loc[2] : pos+loc[3]]))
		start := pos + loc[1]
		rest := b[start:]
		end := endobjKw.FindIndex(rest)
		if end == nil {
			break
		}
		next := start + end[1]
		body := rest[:end[0]]
		if s := streamKw.FindIndex(body); s != nil {
			body = rest[:s[0]]
			es := bytes.Index(rest[s[1]:], []byte("endstream"))
			if es < 0 {
				break
			}
			after := s[1] + es + len("endstream")
			e2 := endobjKw.FindIndex(rest[after:])
			if e2 == nil {
				break
			}
			next = start + after + e2[1]
			if d, _ := parse(body).(map[string]any); d["Type"] == name("ObjStm") {
				if err := unpack(objs, d, streamData(rest[s[1]:s[1]+es], d), &budget); err != nil {
					return nil, fmt.Errorf("object stream %d: %w", num, err)
				}
			}
		}
		objs[num] = body
		pos = next
	}
	return objs, nil
}

// streamData is a stream's bytes between the EOL after "stream" and
// "endstream": /Length of them when that is a direct number that fits.
func streamData(raw []byte, d map[string]any) []byte {
	if bytes.HasPrefix(raw, []byte("\r\n")) {
		raw = raw[2:]
	} else if len(raw) > 0 && (raw[0] == '\n' || raw[0] == '\r') {
		raw = raw[1:]
	}
	if n, ok := d["Length"].(float64); ok && n >= 0 && int(n) <= len(raw) {
		return raw[:int(n)]
	}
	return bytes.TrimRight(raw, "\r\n")
}

// unpack adds the objects of the object stream d, whose data is raw, to objs.
func unpack(objs map[ref][]byte, d map[string]any, raw []byte, budget *int) error {
	data := raw
	switch f := d["Filter"]; {
	case f == nil:
	case f == name("FlateDecode") || isFlate(f):
		if d["DecodeParms"] != nil {
			return errors.New("decode parameters are not supported")
		}
		zr, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		if data, err = io.ReadAll(io.LimitReader(zr, int64(*budget)+1)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("filter %v is not supported", f)
	}
	if *budget -= len(data); *budget < 0 {
		return fmt.Errorf("object streams unpack to more than %d bytes", maxUnpacked)
	}
	nf, okN := d["N"].(float64)
	ff, okF := d["First"].(float64)
	// Range-checked as floats: converting an out-of-range float to int is
	// implementation-defined.
	if !okN || !okF || !(nf >= 0 && nf <= maxPages) || !(ff >= 0 && ff <= float64(len(data))) {
		return errors.New("bad /N or /First")
	}
	n, first := int(nf), int(ff)
	head := tokens(data[:first])
	if len(head) < 2*n {
		return errors.New("the header names fewer objects than /N")
	}
	nums, offs := make([]int, n), make([]int, n+1)
	for i := range n {
		num, err1 := strconv.Atoi(head[2*i])
		off, err2 := strconv.Atoi(head[2*i+1])
		if err1 != nil || err2 != nil || off < 0 || off > len(data)-first || (i > 0 && off < offs[i-1]) {
			return errors.New("bad header")
		}
		nums[i], offs[i] = num, off
	}
	offs[n] = len(data) - first
	for i, num := range nums {
		objs[ref(num)] = data[first+offs[i] : first+offs[i+1]]
	}
	return nil
}

func isFlate(f any) bool {
	a, ok := f.([]any)
	return ok && len(a) == 1 && a[0] == name("FlateDecode")
}

type inherited struct {
	box    []any
	rotate int
}

type walker struct {
	objs  map[ref][]byte
	seen  map[ref]bool
	sizes []Size
}

func (w *walker) walk(r ref, in inherited, depth int) error {
	if depth > maxDepth {
		return errors.New("page tree too deep")
	}
	if w.seen[r] {
		return errors.New("page tree has a cycle")
	}
	w.seen[r] = true
	d, err := dictOf(w.objs, r)
	if err != nil {
		return fmt.Errorf("page tree object %d: %w", r, err)
	}
	if box, ok := resolve(w.objs, d["MediaBox"]).([]any); ok {
		in.box = box
	}
	if rot, ok := resolve(w.objs, d["Rotate"]).(float64); ok {
		in.rotate = int(rot)
	}
	if kids, ok := resolve(w.objs, d["Kids"]).([]any); ok && d["Type"] != name("Page") {
		for _, k := range kids {
			kr, ok := k.(ref)
			if !ok {
				return errors.New("page tree kid is not a reference")
			}
			if err := w.walk(kr, in, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if len(w.sizes) >= maxPages {
		return fmt.Errorf("more than %d pages", maxPages)
	}
	s, err := size(w.objs, in)
	if err != nil {
		return fmt.Errorf("page %d: %w", len(w.sizes)+1, err)
	}
	w.sizes = append(w.sizes, s)
	return nil
}

func size(objs map[ref][]byte, in inherited) (Size, error) {
	if len(in.box) != 4 {
		return Size{}, errors.New("no MediaBox")
	}
	var v [4]float64
	for i, x := range in.box {
		f, ok := resolve(objs, x).(float64)
		if !ok {
			return Size{}, errors.New("MediaBox is not four numbers")
		}
		v[i] = f
	}
	s := Size{Width: math.Abs(v[2] - v[0]), Height: math.Abs(v[3] - v[1])}
	if s.Width == 0 || s.Height == 0 || math.IsInf(s.Width, 0) || math.IsInf(s.Height, 0) {
		return Size{}, errors.New("empty MediaBox")
	}
	if r := ((in.rotate % 360) + 360) % 360; r == 90 || r == 270 {
		s.Width, s.Height = s.Height, s.Width
	}
	return s, nil
}

// The parsed values: a dictionary, an array, a number, a name or a reference.
type (
	ref  int
	name string
)

func dictOf(objs map[ref][]byte, r ref) (map[string]any, error) {
	body, ok := objs[r]
	if !ok {
		return nil, errors.New("not found")
	}
	d, ok := parse(body).(map[string]any)
	if !ok {
		return nil, errors.New("not a dictionary")
	}
	return d, nil
}

// resolve follows one indirect reference to a direct value.
func resolve(objs map[ref][]byte, v any) any {
	if r, ok := v.(ref); ok {
		if body, ok := objs[r]; ok {
			return parse(body)
		}
		return nil
	}
	return v
}

// parse reads the first value of body; strings and anything else it does not
// need come back as nil.
func parse(body []byte) any {
	p := parser{toks: tokens(body)}
	return p.value(0)
}

type parser struct {
	toks []string
	i    int
}

func (p *parser) next() string {
	if p.i >= len(p.toks) {
		return ""
	}
	p.i++
	return p.toks[p.i-1]
}

func (p *parser) value(depth int) any {
	t := p.next()
	if depth > maxDepth {
		return nil
	}
	switch {
	case t == "<<":
		d := map[string]any{}
		for {
			k := p.next()
			if k == ">>" || k == "" {
				return d
			}
			if k[0] != '/' {
				continue
			}
			d[k[1:]] = p.value(depth + 1)
		}
	case t == "[":
		var a []any
		for p.i < len(p.toks) && p.toks[p.i] != "]" {
			a = append(a, p.value(depth+1))
		}
		p.next()
		return a
	case t != "" && t[0] == '/':
		return name(t[1:])
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return nil
	}
	// "n g R" is a reference.
	if p.i+1 < len(p.toks) && p.toks[p.i+1] == "R" && isInt(t) && isInt(p.toks[p.i]) {
		p.i += 2
		return ref(int(f))
	}
	return f
}

func isInt(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil
}

// tokens splits PDF object syntax into delimiters, names and bare words;
// literal and hex strings each become one "()" token.
func tokens(b []byte) []string {
	var out []string
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case isSpace(c):
			i++
		case c == '%':
			for i < len(b) && b[i] != '\n' && b[i] != '\r' {
				i++
			}
		case c == '<' && i+1 < len(b) && b[i+1] == '<', c == '>' && i+1 < len(b) && b[i+1] == '>':
			out = append(out, string(b[i:i+2]))
			i += 2
		case c == '[' || c == ']':
			out = append(out, string(c))
			i++
		case c == '(':
			i = skipString(b, i)
			out = append(out, "()")
		case c == '<':
			for i < len(b) && b[i] != '>' {
				i++
			}
			i++
			out = append(out, "()")
		default:
			j := i + 1
			for j < len(b) && !isSpace(b[j]) && !bytes.ContainsRune([]byte("[]<>()/%"), rune(b[j])) {
				j++
			}
			out = append(out, string(b[i:j]))
			i = j
		}
	}
	return out
}

// skipString returns the index after the literal string that starts at b[i].
func skipString(b []byte, i int) int {
	depth := 0
	for ; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return i
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == 0
}

func atoi(b []byte) int {
	n, _ := strconv.Atoi(string(b))
	return n
}
