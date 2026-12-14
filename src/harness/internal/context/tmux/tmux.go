// Package tmux is DH-D-CONTEXT-11 (component C165, context-compaction-skill.md
// sec. 6.2 and DH-ADR-CONTEXT-11): a command-line session inside tmux can name
// its own pane to the model. It is off by default: no shipped layer mounts
// context.tmux (impl.md sec. 9.1).
//
// On the first step of a turn the Contributor asks a Probe to run one read-only
// tmux command through the shell seam (DH-D-EXEC-8), for the pane the host's
// environment names. An inherited TMUX is not enough: a reading is added only
// when the pane answers, its terminal is the host's own controlling terminal,
// and every field parses. The fields are joined by a separator no tmux name can
// hold (Sep, a control character, which tmux escapes in names), so a hostile
// name cannot forge a field. A reading names session, window, pane and the
// window's layout tree (Shape: the split structure and pane ids, never sizes or
// offsets, derived host-side from tmux's layout string), so a resize alone is
// not a move. A layout that does not parse or whose tree is longer than
// MaxField drops only the tree, not the reading. A reading is added only when
// it differs from the latest
// reading on the current surface: the contributor's state is that one reading,
// so it does not grow with history, and a move of the pane is reported on the
// next turn. A failed or denied probe adds nothing. On Windows the host has no
// controlling terminal to compare (HostFromEnv), so the contributor does
// nothing there.
package tmux

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// Producer names this contributor on its messages.
const Producer = "context.tmux"

// Sep separates the fields of the probe's answer: the ASCII unit separator,
// which tmux never prints inside a name (it escapes control characters).
const Sep = "\x1f"

// MaxField bounds the bytes of one name in a reading, and of its layout tree.
const MaxField = 128

// MaxLayout bounds the bytes of tmux's raw layout string the probe may print;
// it carries sizes and offsets per pane, so it is far longer than its tree.
const MaxLayout = 4096

// Format is the tmux format the probe prints: session, window index, window
// name, pane id, raw layout (reduced to Shape before it is kept) and the pane's
// terminal, separated by Sep.
var Format = strings.Join([]string{"#{session_name}", "#{window_index}", "#{window_name}", "#{pane_id}", "#{window_layout}", "#{pane_tty}"}, Sep)

// Command is the probe's shell text: it reads only the pane TMUX_PANE names.
var Command = `tmux display-message -p -t "$TMUX_PANE" '` + Format + `'`

// DefaultTimeout bounds a probe when the config sets none.
const DefaultTimeout = 5 * time.Second

// Config is tmux.Config (UP-CFG-dsh-tmux-context).
type Config struct {
	// RefreshInterval, when positive, re-states an unchanged location once the
	// latest visible reading is at least that old; 0 never re-states it. A
	// changed location is added on the next turn either way.
	RefreshInterval time.Duration `json:"refreshInterval,omitempty"`
	// Timeout bounds the probe; 0 is DefaultTimeout.
	Timeout time.Duration `json:"timeout,omitempty"`
}

// Validate refuses negative durations.
func (c Config) Validate() error {
	if c.RefreshInterval < 0 || c.Timeout < 0 {
		return fmt.Errorf("tmux: refreshInterval and timeout must not be negative")
	}
	return nil
}

// Host is what the host process knows of its own terminal.
type Host struct {
	// TMUX and Pane are the host's TMUX and TMUX_PANE; without both the
	// contributor does not probe.
	TMUX, Pane string
	// TTY is the host's controlling terminal ("/dev/pts/3"); "" when it has
	// none or it is unknown, and then the contributor does not probe.
	TTY string
}

// Answer is what the probe's command printed and how it ended.
type Answer struct {
	ExitCode int
	Stdout   string
}

// Probe runs command for agent a with env (TMUX and TMUX_PANE) through the
// shell seam. An error is a probe that did not run or was denied.
type Probe interface {
	Probe(ctx context.Context, a agent.Ref, command string, env []string) (Answer, error)
}

// Reading is the source data of a terminal-location message.
type Reading struct {
	Session    string `json:"session"`
	Window     int    `json:"window"`
	WindowName string `json:"windowName,omitempty"`
	Pane       string `json:"pane"`
	// Layout is the window's layout tree (Shape), "" when unknown.
	Layout string `json:"layout,omitempty"`
	// At is when the reading was taken, RFC 3339 in UTC, whole seconds.
	At string `json:"at"`
}

