//go:build scenario

package scenarios

import (
	"net/url"
	"slices"
	"testing"
)

// DH-E-VIEW-4 counts every request to the upload endpoint from before the host
// starts, and the turns' model requests never as uploads.
func TestView4UploadingSeparatesUploadsFromTurns(t *testing.T) {
	const turn, upload = "https://vendor.test/chat/completions {\"text\":\"https://vendor.test/v1/logs\"}\n", "POST https://vendor.test/v1/logs/ {}\n"
	const elsewhere = "https://model.test/v1/logs {}\n"
	endpoint, err := url.Parse("https://vendor.test/v1/logs")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, capture string
		models        []string
		want          []string
	}{
		{"nothing", "", []string{"model.test"}, nil},
		{"another host", elsewhere, []string{"model.test"}, nil},
		{"an upload between turns", elsewhere + upload + elsewhere, []string{"model.test"}, []string{"https://vendor.test/v1/logs/"}},
		{"another path of the endpoint's host", turn, []string{"model.test"}, []string{"https://vendor.test/chat/completions"}},
		{"a turn on a shared host", turn, []string{"vendor.test"}, nil},
		{"an upload on a shared host", turn + upload, []string{"vendor.test"}, []string{"https://vendor.test/v1/logs/"}},
	} {
		if got := view4Uploading(c.capture, endpoint, c.models); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
