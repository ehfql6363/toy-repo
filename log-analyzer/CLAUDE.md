# log-analyzer

A web log analyzer that runs on localhost. It must work inside an air-gapped network.

## Hard constraints

- **Go standard library only.** Add no third-party module: the binary must build and run offline.
- **Single binary.** The web UI lives in `web/` and is embedded with `embed`. Add no runtime file dependency.
- **Bind to localhost by default** (`127.0.0.1:8080`). Keep the Host/Origin checks in `internal/server`.
- **Every upload counts against the memory budget** (`-max-memory-mb`): decompressed bytes plus `store.EntryOverhead` per entry, checked while parsing and again when storing. A new way to load data must go through the same check.
- **AI features are optional.** AI is off unless `-ai-model` is set. Every non-AI feature must work when no model is running.
- **AI goes through one OpenAI-compatible client** (`internal/ai`). It talks to Ollama (`-ai-url http://127.0.0.1:11434/v1`, the default) or a company gateway (`-ai-url https://...`).
- **The API key is read only from the env var `LOG_ANALYZER_AI_KEY`.** Never accept it as a flag, never send it to the browser, never log it.
- **Only the question, the current time and the files' time ranges go to the AI. Log lines never do.** Sending log text (e.g. for a summary) needs the company's security policy confirmed first.
- **Times come from rules, not the model, when the rules can read them.** `internal/ai/when.go` reads Korean time words (어제 밤 11시쯤, 10분 전); small models got these wrong in tests. A model time is dropped when the question names no time. Keywords absent from every loaded log are dropped by the server. Words of the question that a loaded log holds (메일, an IP, W21) are added by the server, and the model's levels are never narrower than WARN/ERROR/FATAL: in tests a 3B model wrote "email" for 메일 and kept only ERROR when the incident was WARN.
- **Never trust the model's JSON.** `ai.parseFilter` validates every field; the UI only fills the search form so the user can see and edit it.

## Layout

```
main.go              flags, embedding, server start
internal/parser/     line parsing, format auto-detection, multi-line merging
internal/search/     filtering, regex matching, time-ordered merging across files, cause candidates (rare lines before an incident)
internal/store/      in-memory store of uploaded files
internal/ai/         OpenAI-compatible client: situation text -> search filter
internal/server/     HTTP API and security middleware
web/                 static UI (vanilla HTML/CSS/JS, no build step)
cmd/loggen/          test-log generator: ten realistic files with known incidents, times relative to now
packaging/           launchers copied into release zips (start.bat, start-with-ai.sh, ...)
build.sh             release zips for Windows, macOS, Linux into dist/
README.md            end-user guide in Korean; ships in every zip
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
./build.sh 0.1.0                                # release zips in dist/
go run ./cmd/loggen -out test-logs -mb 200       # ten test logs, 200 MB each, plus scenario.txt
./log-analyzer -ai-model qwen2.5:3b              # with local Ollama (thinking is turned off per request)
LOG_ANALYZER_AI_KEY=... ./log-analyzer -ai-url https://ai.example.local/v1 -ai-model <model>
```

## Conventions

- Parsing streams line by line; never read a whole file into memory just to split it.
- Parser tests are table-driven: one sample log line per row.
- No regex on the per-line hot path. Line formats are matched by the hand-written scanners in `internal/parser/scan.go`; plain-text search uses the literal matchers in `internal/search/match.go`. Regexes are used only when the user ticks "정규식".
- Each scanner or literal matcher has a reference regex in its `_test.go` file and a fuzz test that compares the two. When you change one, change its reference and run the fuzz test.
- In the UI, put log text into the DOM with `textContent` only, never `innerHTML`: log lines are untrusted input.
- UI text is Korean.
- README.md is for end users, not developers: keep it in Korean and update it when a flag, a message or a supported format changes.
- Launcher scripts in `packaging/` stay ASCII-only: cmd.exe misreads UTF-8 batch files.
