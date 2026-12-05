package subprocess

import (
	"net"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Trust is the mark recorded for every tree from its launch plan (step 19.4.4):
// a tree started with sandbox.Trusted is Trusted; every other plan, confined or
// not, makes an Untrusted tree. A process in no tree of the host is Outside.
type Trust string

// The trust marks.
const (
	Trusted   Trust = "trusted"
	Untrusted Trust = "untrusted"
	Outside   Trust = "outside"
)

func trustOf(l sandbox.Launch) Trust {
	if l.IsTrusted() {
		return Trusted
	}
	return Untrusted
}

// Trust is the mark of p's tree; Outside for a detached launch, which belongs to
// no tree.
func (p *Process) Trust() Trust {
	if p.detached {
		return Outside
	}
	return p.trust
}

// Tree is PeerTree's answer: which tree the process behind a connection is in.
type Tree struct {
	// Trust is the tree's mark, or Outside when the process is in no tree the
	// registry holds.
	Trust Trust
	// Exact is true when the answer comes from exact membership (job object,
	// control group). On the process-group rung it is best effort: a member can
	// leave its group, so an Untrusted process may be answered Outside.
	Exact bool
	// Peer is the pid of the process behind the connection.
	Peer int
	// Root is the direct child of the tree it is in; 0 when Outside.
	Root int
	// Owner is that tree's owner kind; "" when Outside.
	Owner OwnerKind
}

// PeersNamed reports whether this system can name the process behind a local
// connection (a Unix socket's peer, a loopback TCP connection's owner); where it
// cannot, PeerTree always fails with subprocess/peer-unknown.
func PeersNamed() bool { return peersNamed }

// peerPid names the process behind a local connection: the peer credentials of
// a Unix socket, the owner of the other end of a loopback TCP connection. It is
// per system (peer_*.go); the trust tests replace it with a fake lookup.
var peerPid = connPeerPid

// started holds every tree Start created in this OS process, whichever owner
// started it, until the tree is gone (tracked drops it then). The peer rule
// answers from it: a registry holds only the trees its owner added, and a tree
// nobody added must still be known for what it is, or a command started for the
// model would be served at the host's endpoints as an Outside process.
var started struct {
	sync.Mutex
	procs []*Process
}

// track adds p to the trees started in this process; a detached launch belongs
// to no tree and is not tracked.
func track(p *Process) {
	if p.detached {
		return
	}
	started.Lock()
	started.procs = append(started.procs, p)
	started.Unlock()
}

// tracked returns the started trees that are not gone, dropping the gone ones.
func tracked() []*Process {
	started.Lock()
	defer started.Unlock()
	live := started.procs[:0]
	for _, p := range started.procs {
		if !p.gone() {
			live = append(live, p)
		}
	}
	clear(started.procs[len(live):])
	started.procs = live
	return slices.Clone(live)
}

// PeerTree answers whether the local process behind c is in an Untrusted or a
// Trusted tree of this registry or of those Start created in this OS process,
// or Outside (DH-D-EXEC-2; A18 refuses a process started for the model at the
// control endpoint). Membership is the job's on
// Windows and the control group's on Linux, which is exact, and the process
// group's and parent chain's on the process-group rung, which is best effort.
// It fails with subprocess/peer-unknown when the peer cannot be named on this
// system or for this kind of connection.
func (r *Registry) PeerTree(c net.Conn) (Tree, error) {
	pid, err := peerPid(c)
	if err != nil {
		return Tree{}, herr.Wrap(ReasonPeerUnknown, err, "name the process behind the connection")
	}
	return r.treeOf(pid), nil
}

// treeOf finds the tree pid is in: a registered one, else one Start created in
// this process (started).
func (r *Registry) treeOf(pid int) Tree {
	exact := true
	trees := r.Live()
	for _, p := range tracked() {
		if !slices.Contains(trees, p) {
			trees = append(trees, p)
		}
	}
	for _, p := range trees {
		in := false
		_ = p.withOwner(func(o treeOwner) error { in = o.member(pid); return nil })
		if in {
			return Tree{Trust: p.Trust(), Exact: p.report.Exact, Peer: pid, Root: p.Pid(), Owner: p.report.Kind}
		}
		exact = exact && p.report.Exact
	}
	return Tree{Trust: Outside, Exact: exact, Peer: pid}
}

// controlSockets are the host's control-socket paths, which no child environment
// may hold (DH-ADR-EXEC-8). Slot 0 is SetControlSocket's; every other slot is one
// ProtectControlSocket registration, so each host keeps its own path protected
// until it releases it.
var controlSockets = struct {
	sync.Mutex
	seq   int
	paths map[int]string
}{paths: map[int]string{}}

// SetControlSocket records the host's control-socket path; from then on Start
// refuses a Spec whose environment holds it in any value, so no child is ever
// given the way to the host's control endpoint. An empty path clears it; paths
// registered with ProtectControlSocket are not touched.
func SetControlSocket(path string) {
	controlSockets.Lock()
	defer controlSockets.Unlock()
	if path == "" {
		delete(controlSockets.paths, 0)
		return
	}
	controlSockets.paths[0] = path
}

// ProtectControlSocket adds path to the protected control-socket paths until the
// returned release is called; releasing removes this registration only, so other
// hosts' paths stay protected. Release is idempotent.
func ProtectControlSocket(path string) (release func()) {
	if path == "" {
		return func() {}
	}
	controlSockets.Lock()
	controlSockets.seq++
	id := controlSockets.seq
	controlSockets.paths[id] = path
	controlSockets.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			controlSockets.Lock()
			delete(controlSockets.paths, id)
			controlSockets.Unlock()
		})
	}
}

// checkControlSocket refuses an environment that holds a control-socket path.
func checkControlSocket(env Env) error {
	controlSockets.Lock()
	paths := make([]string, 0, len(controlSockets.paths))
	for _, p := range controlSockets.paths {
		paths = append(paths, p)
	}
	controlSockets.Unlock()
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		for _, p := range paths {
			if strings.Contains(value, p) {
				return herr.Newf(ReasonBadArgument, "the child environment's %s holds the host's control-socket path; no child is given it", name)
			}
		}
	}
	return nil
}
