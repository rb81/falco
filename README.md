# Falco

Falco is a personal AI agent that runs on your own computer. You chat with it
in your browser; for bigger jobs it starts background tasks you can follow on
the Tasks page. Your data, keys and chat history stay on your machine.
Connected services receive data only when you use them.

## What it does

- **Chat** with an AI model you choose — OpenRouter, OpenAI, Ollama or any
  OpenAI-compatible provider. The model must support tool calls.
- **Background tasks** for bigger jobs: research, file processing, multi-step
  work. Follow progress live, add context or stop a task mid-run.
- **Approval gates** for anything sensitive: outgoing messages to new
  recipients, incoming mail from unknown senders, file deletions and contact
  changes all wait for your decision on the Review page.
- **Workspaces** group chats with their own instructions for the agent.
- **Library** stores your reference files; the agent searches and reads them
  when relevant.
- **Memory** keeps facts the agent should remember across conversations.
- **Voice mode** talks and listens locally — speech models run in your browser,
  no audio leaves your device.
- **Plugins** add capabilities: file storage (WebDAV, SFTP), email (SMTP/IMAP),
  calendars (CalDAV), web search (Exa), tool servers (MCP) and more.
- **Timers and autopilot** schedule reminders and let long tasks run past
  per-run limits.

## How it works

Falco is a single binary with an embedded web interface. It listens on
`127.0.0.1:8484` by default — only your computer can reach it. All data lives
in one directory (`~/.local/share/falco` by default): a SQLite database, your
Library files, and encrypted secrets. The browser talks to the binary over a
local HTTP API protected by a session cookie and CSRF tokens.

When the agent needs a capability it does not have built in, it calls a
**plugin** through an **adapter**. The adapter owns the rules — which operations
exist, what access levels mean, what limits apply. The plugin declares its
capabilities within those rules. This keeps third-party code contained.

## Install

### One command (macOS and Linux)

```sh
curl -fsSL https://raw.githubusercontent.com/rb81/falco/main/install.sh | sh
```

This downloads the latest release for your computer, verifies its checksum,
and installs `falco` to `~/.local/bin`. To update an existing installation,
re-run it with `--upgrade`; on Linux, `--systemd` also enables auto-start:

```sh
curl -fsSL https://raw.githubusercontent.com/rb81/falco/main/install.sh | sh -s -- --upgrade
```

### Windows (PowerShell)

```powershell
irm https://github.com/rb81/falco/releases/latest/download/falco-windows-amd64.exe -OutFile "$env:USERPROFILE\falco.exe"
```

(On an ARM64 Windows device, use `falco-windows-arm64.exe` in the address.)
Then run `falco.exe` from your user folder.

### From source (requires Go 1.26+)

```sh
git clone https://github.com/rb81/falco
cd falco
go run ./cmd/falco
```

Then open <http://127.0.0.1:8484> in your browser.

A container image is published with each release (`ghcr.io/rb81/falco`,
Podman and Docker) — see [docs/containers.md](docs/containers.md) for the
registry facts and a reference Podman deployment.

### First-time setup

1. Falco asks you to choose a password (at least 15 characters). There is no
   email recovery, so keep it safe.
2. Open **Settings → Models** and choose **Add a provider**. Pick your provider,
   paste your API key and confirm you trust it.
3. Under **Main model**, the model list fills in by itself. Choose one and press
   **Test and save**. Falco checks that the model can reply and call tools
   before it saves.
4. Go to **Chat** and say hello.

## Using Falco

- **Chat**: Enter sends, Shift+Enter adds a new line. **Stop** ends a reply in
  progress. Hover a message for **Copy**, **Edit and resend** and **Retry**.
  Rename or delete a chat from its header. Deleting removes the chat, its
  background tasks and their history for good; records kept by plugins, such as
  sent mail, stay. Details: [docs/chat-deletion.md](docs/chat-deletion.md).
- **Workspaces**: group chats in the sidebar. Each workspace can have its own
  instructions for the agent in its chats (never for workers). Create one with
  **+** next to *Workspaces*. See [workspaces](docs/workspaces.md).
- **Tasks**: a table of the agent's background work. Open one to read the brief
  and result, follow what the worker did, add context or stop it. A badge shows
  whenever tasks are running.
- **Review**: outgoing messages held because a recipient is not approved yet,
  and incoming messages the safety check held back. Approve, discard or decide
  later. See [channels](docs/channels.md) and [guardian](docs/guardian.md).
- **Contacts**: people the agent writes to or hears from, each with their
  addresses and approval status. See [contacts](docs/contacts.md).
- **Timers**: reminders and scheduled actions the agent has set. See
  [timers](docs/timers.md).
- **Files**: connect WebDAV or SFTP storage as a file account; local files live
  in the Library. See [files](docs/files.md).
- **Memory**: a bank of things the agent was told to keep. Only the agent sees
  them, never workers. See [memory](docs/memory.md).
- **Voice mode**: talk to the agent and hear short spoken replies. Speech
  recognition and voices are small open models that run in your browser after a
  one-time, hash-checked download. See [voice](docs/voice.md).

### Settings

- **Voice**: pick the speech models, voice and speed; download or delete models.
- **Agent**: the name, description, personality and standing rules.
- **Memory**: the suggestion switch and how many memories are suggested.
- **Models**: providers, the main model, the default worker model, and named
  worker models. A one-shot preset can make **images or audio**.
- **Tools**: tool servers (MCP). Each tool must be approved before the agent may
  use it. Web search through Exa is built in.
- **Calendars**: CalDAV accounts with per-account access levels.
- **Skills**: built-in abilities and your preferences for them.
- **Advanced**: limits and how long chats are shortened. The defaults suit most
  people.

## Long tasks

Open **Autopilot** in the chat's top bar to let the agent keep going past its
per-run limits until the task is done or you press **Stop**. You can set an
optional token budget and time budget. Autopilot never approves anything for
you. See [autopilot](docs/autopilot.md).

## Options

| Flag | Meaning |
| --- | --- |
| `-data DIR` | Where Falco keeps its data. Default `~/.local/share/falco`. |
| `-listen ADDR` | Address to listen on, written `host:port`. Default `127.0.0.1:8484` (this computer only). |
| `-origin URL`, `-tls-cert FILE`, `-tls-key FILE` | Required together for direct HTTPS access from other computers. |
| `-behind-proxy` | Serve HTTP to a [trusted TLS-terminating reverse proxy](docs/web.md#reverse-proxy) instead of serving TLS directly. Requires an explicit HTTPS `-origin`. |

## For developers

```sh
go test ./...
go vet ./...
```

Technical notes for each part of the code are in [docs](docs/INDEX.md). Start
with [Web server and application](docs/web.md). Rules for AI agents working on
the codebase are in [AGENTS.md](AGENTS.md). To write a plugin, see
[Writing a plugin](docs/writing-plugins.md).

## License

Apache License 2.0. See [LICENSE](LICENSE).
