package web

import (
	"io"
	"mime/multipart"
	"strings"
	"testing"
	"testing/iotest"
)

var formSplits = map[string]func(io.Reader) io.Reader{
	"whole":       func(r io.Reader) io.Reader { return r },
	"byte a read": iotest.OneByteReader,
	"half a read": iotest.HalfReader,
	"EOF at once": iotest.DataErrReader,
}

// Once strict, the multipart reader ends with a plain io.EOF for a closed form
// only, however the body is split into reads, whatever its parts hold and whether
// its first part was read before.
func TestFormReaderEndsWithTheForm(t *testing.T) {
	const part = "--B\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n"
	const file = part + "one\r\n-- two --B-\r\n"
	lf := strings.ReplaceAll(file, "\r\n", "\n")
	for body, closed := range map[string]bool{
		file + "--B--\r\n":                     true,
		file + "--B--":                         true,
		file + "--B-- \t\r\n":                  true,
		file + "--B-- \t":                      true,
		file + "--B--\r\nafter the form":       true,
		"--B--\r\n":                            true,
		"--B--":                                true,
		lf + "--B--\n":                         true,
		lf + "--B--":                           true,
		part + "a\n--B--\nb\r\n--B--\r\n":      true,
		strings.Repeat(file, 1000) + "--B--":   true,
		file + "--B--\r":                       false,
		file + "--B-":                          false,
		file + "--B":                           false,
		file + "--B\r\n":                       false,
		file + "--B\r\nContent-Type: x\r\n":    false,
		file + "--B\r\nContent-Type: x/y\r":    false,
		file[:len(file)-4]:                     false,
		"":                                     false,
		lf + "--B\n":                           false,
		part + "a\n--B--\n":                    false,
		part + "a\n--B--\nb\r\n--B\r\n":        false,
		part + "a\n--B--x\r\n--B\r\n":          false,
		part + "a\r\n--B--x\r\n--B\r\n":        false,
		part + "a\r\n --B--\r\n--B\r\n":        false,
		strings.Repeat(file, 1000) + "--B\r\n": false,
	} {
		for name, split := range formSplits {
			for _, late := range []bool{false, true} {
				if late && !strings.Contains(body, "form-data") {
					continue
				}
				f := newFormReader(io.NopCloser(split(strings.NewReader(body))))
				mr := multipart.NewReader(f, "B")
				var err, read error
				next := func() {
					var p *multipart.Part
					if p, err = mr.NextPart(); err == nil {
						_, read = io.Copy(io.Discard, p)
					}
				}
				if late {
					next()
				}
				inTime := f.demand()
				for err == nil && read == nil {
					next()
				}
				if got := inTime && err == io.EOF; got != closed {
					t.Errorf("%s, first part read before %t: the form that ends with %q is closed: %t (%t, %v, %v)",
						name, late, body[max(0, len(body)-60):], got, inTime, err, read)
				}
			}
		}
	}
}

// A body whose route does not ask for a closed form is passed on as it is, and a
// form that ended by then is known.
func TestFormReaderChangesNothingUnasked(t *testing.T) {
	for name, split := range formSplits {
		const body = "--B\r\nContent-Disposition: form-data\r\n\r\none"
		f := newFormReader(io.NopCloser(split(strings.NewReader(body))))
		if b, err := io.ReadAll(f); string(b) != body || err != nil {
			t.Errorf("%s: the body = %q, %v", name, b, err)
		}
		if _, err := f.Read(make([]byte, 1)); err != io.EOF {
			t.Errorf("%s: after its end the body gives %v", name, err)
		}
		if f.demand() {
			t.Errorf("%s: the ended form is not known", name)
		}
	}
}
