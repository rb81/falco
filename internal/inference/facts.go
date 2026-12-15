// This file combines two sources of model facts (context size, prices and
// features). A provider's own model list is trusted first, because it describes
// the model as that provider serves it. The public reference list fills what
// the provider does not say, and is the default when a provider says nothing.
package inference

import (
	"context"
	"encoding/json"
	"slices"

	"falco/internal/appconfig"
)

// SaveProviderModels remembers the facts a provider reported for its models.
// Only entries that state something beyond a name are kept, which bounds the
// size. The stored list goes away with the provider instance.
func SaveProviderModels(ctx context.Context, config *appconfig.Store, instanceID string, models []Model) error {
	var keep []Model
	for _, m := range models {
		if m.ContextLength > 0 || m.PromptPrice > 0 || m.CompletionPrice > 0 || len(m.Params) > 0 || len(m.Inputs) > 0 || len(m.Outputs) > 0 {
			keep = append(keep, m)
		}
	}
	var raw json.RawMessage
	if len(keep) > 0 {
		var err error
		if raw, err = json.Marshal(keep); err != nil {
			return err
		}
	}
	return config.SaveInstanceModels(ctx, instanceID, raw)
}

// ProviderModels returns the facts remembered for one provider instance, or
// nil when it never reported any.
func ProviderModels(ctx context.Context, config *appconfig.Store, instanceID string) []Model {
	if config == nil {
		return nil
	}
	raw, err := config.GetInstanceModels(ctx, instanceID)
	if err != nil || len(raw) == 0 {
		return nil
	}
	return decodeCatalog(raw)
}

// Lookup finds the facts for a model name. A provider entry with exactly that
// id wins field by field; the reference list fills fields the provider left
// empty. FromProvider tells the screen which source spoke.
func Lookup(provider, reference []Model, name string) (Match, bool) {
	ref, refOK := BestMatch(reference, name)
	i := slices.IndexFunc(provider, func(m Model) bool { return m.ID == name })
	if i < 0 {
		return ref, refOK
	}
	got := provider[i]
	// Only a full-word reference match may fill gaps; a guess must not speak for a provider's model.
	if refOK && ref.Exact {
		if got.Name == "" {
			got.Name = ref.Model.Name
		}
		if got.ContextLength == 0 {
			got.ContextLength = ref.Model.ContextLength
		}
		if got.PromptPrice == 0 && got.CompletionPrice == 0 {
			got.PromptPrice, got.CompletionPrice = ref.Model.PromptPrice, ref.Model.CompletionPrice
		}
		if len(got.Params) == 0 {
			got.Params = ref.Model.Params
		}
		if len(got.Inputs) == 0 {
			got.Inputs = ref.Model.Inputs
		}
		if len(got.Outputs) == 0 {
			got.Outputs = ref.Model.Outputs
		}
	}
	return Match{Model: got, Score: 1, Exact: true, FromProvider: true}, true
}
