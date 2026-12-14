package builtin

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments/quarantine"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/policy"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
)

// The storage items of K16 (DSH-M2-GAPS architecture.md sec. 3.2.7): no shipped
// profile mounts any (each has an optional.yml row); a layer inserts them, as
// the DH-E-STORAGE-6 seed does.
const (
	// AttachmentsName is the attachment store over the home's blobs/
	// (storage/attachments), provided under attachments.Key.
	AttachmentsName = "storage.attachments"
	// SpillName is the spill store over the home's spill/ (storage/spill/local),
	// provided under spill.Key.
	SpillName = "storage.spill"
	// SpillPolicyName is the pipeline's spill seat (storage/spill/policy) over
	// the store storage.spill provides.
	SpillPolicyName = policy.SeatID
)

// SpillConfig configures storage.spill; an unset field is its default
// (spill/local.DefaultConfig).
type SpillConfig struct {
	// MaxAgeHours is how long a file is kept, in hours, even while cited; 0
	// keeps it while it is referenced. storage.retention enforces it unless
	// its own spillMaxAgeHours is set.
	MaxAgeHours *int `json:"maxAgeHours,omitempty"`
	// MaxSaveBytes bounds every file.
	MaxSaveBytes int64 `json:"maxSaveBytes,omitempty"`
}

func (c SpillConfig) local() spilllocal.Config {
	cfg := spilllocal.DefaultConfig
	if c.MaxAgeHours != nil {
		cfg.MaxAge = time.Duration(*c.MaxAgeHours) * time.Hour
	}
	if c.MaxSaveBytes > 0 {
		cfg.MaxSaveBytes = c.MaxSaveBytes
	}
	return cfg
}

// spillStore is storage.spill: the launch's home (home.Key) is required; its
// spill/ must be private, or the store refuses with spill/not-private and only
// it and the items injecting it fail (home.Check leaves spill/ to it). The
// session store, when one is mounted, gives forks read access to their
// source's files and keeps the files another session cites.
var spillStore = cordis.Define(SpillName, func(ctx *cordis.Context, cfg SpillConfig) error {
	layout, ok := home.Key.Lookup(ctx)
	if !ok {
		return fmt.Errorf("%s is mounted without the launch's home (%s)", SpillName, home.Key.Name())
	}
	var opts []spilllocal.Option
	if st, ok := session.StoreKey.Lookup(ctx); ok {
		opts = append(opts, spilllocal.WithLineage(spilllocal.ForkLineage(st)))
		if c, ok := st.(spilllocal.Citer); ok {
			opts = append(opts, spilllocal.WithCiter(c))
		}
	}
	s, err := spilllocal.New(layout, cfg.local(), opts...)
	if err != nil {
		return err
	}
	_, err = spill.Key.Provide(ctx, spill.Store(s))
	return err
})

// SpillSeatConfig is the JSON part of policy.Config; a zero field is its
// default.
type SpillSeatConfig struct {
	MaxInlineTokens    int    `json:"maxInlineTokens,omitempty"`
	ImageTokenFallback int    `json:"imageTokenFallback,omitempty"`
	ReadTool           string `json:"readTool,omitempty"`
}

// spillPolicy is storage.spill.policy: it fills the tool pipeline's spill seat
// with the store storage.spill provides, so a result over the inline budget is
// saved and cited rather than sent whole.
var spillPolicy = cordis.Define(SpillPolicyName, func(ctx *cordis.Context, cfg SpillSeatConfig) error {
	store, err := spill.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, _, err = policy.Mount(ctx, svc, store, policy.Config{
		MaxInlineTokens: cfg.MaxInlineTokens, ImageTokenFallback: cfg.ImageTokenFallback, ReadTool: cfg.ReadTool,
	})
	return err
}, cordis.WithInject(spill.Key.Name(), htools.Key.Name()))

// AttachConfig configures storage.attachments; a zero field is its default
// (attachments.DefaultConfig).
type AttachConfig struct {
	// MaxFileBytes bounds one file.
	MaxFileBytes int64 `json:"maxFileBytes,omitempty"`
}

