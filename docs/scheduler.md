# Scheduler

The `scheduler` package runs queued workers and wakes idle conversations in
the background. It has two parts, both started by the application and both
stopped by cancelling their context.

## Worker pool

`scheduler.New(Config)` then `Run(ctx)` (both return an error on invalid
config).

- `Runner` runs one queued worker (`runner.Runner.RunNext`).
- `MaxWorkers` returns the concurrency limit. It is read on every cycle, so a
  change in the settings applies without a restart. Values below 1 are
  reported and no work starts; the hard cap is 64.
- `Recover` (use `workers.Store.Recover`) runs once at startup before any
  worker: workers left `running` by a stop or crash are put back in the queue
  with a note of their earlier progress, and their origin conversation is
  told; workers that failed as `interrupted` within the last 24 hours are
  requeued too. Queued workers are left as they are.
  If it fails, `Run` returns the error and starts nothing.
- `Notify()` wakes the pool at once and never blocks. Pass it to the gateway
  with `orchestrator.WithSpawnNotify`. The pool also checks every `Poll`
  (two seconds by default) and whenever a run ends.
- `OnRun(workerID, err)` is called after every run (use it to wake the
  conversation). `OnError(err)` receives infrastructure errors such as a
  failed claim; those are retried only at the next poll, so a broken database
  cannot make the pool spin.
- `Run` returns after all started runs have finished. Cancelling the context
  stops the runs, and the runner records them as interrupted.

The pool never runs more workers than `MaxWorkers`. When the limit is lowered,
running workers finish; no new ones start until fewer than the limit run.

## Waker

`scheduler.NewWaker(WakerConfig)` then `Run(ctx)` (both return an error on
invalid config). `Conversations` is the `orchestrator.Loop` or a wrapper around
it (the application passes its autopilot controller).

- `Wake(conversationID)` asks for a run. Call it after storing a user message.
  It never blocks. A run starts only if the conversation has pending messages
  or worker completions, so a spurious wake does not call the model.
- `WakeWorker(ctx, workerID)` wakes the conversation that created the worker.
  Call it from the pool's `OnRun`. It needs `Origin` (`workers.Store.Origin`).
- Only one run per conversation exists at a time. A wake during a run causes
  one more check when the run ends. The loop's own exclusive claim still
  protects against other processes; a "busy" error from it is passed to
  `OnError` (the application chooses to ignore it).
- At startup and every `Sweep` (30 seconds by default) the waker also wakes
  all conversations with pending messages, which covers restarts and missed
  wake-ups. A run that fails is reported through `OnError` and is not retried
  immediately. If its messages are still undelivered, the next sweep (within
  30 seconds) wakes the conversation again; once delivered, it wakes only on
  new messages or worker completions.
- `MaxRuns` (default 4) bounds simultaneous conversation runs; a value above
  64 is rejected.

## Startup order

1. Open the database and build the runner, gateway and loop.
2. Start the pool (it recovers interrupted workers first).
3. Start the waker; its startup sweep resumes pending conversations.

## Database note

`storage.Open` begins every transaction with the write lock. Without it,
background workers and the orchestrator writing at the same time could fail
with "database is locked" in transactions that read before writing.
