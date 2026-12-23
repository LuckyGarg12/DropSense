package watcher

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/LuckyGarg12/dropsense/internal/scanner"
	"github.com/LuckyGarg12/dropsense/internal/syncer"
)

type Daemon struct {
	reconciler *syncer.Reconciler
	sourceDir  string
	viewDir    string
	debounce   time.Duration

	fsw         *fsnotify.Watcher
	mu          sync.Mutex
	isSyncing   bool
	lastSyncEnd time.Time
}

func NewDaemon(r *syncer.Reconciler, sourceDir, viewDir string, debounce time.Duration) (*Daemon, error) {
	absSource, err := filepath.Abs(sourceDir)
	if err != nil {
		return nil, err
	}
	absView, err := filepath.Abs(viewDir)
	if err != nil {
		return nil, err
	}

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	return &Daemon{
		reconciler: r,
		sourceDir:  absSource,
		viewDir:    absView,
		debounce:   debounce,
		fsw:        fsw,
	}, nil
}

// Run performs an initial sync, attaches watchers, and blocks until ctx is canceled.
func (d *Daemon) Run(ctx context.Context) error {
	defer d.fsw.Close()

	// 1. Initial startup reconciliation (catches all offline drift before watching)
	fmt.Println("[WATCHER] Running initial reconciliation...")
	if err := d.runSync(ctx); err != nil {
		return fmt.Errorf("initial sync failed: %w", err)
	}

	// 2. Watch sourceDir (top-level) and viewDir (recursively)
	if err := d.fsw.Add(d.sourceDir); err != nil {
		return fmt.Errorf("failed to watch source dir %s: %w", d.sourceDir, err)
	}
	if err := d.watchViewTree(); err != nil {
		return fmt.Errorf("failed to watch view dir %s: %w", d.viewDir, err)
	}

	fmt.Printf("[WATCHER] Actively watching:\n  Source: %s\n  View:   %s (debounce: %s)\n",
		d.sourceDir, d.viewDir, d.debounce)

	// 3. Trailing-edge debouncer timer (starts stopped)
	timer := time.NewTimer(d.debounce)
	if !timer.Stop() {
		<-timer.C
	}
	pending := false

	for {
		select {
		case <-ctx.Done():
			timer.Stop()
			fmt.Println("\n[WATCHER] Shutting down gracefully...")
			return nil

		case event, ok := <-d.fsw.Events:
			if !ok {
				return nil
			}
			if !d.shouldProcessEvent(event) {
				continue
			}

			// If a new folder was created inside viewDir, start watching it too
			if event.Has(fsnotify.Create) && d.isInsideView(event.Name) {
				if info, err := os.Lstat(event.Name); err == nil && info.IsDir() {
					_ = d.watchViewTree()
				}
			}

			if !d.shouldProcessEvent(event) {
				continue
			}
			// Reset trailing-edge debounce timer
			if !timer.Stop() && pending {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(d.debounce)
			pending = true

		case <-timer.C:
			pending = false
			if err := d.runSync(ctx); err != nil {
				log.Printf("[WATCHER] Sync error: %v", err)
				continue
			}
			// Ensure any newly created category folders in viewDir are also watched
			_ = d.watchViewTree()

		case err, ok := <-d.fsw.Errors:
			if !ok {
				return nil
			}
			log.Printf("[WATCHER] fsnotify error: %v", err)
		}
	}
}

// runSync executes Sync() while suppressing self-generated viewDir events.
func (d *Daemon) runSync(ctx context.Context) error {
	d.mu.Lock()
	d.isSyncing = true
	d.mu.Unlock()

	err := d.reconciler.Sync(ctx, d.sourceDir, d.viewDir)

	d.mu.Lock()
	d.isSyncing = false
	d.lastSyncEnd = time.Now()
	d.mu.Unlock()

	return err
}

// watchViewTree registers viewDir and all its subdirectories with fsnotify.
// Calling Add() on an already-watched directory is a safe no-op in fsnotify.
func (d *Daemon) watchViewTree() error {
	return filepath.WalkDir(d.viewDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			return d.fsw.Add(path)
		}
		return nil
	})
}

func (d *Daemon) shouldProcessEvent(event fsnotify.Event) bool {
	// Ignore pure metadata/chmod noise
	if event.Op == fsnotify.Chmod {
		return false
	}

	// Ignore hidden and temporary browser download files
	if scanner.ShouldIgnore(event.Name) {
		return false
	}

	// Suppress feedback loop: ignore viewDir events caused by our own Sync()
	if d.isInsideView(event.Name) {
		d.mu.Lock()
		suppress := d.isSyncing || time.Since(d.lastSyncEnd) < 250*time.Millisecond
		d.mu.Unlock()
		if suppress {
			return false
		}
	}

	return true
}

func (d *Daemon) isInsideView(path string) bool {
	rel, err := filepath.Rel(d.viewDir, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
