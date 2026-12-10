# log-analyzer

A web log analyzer that runs on localhost. It must work inside an air-gapped network.

## Hard constraints

- **Go standard library only.** Add no third-party module: the binary must build and run offline.
- **Single binary.** The web UI lives in `web/` and is embedded with `embed`. Add no runtime file dependency.
- **Bind to localhost by default** (`127.0.0.1:8080`). Keep the Host/Origin checks in `internal/server`.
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
go test -run=^$ -bench=. ./internal/parser
go vet ./...
go build -o log-analyzer .
```

## Conventions

- Parsing streams line by line; never read a whole file into memory just to split it.
- Parser tests are table-driven: one sample log line per row.
- In the UI, put log text into the DOM with `textContent` only, never `innerHTML`: log lines are untrusted input.
- UI text is Korean.
