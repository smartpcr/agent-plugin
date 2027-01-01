package web

import (
	"io"
	"mime/multipart"
	"strings"
	"testing"
	"testing/iotest"
)

// A form's reader knows whether the form was closed, however the body is split
// into reads.
func TestFormReaderSeesTheClosingBoundary(t *testing.T) {
	const file = "--B\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\none\r\n-- two --B-\r\n"
	for name, split := range map[string]func(io.Reader) io.Reader{
		"whole":       func(r io.Reader) io.Reader { return r },
		"byte a read": iotest.OneByteReader,
		"half a read": iotest.HalfReader,
		"EOF at once": iotest.DataErrReader,
	} {
		for body, closed := range map[string]bool{
			file + "--B--\r\n":                  true,
			file + "--B--":                      true,
			file + "--B--\r\nafter the form":    true,
			"--B--\r\n":                         true,
			file + "--B-":                       false,
			file + "--B":                        false,
			file + "--B\r\n":                    false,
			file + "--B\r\nContent-Type: x\r\n": false,
			file + "--B\r\nContent-Type: x/y\r": false,
			file[:len(file)-4]:                  false,
			"":                                  false,
		} {
			f := newFormReader(io.NopCloser(split(strings.NewReader(body))), `multipart/form-data; boundary="B"`)
			mr := multipart.NewReader(f, "B")
			var err error
			for err == nil {
				var p *multipart.Part
				if p, err = mr.NextPart(); err == nil {
					_, err = io.Copy(io.Discard, p)
				}
			}
			if f.unclosed() == closed {
				t.Errorf("%s: the form %q is unclosed: %t (its reading ended with %v)", name, body, f.unclosed(), err)
			}
		}
	}
}

// A form whose header only Go's multipart reader takes is not called closed.
func TestFormReaderWithAnUnreadableBoundary(t *testing.T) {
	f := newFormReader(io.NopCloser(strings.NewReader("--B--\r\n\r\n----\r\n")), "multipart/form-data; x=1; x=2; boundary=B")
	if _, err := io.Copy(io.Discard, f); err != nil || !f.unclosed() {
		t.Errorf("the form is unclosed: %t, %v", f.unclosed(), err)
	}
}
