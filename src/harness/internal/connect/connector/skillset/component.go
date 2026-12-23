package skillset

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/fsprovider"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ComponentName is the catalogue name of the skill-set registrant.
const ComponentName = "connector.skillset"

// Key is the running registrant: its sets' accounts, and their install and
// verify actions.
var Key = cordis.NewServiceKey[*Service]("connector.skillset")

// StaleAfter is how long an installed set no longer configured, or a staging
// copy an interrupted install left, stays before retention removes it.
const StaleAfter = 24 * time.Hour

// Config is connector.skillset's configuration: the pinned sets to turn on.
type Config struct {
	// Root is where sets are installed; empty is <home>/connectors/skillsets.
	Root string `json:"root,omitempty"`
	Sets []Set  `json:"sets,omitempty"`
}

// Component is connector.skillset (DH-D-CONNECT-9): it installs each
// configured set from its local source, checked against its pin, and
// registers its skills in skill.registry, each listing and load verifying the
// installed copy first, and provides Key. A set that is refused fails the load.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, cfg Config) error {
	reg, err := skill.Key.Get(ctx)
	if err != nil {
		return err
	}
	root := cfg.Root
	if root == "" {
		l, ok := home.Key.Lookup(ctx)
		if !ok {
			return herr.New(ReasonBadSkillset, "no root is configured and no home is mounted")
		}
		root = filepath.Join(l.Root(), "connectors", "skillsets")
	}
	s := New(root)
	if _, err := ctx.Effect(ComponentName+".refs", func() (cordis.Disposer, error) { return s.Close, nil }); err != nil {
		return err
	}
	for _, set := range cfg.Sets {
		if err := s.Register(set); err != nil {
			return err
		}
	}
	if _, err := Key.Provide(ctx, s); err != nil {
		return err
	}
	// The sweep follows the collector: registered when one is provided, even
	// later, and moved to a collector that replaces it.
	if _, err := ctx.Inject([]string{retention.Key.Name()}, func(ctx *cordis.Context) error {
		c, err := retention.Key.Get(ctx)
		if err != nil {
			return err
		}
		step := ComponentName + ":" + root
		_, err = ctx.Effect(step, func() (cordis.Disposer, error) {
			if err := c.Register(step, func(ctx context.Context) error {
				_, err := s.Sweep(ctx, time.Now().Add(-StaleAfter))
				return err
			}); err != nil {
				return nil, err
			}
			return func() error { c.Unregister(step); return nil }, nil
		})
		return err
	}); err != nil {
		return err
	}
	for _, set := range cfg.Sets {
		if _, err := s.Install(context.Background(), set.Name); err != nil {
			return err
		}
		if _, err := reg.RegisterProvider(ctx, provider{s: s, name: set.Name},
			skill.ProviderOptions{Name: ComponentName + "." + set.Name, Class: skill.ClassCustom}); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(skill.Key.Name()))

// Item is connector.skillset's catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: ComponentName, Component: Component, Config: reflect.TypeFor[Config](),
		Provides: []string{Key.Name()}}
}

// provider lists and loads the skills of one installed set: each directory
// holding a SKILL.md.
type provider struct {
	s    *Service
	name string
}

func (p provider) List(ctx context.Context, _ skill.Lookup) (skill.Observation, error) {
	dir, _, err := p.s.Load(ctx, p.name)
	if err != nil {
		return skill.Observation{}, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return skill.Observation{}, err
	}
	var o skill.Observation
	for _, e := range ents {
		path := filepath.Join(dir, e.Name(), "SKILL.md")
		if !e.IsDir() {
			continue
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		c, _, perr := fsprovider.Parse(data, e.Name())
		if err = errors.Join(err, perr); err != nil {
			o.Skipped = append(o.Skipped, skill.Skipped{Name: e.Name(), Path: path, Reason: err.Error()})
			continue
		}
		c.Path, c.Dir = path, filepath.Dir(path)
		o.Candidates = append(o.Candidates, c)
	}
	return o, nil
}

// Load verifies the set again, so a copy changed since its listing is not
// read.
func (p provider) Load(ctx context.Context, _ skill.Lookup, c skill.Candidate) (skill.Body, error) {
	if _, _, err := p.s.Load(ctx, p.name); err != nil {
		return skill.Body{}, err
	}
	data, err := os.ReadFile(c.Path)
	if err != nil {
		return skill.Body{}, herr.Newf(skill.CodeReadFailed, "skill %s: %v", c.Name, err)
	}
	_, text, err := fsprovider.Parse(data, c.Name)
	if err != nil {
		return skill.Body{}, err
	}
	sum := sha256.Sum256(data)
	return skill.Body{Text: text, Digest: "sha256:" + hex.EncodeToString(sum[:]), Bytes: len(data)}, nil
}
