# Falco

Falco is an open-source personal agent system in early development.

The current components store bounded, searchable text results and durable
worker state in SQLite. There is no worker executor or application interface yet.

## Requirements

Go 1.26 or newer is required to build and test the current code.

## Development

Run the tests and checks from the project directory:

```sh
go test ./...
go vet ./...
```

The [storage guide](docs/storage.md) and [worker guide](docs/workers.md)
describe the components and their current limitations.

## License

Apache License 2.0. See [LICENSE](LICENSE).
