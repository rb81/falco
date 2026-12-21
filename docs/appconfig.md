# Application and model configuration

`internal/appconfig` stores model-role bindings, named worker model presets,
cached model catalog suggestions, and configurable runtime limits in SQLite.

## Model roles and worker models

- `SetRole` and `GetRole` bind the `orchestrator` and `worker` roles to an
  existing `inference` plugin instance, model name, streaming flag (`Stream`,
  on by default in callers), and bounded JSON options object.
- `PutWorkerModel`, `ListWorkerModels`, `ResolveWorkerModel`, and
  `DeleteWorkerModel` manage ordered worker model presets with declared
  capabilities (for example `["text"]`; `image` and `audio` mark presets that make
  media and require the one-shot mode, see [artifacts](artifacts.md)). `ResolveWorkerModel` selects a named
  preset or falls back to the first ordered entry when `name` is empty.
  A preset also has a `Mode` (`agent`, the default, or `one-shot`) and optional
  `Notes` for the agent, and a `Structured` setting (`auto`, `on` or `off`) that
  overrides whether strict tools and a JSON reply format are requested. They are kept in the `worker_model_extras` table and
  removed with the preset.
  `Inputs` lists what the model can take in (`text` always, plus `image` and/or
  `audio`; none means text only), kept in the same table. A preset's `Options`
  is a bounded JSON object of per-request provider settings (for example
  `audio_voice` for an audio preset); settings validate it against the
  provider plugin's declared option schema before saving, and the resolver
  passes it to every request the preset makes.
- The built-in `general` worker (`GeneralWorker`) has no model of its own: it uses
  the main agent's model and is text in, text out, with tools. `AvailableWorkerModels`
  lists the presets followed by it (a preset named `general` replaces it);
  `ResolveWorkerModel("general")` finds it. It is never the default while a real
  preset exists, and `ListWorkerModels` (used by settings) does not include it.
- `SaveCatalog` and `GetCatalog` store cached model suggestion payloads (such
  as the reference model list) up to 4 MiB.

## Runtime limits and pruning thresholds

`GetRuntimeSettings` returns saved settings or defaults matching the core
policy (4 concurrent workers, 25 orchestrator tool calls, 20 default worker
tool calls / 600s default run time, 100 max worker tool calls / 3600s max run
time, 3 model retries, loop threshold 3, 2000 chunk tokens, 80% prune trigger,
60% prune target). `SetRuntimeSettings` enforces hard ceilings and requires
`1 <= PruneTargetPercent < PruneTriggerPercent <= 100`.
