// Package clock is DH-D-CONTEXT-3 (component C101, context-compaction-skill.md
// §6.2 and DH-ADR-CONTEXT-11): the model knows the time.
//
// The Contributor adds one reading to a step: the time in whole seconds, the
// elapsed time since the previous reading and one zone. The zone is the one the
// carrier supplied on the step's user messages (agent.ClientRecord), else the
// user's setting (Config.TimeZone). When the messages carry different zones, or
// no zone is known, the reading says so and tells the model to ask; the host
// process's zone is never used. A reading is added when none is on the current
// surface, when the zone changed, or when Config.RefreshInterval has passed: the
// contributor's state is the latest reading on the surface, so it does not grow
// with history, and a reading compaction shadowed is entered again. The sampled
// instant is in the message source, so a replay calls no clock.
//
// The terminal location (DH-D-CONTEXT-11, the tmux contributor) is not part of
// this package and stays off by default (owner answer, M4-C-10).
package clock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
)

// Producer names this contributor on its messages.
const Producer = "context.clock"

// The zone policies of a reading.
const (
	// PolicyClient is a zone the carrier supplied on the step's messages.
	PolicyClient = "client"
	// PolicySetting is the user's configured zone.
	PolicySetting = "setting"
	// PolicyMixed is a turn whose messages carry different zones.
	PolicyMixed = "mixed"
	// PolicyUnavailable is a turn with no known zone.
	PolicyUnavailable = "unavailable"
)

// Config is clock.Config (UP-CFG-dsh-time-context).
type Config struct {
	// TimeZone is the user's IANA zone setting, "" for none.
	TimeZone string `json:"timeZone,omitempty"`
	// RefreshInterval is how long a reading stays current; 0 adds one at every
	// step.
	RefreshInterval time.Duration `json:"refreshInterval,omitempty"`
	// MaxZonesPerTurn bounds the zones a mixed reading names.
	MaxZonesPerTurn int `json:"maxZonesPerTurn,omitempty"`
}

// Default is the configuration with its defaults.
func Default() Config { return Config{RefreshInterval: 10 * time.Minute, MaxZonesPerTurn: 4} }

// Validate refuses a negative interval, a zone bound below one and a setting
// that is not an IANA zone.
func (c Config) Validate() error {
	if c.RefreshInterval < 0 {
		return fmt.Errorf("clock: refreshInterval %s is negative", c.RefreshInterval)
	}
	if c.MaxZonesPerTurn < 1 {
		return fmt.Errorf("clock: maxZonesPerTurn %d is below 1", c.MaxZonesPerTurn)
	}
	if c.TimeZone != "" {
		if _, r := caltime.LoadZone(c.TimeZone); r != caltime.OK {
			return fmt.Errorf("clock: timeZone %q: %s", c.TimeZone, r)
		}
	}
	return nil
}

// NowKey is the injected clock of the context.clock component: a test or a
// replay host provides a fixed one; when none is provided it is time.Now.
var NowKey = cordis.NewServiceKey[func() time.Time]("context.clock.now")

// Reading is the source data of a clock message.
type Reading struct {
	// At is the sampled instant, RFC 3339 in UTC, whole seconds.
	At string `json:"at"`
	// Zone is the one zone of a client or setting reading.
	Zone string `json:"zone,omitempty"`
	// Zones are the different zones of a mixed reading, in order of arrival.
	Zones  []string `json:"zones,omitempty"`
	Policy string   `json:"policy"`
	// ElapsedMs is the time since the previous reading on the surface.
	ElapsedMs int64 `json:"elapsedMs,omitempty"`
}

// Contributor is the clock's request contributor; it is optional.
type Contributor struct {
	Config Config
	// Now is the injected clock. Required.
	Now func() time.Time
}

// Name is request.KindClock.
func (Contributor) Name() string { return request.KindClock }

// Required is false: a failed reading is skipped for the step.
func (Contributor) Required() bool { return false }

