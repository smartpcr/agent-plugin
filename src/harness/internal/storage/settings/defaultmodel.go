package settings

import (
	"context"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// DefaultModelNamespace is the machine-state namespace holding the saved default
// model, one record under defaultModelKey (DH-D-AGENT-8).
const DefaultModelNamespace = "settings.default-model"

const defaultModelKey = "default"

type savedModel struct {
	ID vocab.RouteID `json:"id"`
}

// DefaultModel is the user's saved default model: a catalogue id kept in the home
// database, so it outlives the process. It holds the id only; which route and
// model it names is the catalogue's to resolve when an agent reads it.
type DefaultModel struct {
	ns *kv.Namespace[savedModel]
}

// OpenDefaultModel opens the saved default on db.
func OpenDefaultModel(ctx context.Context, db kv.DB) (*DefaultModel, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[savedModel]{Namespace: DefaultModelNamespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	return &DefaultModel{ns: ns}, nil
}

// Save makes id the saved default.
func (d *DefaultModel) Save(ctx context.Context, id vocab.RouteID) error {
	if err := id.Validate(); err != nil {
		return fmt.Errorf("settings: the default model: %w", err)
	}
	return d.ns.Update(ctx, func(tx *kv.Txn[savedModel]) error { return tx.Put(defaultModelKey, savedModel{ID: id}) })
}

// Clear removes the saved default, so the catalogue's applies.
func (d *DefaultModel) Clear(ctx context.Context) error {
	return d.ns.Update(ctx, func(tx *kv.Txn[savedModel]) error { return tx.Delete(defaultModelKey) })
}

// Saved is the saved default's id, false when none is saved.
func (d *DefaultModel) Saved() (vocab.RouteID, bool, error) {
	v, ok, err := d.ns.Get(defaultModelKey)
	if err != nil || !ok {
		return "", false, err
	}
	return v.ID, true, nil
}

// DefaultModelName is the catalogue name of DefaultModelComponent.
const DefaultModelName = "storage.default-model"

// DefaultModelKey is the saved default model's service key.
var DefaultModelKey = cordis.NewServiceKey[*DefaultModel](DefaultModelName)

// DefaultModelComponent is storage.default-model: the saved default over the
// home database storage.db shares, provided under DefaultModelKey for the agent
// driver to resolve each new agent's default with.
var DefaultModelComponent = cordis.Define(DefaultModelName, func(ctx *cordis.Context, _ cordis.None) error {
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	d, err := OpenDefaultModel(ctx.Lifetime(), db)
	if err != nil {
		return err
	}
	_, err = DefaultModelKey.Provide(ctx, d)
	return err
}, cordis.WithInject(kv.DBKey.Name()))
