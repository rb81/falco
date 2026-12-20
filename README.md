# Falco

Falco is a personal AI agent that runs on your own computer. You chat with it
in your browser. For bigger jobs it starts background tasks, which you can
follow on the Tasks page. Keys and chat history are stored on your machine;
connected services receive data when you use them.

## What you need

- A computer running Linux, macOS or Windows.
- [Go](https://go.dev/dl/) 1.26 or newer, to build and run it.
- An account with an AI provider such as [OpenRouter](https://openrouter.ai),
  OpenAI, or a local server such as Ollama. The provider's model must support
  tool calls.

## Start Falco

```sh
go run ./cmd/falco
```

Then open <http://127.0.0.1:8484> in your browser.

The first time, Falco asks you to choose a password (at least 15 characters).
There is no email recovery, so keep it safe.

## First-time setup

1. Open **Settings → Models** and choose **Add a provider**. Pick your provider,
   paste your API key and confirm you trust it.
2. Under **Main model**, the model list fills in by itself. Choose one and press
   **Test and save**. Falco checks that the model can reply and call tools
   before it saves.
3. Go to **Chat** and say hello.

## Using Falco

- **Chat**: Enter sends, Shift+Enter adds a new line. **Stop** ends a reply in
  progress. Hover a message for **Copy**, **Edit and resend** and **Retry**.
  Rename or delete a chat from its header. Deleting removes the chat, its
  background tasks and their history for good; records kept by plugins, such as
  sent mail, stay. Deleting many chats runs in the background with a progress
  bar. Details: [docs/chat-deletion.md](docs/chat-deletion.md).
- **Workspaces**: group chats in the sidebar. Each workspace can have its own
  instructions for the agent in its chats (never for workers). Create one with
  **+** next to *Workspaces*, start a chat in it, move a chat with the folder
  button in its header, and change or delete it from its gear button. Deleting
  a workspace keeps its chats. See [workspaces](docs/workspaces.md).
- **Tasks**: a table of the agent's background work (chat, task number, status,
  start time). Search by chat, brief or task number, and use **Show** to see
  all tasks, those working or waiting, those done, or those stopped or failed.
  Open one to read the brief and result, follow what the worker did, add
  context or stop it. **Search what workers found** looks for words in the
  results of finished tasks. A badge shows whenever tasks are running.
  Chats get a short title automatically.
- **Review**: two tabs, each with a count. **Waiting for you** lists outgoing
  messages held because a recipient is not approved yet. **Quarantined** lists
  incoming messages the safety check held back; the agent cannot see them. Press
  **Review** on a row to read the whole message. A held message can be
  **Approved and sent** (this also approves its recipients), **Discarded** or
  left with **Decide later**. A quarantined one can be **Released to the agent**,
  **Discarded**, or its sender blocked and the message discarded. See
  [channels](docs/channels.md) and [guardian](docs/guardian.md).
- **Contacts**: people the agent writes to or hears from, each with their
  addresses. Search by name, address, label or note, and filter by group. For
  each address you see its status (approved, waiting for a decision or blocked)
  and whether it is an **approver**, someone who may approve messages for the
  agent. Use the icons on a row to approve, block, make or remove an approver,
  edit the label or delete it. **Add a person** and **Add an address** create
  new entries. When the agent asks to edit or delete a contact, the change waits
  here (or in the approval dialog) until you approve or discard it. See
  [contacts](docs/contacts.md).
- **Timers**: reminders and scheduled actions the agent has set, with name,
  schedule (once or every so often), next run and status (scheduled, running,
  done, failed, outcome unknown, missed or cancelled). Cancel a scheduled one
  with **Cancel**. See [timers](docs/timers.md).
- **Files**: connect optional file storage and browse, upload or download files
  where supported. Managed local storage requires Linux; remote connections
  have their own limits and approval requirements. See [files](docs/files.md).
- **Memory**: a bank of things the agent was told to keep or chose to keep.
  Falco suggests the few that may matter with each message. Only the agent sees
  them, never workers. Review, edit, promote, archive or delete them on
  the Memory page; the suggestion settings are in Settings > Memory. See [memory](docs/memory.md).
- **Voice mode**: talk to the agent and hear short spoken replies. Speech
  recognition and voices are small open models that run in your browser after a
  one-time, hash-checked download; no audio goes to any third party. See
  [voice](docs/voice.md) and [voice plugins](docs/voice-plugins.md).
- **Settings**
  - **Voice**: pick the speech models, voice and speed; download or delete models.
  - **Agent**: the name, description, personality and standing rules.
  - **Memory**: the suggestion switch and how many memories are suggested with
    each message. Manage the memories themselves on the Memory page.
  - **Models**: providers, the main model, the default worker model, and named
    worker models. A one-shot preset can make **images or audio**; the files are
    saved with the task and shown in the chat and on the Tasks page. See
    [artifacts](docs/artifacts.md).
  - **Tools**: tool servers (MCP). A green light means connected. Each tool must
    be approved before the agent may use it. Web search through Exa is built
    in; add its key if you have one.
  - **Calendars**: CalDAV accounts. For each, you choose whether the agent may
    only read, also add and edit events, or also delete them.
  - **Skills**: built-in abilities and your preferences for them.
  - **Advanced**: limits and how long chats are shortened. The defaults suit
    most people.

## Long tasks

Open **Autopilot** in the chat's top bar to let the agent keep going past its
per-run limits until the task is done or you press **Stop**. You can set an
optional token budget and time budget; by default there is no limit. Autopilot
never approves anything for you. See [autopilot](docs/autopilot.md).

## Options

| Flag | Meaning |
| --- | --- |
| `-data DIR` | Where Falco keeps its data. Default `~/.local/share/falco`. |
| `-listen ADDR` | Address to listen on. Written `host:port`. Default `127.0.0.1:8484` (this computer only). |
| `-origin URL`, `-tls-cert FILE`, `-tls-key FILE` | Needed together to make Falco reachable from other computers. Use HTTPS. |

## For developers

```sh
go test ./...
go vet ./...
```

Technical notes for each part of the code are in [docs](docs). Start with
[Web server and application](docs/web.md).

Smaller modules: [autopilot](docs/autopilot.md), [artifacts](docs/artifacts.md), [results](docs/results.md), [usage](docs/usage.md),
[worker tools](docs/worker-tools.md), [tool-call IDs](docs/tool-call-ids.md),
[now context](docs/now-context.md) and
[architecture rules](docs/architecture-rules.md).

## License

Apache License 2.0. See [LICENSE](LICENSE).
