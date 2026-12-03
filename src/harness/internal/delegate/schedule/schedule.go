// Package schedule is the durable schedule store of C126 (DH-D-JOBS-4,
// DH-D-JOBS-5; docs/harness/areas/jobs-schedule-goal-plan.md §6.2,
// DH-ADR-JOBS-5 to DH-ADR-JOBS-7): two typed tables of the home database
// (schedules and schedule_deliveries), times computed by the pure rules of
// package recur, the latest-only catch-up Resolve(committed, now), and the
// per-occurrence claim whose epoch fences the receipt, so an occurrence is
// recorded once by one process however many share the home.
//
// No function here reads a clock unless it was handed one: now is an argument
// or the Store's injected Now.
package schedule

import (
	"errors"
	"fmt"
	"time"
)

// ID names a schedule.
type ID string

// Status is a schedule's state.
type Status string

// The states. An invalid row is listed with its error, never fired and never
// deleted automatically.
const (
	StatusActive  Status = "active"
	StatusPaused  Status = "paused"
	StatusEnded   Status = "ended"
	StatusInvalid Status = "invalid"
)

// Author says who wrote a schedule's prompt.
type Author string

// The authors.
const (
	AuthorHuman Author = "human"
	AuthorModel Author = "model"
)

// TargetKind is where a delivery goes.
type TargetKind string

// The target kinds: an existing session, one session created at the first
// delivery and reused after, or a new session per delivery.
const (
	TargetSession TargetKind = "session"
	TargetNewOnce TargetKind = "new_once"
	TargetNew     TargetKind = "new"
)

// Target is a schedule's target; Session is set for TargetSession only.
type Target struct {
	Kind    TargetKind `json:"kind"`
	Session string     `json:"session,omitempty"`
}

// SourceTime is the only source a schedule row may carry (DH-ADR-JOBS-12).
const SourceTime = "time"

// RowVersion is the row layout this build reads and writes; a newer one is
// invalid.
const RowVersion = 1

// Caller is who calls the service: an agent's session, or an owner principal
// when Session is "". Depth is the agent's delegation depth.
type Caller struct {
	Session string
	Owner   string
	Depth   int
}

// IsOwner reports whether c is an owner principal, who sees every schedule.
func (c Caller) IsOwner() bool { return c.Session == "" }

// creator is the row's creator column for c.
func (c Caller) creator() string {
	if c.IsOwner() {
		return "owner:" + c.Owner
	}
	return c.Session
}

// Claim is a row's per-occurrence claim; zero when none.
type Claim struct {
	Instance   string
	Epoch      int64
	Occurrence time.Time
}

// Schedule is one row as the service shows it.
type Schedule struct {
	ID             ID
	Version        int
	Title          string
	Prompt         string // "" in List results
	Timing         Timing
	NextAt         time.Time // zero when paused or ended
	Status         Status
	StatusReason   string
	Target         Target
	PendingSession string
	Creator        string
	Author         Author
	Source         string
	ExpireAfter    time.Duration
	Revision       int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
	Claim          Claim
	Attempts       int
	Generation     int
	RetryAt        time.Time
	// Err is why an invalid row did not decode.
	Err string
}

// DeliveryState is a delivery row's state.
type DeliveryState string

// The delivery states.
const (
	DeliveryEnqueued  DeliveryState = "enqueued"
	DeliveryRan       DeliveryState = "ran"
	DeliveryDiscarded DeliveryState = "discarded"
	DeliverySkipped   DeliveryState = "skipped"
	DeliveryFailed    DeliveryState = "failed"
)

// Delivery is one schedule_deliveries row.
type Delivery struct {
	Schedule      ID
	Occurrence    time.Time
	MessageID     string
	TargetSession string
	State         DeliveryState
	Turn          int
	Cause         string
	Missed        int
	LateBy        time.Duration
	DeliveredAt   time.Time
	Prompt        string
}

// Config is schedule.Config of §6.2 (UP-CFG-dsh-schedule); the caps are the
// owner's M4-C-10 answer for S30, which kept these defaults.
type Config struct {
	Fire                   bool            `json:"fire,omitempty"`
	WakeCap                time.Duration   `json:"wakeCap,omitempty"`
	DeliveryHistoryDays    int             `json:"deliveryHistoryDays,omitempty"`
	DeliveryHistoryRecords int             `json:"deliveryHistoryRecords,omitempty"`
	NewSessionInterval     time.Duration   `json:"newSessionInterval,omitempty"`
	MaxConcurrentNewSess   int             `json:"maxConcurrentNewSessions,omitempty"`
	MaxActive              int             `json:"maxActive,omitempty"`
	MaxPerSession          int             `json:"maxPerSession,omitempty"`
	MaxPromptBytes         int             `json:"maxPromptBytes,omitempty"`
	RetryBackoff           []time.Duration `json:"retryBackoff,omitempty"`
	MaxDeliveryAttempts    int             `json:"maxDeliveryAttempts,omitempty"`
}

