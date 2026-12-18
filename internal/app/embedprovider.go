// This file connects the search index to the inference providers set up in
// Falco. The index asks for the providers that can embed text, the models each
// offers, and for vectors; this adapter answers through the inference module,
// so providers, keys and network approvals stay in one place.
package app

import (
	"context"
	"errors"
	"fmt"

	"falco/internal/embed"
	"falco/internal/inference"
	"falco/internal/plugins"
)

// embedProvider implements embed.Provider on top of the inference resolver.
type embedProvider struct {
	store    *plugins.Store
	resolver *inference.Resolver
}

// Providers lists the enabled inference instances whose plugin can embed text.
func (p *embedProvider) Providers(ctx context.Context) ([]embed.ProviderInfo, error) {
	list, err := p.store.ListPlugins(ctx, "inference")
	if err != nil {
		return nil, err
	}
	ofAdapter := map[string]bool{}
	for _, pl := range list {
		ofAdapter[pl.ID] = true
	}
	instances, err := p.store.ListInstances(ctx)
	if err != nil {
		return nil, err
	}
	out := []embed.ProviderInfo{}
	for _, in := range instances {
		if !in.Enabled || !ofAdapter[in.PluginID] {
			continue
		}
		client, err := p.resolver.Client(in.ID)
		if err != nil || !client.HasEmbeddings(ctx) {
			continue
		}
		out = append(out, embed.ProviderInfo{ID: in.ID, Name: in.Name})
	}
	return out, nil
}

// Models lists the embedding models one instance offers.
func (p *embedProvider) Models(ctx context.Context, instance string) ([]string, error) {
	client, err := p.client(ctx, instance)
	if err != nil {
		return nil, err
	}
	models, err := client.ListEmbeddingModels(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(models))
	for _, m := range models {
		names = append(names, m.ID)
	}
	return names, nil
}

// Embed turns the texts into vectors. A provider that refuses the input for
// good is reported as embed.ErrRejected so the chunk is not retried forever;
// every other failure is treated as temporary.
func (p *embedProvider) Embed(ctx context.Context, instance, model string, inputs []string) ([][]float32, error) {
	client, err := p.client(ctx, instance)
	if err != nil {
		return nil, err
	}
	vecs, err := client.Embed(ctx, model, inputs)
	var perr *inference.Error
	if errors.As(err, &perr) && (perr.Code == "invalid_request" || perr.Code == "context_length") {
		return nil, fmt.Errorf("%w: %s", embed.ErrRejected, perr.Code)
	}
	return vecs, err
}

// client returns the inference client for an instance that can embed text.
func (p *embedProvider) client(ctx context.Context, instance string) (*inference.Client, error) {
	providers, err := p.Providers(ctx)
	if err != nil {
		return nil, err
	}
	for _, pi := range providers {
		if pi.ID == instance {
			return p.resolver.Client(instance)
		}
	}
	return nil, embed.ErrNoProvider
}
