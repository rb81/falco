# Autopilot

Lets one chat keep working on a long task without you pressing "continue".

## What it does

A chat run stops at its limits (model calls, tool calls or time). Normally the
chat then waits for you. With autopilot on, the app sends a short continue
message and runs the agent again. This repeats until:

- the agent gives a final answer (autopilot stays on for the next task),
- you press **Stop**,
- a token or time budget you set is used up,
- a run fails, the agent repeats the same step, or the chat cannot fit its
  context. Autopilot then turns itself off and shows the reason.

## What it does not do

It never approves anything. Held mail, contact changes, tool approvals and
sender review still wait for you. It only restarts runs that ended at a limit.

## Budgets

Both are optional; zero means no limit. Tokens count the agent and its
workers from the moment autopilot is turned on. If usage cannot be read, the
token budget counts as used up. Time is capped at 720 hours.

## Code

- `internal/autopilot`: the settings store (`conversation_autopilot`) and the
  `Controller` that wraps the chat loop.
- `GET`/`PUT /api/conversations/{id}/autopilot`: `PUT` takes `enabled`,
  `max_tokens`, `max_hours`; `GET` returns those plus `runs`, `used_tokens`,
  `reason`.
- While autopilot is on, the agent gets an extra fixed instruction (a
  `developer`-role message named `autopilot`) to keep going and resume stopped
  workers.
- Very long chats keep working: see [context pruning](ctxprune.md).
