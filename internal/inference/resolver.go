// This file chooses which model answers a turn. The Resolver re-reads the
// saved configuration on every call, so changes made in the settings page
// apply to the next turn without a restart.
package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"falco/internal/appconfig"
	"falco/internal/orchestrator"
	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/runner"
)

// ErrNotConfigured means no model has been chosen for the requested role.
var ErrNotConfigured = errors.New("inference: no model is configured")

// Resolver builds models from the saved role and worker-model settings.
type Resolver struct {
	config   *appconfig.Store
	plugins  *plugins.Store
	engine   pluginrt.Engine
	registry *pluginrt.RequestRegistry
	options  []Option
	// OnUsage, if set, receives usage after every successful call.
	OnUsage func(context.Context, UsageRecord)
	// Context, if set, supplies the date, time and place note for every call.
	Context func(context.Context) string
	// MaxOutputTokens overrides DefaultMaxOutputTokens when positive.
	MaxOutputTokens int
}

// NewResolver creates a resolver. All clients it makes share one request registry.
func NewResolver(config *appconfig.Store, store *plugins.Store, engine pluginrt.Engine, opts ...Option) (*Resolver, error) {
	if config == nil || store == nil || engine == nil {
		return nil, errors.New("inference: config, plugin store and engine are required")
	}
	r := &Resolver{config: config, plugins: store, engine: engine, registry: pluginrt.NewRequestRegistry()}
	r.options = append([]Option{WithRegistry(r.registry)}, opts...)
	return r, nil
}

// build makes a model config and client for one saved binding.
func (r *Resolver) build(instanceID, model string, stream bool, options json.RawMessage) (*Client, ModelConfig, error) {
	client, err := NewClient(r.plugins, r.engine, instanceID, r.options...)
	if err != nil {
		return nil, ModelConfig{}, err
	}
	cfg := ModelConfig{Model: model, Stream: stream, MaxOutputTokens: r.MaxOutputTokens, OnUsage: r.OnUsage, Context: r.Context}
	if len(options) > 0 && string(options) != "{}" && string(options) != "null" {
		cfg.Options = options
	}
	cfg.Features = r.features(instanceID, model)
	cfg.SeesImages = r.readsImages(instanceID, model)
	return client, cfg, nil
}

// features looks the model up, first in what the provider itself reported and
// then in the cached public list, and returns the structured-output abilities
// found. No list, or no match that uses every word of the name, means no
// features (nothing optional is sent).
func (r *Resolver) features(instanceID, model string) Features {
	ctx := context.Background()
	match, ok := Lookup(ProviderModels(ctx, r.config, instanceID), CachedModels(ctx, r.config), model)
	if !ok || !match.Exact {
		return Features{}
	}
	return Features{
		StrictTools:    match.Model.Has("strict_tool_schemas"),
		ResponseFormat: match.Model.Has("structured_outputs") || match.Model.Has("response_format"),
	}
}

// readsImages reports whether the model lists images among its inputs, in the
// provider's own list or the cached public one. Unknown models count as "no".
func (r *Resolver) readsImages(instanceID, model string) bool {
	ctx := context.Background()
	match, ok := Lookup(ProviderModels(ctx, r.config, instanceID), CachedModels(ctx, r.config), model)
	return ok && match.Exact && slices.Contains(match.Model.Inputs, "image")
}

// WorkerCatalog returns the worker presets the agent can pick from. It is the
// saved list, except that the built-in general worker takes in images exactly
// when the main agent's model does, since it runs on that model.
func (r *Resolver) WorkerCatalog() orchestrator.WorkerModelCatalog { return resolverCatalog{r} }

// resolverCatalog implements orchestrator.WorkerModelCatalog over a Resolver.
type resolverCatalog struct{ r *Resolver }

// AvailableWorkerModels lists presets with inherited inputs filled in.
func (c resolverCatalog) AvailableWorkerModels(ctx context.Context) ([]appconfig.WorkerModel, error) {
	list, err := c.r.config.AvailableWorkerModels(ctx)
	for i := range list {
		list[i] = c.r.withInherited(ctx, list[i])
	}
	return list, err
}

// ResolveWorkerModel finds one preset with inherited inputs filled in.
func (c resolverCatalog) ResolveWorkerModel(ctx context.Context, name string) (appconfig.WorkerModel, error) {
	wm, err := c.r.config.ResolveWorkerModel(ctx, name)
	if err != nil {
		return wm, err
	}
	return c.r.withInherited(ctx, wm), nil
}

// withInherited adds "image" to an inheriting preset when the main model reads images.
func (r *Resolver) withInherited(ctx context.Context, wm appconfig.WorkerModel) appconfig.WorkerModel {
	if !wm.Inherit {
		return wm
	}
	role, err := r.config.GetRole(ctx, appconfig.RoleOrchestrator)
	if err == nil && r.readsImages(role.InstanceID, role.Model) {
		wm.Inputs = append(append([]string{}, wm.Inputs...), "image")
	}
	return wm
}

