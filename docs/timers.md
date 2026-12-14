# Timers

`internal/timers` stores things to do later and runs them. It is a core service
with no knowledge of any provider.

- **Reminder:** text that comes back to the conversation at the due time.
- **Plugin action:** an instance, an operation and arguments. Only operations the
  plugin marks `schedulable` are accepted. When the timer fires the adapter checks
  the instance, access level and contact approvals again, so a timer can never do
  more than the agent could do at that moment.

The agent uses `timer_create`, `timer_list` and `timer_cancel`. The user lists
and cancels timers in Settings → Channels.

## Rules

- At most 100 pending timers; at most 366 days ahead; arguments up to 64 KiB;
  repeats at least every 5 minutes.
- A timer runs only after an atomic claim, so it never runs twice at once.
- A one-shot timer more than 10 minutes late is `missed`, not run. A repeating
  timer skips missed occurrences and waits for the next.
- The idempotency key is `timer-<id>-<run time>`, so a retry cannot send twice.
- A timer left `running` by a stopped process becomes `uncertain` and is not
  retried. Failed and uncertain results notify the conversation.
- Timers belong to their instance: uninstalling the plugin deletes them.
