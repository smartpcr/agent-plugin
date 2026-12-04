package remoteimage

import (
	"context"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/httpfetch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// Timeout bounds one image fetch.
const Timeout = 20 * time.Second

// Egress is the production Fetch, held to web_fetch's rules: the address must
// pass guard.CheckURL; its origin must hold a web-fetch permit (only an origin
// the operator opted in gets one, httpfetch.GatePermits), asked before a name
// is resolved; the host must resolve to addresses pol allows (production passes
// the zero Policy: public addresses only); and egress's client sends it under
// the permit with pol's dial guard, following no redirect, with no cookie and
// no referrer.
func Egress(e *egress.Service, permits httpfetch.Permits, resolver *net.Resolver, pol guard.Policy) Fetch {
	return func(ctx context.Context, addr string, limit int64) (int, []byte, error) {
		u, err := guard.CheckURL(addr)
		if err != nil {
			return 0, nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, Timeout)
		defer cancel()
		permit, release, err := permits(ctx, httpfetch.Origin(u))
		if err != nil {
			return 0, nil, err
		}
		defer release()
		if err := pol.CheckHost(ctx, resolver, u); err != nil {
			return 0, nil, err
		}
		client, err := e.Client(httpfetch.PermitKind, permit, egress.Options{Label: "remoteimage", Guard: pol.Guard(), Owner: ctx})
		if err != nil {
			return 0, nil, err
		}
		defer e.Release(client)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Accept", "image/png,image/jpeg,image/gif,image/webp")
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
		return resp.StatusCode, body, err
	}
}
