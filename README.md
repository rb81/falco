# Falco

Falco is an open-source personal agent system in early development.

The current components store bounded, searchable text results and durable
worker state and ordered messages in SQLite. A worker executor is tested with
model and tool doubles, alongside an internal orchestrator gateway and bounded
conversation loop. `cmd/falco` runs them behind a local web interface.

## Requirements

Go 1.26 or newer is required to build and test the current code.

## Running

```sh
go run ./cmd/falco   # then open http://127.0.0.1:8484 and set an administrator password
```

The server listens on loopback only unless you give TLS files and an origin.
See [Web server and application](docs/web.md) for flags, security model and
limitations.

## Development

Run the tests and checks from the project directory:

```sh
go test ./...
go vet ./...
```

## Documentation

The guides in [docs](docs) document the current components and their boundaries:

- [Storage and migrations](docs/storage.md)
- [Administrator authentication](docs/auth.md)
- [Encrypted secret storage](docs/secrets.md)
- [Known-secret redaction](docs/redaction.md)
- [Outbound HTTPS egress](docs/http-egress.md)
- [Plugin metadata parser](docs/plugin-metadata.md)
- [Plugin runtime](docs/plugin-runtime.md)
- [Plugin registry and instances](docs/plugins.md)
- [Application and model configuration](docs/appconfig.md)
- [Skills store](docs/skills.md)
- [Editable agent instructions](docs/instructions.md)
- [External tool authorization](docs/tool-policy.md)
- [Worker tool dispatcher](docs/tool-dispatch.md)
- [Worker storage](docs/workers.md)
- [Worker executor](docs/runner.md)
- [Message inbox and transcript search](docs/inbox.md)
- [Orchestrator operations](docs/orchestrator.md)
- [Chat Completions codec](docs/chat-completions.md)
- [Web server and application](docs/web.md)

## License

Apache License 2.0. See [LICENSE](LICENSE).
