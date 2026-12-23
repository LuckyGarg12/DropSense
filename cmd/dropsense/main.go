package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/LuckyGarg12/dropsense/internal/ai"
	"github.com/LuckyGarg12/dropsense/internal/pb"
	"github.com/LuckyGarg12/dropsense/internal/search"
	"github.com/LuckyGarg12/dropsense/internal/store"
	"github.com/LuckyGarg12/dropsense/internal/syncer"
	"github.com/LuckyGarg12/dropsense/internal/watcher"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	if e := run(); e != nil && e != context.Canceled {
		log.Fatal(e)
	}
}
func run() error {
	var cmd, q string
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "search", "ask":
			if len(args) < 2 {
				return fmt.Errorf("provide a quoted query")
			}
			cmd, q, args = args[0], args[1], args[2:]
		case "index":
			cmd, args = args[0], args[1:]
		}
	}
	source := flag.String("source", "", "source directory")
	view := flag.String("view", "./DropSenseView", "virtual link directory")
	db := flag.String("db", "./dropsense.db", "SQLite database")
	watch := flag.Bool("watch", false, "watch for changes")
	enabled := flag.Bool("ai", false, "enable background indexing")
	debounce := flag.Duration("debounce", 2*time.Second, "watch debounce")
	limit := flag.Int("limit", 10, "maximum results")
	history := flag.Bool("history", false, "show last 50 AI routing changes")
	status := flag.Bool("status", false, "show indexing status")
	preview := flag.Bool("preview", false, "preview indexed routes without moving links")
	reroute := flag.Bool("reroute", false, "reconsider automatic placements using cached document embeddings")
	file := flag.String("file", "", "refresh one indexed source filename")
	port := flag.Int("ai-port", 50051, "local AI service port")
	retry := flag.Bool("retry-failed", false, "reset failed jobs")
	rebuild := flag.Bool("rebuild", false, "reindex all files")
	if e := flag.CommandLine.Parse(args); e != nil {
		return e
	}
	if *reroute && (cmd != "index" || *watch || *retry || *rebuild || *status || *history || *preview || *file != "") {
		return fmt.Errorf("use index --reroute --source DIR")
	}
	if *preview && (cmd != "index" || *watch || *retry || *rebuild || *status || *history) {
		return fmt.Errorf("use index --preview --source DIR [--file NAME]")
	}
	if flag.NArg() != 0 || *limit < 1 {
		return fmt.Errorf("unexpected arguments or invalid limit")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var e error
	if *source != "" {
		*source, e = filepath.Abs(*source)
		if e != nil {
			return e
		}
	}
	*view, e = filepath.Abs(*view)
	if e != nil {
		return e
	}
	if *source != "" {
		for _, p := range []string{*view, *db} {
			abs, err := filepath.Abs(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(*source, abs)
			if err == nil && filepath.IsLocal(rel) {
				return fmt.Errorf("keep view and database outside source")
			}
		}
	}
	st, e := store.NewStore(*db)
	if e != nil {
		return e
	}
	defer st.Close()
	conn, e := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", *port), grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(16<<20)))
	if e != nil {
		return e
	}
	defer conn.Close()
	if cmd == "index" || *enabled {
		ai.Monitor(ctx, conn, *watch)
	} else if cmd == "" {
		log.Print("[AI] disabled — use --ai to enable indexing")
	}
	if cmd == "index" && *history {
		rows, err := st.DB().QueryContext(ctx, "SELECT datetime(created_at,'unixepoch','localtime'), previous_path,selected_path,reason FROM routing_decisions r JOIN source_files s ON s.id=r.source_file_id WHERE (?='' OR source_dir=?) ORDER BY r.id DESC LIMIT 50", *source, *source)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var at, old, next, reason string
			if err = rows.Scan(&at, &old, &next, &reason); err != nil {
				return err
			}
			fmt.Printf("%s [AI ROUTE] %s -> %s (%s)\n", at, old, next, reason)
		}
		return rows.Err()
	}
	if cmd == "index" && (*retry || *rebuild || *status) {
		if *retry || *rebuild {
			_, e = st.DB().Exec(`UPDATE source_files SET ai_status='PENDING',lease=0,ai_error=NULL,ai_next_retry=0,ai_attempts=0,route_pending=0 WHERE (? OR ai_status='FAILED' OR ai_error IS NOT NULL) AND (?='' OR source_dir=?) AND lease<=unixepoch()`, *rebuild, *source, *source)
			if e != nil {
				return e
			}
		}
		if *status || *source == "" {
			rows, e := st.DB().Query("SELECT ai_status,count(*),coalesce(max(ai_error),'') FROM source_files s JOIN virtual_links v ON s.id=v.source_file_id WHERE (?='' OR source_dir=?) GROUP BY ai_status", *source, *source)
			if e != nil {
				return e
			}
			defer rows.Close()
			for rows.Next() {
				var state, msg string
				var n int
				if e = rows.Scan(&state, &n, &msg); e != nil {
					return e
				}
				fmt.Println(state, n, msg)
			}
			return rows.Err()
		}
	}
	client := pb.NewAIServiceClient(conn)
	if cmd == "search" {
		return search.Files(ctx, st.DB(), client, q, *source, *limit, os.Stdout)
	}
	if cmd == "ask" {
		hits, e := search.Find(ctx, st.DB(), client, q, *source)
		if e != nil {
			return e
		}
		return search.Answer(ctx, client, q, hits, *limit, os.Stdout)
	}
	if *source == "" {
		return fmt.Errorf("provide --source")
	}
	r := syncer.NewReconciler(st)
	w := ai.Worker{DB: st.DB(), Client: client, Sync: r, Source: *source, View: *view}
	if *preview {
		return w.PreviewRoutes(ctx, *file)
	}
	if *file != "" {
		if cmd != "index" || *watch || filepath.Base(*file) != *file {
			return fmt.Errorf("use index --source DIR --file NAME")
		}
		return w.Refresh(ctx, filepath.Join(*source, *file))
	}
	active := *enabled || cmd == "index"
	if *watch {
		d, e := watcher.NewDaemon(r, *source, *view, *debounce)
		if e != nil {
			return e
		}
		if !active {
			return d.Run(ctx)
		}
		if e = r.Sync(ctx, *source, *view); e != nil {
			return e
		}
		done := make(chan error, 1)
		go func() { done <- w.Run(ctx, true); cancel() }()
		e = d.Run(ctx)
		cancel()
		if err := <-done; err != nil {
			return err
		}
		return e
	}
	if e = r.Sync(ctx, *source, *view); e != nil {
		return e
	}
	if active {
		if *reroute {
			if _, e = st.DB().ExecContext(ctx, `UPDATE source_files SET route_pending=1,ai_attempts=0,ai_next_retry=0,ai_error=NULL WHERE source_dir=? AND ai_status='INDEXED' AND lease<=unixepoch() AND EXISTS(SELECT 1 FROM virtual_links WHERE source_file_id=source_files.id AND status='ACTIVE' AND is_user_modified=0)`, *source); e != nil {
				return e
			}
		}
		return w.Run(ctx, false)
	}
	fmt.Println("Sync & reconciliation complete.")
	return nil
}