// attachmentStore is storage.attachments: the attachment store over the
// launch's home (home.Key, required), provided under attachments.Key. It also
// listens outermost on llm.StreamAround, so every model attempt, served by a
// provider or a replay alike, first copies the images its request carries to
// <home>/cache/request-images/, private to the current user.
var attachmentStore = cordis.Define(AttachmentsName, func(ctx *cordis.Context, cfg AttachConfig) error {
	layout, ok := home.Key.Lookup(ctx)
	if !ok {
		return fmt.Errorf("%s is mounted without the launch's home (%s)", AttachmentsName, home.Key.Name())
	}
	blobs, err := blob.New(layout)
	if err != nil {
		return err
	}
	s, err := attachments.New(blobs, attachments.Config{MaxFileBytes: cfg.MaxFileBytes})
	if err != nil {
		return err
	}
	if _, err := attachments.Key.Provide(ctx, s); err != nil {
		return err
	}
	dir := layout.CacheRequestImages()
	_, err = llm.StreamAround.Prepend(ctx, func(_ *cordis.Context, req llm.StreamRequest, next func() (llm.StreamDecision, error)) (llm.StreamDecision, error) {
		msgs, err := req.Request.Messages()
		if err != nil {
			return nil, err
		}
		if _, err := s.CopyRequestImages(req.Ctx, dir, msgs); err != nil {
			if _, ok := quarantine.Class(err); ok {
				f, ferr := vocab.NewFailure(vocab.CodeAttachmentUnreadable, err.Error())
				if ferr != nil {
					return nil, ferr
				}
				return nil, f
			}
			return nil, err
		}
		return next()
	})
	if err != nil {
		return err
	}
	_, err = agent.AttemptFailed.On(ctx, quarantineRepair(ctx, quarantine.New(s)))
	return err
})

// quarantineRepair is storage.attachments' agent.AttemptFailed listener
// (DH-D-STORAGE-10): an attempt refused with llm/attachment-unreadable has
// every image of the agent's live session resolved (quarantine.Sweep), so a
// missing or corrupt object is set aside with one attachment/quarantined, and
// the attempt is retried at once on the request rebuilt from the history,
// which carries the placeholder. A sweep that quarantined nothing read every
// image back (an attachment/read-failed that passed), so the attempt is
// retried as well. It repairs once per step; a second refusal in the step, a
// session it cannot reach, or a sweep that fails (logged) passes the failure
// on, so the turn ends with it rather than with an extension error.
func quarantineRepair(scope *cordis.Context, q *quarantine.Quarantiner) func(*cordis.Context, agent.AttemptFailure, func(agent.AttemptFailure) (agent.AttemptDecision, error)) (agent.AttemptDecision, error) {
	type step struct {
		turn, step int
	}
	var mu sync.Mutex
	repaired := map[agent.Ref]step{}
	return func(_ *cordis.Context, f agent.AttemptFailure, next func(agent.AttemptFailure) (agent.AttemptDecision, error)) (agent.AttemptDecision, error) {
		if f.Failure == nil || f.Failure.Code != vocab.CodeAttachmentUnreadable {
			return next(f)
		}
		reg, ok := agent.Agents.Lookup(scope)
		if !ok || reg == nil {
			return next(f)
		}
		a, err := reg.Resolve(f.Agent)
		if err != nil {
			return next(f)
		}
		log, ok := a.Session().(quarantine.Log)
		if !ok {
			return next(f)
		}
		mu.Lock()
		again := repaired[f.Agent] == step{f.Turn, f.Step}
		repaired[f.Agent] = step{f.Turn, f.Step}
		mu.Unlock()
		if again {
			return next(f)
		}
		ctx := f.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		if _, err := q.Sweep(ctx, log); err != nil {
			scope.Logger().Warnf("%s: repair of %s: %v", AttachmentsName, f.Agent.Session, err)
			return next(f)
		}
		return agent.Retry{Reason: string(vocab.CodeAttachmentUnreadable)}, nil
	}
}

// RetentionName is the home's collector (storage/retention), provided under
// retention.Key and run under the duty lease.
const RetentionName = "storage.retention"

// RetentionConfig configures storage.retention; a zero field is its default
// (retention.DefaultConfig), except SpillMaxAgeHours, which is unset when nil.
type RetentionConfig struct {
	// IntervalHours is how often one instance of the home collects.
	IntervalHours int `json:"intervalHours,omitempty"`
	// GraceHours is the least age of an unreferenced item before it goes; at
	// least one.
	GraceHours int `json:"graceHours,omitempty"`
	// SpillMaxAgeHours removes a spill file this old even while cited; 0
	// keeps it while it is referenced. Unset, it is storage.spill's MaxAge
	// when the spill store is mounted, else the default.
	SpillMaxAgeHours *int `json:"spillMaxAgeHours,omitempty"`
	// Batch is the number of objects judged under one hold of gc.lock.
	Batch int `json:"batch,omitempty"`
}

