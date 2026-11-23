package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/LuckyGarg12/dropsense/internal/store"
	"github.com/LuckyGarg12/dropsense/internal/syncer"
)

func main() {
	sourceDir := flag.String("source", "", "Path to source folder to organize (e.g., ~/Downloads)")
	viewDir := flag.String("view", "./DropSenseView", "Path to organized virtual symlink folder")
	dbPath := flag.String("db", "./dropsense.db", "Path to SQLite state file")
	flag.Parse()

	if *sourceDir == "" {
		log.Fatal("Please provide a --source directory (e.g., go run ./cmd/dropsense --source ~/Downloads)")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	st, err := store.NewStore(*dbPath)
	if err != nil {
		log.Fatalf("Failed to init DB: %v", err)
	}
	defer st.Close()

	reconciler := syncer.NewReconciler(st)
	if err := reconciler.Sync(ctx, *sourceDir, *viewDir); err != nil {
		log.Fatalf("Sync failed: %v", err)
	}

	fmt.Println("Sync & reconciliation complete.")
}
