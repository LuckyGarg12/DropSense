package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/LuckyGarg12/dropsense/internal/store"
	"github.com/LuckyGarg12/dropsense/internal/syncer"
	"github.com/LuckyGarg12/dropsense/internal/watcher"
)

func main() {
	sourceDir := flag.String("source", "", "Path to source folder to organize (e.g., ~/Downloads)")
	viewDir := flag.String("view", "./DropSenseView", "Path to organized virtual symlink folder")
	dbPath := flag.String("db", "./dropsense.db", "Path to SQLite state file")
	watchMode := flag.Bool("watch", false, "Keep running and actively watch for changes")
	debounce := flag.Duration("debounce", 2*time.Second, "Wait duration after filesystem activity before syncing")
	flag.Parse()

	if *sourceDir == "" {
		log.Fatal("Please provide a --source directory (e.g., go run ./cmd/dropsense --source ~/Downloads --watch)")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	st, err := store.NewStore(*dbPath)
	if err != nil {
		log.Fatalf("Failed to init DB: %v", err)
	}
	defer st.Close()

	reconciler := syncer.NewReconciler(st)

	if *watchMode {
		daemon, err := watcher.NewDaemon(reconciler, *sourceDir, *viewDir, *debounce)
		if err != nil {
			log.Fatalf("Failed to init watcher: %v", err)
		}
		if err := daemon.Run(ctx); err != nil {
			log.Fatalf("Watcher exited with error: %v", err)
		}
		return
	}

	if err := reconciler.Sync(ctx, *sourceDir, *viewDir); err != nil {
		log.Fatalf("Sync failed: %v", err)
	}
	fmt.Println("Sync & reconciliation complete.")
}
