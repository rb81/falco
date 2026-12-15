// This file keeps the reference model list: public facts (context size, price,
// features) about well-known models, used only to fill in what a provider does
// not report. The list is fetched by a plugin that declares reference_models in
// its metadata, through the adapter like any other plugin call, and cached. The
// core knows no provider or list format. A failure is never fatal: the user can
// always type a model name by hand.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"falco/internal/appconfig"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
)

// Catalog constants.
const (
	// CatalogSource is the cache key for the reference list.
	CatalogSource = "reference"
	// DefaultCatalogTTL is how long a cached list counts as fresh.
	DefaultCatalogTTL = 24 * time.Hour
)

// ErrNoReferenceSource means no enabled provider's plugin offers a reference list.
var ErrNoReferenceSource = errors.New("inference: no plugin offers a reference model list")

// CachedModels returns the stored list without using the network. It returns
// nil when nothing is stored. Staleness is ignored on purpose: an old size or
// price is better than none. If nothing is stored under CatalogSource, the
// newest list stored under any older source name is used, so a database made
// before the list came from a plugin keeps its sizes and prices.
func CachedModels(ctx context.Context, config *appconfig.Store) []Model {
	cached, err := config.GetCatalog(ctx, CatalogSource)
	if errors.Is(err, appconfig.ErrNotFound) {
		cached, err = config.NewestCatalog(ctx)
	}
	if err != nil {
		return nil
	}
	return decodeCatalog(cached.Models)
}

// Catalog serves the cached reference list and refreshes it when stale.
type Catalog struct {
	config *appconfig.Store
	source func(context.Context) (*Client, error)
	ttl    time.Duration
	now    func() time.Time
}

// NewCatalog creates a catalog that asks an enabled inference plugin which
// declares reference_models. Calls go through the normal plugin permissions.
func NewCatalog(config *appconfig.Store, store *plugins.Store, engine pluginrt.Engine, opts ...Option) *Catalog {
	return newCatalog(config, func(ctx context.Context) (*Client, error) {
		list, err := store.ListInstances(ctx)
		if err != nil {
			return nil, err
		}
		for _, inst := range list {
			if !inst.Enabled {
				continue
			}
			p, err := store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
			if err != nil || p.Adapter != "inference" || !p.Meta.ReferenceModels {
				continue
			}
			return NewClient(store, engine, inst.ID, opts...)
		}
		return nil, ErrNoReferenceSource
	}, DefaultCatalogTTL)
}

// newCatalog builds a catalog with an explicit source and TTL (used by tests).
func newCatalog(config *appconfig.Store, source func(context.Context) (*Client, error), ttl time.Duration) *Catalog {
	return &Catalog{config: config, source: source, ttl: ttl, now: time.Now}
}

// Suggestions returns the cached list, refreshing it first when missing or
// older than the TTL. If refreshing fails it returns whatever is cached
// (possibly nothing) together with the error; callers may show the list and
// ignore the error.
func (c *Catalog) Suggestions(ctx context.Context) ([]Model, error) {
	cached, err := c.config.GetCatalog(ctx, CatalogSource)
	if err == nil && c.now().Sub(cached.FetchedAt) < c.ttl {
		// An empty or damaged stored list is never trusted: fetch again.
		if models := decodeCatalog(cached.Models); len(models) > 0 {
			return models, nil
		}
		err = appconfig.ErrNotFound
	}
	if err != nil && !errors.Is(err, appconfig.ErrNotFound) {
		return nil, err
	}
	models, ferr := c.fetch(ctx)
	if ferr != nil {
		return CachedModels(ctx, c.config), ferr
	}
	return models, nil
}

// decodeCatalog parses a stored list, returning nothing if it is damaged.
func decodeCatalog(raw json.RawMessage) []Model {
	var models []Model
	if json.Unmarshal(raw, &models) != nil {
		return nil
	}
	return models
}

// fetch asks the plugin for the list (already checked by the adapter) and caches it.
func (c *Catalog) fetch(ctx context.Context) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client, err := c.source(ctx)
	if err != nil {
		return nil, err
	}
	models, err := client.ReferenceModels(ctx)
	if err != nil {
		return nil, fmt.Errorf("inference: fetch reference models: %w", err)
	}
	if len(models) == 0 {
		return nil, errors.New("inference: reference list has no models")
	}
	encoded, err := json.Marshal(models)
	if err != nil {
		return nil, err
	}
	if err := c.config.SaveCatalog(ctx, CatalogSource, encoded); err != nil {
		return nil, err
	}
	return models, nil
}
