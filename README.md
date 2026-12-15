# Falco

Falco is a personal AI agent that runs on your own computer. You chat with it
in your browser. For bigger jobs it starts background tasks, which you can
follow on the Tasks page. Your data, keys and chat history stay on your
machine.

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
  Rename or delete a chat from its header.
- **Tasks**: a table of the agent's background work (chat, task number, status,
  start time). Open one to read the brief and result, follow what the worker
  did, add context or stop it. A badge shows whenever tasks are running.
  Chats get a short title automatically.
- **Settings**
  - **Agent**: the name, description, personality and standing rules.
  - **Models**: providers, the main model, the default worker model, and named
    worker models.
  - **Tools**: tool servers (MCP). A green light means connected. Each tool must
    be approved before the agent may use it. Web search through Exa is built
    in; add its key if you have one.
  - **Calendars**: CalDAV accounts. For each, you choose whether the agent may
    only read, also add and edit events, or also delete them.
  - **Skills**: built-in abilities and your preferences for them.
  - **Advanced**: limits and how long chats are shortened. The defaults suit
    most people.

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

## License

Apache License 2.0. See [LICENSE](LICENSE).