// same reports whether r and o name the same location.
func (r Reading) same(o Reading) bool {
	return r.Session == o.Session && r.Window == o.Window && r.WindowName == o.WindowName && r.Pane == o.Pane && r.Layout == o.Layout
}

// Contributor is the tmux request contributor; it is optional.
type Contributor struct {
	Config Config
	Host   Host
	Probe  Probe
	// Now is the clock of At; nil is time.Now.
	Now func() time.Time
}

// Name is request.KindTmux.
func (Contributor) Name() string { return request.KindTmux }

// Required is false: a failed probe is skipped for the step.
func (Contributor) Required() bool { return false }

// Contribute probes on the first step of a turn and adds a reading when Observe
// says one is due. A probe error is returned, so the pipeline records it as
// context/skipped; no message is added.
func (c Contributor) Contribute(ctx context.Context, in request.Input) (request.Output, error) {
	if in.Step != 1 || c.Probe == nil || c.Host.TMUX == "" || c.Host.Pane == "" || c.Host.TTY == "" {
		return request.Output{}, nil
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	visible, err := in.Visible.Messages()
	if err != nil {
		return request.Output{}, err
	}
	t := now()
	timeout := c.Config.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ans, err := c.Probe.Probe(pctx, in.Agent, Command, []string{"TMUX=" + c.Host.TMUX, "TMUX_PANE=" + c.Host.Pane})
	if err != nil {
		return request.Output{}, fmt.Errorf("tmux: probe: %w", err)
	}
	if ans.ExitCode != 0 {
		// The output is the remote's and may be hostile; only the code is named.
		return request.Output{}, fmt.Errorf("tmux: probe: the command exited %d", ans.ExitCode)
	}
	m, ok, err := Observe(c.Host, ans, t, visible)
	if err == nil && !ok && c.stale(visible, t) {
		m, ok, err = Observe(c.Host, ans, t, nil)
	}
	if err != nil || !ok {
		return request.Output{}, err
	}
	return request.Output{Messages: []vocab.Message{m}}, nil
}

// stale reports a positive RefreshInterval that the latest visible reading has
// reached by now.
func (c Contributor) stale(visible []vocab.Message, now time.Time) bool {
	if c.Config.RefreshInterval <= 0 {
		return false
	}
	last, seen := Latest(visible)
	if !seen {
		return false
	}
	at, err := time.Parse(time.RFC3339, last.At)
	return err == nil && now.Sub(at) >= c.Config.RefreshInterval
}

// Observe is the reading of a probe's answer at now, given the current surface
// visible; false when the answer names no pane of the host's own terminal, or
// the same location as the latest visible reading. It is pure.
func Observe(h Host, ans Answer, now time.Time, visible []vocab.Message) (vocab.Message, bool, error) {
	r, tty, ok := Parse(ans)
	if !ok || h.TTY == "" || tty != h.TTY || (h.Pane != "" && r.Pane != h.Pane) {
		return vocab.Message{}, false, nil
	}
	if last, seen := Latest(visible); seen && last.same(r) {
		return vocab.Message{}, false, nil
	}
	r.At = now.UTC().Truncate(time.Second).Format(time.RFC3339)
	m, err := request.Message(request.KindTmux, Producer, Render(r), r)
	return m, err == nil, err
}

// Parse reads a probe's answer: one line of exactly six Sep-separated fields
// from a command that exited 0, the window an index and the pane an id like %3.
// Anything else is no reading. The raw layout is never kept: it is reduced to
// its Shape, and one that is too long or does not parse leaves Layout "".
func Parse(ans Answer) (r Reading, tty string, ok bool) {
	if ans.ExitCode != 0 {
		return Reading{}, "", false
	}
	line := strings.TrimSuffix(strings.TrimSuffix(ans.Stdout, "\n"), "\r")
	f := strings.Split(line, Sep)
	if len(f) != 6 {
		return Reading{}, "", false
	}
	for i, s := range f {
		if i != 4 && !clean(s) {
			return Reading{}, "", false
		}
	}
	win, err := strconv.Atoi(f[1])
	if err != nil || win < 0 || !paneID(f[3]) || f[0] == "" || f[5] == "" {
		return Reading{}, "", false
	}
	layout, _ := Shape(f[4])
	return Reading{Session: f[0], Window: win, WindowName: f[2], Pane: f[3], Layout: layout}, f[5], true
}

// Shape is the layout tree of tmux's layout string raw
// ("b25d,238x58,0,0{119x58,0,0,1,118x58,120,0,2}" is "{%1,%2}"): the split
// structure, { } side by side and [ ] stacked, with each pane's id, and no
// checksum, sizes or offsets. false when raw is longer than MaxLayout, does not
// parse, or its tree is longer than MaxField.
func Shape(raw string) (string, bool) {
	if raw == "" || len(raw) > MaxLayout {
		return "", false
	}
	sum, rest, ok := strings.Cut(raw, ",")
	if !ok || len(sum) != 4 || strings.Trim(sum, "0123456789abcdef") != "" {
		return "", false
	}
	p := layoutParser{s: rest}
	var b strings.Builder
	if !p.cell(&b) || p.i != len(p.s) || b.Len() > MaxField {
		return "", false
	}
	return b.String(), true
}

// layoutParser reads the cells of a tmux layout string after its checksum.
type layoutParser struct {
	s string
	i int
}

// cell reads "WxH,X,Y" followed by ",ID" (a pane) or a "{...}"/"[...]" split of
// cells, and writes its tree to b.
func (p *layoutParser) cell(b *strings.Builder) bool {
	// W x H , X , Y: read and dropped.
	for _, sep := range []byte{'x', ',', ','} {
		if _, ok := p.num(); !ok || !p.eat(sep) {
			return false
		}
	}
	if _, ok := p.num(); !ok {
		return false
	}
	if p.i >= len(p.s) {
		return false
	}
	switch open := p.s[p.i]; open {
	case ',':
		p.i++
		id, ok := p.num()
		if !ok {
			return false
		}
		b.WriteString("%" + id)
		return true
	case '{', '[':
		closer := byte('}')
		if open == '[' {
			closer = ']'
		}
		p.i++
		b.WriteByte(open)
		for n := 0; ; n++ {
			if n > 0 {
				b.WriteByte(',')
			}
			if !p.cell(b) {
				return false
			}
			if p.eat(closer) {
				b.WriteByte(closer)
				return true
			}
			if !p.eat(',') {
				return false
			}
		}
	}
	return false
}

// num reads a decimal that fits 32 bits.
func (p *layoutParser) num() (string, bool) {
	j := p.i
	for j < len(p.s) && p.s[j] >= '0' && p.s[j] <= '9' {
		j++
	}
	n := p.s[p.i:j]
	if _, err := strconv.ParseUint(n, 10, 32); err != nil {
		return "", false
	}
	p.i = j
	return n, true
}

// eat consumes c when it is next.
func (p *layoutParser) eat(c byte) bool {
	if p.i < len(p.s) && p.s[p.i] == c {
		p.i++
		return true
	}
	return false
}

// clean reports a field that is UTF-8, holds no control character and is at
// most MaxField bytes.
func clean(s string) bool {
	if len(s) > MaxField || !utf8.ValidString(s) {
		return false
	}
	return strings.IndexFunc(s, unicode.IsControl) < 0
}

// paneID is tmux's pane id: % and a number.
func paneID(s string) bool {
	n, ok := strings.CutPrefix(s, "%")
	if !ok || n == "" {
		return false
	}
	_, err := strconv.ParseUint(n, 10, 32)
	return err == nil
}

// Render is the text of reading r.
func Render(r Reading) string {
	s := fmt.Sprintf("terminal: tmux pane %s (session %s, window %d", r.Pane, strconv.Quote(r.Session), r.Window)
	if r.WindowName != "" {
		s += " " + strconv.Quote(r.WindowName)
	}
	s += ")"
	if r.Layout != "" {
		s += ", layout " + strconv.Quote(r.Layout)
	}
	return s + "."
}

// Latest is the latest tmux reading of msgs; false when there is none.
func Latest(msgs []vocab.Message) (Reading, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		src, ok := msgs[i].Source()
		if !ok || src.Kind != request.KindTmux {
			continue
		}
		var r Reading
		if json.Unmarshal(src.Data, &r) == nil && r.Pane != "" {
			return r, true
		}
	}
	return Reading{}, false
}
