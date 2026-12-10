# log-analyzer

A web log analyzer that runs on localhost. It must work inside an air-gapped network.

## Hard constraints

- **Go standard library only.** Add no third-party module: the binary must build and run offline.
- **Single binary.** The web UI lives in `web/` and is embedded with `embed`. Add no runtime file dependency.
- **Bind to localhost by default** (`127.0.0.1:8080`). Keep the Host/Origin checks in `internal/server`.
- **Every upload counts against the memory budget** (`-max-memory-mb`): decompressed bytes plus `store.EntryOverhead` per entry, checked while parsing and again when storing. A new way to load data must go through the same check.
- **AI features are optional** (planned: Ollama over localhost HTTP). Every non-AI feature must work when no model is running.

## Layout

```
main.go              flags, embedding, server start
internal/parser/     line parsing, format auto-detection, multi-line merging
internal/search/     filtering, regex matching, time-ordered merging across files
internal/store/      in-memory store of uploaded files
internal/server/     HTTP API and security middleware
web/                 static UI (vanilla HTML/CSS/JS, no build step)
```

## Commands

```bash
go test ./...                                   # all tests
go test -run=^$ -fuzz=FuzzParse -fuzztime=30s ./internal/parser
go test -run=^$ -fuzz=FuzzScanAppStamp -fuzztime=30s ./internal/parser   # scanner vs reference regex
go test -run=^$ -fuzz=FuzzScanAccess -fuzztime=30s ./internal/parser
go test -run=^$ -fuzz=FuzzLiteralMatchers -fuzztime=30s ./internal/search
go test -run=^$ -fuzz=FuzzWholeWord -fuzztime=30s ./internal/search
go test -run=^$ -bench=. ./internal/parser ./internal/search
go vet ./...
go build -o log-analyzer .
```

## Conventions

- Parsing streams line by line; never read a whole file into memory just to split it.
- Parser tests are table-driven: one sample log line per row.
- No regex on the per-line hot path. Line formats are matched by the hand-written scanners in `internal/parser/scan.go`; plain-text search uses the literal matchers in `internal/search/match.go`. Regexes are used only when the user ticks "정규식".
- Each scanner or literal matcher has a reference regex in its `_test.go` file and a fuzz test that compares the two. When you change one, change its reference and run the fuzz test.
- In the UI, put log text into the DOM with `textContent` only, never `innerHTML`: log lines are untrusted input.
- UI text is Korean.
