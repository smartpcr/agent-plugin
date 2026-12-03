package soffice

import (
	"net/url"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFileURLEncodesReservedCharacters(t *testing.T) {
	cases := map[string]string{
		"/home/u/a #b %41 c?d": "file:///home/u/a%20%23b%20%2541%20c%3Fd",
		"/srv/office/slot-0":   "file:///srv/office/slot-0",
	}
	if runtime.GOOS == "windows" {
		cases = map[string]string{
			`C:\Users\u\a #b %41 c`:  "file:///C:/Users/u/a%20%23b%20%2541%20c",
			`\\host\share\office\#1`: "file://host/share/office/%231",
		}
	}
	for dir, want := range cases {
		got := fileURL(dir)
		if got != want {
			t.Errorf("fileURL(%q) = %q, want %q", dir, got, want)
		}
		u, err := url.Parse(got)
		if err != nil || u.Fragment != "" || u.RawQuery != "" {
			t.Errorf("fileURL(%q) = %q does not parse back as one path: %v", dir, got, err)
		}
		back := u.Path
		if u.Host != "" {
			back = "//" + u.Host + back
		} else if runtime.GOOS == "windows" {
			back = back[1:]
		}
		if filepath.FromSlash(back) != dir {
			t.Errorf("fileURL(%q) decodes to %q", dir, back)
		}
	}
}
