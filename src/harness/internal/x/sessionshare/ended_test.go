package sessionshare

import (
	"net/http"
	"strconv"
	"testing"
	"time"
)

// Only the newest maxViewers cookies are remembered, and none longer than its
// browser keeps it (endedFor past its share's end).
func TestViewersAreBoundedAndForgotten(t *testing.T) {
	var v viewers
	knows := func(value string) bool {
		_, ok := v.shareOf(&http.Cookie{Name: "c", Value: value})
		return ok
	}
	live := Share{ID: "live", Until: time.Now().Add(time.Hour)}
	for i := range maxViewers + 1 {
		v.remember(&http.Cookie{Name: "c", Value: strconv.Itoa(i)}, live)
	}
	if len(v.seen) != maxViewers || knows("0") || !knows("1") || !knows(strconv.Itoa(maxViewers)) {
		t.Errorf("%d remembered, first %v, second %v; want %d, without the first alone", len(v.seen), knows("0"), knows("1"), maxViewers)
	}

	v = viewers{}
	v.remember(&http.Cookie{Name: "c", Value: "old"}, Share{ID: "old", Until: time.Now().Add(-endedFor)})
	v.remember(&http.Cookie{Name: "c", Value: "recent"}, Share{ID: "recent", Until: time.Now().Add(time.Minute - endedFor)})
	v.remember(&http.Cookie{Name: "c", Value: "new"}, live)
	if knows("old") || !knows("recent") || !knows("new") {
		t.Errorf("old %v, recent %v, new %v; want only the old one forgotten", knows("old"), knows("recent"), knows("new"))
	}
}
