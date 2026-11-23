# 🗂️ DropSense

**A context-aware, self-healing file router and semantic indexer.**

DropSense is designed to organize cluttered directories (such as your `~/Downloads` folder) without disrupting your active workflow, breaking ongoing browser downloads, or corrupting data. 

Instead of physically moving files, DropSense builds a **Virtual Link Tree**—a separate, organized view of your files using symbolic links. This ensures your original directory remains the single source of truth while providing a beautifully categorized, semantic workspace.

---

## ✨ Key Features (Phase 1)

*   **Zero-Destructive Routing**: DropSense uses Symbolic Links (`os.Symlink`) to create an organized view. Your original files are never physically moved, avoiding broken browser downloads or dangling application pointers.
*   **Self-Healing State Reconciliation**: 
    *   *Source Tracking*: Tracks files using OS-level hardware identifiers (Inodes on Unix, FileIndex on Windows) and SHA-256 hashes. If you rename a file offline, DropSense automatically heals the logical tree.
    *   *User-Edit Awareness*: Manually move a symlink to a different folder? DropSense respects your edits and updates the database so your custom organization is never overwritten.
*   **High-Concurrency Scanning**: Utilizes a Go Fan-Out/Fan-In worker pool pattern to concurrently inspect files, extract Inodes, and detect MIME types via magic bytes.
*   **Deterministic Classification**: Automatically sorts files into categorical folders (e.g., *Installers*, *Archives*, *Data*, *Media*, *Documents*, *Images*) based on deep MIME type inspection, not just file extensions.

---

## 🏗️ Architecture

The Phase 1 prototype operates as an on-demand CLI Batch Synchronization and State Reconciliation engine. 

### The 4-Step Reconciliation Algorithm

Whenever DropSense runs, it processes the state through a strict 4-step pipeline:
1.  **Source Reconciliation**: Scans the physical source directory to detect renamed or deleted files by comparing the disk state against the SQLite database.
2.  **Logical View Reconciliation**: Scans the organized symlink view to detect manual user edits (moving, renaming, or deleting symlinks).
3.  **Self-Healing**: Automatically re-points existing symlinks if their underlying source file was renamed, and prunes dangling symlinks if the source file was deleted.
4.  **Materialization**: Generates new symlinks in the appropriate category folders for any newly discovered, unorganized source files, automatically resolving filename collisions.

### Tech Stack
*   **Core Engine**: Go (GoLang) prioritizing high-concurrency channel orchestration.
*   **State Store**: Pure-Go SQLite driver (`modernc.org/sqlite`). 

---

## 🚀 Getting Started

### Prerequisites
*   [Go 1.26+](https://go.dev/doc/install) installed on your system.

### Installation

1. Clone the repository:
   ```bash
   git clone https://github.com/yourusername/dropsense.git
   cd dropsense
   ```

2. Download dependencies:
   ```bash
   go mod tidy
   ```

3. Build the CLI binary:
   ```bash
   go build -o dropsense ./cmd/dropsense
   ```

### Usage

Run the DropSense synchronizer by providing a source folder (your cluttered directory) and a view folder (where you want the organized symlinks to appear):

```bash
./dropsense --source ~/Downloads --view ~/DropSense --db ./dropsense.db
```

**Testing the Self-Healing Capabilities:**
*   **Rename a source file**: Rename a file in `~/Downloads`. Run DropSense again. Notice how the symlink in `~/DropSense` automatically updates to point to the new filename.
*   **Move a symlink**: Move a PDF symlink from `~/DropSense/Documents` to a new manual folder like `~/DropSense/Taxes`. Run DropSense again. The engine will flag it as a `[USER EDIT]` and permanently respect your new location!

---

## 📂 Project Structure

```text
dropsense/
├── cmd/
│   └── dropsense/
│       └── main.go              # CLI Entrypoint, flags, and graceful shutdown
└── internal/
    ├── rules/
    │   └── classifier.go        # Deterministic rules engine for file categorization
    ├── scanner/
    │   ├── fileid_unix.go       # OS-specific Inode extraction (Unix)
    │   ├── fileid_windows.go    # OS-specific FileIndex extraction (Windows)
    │   └── inspector.go         # Concurrent worker pool, Hasher, & MIME detector
    ├── store/
    │   └── sqlite.go            # Database layer (source_files & virtual_links tables)
    └── syncer/
        └── reconciler.go        # The 4-step orchestration and synchronization algorithm
```

---

## 🗺️ Roadmap

DropSense is being built as a multi-phase project. 
*   **Phase 1 (Current)**: Pure-Go CLI, concurrent batch synchronization, and deterministic state reconciliation.
*   **Phase 2 (Planned)**: Local AI integration via a Python microservice (gRPC). This will introduce semantic chunking, local LLM embeddings, and smart, context-aware file tagging/routing.
*   **Phase 3 (Planned)**: Next.js frontend dashboard utilizing Server-Sent Events (SSE) for real-time visualization, 1-click atomic undo logs, and hybrid RAG search across all indexed files.