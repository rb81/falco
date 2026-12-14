// This file fetches OpenRouter's public model list as optional suggestions
// for the model picker. It goes through the egress client directly (not a
// plugin), keeps only a few fields, and caches the result. A failure is never
// fatal: the user can always type a model name by hand.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"falco/internal/appconfig"
	"falco/internal/httpegress"
)

// Catalog constants.
const (
	// CatalogSource is the cache key for OpenRouter suggestions.
	CatalogSource = "openrouter3"
	// CatalogURL is the public, unauthenticated model list.
	CatalogURL = "https://openrouter.ai/api/v1/models"
	// DefaultCatalogTTL is how long a cached list counts as fresh.
	DefaultCatalogTTL = 24 * time.Hour
	maxCatalogBytes   = 8 << 20
	// legacyCatalogSource is the previous cache key. Its lists lack feature
	// data but still give sizes and prices, so they are used when a fresh
	// download is not possible.
	legacyCatalogSource = "openrouter2"
)

// CachedModels returns the stored list without using the network, preferring
// the current cache and falling back to the older one. It returns nil when
// nothing is stored. Staleness is ignored on purpose: an old size or price is
// better than none.
func CachedModels(ctx context.Context, config *appconfig.Store) []Model {
	for _, source := range []string{CatalogSource, legacyCatalogSource} {
		if cached, err := config.GetCatalog(ctx, source); err == nil {
			if models := decodeCatalog(cached.Models); len(models) > 0 {
				return models
			}
		}
	}
	return nil
}

// Catalog serves cached model suggestions and refreshes them when stale.
type Catalog struct {
	config *appconfig.Store
	http   *httpegress.Client
	url    string
	ttl    time.Duration
	now    func() time.Time
}

// NewCatalog creates a catalog that fetches only from openrouter.ai over HTTPS.
func NewCatalog(config *appconfig.Store) (*Catalog, error) {
	client, err := httpegress.NewWithOptions(
		[]httpegress.Destination{{Hostname: "openrouter.ai", Port: 443}},
		httpegress.Options{MaxStreamBytes: maxCatalogBytes})
	if err != nil {
		return nil, err
	}
	return newCatalog(config, client, CatalogURL, DefaultCatalogTTL), nil
}

// newCatalog builds a catalog with an explicit client, URL and TTL (used by tests).
func newCatalog(config *appconfig.Store, client *httpegress.Client, url string, ttl time.Duration) *Catalog {
	return &Catalog{config: config, http: client, url: url, ttl: ttl, now: time.Now}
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
		if err == nil {
			return decodeCatalog(cached.Models), ferr
		}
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

// fetch downloads the list, keeps id, name, context length, price and the
// supported features, and caches it.
func (c *Catalog) fetch(ctx context.Context) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.http.DoStream(ctx, httpegress.Request{Method: http.MethodGet, URL: c.url, Headers: http.Header{"Accept": {"application/json"}}})
	if err != nil {
		return nil, fmt.Errorf("inference: fetch model catalog: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("inference: model catalog returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if err != nil || len(body) > maxCatalogBytes {
		return nil, errors.New("inference: model catalog response unreadable or too large")
	}
	var wire struct {
		Data []struct {
			ID            string  `json:"id"`
			Name          string  `json:"name"`
			ContextLength float64 `json:"context_length"`
			Architecture  struct {
				Inputs []string `json:"input_modalities"`
			} `json:"architecture"`
			Parameters []string `json:"supported_parameters"`
			Pricing    struct {
				Prompt     string `json:"prompt"`
				Completion string `json:"completion"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("inference: model catalog is not valid JSON: %w", err)
	}
	models := make([]Model, 0, len(wire.Data))
	seen := map[string]bool{}
	for _, d := range wire.Data {
		if len(models) >= MaxModels {
			break
		}
		m := Model{ID: d.ID, Name: d.Name, ContextLength: int64(d.ContextLength),
			PromptPrice: price(d.Pricing.Prompt), CompletionPrice: price(d.Pricing.Completion),
			Params: keep(d.Parameters, keptParams), Inputs: keep(d.Architecture.Inputs, keptInputs)}
		if m.ID == "" || seen[m.ID] || !cleanText(m.ID, MaxModelBytes) || !cleanText(m.Name, MaxModelBytes) ||
			m.ContextLength < 0 || m.ContextLength > MaxTokenCount {
			continue
		}
		seen[m.ID] = true
		models = append(models, m)
	}
	if len(models) == 0 {
		return nil, errors.New("inference: model catalog listed no usable models")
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

// keptParams and keptInputs are the only features stored from the list, so a
// large or odd answer cannot bloat the cache.
var (
	keptParams = []string{"tools", "tool_choice", "response_format", "structured_outputs", "strict_tool_schemas", "reasoning"}
	keptInputs = []string{"text", "image", "file", "audio", "video"}
)

// keep returns the entries of have that are in the allowed list, in the
// allowed list's order and without repeats.
func keep(have, allowed []string) []string {
	var out []string
	for _, a := range allowed {
		for _, h := range have {
			if h == a {
				out = append(out, a)
				break
			}
		}
	}
	return out
}

// price parses OpenRouter's per-token price string. Anything invalid or
// negative (OpenRouter uses -1 for variable-priced routers) becomes zero.
func price(s string) float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 || v > 1 {
		return 0
	}
	return v
}
