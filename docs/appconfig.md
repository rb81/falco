# Application and model configuration

`internal/appconfig` stores model-role bindings, named worker model presets,
cached model catalog suggestions, and configurable runtime limits in SQLite.
It also keeps the model facts each provider instance reported and any
context-window size you set per model.

## Model roles and worker models

- `SetRole` and `GetRole` bind the `orchestrator`, `worker` and `guardian` roles
  to an existing `inference` plugin instance, model name, streaming flag
  (`Stream`, on by default in callers), and bounded JSON options object.
- `PutWorkerModel`, `ListWorkerModels`, `ResolveWorkerModel`, and
  `DeleteWorkerModel` manage ordered worker model presets. A preset declares
  capabilities (for example `["text"]`; `image` and `audio` mark presets that
  make media and require the one-shot mode, see [artifacts](artifacts.md)).
  `ResolveWorkerModel` selects a preset by exact name; an empty `name` returns
  `ErrNotFound` — no preset is implied — and an unknown name is an error.
- A preset also has a `Mode` (`agent`, the default, or `one-shot`), optional
  `Notes` for the agent, a `Structured` setting (`auto`, `on` or `off`) that
  overrides whether strict tools and a JSON reply format are requested, and
  `Inputs` listing what the model can take in (`text` always, plus `image`
  and/or `audio`; none means text only). These are kept in the
  `worker_model_extras` table and removed with the preset.
- A preset's `Options` is a bounded JSON object of per-request provider settings
  (for example `audio_voice` for an audio preset); settings validate it against
  the provider plugin's declared option schema before saving, and the resolver
  passes it to every request the preset makes.
- When the agent names no preset, the resolver falls back to the `worker` role
  (the "Background task model" in Settings > Models). `AvailableWorkerModels`
  lists only the configured presets; `ResolveWorkerModel("")` returns
  `ErrNotFound` so the resolver applies the role.
- `SaveCatalog` and `GetCatalog` store cached model suggestion payloads (such
  as the reference model list) up to 4 MiB.

## Runtime limits and pruning thresholds

`GetRuntimeSettings` returns the saved settings, or these defaults when none
are saved (4 concurrent workers, 25 orchestrator tool calls, 20 default worker
tool calls / 600s default run time, 100 max worker tool calls / 3600s max run
time, 3 model retries, loop threshold 3, 2000 chunk tokens, 80% prune trigger,
60% prune target). `SetRuntimeSettings` enforces hard ceilings and requires
`1 <= PruneTargetPercent < PruneTriggerPercent <= 100`.
