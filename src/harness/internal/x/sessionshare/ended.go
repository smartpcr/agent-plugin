package sessionshare

import (
	"crypto/sha256"
	"net/http"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
)

const (
	// endedFor is how long after its share's end a viewer's browser keeps its
	// cookie, and this process what that cookie was, so that a reload says why it
	// is refused. The cookie admits nobody meanwhile: its browser session is
	// deleted when the share ends and expires at the share's end regardless.
	endedFor = time.Hour
	// maxViewers bounds the viewers remembered; the one that joined first goes first.
	maxViewers = 1024
)

// viewers remembers which share each viewer cookie issued here was for, by the
// cookie's digest, for the refusal of a viewer whose share ended. It is memory
// only and admits nothing.
type viewers struct {
	mu   sync.Mutex
	seen []viewer
}

type viewer struct {
	name   string
	digest [sha256.Size]byte
	share  ID
	until  time.Time
}

// remember notes c, issued to sh's viewer, and lets c outlive sh by endedFor in
// the browser.
func (v *viewers) remember(c *http.Cookie, sh Share) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now, kept := time.Now(), v.seen[:0]
	for _, s := range v.seen {
		if now.Before(s.until.Add(endedFor)) {
			kept = append(kept, s)
		}
	}
	if len(kept) >= maxViewers {
		kept = kept[1:]
	}
	v.seen = append(kept, viewer{name: c.Name, digest: sha256.Sum256([]byte(c.Value)), share: sh.ID, until: sh.Until})
	c.MaxAge += int(endedFor / time.Second)
	c.Expires = c.Expires.Add(endedFor)
}

// explain is the web.SignedOut of the viewers: the message that a share ended, for
// a request with the cookie of a share that is no longer live.
func (v *viewers) explain(reg *Registry) func(*http.Request) (ui.MsgKey, bool) {
	return func(req *http.Request) (ui.MsgKey, bool) {
		for _, c := range req.Cookies() {
			if id, ok := v.shareOf(c); ok {
				select {
				case <-reg.Done(id):
					return msg.ShareEnded, true
				default:
				}
			}
		}
		return "", false
	}
}

func (v *viewers) shareOf(c *http.Cookie) (ID, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	digest := sha256.Sum256([]byte(c.Value))
	for _, s := range v.seen {
		if s.name == c.Name && s.digest == digest {
			return s.share, true
		}
	}
	return "", false
}
