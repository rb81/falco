# Falco

Falco is an open-source personal agent system in early development.

The results store is the first component. It stores bounded, searchable text
results in SQLite. There is no application interface yet.

## Requirements

Go 1.26 or newer is required to build and test the current code.

## Development

Run the tests and checks from the project directory:

```sh
go test ./...
go vet ./...
```

The [storage guide](docs/storage.md) describes the results package and its
current limitations.

## License

Apache License 2.0. See [LICENSE](LICENSE).