// spillMaxAger is the spill store whose Config records the MaxAge the
// collector enforces (spill/local.Store).
type spillMaxAger interface{ Config() spilllocal.Config }

// config builds the collector's config; store is the mounted spill store, or
// nil. An explicit SpillMaxAgeHours wins over the store's MaxAge.
func (c RetentionConfig) config(store spill.Store) retention.Config {
	cfg := retention.DefaultConfig()
	for _, f := range []struct {
		hours int
		to    *time.Duration
	}{{c.IntervalHours, &cfg.Interval}, {c.GraceHours, &cfg.UnreferencedGrace}} {
		if f.hours > 0 {
			*f.to = time.Duration(f.hours) * time.Hour
		}
	}
	switch s, ok := store.(spillMaxAger); {
	case c.SpillMaxAgeHours != nil:
		cfg.SpillMaxAge = time.Duration(*c.SpillMaxAgeHours) * time.Hour
	case ok:
		cfg.SpillMaxAge = s.Config().MaxAge
	}
	if c.Batch > 0 {
		cfg.Batch = c.Batch
	}
	return cfg
}

// retentionFirst is how long after loading storage.retention first asks for the
// duty: the launch's other items register their sweeps meanwhile.
var retentionFirst = time.Minute

// retentionDuty is what storage.retention needs of the session store: the duty
// lease and the references its events and blob_refs rows hold
// (sqlite.Store).
type retentionDuty interface {
	retention.DutyRunner
	retention.Source
}

// retentionStore is storage.retention (DH-D-STORAGE-9): the collector of the
// launch's home (home.Key, required) over its blobs, judging references by the
// session store (session.StoreKey, required: a store with duties, as the
// SQLite one) and by the composer's durable drafts, read from the session
// store's own database (the SQLite store is one) or else the home database
// (kv.DBKey), whether or not a composer is mounted; with neither it refuses
// to load rather than collect without them. It provides
// the collector under retention.Key, for areas to register their sweeps, and
// runs a round under the duty lease, on one instance of the home at a time,
// at most once per interval, until the item is unloaded.
var retentionStore = cordis.Define(RetentionName, func(ctx *cordis.Context, cfg RetentionConfig) error {
	layout, ok := home.Key.Lookup(ctx)
	if !ok {
		return fmt.Errorf("%s is mounted without the launch's home (%s)", RetentionName, home.Key.Name())
	}
	st, err := session.StoreKey.Get(ctx)
	if err != nil {
		return err
	}
	duty, ok := st.(retentionDuty)
	if !ok {
		return fmt.Errorf("%s: the session store %T runs no duties", RetentionName, st)
	}
	sources := []retention.Source{duty}
	db, _ := st.(kv.DB)
	if db == nil {
		if d, ok := kv.DBKey.Lookup(ctx); ok && d != nil {
			db = d
		}
	}
	if db == nil {
		return fmt.Errorf("%s: no database holds the composer's drafts: the session store %T is none and %s is not mounted", RetentionName, st, kv.DBKey.Name())
	}
	drafts, err := composer.Open(ctx.Lifetime(), db)
	if err != nil {
		return err
	}
	sources = append(sources, drafts)
	blobs, err := blob.New(layout)
	if err != nil {
		return err
	}
	spills, _ := spill.Key.Lookup(ctx)
	c, err := retention.New(layout, blobs, cfg.config(spills), sources)
	if err != nil {
		return err
	}
	if _, err := retention.Key.Provide(ctx, c); err != nil {
		return err
	}
	log := ctx.Logger()
	_, err = ctx.Effect(RetentionName+".duty", func() (cordis.Disposer, error) {
		stop := c.Schedule(ctx.Lifetime(), duty, retentionFirst, func(err error) { log.Warnf("%s: %v", RetentionName, err) })
		return func() error { stop(); return nil }, nil
	})
	return err
}, cordis.WithInject(session.StoreKey.Name()))

func storageItems() []catalog.Item {
	return []catalog.Item{
		{Name: AttachmentsName, Component: attachmentStore, Config: reflect.TypeFor[AttachConfig](), Provides: []string{attachments.Key.Name()}},
		{Name: SpillName, Component: spillStore, Config: reflect.TypeFor[SpillConfig](), Provides: []string{spill.Key.Name()}},
		{Name: SpillPolicyName, Component: spillPolicy, Config: reflect.TypeFor[SpillSeatConfig]()},
		{Name: RetentionName, Component: retentionStore, Config: reflect.TypeFor[RetentionConfig](), Provides: []string{retention.Key.Name()}},
	}
}
