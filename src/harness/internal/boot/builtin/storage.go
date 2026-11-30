package builtin

import (
	"fmt"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/policy"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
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

// SpillConfig configures storage.spill; a zero field is its default
// (spill/local.DefaultConfig).
type SpillConfig struct {
	// MaxAgeHours is how long a file is kept, in hours.
	MaxAgeHours int `json:"maxAgeHours,omitempty"`
	// MaxSaveBytes bounds every file.
	MaxSaveBytes int64 `json:"maxSaveBytes,omitempty"`
}

func (c SpillConfig) local() spilllocal.Config {
	cfg := spilllocal.DefaultConfig
	if c.MaxAgeHours > 0 {
		cfg.MaxAge = time.Duration(c.MaxAgeHours) * time.Hour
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
			return nil, err
		}
		return next()
	})
	return err
})

func storageItems() []catalog.Item {
	return []catalog.Item{
		{Name: AttachmentsName, Component: attachmentStore, Config: reflect.TypeFor[AttachConfig](), Provides: []string{attachments.Key.Name()}},
		{Name: SpillName, Component: spillStore, Config: reflect.TypeFor[SpillConfig](), Provides: []string{spill.Key.Name()}},
		{Name: SpillPolicyName, Component: spillPolicy, Config: reflect.TypeFor[SpillSeatConfig]()},
	}
}