// Contribute adds a reading when Observe says one is due.
func (c Contributor) Contribute(_ context.Context, in request.Input) (request.Output, error) {
	if c.Now == nil {
		return request.Output{}, errors.New("clock: no clock is injected")
	}
	visible, err := in.Visible.Messages()
	if err != nil {
		return request.Output{}, err
	}
	m, ok, err := Observe(c.Config, c.Now(), in.Claimed, visible)
	if err != nil || !ok {
		return request.Output{}, err
	}
	return request.Output{Messages: []vocab.Message{m}}, nil
}

// Observe is the reading for a step at now whose claimed batch is claimed,
// given the current surface visible; false when the latest visible reading is
// still current. It is pure.
func Observe(c Config, now time.Time, claimed, visible []vocab.Message) (vocab.Message, bool, error) {
	now = now.UTC().Truncate(time.Second)
	last, seen := Latest(visible)
	r := zoneOf(c, claimed, last, seen)
	r.At = now.Format(time.RFC3339)
	if seen {
		if at, err := time.Parse(time.RFC3339, last.At); err == nil {
			r.ElapsedMs = now.Sub(at).Milliseconds()
			same := last.Policy == r.Policy && last.Zone == r.Zone && slices.Equal(last.Zones, r.Zones)
			if same && c.RefreshInterval > 0 && now.Sub(at) < c.RefreshInterval {
				return vocab.Message{}, false, nil
			}
		}
	}
	m, err := request.Message(request.KindClock, Producer, render(r, now), r)
	return m, err == nil, err
}

// Latest is the latest clock reading of msgs; false when there is none.
func Latest(msgs []vocab.Message) (Reading, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		src, ok := msgs[i].Source()
		if !ok || src.Kind != request.KindClock {
			continue
		}
		var r Reading
		if json.Unmarshal(src.Data, &r) == nil && r.At != "" {
			return r, true
		}
	}
	return Reading{}, false
}

// zoneOf is the zone part of the reading. The zones come from the claimed user
// messages; a step that claimed none (a later step of a turn) keeps the last
// reading's zone.
func zoneOf(c Config, claimed []vocab.Message, last Reading, seen bool) Reading {
	var zones []string
	users := 0
	for _, m := range claimed {
		src, ok := m.Source()
		if !ok || src.Kind != "user" {
			continue
		}
		users++
		var d struct {
			Client struct {
				TimeZone string `json:"timeZone"`
			} `json:"client"`
		}
		if len(src.Data) == 0 || json.Unmarshal(src.Data, &d) != nil {
			continue
		}
		z := d.Client.TimeZone
		if _, r := caltime.LoadZone(z); r == caltime.OK && !slices.Contains(zones, z) {
			zones = append(zones, z)
		}
	}
	switch {
	case users == 0 && seen:
		return Reading{Zone: last.Zone, Zones: slices.Clone(last.Zones), Policy: last.Policy}
	case len(zones) == 1:
		return Reading{Zone: zones[0], Policy: PolicyClient}
	case len(zones) > 1:
		if n := max(c.MaxZonesPerTurn, 1); len(zones) > n {
			zones = zones[:n]
		}
		return Reading{Zones: zones, Policy: PolicyMixed}
	case c.TimeZone != "":
		return Reading{Zone: c.TimeZone, Policy: PolicySetting}
	}
	return Reading{Policy: PolicyUnavailable}
}

// render is the text of reading r taken at now.
func render(r Reading, now time.Time) string {
	var b strings.Builder
	switch r.Policy {
	case PolicyClient, PolicySetting:
		loc, _ := caltime.LoadZone(r.Zone)
		if loc == nil {
			loc = time.UTC
		}
		fmt.Fprintf(&b, "The current time is %s (%s).", now.In(loc).Format("Monday 2006-01-02 15:04:05 MST, UTC-07:00"), r.Zone)
	case PolicyMixed:
		fmt.Fprintf(&b, "The current time is %s. The user's messages name different time zones (%s): ask the user which one applies before reading a local time.", now.Format(time.RFC3339), strings.Join(r.Zones, ", "))
	default:
		fmt.Fprintf(&b, "The current time is %s. The user's time zone is unknown: ask the user before reading a local time.", now.Format(time.RFC3339))
	}
	if r.ElapsedMs > 0 {
		fmt.Fprintf(&b, " %s have passed since the previous reading.", time.Duration(r.ElapsedMs)*time.Millisecond)
	}
	return b.String()
}
