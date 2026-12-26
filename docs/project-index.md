<!-- How the generated project index (docs/INDEX.md) works and when to regenerate it. -->
# Project index

`docs/INDEX.md` is a map of the repository: every Go package under `cmd/` and
`internal/` with a one-line
purpose and its docs, the front-end and plugin file names, and every doc with a
one-line summary. It exists so a person or an AI agent can find the right files
without searching the whole tree. It is generated; never edit it by hand.

## Use it

Read `docs/INDEX.md` first, pick the package and docs for your task, and open
only those. Search the tree only when the index does not answer the question.

## Regenerate it

From the repository root:

```sh
go run ./cmd/mkindex          # rewrite docs/INDEX.md
go run ./cmd/mkindex -check   # exit 1 if it is out of date, change nothing
```

Run it, and commit the result with your change, whenever you:

- add, remove or rename a Go package, doc or front-end file;
- change a package comment, a file's header comment, or a doc's title, leading
  `<!-- -->` comment or first paragraph.

The output has no dates or other changing data, so it only changes when the
repository does.

## Where the text comes from

- **Package**: the package comment (`// Package x ...`); else the header comment
  of `doc.go` or of the file named after the directory; else of the first
  non-test file; else of the first test file. Only the first sentence is kept,
  cut to 110 characters. Give every package a clear first sentence.
- **Docs column**: the doc named after the directory, then any `docs/x.md`
  mentioned in the package's non-test comments, at most three in total.
- **Doc summary**: the leading `<!-- ... -->` comment if the file has one, else
  the first plain paragraph after the title.
- **Front-end and plugin files**: names only, for every `.js`, `.css` and `.html`
  file (except `*.test.*`) in a folder under `cmd/` or `internal/`.
- Folders named `testdata` or `node_modules`, and hidden folders, are skipped.

## Code

`cmd/mkindex` is one source file, `main.go`, using only the standard library
(`go/parser` for Go comments; `-root` points it at another tree). `cmd/mkindex/main_test.go` checks the output on a small fixture tree,
that two runs give the same text, and that `-check` fails on a stale index.