// ConversationModel returns the orchestrator's model. The role is read again on each turn.
func (r *Resolver) ConversationModel() orchestrator.ConversationModel {
	return conversationFunc(func(ctx context.Context, req orchestrator.ConversationRequest) (orchestrator.ConversationTurn, error) {
		role, err := r.config.GetRole(ctx, appconfig.RoleOrchestrator)
		if errors.Is(err, appconfig.ErrNotFound) {
			return orchestrator.ConversationTurn{}, fmt.Errorf("%w: orchestrator", ErrNotConfigured)
		}
		if err != nil {
			return orchestrator.ConversationTurn{}, err
		}
		client, cfg, err := r.build(role.InstanceID, role.Model, role.Stream, role.Options)
		if err != nil {
			return orchestrator.ConversationTurn{}, err
		}
		m, err := NewConversationModel(client, cfg)
		if err != nil {
			return orchestrator.ConversationTurn{}, err
		}
		return m.Next(ctx, req)
	})
}

// WorkerModel returns the model for worker runs. The worker definition's
// model field names a preset; an empty name picks the first preset, or the
// worker role when no presets exist. Unknown names are an error.
func (r *Resolver) WorkerModel() runner.Model {
	return workerFunc(func(ctx context.Context, req runner.Request) (runner.Turn, error) {
		name := req.Definition.Model
		wm, err := r.config.ResolveWorkerModel(ctx, name)
		var client *Client
		var cfg ModelConfig
		switch {
		case err == nil:
			if !appconfig.ProducesOutput(wm.Capabilities) {
				return runner.Turn{}, fmt.Errorf("inference: worker model %q declares no output (text, image or audio)", wm.Name)
			}
			if wm.Inherit {
				// The built-in general worker uses the main agent's model.
				var role appconfig.RoleModel
				if role, err = r.config.GetRole(ctx, appconfig.RoleOrchestrator); errors.Is(err, appconfig.ErrNotFound) {
					return runner.Turn{}, fmt.Errorf("%w: orchestrator", ErrNotConfigured)
				} else if err != nil {
					return runner.Turn{}, err
				}
				wm.InstanceID, wm.Model, wm.Stream, wm.Options = role.InstanceID, role.Model, role.Stream, role.Options
			}
			client, cfg, err = r.build(wm.InstanceID, wm.Model, wm.Stream, wm.Options)
			cfg.OneShot = wm.Mode == appconfig.ModeOneShot
			cfg.OutputModalities = r.withModelText(wm.InstanceID, wm.Model, outputModalities(wm.Capabilities))
			cfg.Features = overrideFeatures(cfg.Features, wm.Structured)
		case errors.Is(err, appconfig.ErrNotFound) && name == "":
			var role appconfig.RoleModel
			role, err = r.config.GetRole(ctx, appconfig.RoleWorker)
			if errors.Is(err, appconfig.ErrNotFound) {
				return runner.Turn{}, fmt.Errorf("%w: worker", ErrNotConfigured)
			}
			if err == nil {
				client, cfg, err = r.build(role.InstanceID, role.Model, role.Stream, role.Options)
			}
		case errors.Is(err, appconfig.ErrNotFound):
			return runner.Turn{}, fmt.Errorf("inference: unknown worker model %q", name)
		}
		if err != nil {
			return runner.Turn{}, err
		}
		m, err := NewWorkerModel(client, cfg)
		if err != nil {
			return runner.Turn{}, err
		}
		return m.Next(ctx, req)
	})
}

// withModelText adds text to a media request when the model's known facts say
// it also outputs text: providers reject image-only for such models. Order
// follows the provider docs (media first, then text). Unknown facts, or a
// text-only request, leave the list as ticked.
func (r *Resolver) withModelText(instanceID, model string, modalities []string) []string {
	if len(modalities) == 0 || slices.Contains(modalities, ModalityText) {
		return modalities
	}
	match, ok := Lookup(ProviderModels(context.Background(), r.config, instanceID), CachedModels(context.Background(), r.config), model)
	if !ok || !match.Exact || !slices.Contains(match.Model.Outputs, ModalityText) {
		return modalities
	}
	return append(slices.Clone(modalities), ModalityText)
}

// outputModalities picks the output modalities out of a preset's capability
// list, media first as provider docs list them. Text-only presets return nil,
// so ordinary workers send no modalities.
func outputModalities(capabilities []string) []string {
	if !wantsMedia(capabilities) {
		return nil
	}
	var out []string
	for _, m := range []string{ModalityImage, ModalityAudio, ModalityText} {
		if slices.Contains(capabilities, m) {
			out = append(out, m)
		}
	}
	return out
}

// Client returns a client for an instance, for the settings page (list and test).
func (r *Resolver) Client(instanceID string) (*Client, error) {
	return NewClient(r.plugins, r.engine, instanceID, r.options...)
}

// conversationFunc adapts a function to orchestrator.ConversationModel.
type conversationFunc func(context.Context, orchestrator.ConversationRequest) (orchestrator.ConversationTurn, error)

// Next calls the function.
func (f conversationFunc) Next(ctx context.Context, r orchestrator.ConversationRequest) (orchestrator.ConversationTurn, error) {
	return f(ctx, r)
}

// workerFunc adapts a function to runner.Model.
type workerFunc func(context.Context, runner.Request) (runner.Turn, error)

// Next calls the function.
func (f workerFunc) Next(ctx context.Context, r runner.Request) (runner.Turn, error) {
	return f(ctx, r)
}

// overrideFeatures applies a preset's structured-output setting to what the
// model list reported: "on" forces both, "off" removes both, anything else
// keeps the listed features.
func overrideFeatures(listed Features, setting string) Features {
	switch setting {
	case appconfig.StructuredOn:
		return Features{StrictTools: true, ResponseFormat: true}
	case appconfig.StructuredOff:
		return Features{}
	}
	return listed
}
