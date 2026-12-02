package builtin

import (
	"fmt"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// CatalogueName is the model catalogue item (C87, DH-D-LLM-4): it provides
// llm.catalogue, which the SDK server (H-2), the web host's model list and
// selection (H-5) and agent.driver's default read. No shipped profile mounts it
// until the catalogue facts are settled (M4-C-10); a layer inserts it next to
// the routes its entries name.
const CatalogueName = "llm.catalogue"

// CatalogueConfig is the configuration of the model catalogue item.
type CatalogueConfig struct {
	// Default is the id of the entry a new session selects.
	Default string `json:"default"`
	// Entries are the catalogued models, in the order a list shows them.
	Entries []CatalogueEntryConfig `json:"entries"`
}

// CatalogueEntryConfig is one catalogued model (llm.Entry).
type CatalogueEntryConfig struct {
	ID            string                `json:"id"`
	Route         string                `json:"route"`
	Model         string                `json:"model"`
	Wire          string                `json:"wire"`
	DisplayName   string                `json:"displayName"`
	ContextWindow int                   `json:"contextWindow"`
	Images        *CatalogueImageConfig `json:"images,omitempty"`
	Price         *CataloguePriceConfig `json:"price,omitempty"`
}

// CatalogueImageConfig is an entry's image budget; absent accepts no image.
type CatalogueImageConfig struct {
	MaxImages int   `json:"maxImages"`
	MaxBytes  int64 `json:"maxBytes"`
	MaxEdge   int   `json:"maxEdge"`
}

// CataloguePriceConfig is an entry's list price in micro-US-dollars per million
// tokens; absent is unknown, never free.
type CataloguePriceConfig struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
}

// Catalogue is the catalogue the configuration describes; llm.NewCatalogue
// judges every entry and the default.
func (c CatalogueConfig) Catalogue() (*llm.Catalogue, error) {
	if len(c.Entries) == 0 {
		return nil, fmt.Errorf("%s: entries is empty; catalogue at least one model", CatalogueName)
	}
	entries := make([]llm.Entry, 0, len(c.Entries))
	for _, e := range c.Entries {
		en := llm.Entry{
			ID: vocab.RouteID(e.ID), Route: vocab.RouteID(e.Route), Model: e.Model, Wire: llm.Wire(e.Wire),
			DisplayName: e.DisplayName, ContextWindow: e.ContextWindow,
		}
		if im := e.Images; im != nil {
			en.Images = llm.ImageBudget{MaxImages: im.MaxImages, MaxBytes: im.MaxBytes, MaxEdge: im.MaxEdge}
		}
		if p := e.Price; p != nil {
			en.Price = &llm.Price{Input: p.Input, Output: p.Output, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite}
		}
		entries = append(entries, en)
	}
	cat, err := llm.NewCatalogue(vocab.RouteID(c.Default), entries...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", CatalogueName, err)
	}
	return cat, nil
}

// catalogueComponent provides llm.catalogue from its configuration.
var catalogueComponent = cordis.Define(CatalogueName, func(ctx *cordis.Context, cfg CatalogueConfig) error {
	cat, err := cfg.Catalogue()
	if err != nil {
		return err
	}
	_, err = llm.CatalogueKey.Provide(ctx, cat)
	return err
})

func catalogueItem() catalog.Item {
	return catalog.Item{
		Name: CatalogueName, Component: catalogueComponent, Config: reflect.TypeFor[CatalogueConfig](),
		Provides: []string{llm.CatalogueKey.Name()},
	}
}
