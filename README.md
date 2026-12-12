# Falco

Falco is an open-source personal agent system in early development.

The current components store bounded, searchable text results and durable
worker state and ordered messages in SQLite. A worker executor is tested with
model and tool doubles, alongside an internal orchestrator gateway and bounded
conversation loop. Real integrations and an application interface are not
available yet.

## Requirements

Go 1.26 or newer is required to build and test the current code.

## Development

Run the tests and checks from the project directory:

```sh
go test ./...
go vet ./...
```

The [storage guide](docs/storage.md), [worker guide](docs/workers.md) and
[executor guide](docs/runner.md) describe their current limitations. The
[orchestrator guide](docs/orchestrator.md) covers internal operations.
The [inbox guide](docs/inbox.md) explains message delivery and its limits.
The [redaction guide](docs/redaction.md) describes the standalone exact-match
utility and its limitations. The [Chat Completions codec guide](docs/chat-completions.md)
describes the isolated protocol mapping, with no network integration.
The [tool dispatcher guide](docs/tool-dispatch.md) describes the default-deny
worker authorization foundation and its integration limits.

## License

Apache License 2.0. See [LICENSE](LICENSE).