// WithDefaults is c with each zero field set to DefaultConfig's.
func (c Config) WithDefaults() Config {
	d := DefaultConfig()
	pick := func(v *int, def int) {
		if *v == 0 {
			*v = def
		}
	}
	pickD := func(v *time.Duration, def time.Duration) {
		if *v == 0 {
			*v = def
		}
	}
	pickD(&c.WakeCap, d.WakeCap)
	pickD(&c.NewSessionInterval, d.NewSessionInterval)
	pick(&c.DeliveryHistoryDays, d.DeliveryHistoryDays)
	pick(&c.DeliveryHistoryRecords, d.DeliveryHistoryRecords)
	pick(&c.MaxConcurrentNewSess, d.MaxConcurrentNewSess)
	pick(&c.MaxActive, d.MaxActive)
	pick(&c.MaxPerSession, d.MaxPerSession)
	pick(&c.MaxPromptBytes, d.MaxPromptBytes)
	pick(&c.MaxDeliveryAttempts, d.MaxDeliveryAttempts)
	if len(c.RetryBackoff) == 0 {
		c.RetryBackoff = d.RetryBackoff
	}
	return c
}

// MinInterval is the floor between two firings of one schedule.
const MinInterval = 60 * time.Second

// MaxTitle is the longest title, in characters.
const MaxTitle = 120

// DefaultConfig is the defaults of §6.2.
func DefaultConfig() Config {
	return Config{
		WakeCap:                30 * time.Second,
		DeliveryHistoryDays:    30,
		DeliveryHistoryRecords: 200,
		NewSessionInterval:     60 * time.Second,
		MaxConcurrentNewSess:   4,
		MaxActive:              500,
		MaxPerSession:          20,
		MaxPromptBytes:         16384,
		RetryBackoff:           []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour},
		MaxDeliveryAttempts:    5,
	}
}

// Validate refuses a config outside its stated bounds; a zero field takes
// its default (a jobs.schedule layer may set only some fields).
func (c Config) Validate() error {
	c = c.WithDefaults()
	switch {
	case c.WakeCap < time.Second || c.WakeCap > 5*time.Minute:
		return Errorf(CodeInvalid, "wakeCap %s is outside 1s to 5m", c.WakeCap)
	case c.NewSessionInterval < MinInterval || c.NewSessionInterval > 7*24*time.Hour:
		return Errorf(CodeInvalid, "newSessionInterval %s is outside 60s to one week", c.NewSessionInterval)
	case c.DeliveryHistoryDays < 1 || c.DeliveryHistoryRecords < 1:
		return Errorf(CodeInvalid, "delivery history bounds must be positive")
	case c.MaxActive < 1 || c.MaxPerSession < 1 || c.MaxPromptBytes < 1 || c.MaxConcurrentNewSess < 1:
		return Errorf(CodeInvalid, "caps must be positive")
	case len(c.RetryBackoff) == 0 || c.MaxDeliveryAttempts < 1:
		return Errorf(CodeInvalid, "retryBackoff and maxDeliveryAttempts must be set")
	}
	return nil
}

// Code classifies a schedule error.
type Code string

// The error codes.
const (
	CodeInvalid     Code = "schedule/invalid"
	CodeNotFound    Code = "schedule/not-found"
	CodeConflict    Code = "schedule/conflict"
	CodeCap         Code = "schedule/cap"
	CodeClaimed     Code = "schedule/claimed"
	CodeStaleClaim  Code = "schedule/stale-claim"
	CodeNotDue      Code = "schedule/not-due"
	CodeUnavailable Code = "schedule/unavailable"
	CodeDelegated   Code = "schedule/delegated"
	// CodeThrottled: a claim that would create a session is over
	// newSessionInterval or maxConcurrentNewSessions; the row stays due.
	CodeThrottled Code = "schedule/throttled"
	// CodeTargetMissing, CodeTargetArchived and CodeTargetHeld are what a
	// Deliverer reports of the target session: it does not exist, it was
	// deleted, or another live process holds its lease.
	CodeTargetMissing  Code = "schedule/target-missing"
	CodeTargetArchived Code = "schedule/target-archived"
	CodeTargetHeld     Code = "schedule/target-held"
)

// Error is a schedule error with its code.
type Error struct {
	Code Code
	Msg  string
	Err  error
}

func (e *Error) Error() string {
	if e.Msg == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Msg
}

func (e *Error) Unwrap() error { return e.Err }

// Is matches an *Error of the same code.
func (e *Error) Is(target error) bool {
	var t *Error
	return errors.As(target, &t) && t.Code == e.Code
}

// Errorf is an *Error with a formatted message.
func Errorf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// The sentinels, for errors.Is.
var (
	ErrInvalid     = &Error{Code: CodeInvalid}
	ErrNotFound    = &Error{Code: CodeNotFound}
	ErrConflict    = &Error{Code: CodeConflict}
	ErrCap         = &Error{Code: CodeCap}
	ErrClaimed     = &Error{Code: CodeClaimed}
	ErrStaleClaim  = &Error{Code: CodeStaleClaim}
	ErrNotDue      = &Error{Code: CodeNotDue}
	ErrUnavailable = &Error{Code: CodeUnavailable}
	ErrDelegated   = &Error{Code: CodeDelegated}
	ErrThrottled   = &Error{Code: CodeThrottled}

	ErrTargetMissing  = &Error{Code: CodeTargetMissing}
	ErrTargetArchived = &Error{Code: CodeTargetArchived}
	ErrTargetHeld     = &Error{Code: CodeTargetHeld}
)
