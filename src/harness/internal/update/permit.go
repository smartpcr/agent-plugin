package update

import "context"

// PermitKind is the egress kind of every update request.
const PermitKind = "update-check"

// Request is the egress permit of an explicit request: `dsh update`, which the
// user runs by name. An explicit request is made with the sharing off-switch
// set (DH-ADR-27); the automatic check, by contrast, takes its permit from the
// sharing gate. The permit covers one origin and ends with ctx.
type Request struct {
	Origin string
	Ctx    context.Context
}

func (r Request) Kind() string             { return PermitKind }
func (r Request) Destination() string      { return r.Origin }
func (r Request) Context() context.Context { return r.Ctx }
