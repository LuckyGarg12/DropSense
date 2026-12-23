# DropSense

DropSense organizes a folder such as Downloads into a separate, browsable tree of symbolic links. The Go CLI can sync once or watch for changes. Optional local AI adds topic folders, content search, and answers with page or slide citations.

```text
Downloads/                              DropSenseView/
├── lecture.pptx                        ├── Documents/
├── networking-notes.pdf                │   └── Academics/
└── setup.msi                           │       └── Computer Networking/
                                        │           ├── lecture.pptx
                                        │           └── networking-notes.pdf
                                        └── Installers/
                                            └── setup.msi
```

This example shows one possible result after AI routing. Without AI, both documents appear directly under `Documents`.

**DropSense leaves the originals in place.** Moving or deleting a link changes the view. Opening a link and editing its contents changes the original file.

## Quick start

Install [Go 1.26 or later](https://go.dev/doc/install). On Windows, enable Developer Mode or run with permission to create symbolic links. The examples use PowerShell from the repository root.

```powershell
git clone https://github.com/LuckyGarg12/DropSense.git
Set-Location DropSense
go build -o build/dropsense.exe ./cmd/dropsense
.\build\dropsense.exe --source "$HOME\Downloads"
```

Open `DropSenseView` to see the result. DropSense creates `dropsense.db` in the working directory to remember file identities, links, and manual changes. For a local test collection, substitute `tmp/downloads` for `"$HOME\Downloads"` throughout the examples.

To keep the view up to date, run the watcher. Press **Ctrl+C** to stop it.

```powershell
.\build\dropsense.exe --source "$HOME\Downloads" --watch
```

| Option | Default | Behavior |
| --- | --- | --- |
| `--source` | Required for sync and indexing | Scans files directly inside this directory. Source subfolders are excluded. |
| `--view` | `./DropSenseView` | Holds the organized links. The watcher monitors its subfolders recursively. |
| `--db` | `./dropsense.db` | Stores SQLite state and any indexed content. |
| `--watch` | Off | Runs an initial sync and then listens for filesystem changes. |
| `--debounce` | `2s` | Waits for a quiet interval after changes before syncing. |
| `--ai` | Off | Enables indexing and topic routing during a sync or watch session. |

Keep the view and database **outside the source directory**. Use a dedicated view and one database per source/view pair. Relative paths resolve from the working directory. If you change `--db`, pass the same path to every command, including search and ask. Keep `--view` consistent across sync, indexing, and preview.

## How sync handles changes

- **New files** go into Documents, Images, Data, Media, Archives, Installers, or Other based on extension and detected content type. The scanner ignores dotfiles, editor locks, backups, and incomplete downloads.
- **Renaming a source file** updates its active link's filename and target while preserving the folder. DropSense uses OS file identity and SHA-256 to recognize offline changes.
- **Moving or renaming a link** inside the view marks it as manually placed. Automatic routing leaves it there. Deleting the link records its removal so later syncs do not recreate it.
- **Identical files** share one visible link per source directory. If its target disappears, DropSense switches to a remaining copy. Removing the last copy prunes the link.
- **Editing content** invalidates the old index and queues the new version for analysis. Unchanged files reuse cached metadata.

## Enable local AI

The Go-only workflow above needs neither Python nor Ollama. For AI features, install Python 3.13 and [Ollama](https://ollama.com/). With Ollama running, prepare the environment once.

```powershell
python -m venv .venv
.\.venv\Scripts\python.exe -m pip install -r ai-service/requirements.txt
ollama pull qwen2.5:3b
ollama pull nomic-embed-text:v1.5
```

**Terminal 1** runs the Python service. Its source must match the directory used by Go.

```powershell
.\.venv\Scripts\python.exe ai-service/server.py --source "$HOME\Downloads"
```

**Terminal 2** runs a one-time sync and processes available indexing jobs.

```powershell
.\build\dropsense.exe index --source "$HOME\Downloads"
.\build\dropsense.exe index --status
```

For continuous indexing, use the following command instead of the one-time run. Stop any previous watcher for this source first.

```powershell
.\build\dropsense.exe --source "$HOME\Downloads" --watch --ai
```

The watcher creates rule-based links immediately. A separate Go worker calls Python over gRPC for extraction, OCR, summaries, tags, embeddings, and routing suggestions. Go owns SQLite and all changes to the view. If the AI service goes offline, the watcher continues syncing and retries indexing when the service returns.

### Configuration and privacy

| Setting | Default | Purpose |
| --- | --- | --- |
| Python `--port` and Go `--ai-port` | `50051` | Match these ports if the default is occupied. The service binds to loopback. |
| Ollama endpoint | `127.0.0.1:11434` | Runs local inference. |
| `DROPSENSE_LLM_MODEL` | `qwen2.5:3b` | Generates summaries, tags, route proposals, and answers. |
| `DROPSENSE_EMBED_MODEL` | `nomic-embed-text:v1.5` | Produces 768-dimensional embeddings. Rebuild the index when switching models. |
| `SOFFICE` | System lookup | Optional path to LibreOffice for legacy PowerPoint conversion. |

Set environment variables in the Python terminal before starting the service. Restart both processes after updating the shared gRPC contract.

**Keep the database private.** Extracted passages, speaker notes, summaries, and file paths are stored locally in plaintext. Keep the database, its WAL files, and the generated view out of version control. Use the local services on a trusted machine.

### Supported content

| Files | What gets indexed |
| --- | --- |
| PDF | Page text, with OCR for sparse text or repeated watermarks on scanned pages |
| PPTX | Slide text, tables, accessible chart labels, speaker notes, and OCR of embedded pictures |
| PPT | Temporary conversion to PPTX using [LibreOffice](https://www.libreoffice.org/) |
| DOCX | Paragraphs and tables |
| TXT, Markdown, CSV, JSON | UTF-8 text |
| PNG, JPG, JPEG, WebP | Text recognized by RapidOCR |

Unsupported formats, empty extractions, and files larger than 50 MiB are skipped by the indexer. Their filenames remain searchable after sync. Indexing stops at 200 sections or 100,000 extracted characters. Truncated results are marked in `source_files.ai_partial`. Diagrams without legible text may yield little searchable content.

## Find files or ask a question

Run these commands from the same working directory as the sync, or specify the database with `--db`.

```powershell
.\build\dropsense.exe search "network protocols" --limit 5
.\build\dropsense.exe ask "How does TCP slow start work?"
```

**Search** lists unique filenames and full original paths. Direct filename matches come first. For non-exact queries, DropSense also searches indexed text using SQLite FTS5 BM25 and vector cosine similarity, then combines the rankings with reciprocal rank fusion. Filename and keyword search still work when query embeddings are unavailable.

**Ask** streams a direct answer from local Ollama using retrieved passages. The source list includes only cited passages, with filenames and locations such as page or slide numbers. Check important claims against the originals. Answer generation requires the Python service and Ollama.

Both commands accept `--source` to filter by source directory. Put the quoted query immediately after the command, before flags. `--limit` defaults to 10 files for search. Ask uses at most six passages and at most three per file.

## Review and manage routing

Run these commands after indexing. Stop the watcher before running a separate command that changes the queue or view.

| Command after `dropsense.exe` | Effect |
| --- | --- |
| `index --status` | Checks Python service health and lists counts by indexing state. |
| `index --history` | Shows the latest 50 recorded routing decisions, including paths and reasons. |
| `index --preview --source DIR` | Scores eligible indexed files without claiming jobs or moving links. |
| `index --preview --source DIR --file "lecture.pptx"` | Previews one indexed filename. |
| `index --reroute --source DIR` | Syncs and reconsiders active automatic placements using cached embeddings. |
| `index --file "lecture.pptx" --source DIR` | Reanalyzes one tracked, automatically managed file. |
| `index --retry-failed --source DIR` | Requeues failed jobs and processes available work. |
| `index --rebuild --source DIR` | Requeues files for full analysis, including new embeddings. |

Without `--source`, `--retry-failed` and `--rebuild` update the queue across the database and report counts. Run an indexer or AI watcher to process that work.

**Preview and reroute can differ.** Preview uses the current folder tree and may populate derived caches. During a real batch, later files can reuse folders created for earlier files. Rerouting preserves manual placements and removed links. It does not delete old folders.

### How topic folders are chosen

AI routing adds up to two levels under Documents and Images. CSV and JSON files can be indexed while staying in Data.

1. The service proposes topics from file metadata and content without seeing existing folder names. Up to two similar documents can supply a shared subject.
2. Go compares the document's normalized chunk embeddings with existing and proposed folder profiles. Manual placements and strong previous matches help refine existing profiles.
3. A new general topic needs support from another distinct, automatically managed file still in the base category. A previously deferred file can be reconsidered when that topic becomes available. Résumés, invoices, receipts, certificates, and bank statements can receive a purpose folder individually.
4. Names, aliases, and profile similarity help suppress duplicates. Uncertain decisions leave the current placement unchanged.

The current score thresholds are **0.65 for reuse** and **0.76 for creation**. A new topic must beat an eligible existing destination by at least 0.05. These are experimental ranking scores. Use `[AI SCORES]`, `[AI ROUTE]`, and `[AI KEEP]` in the console to inspect decisions.

### Troubleshooting

- **No links appear.** Check symlink permissions, the source path, and whether the files are inside a nested source folder.
- **The AI service reports OFFLINE.** Start the Python process and check that its port matches the CLI. The AI watcher checks for health changes every ten seconds.
- **The service reports SERVING but inference fails.** The health check covers Python. Check Ollama separately with `ollama list`, verify both models are installed, and inspect the Python logs.
- **Search returns filenames but ask has no evidence.** Check `index --status` and confirm the file format, extracted text, and database path.

## Development

| Location | Responsibility |
| --- | --- |
| `cmd/dropsense` | CLI commands, flags, and shutdown |
| `internal/scanner`, `internal/rules` | Concurrent inspection, identity, hashing, and rule-based categories |
| `internal/syncer`, `internal/watcher` | Reconciliation, link recovery, and filesystem events |
| `internal/store` | Pure-Go SQLite, migrations, chunk storage, and FTS5 |
| `internal/ai`, `internal/search` | Background indexing, folder ranking, retrieval, and answer streaming |
| `ai-service` | Python gRPC service, extraction, OCR, and Ollama integration |
| `proto/ai.proto`, `internal/pb` | Shared service contract and generated Go bindings |

Run the Go and Python checks from the repository root. The race detector requires a supported Go race toolchain.

```powershell
go test ./...
go vet ./...
go test -race ./...
.\.venv\Scripts\python.exe -m unittest discover -s ai-service
```

With the CLI built and Ollama running, the optional live smoke test creates a temporary presentation and checks indexing, folder reuse, search, and a cited answer.

```powershell
.\.venv\Scripts\python.exe -X utf8 ai-service/live_smoke.py
```

Regenerate both language bindings after changing `proto/ai.proto`.

```powershell
$env:GOBIN = "$PWD\build"
$env:Path = "$env:GOBIN;$env:Path"
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.6
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1
.\.venv\Scripts\python.exe -m grpc_tools.protoc -Iproto --python_out=ai-service --grpc_python_out=ai-service --go_out=. --go_opt=module=github.com/LuckyGarg12/dropsense --go-grpc_out=. --go-grpc_opt=module=github.com/LuckyGarg12/dropsense proto/ai.proto
```

## Project status

The Go organizer and watcher (Phase 1) and local AI, hybrid search, and question answering (Phase 2) are implemented. Routing quality is still being evaluated. A local Go HTTP/SSE API and Next.js dashboard are planned for Phase 3.
