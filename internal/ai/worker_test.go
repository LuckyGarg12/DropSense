package ai_test

import (
	"context"
	"github.com/LuckyGarg12/dropsense/internal/ai"
	"github.com/LuckyGarg12/dropsense/internal/pb"
	"github.com/LuckyGarg12/dropsense/internal/search"
	"github.com/LuckyGarg12/dropsense/internal/store"
	"github.com/LuckyGarg12/dropsense/internal/syncer"
	"google.golang.org/grpc"
	"os"
	"path/filepath"
	"testing"
)

type fake struct{ pb.AIServiceClient }

func vector() *pb.Vector {
	v := &pb.Vector{Model: "test", Values: make([]float32, 768)}
	v.Values[0] = 1
	return v
}
func (fake) AnalyzeFile(context.Context, *pb.File, ...grpc.CallOption) (*pb.Analysis, error) {
	return &pb.Analysis{Summary: "Computer networks: TCP", Chunks: []*pb.Chunk{{Location: "Slide 1", Content: "TCP congestion", Vector: vector()}}}, nil
}
func (fake) EmbedQuery(context.Context, *pb.Query, ...grpc.CallOption) (*pb.Vector, error) {
	return vector(), nil
}
func (fake) GenerateFolderProfile(context.Context, *pb.Query, ...grpc.CallOption) (*pb.Profile, error) {
	return &pb.Profile{Vector: vector(), Aliases: []string{"Networking"}}, nil
}
func (fake) ProposeRoutes(context.Context, *pb.Query, ...grpc.CallOption) (*pb.Proposals, error) {
	return &pb.Proposals{DocumentType: "academic", Routes: []*pb.Route{{Topic: "Networking"}}}, nil
}
func TestIndex(t *testing.T) {
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dir, view := t.TempDir(), t.TempDir()
	st, e := store.NewStore(filepath.Join(t.TempDir(), "test.db"))
	must(e)
	defer st.Close()
	ctx := t.Context()
	r := syncer.NewReconciler(st)
	w := ai.Worker{DB: st.DB(), Client: fake{}, Sync: r, Source: dir, View: view}
	folder := filepath.Join(view, "Documents", "Computer Networks")
	must(os.MkdirAll(folder, 0755))
	file := filepath.Join(dir, "deck.pptx")
	must(os.WriteFile(file, []byte("slides"), 0600))
	must(r.Sync(ctx, dir, view))
	must(w.Run(ctx, false))
	var status, msg string
	must(st.DB().QueryRow("SELECT ai_status,coalesce(ai_error,'') FROM source_files").Scan(&status, &msg))
	if status != "INDEXED" || msg != "" {
		t.Fatal(status, msg)
	}
	target, e := os.Readlink(filepath.Join(folder, "deck.pptx"))
	must(e)
	data, e := os.ReadFile(filepath.Join(folder, "deck.pptx"))
	must(e)
	if string(data) != "slides" {
		t.Fatal("wrong link content")
	}
	if target != file {
		t.Fatal(target)
	}
	backup := filepath.Join(dir, "backup.pptx")
	must(os.WriteFile(backup, []byte("slides"), 0600))
	must(r.Sync(ctx, dir, view))
	must(os.Remove(file))
	must(r.Sync(ctx, dir, view))
	hits, e := search.Find(ctx, st.DB(), fake{}, "TCP", dir)
	must(e)
	if len(hits) != 1 || hits[0].Location != "Slide 1" || hits[0].Path != backup {
		t.Fatal(hits)
	}
	must(os.WriteFile(backup, []byte("completely different"), 0600))
	must(r.Sync(ctx, dir, view))
	var n int
	must(st.DB().QueryRow("SELECT count(*) FROM file_chunks_fts WHERE file_chunks_fts MATCH 'TCP'").Scan(&n))
	if n != 0 {
		t.Fatal(n)
	}
}

type unrelated struct{ fake }

func (unrelated) GenerateFolderProfile(context.Context, *pb.Query, ...grpc.CallOption) (*pb.Profile, error) {
	v := vector()
	v.Values[0] = 0
	v.Values[1] = 1
	return &pb.Profile{Vector: v}, nil
}
func TestRejectUnrelatedVectors(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	source, view := t.TempDir(), t.TempDir()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "db"))
	must(err)
	defer st.Close()
	must(os.MkdirAll(filepath.Join(view, "Documents", "GPU Computing"), 0755))
	must(os.WriteFile(filepath.Join(source, "lecture.pptx"), []byte("networks"), 0600))
	r := syncer.NewReconciler(st)
	must(r.Sync(t.Context(), source, view))
	w := ai.Worker{DB: st.DB(), Client: unrelated{}, Sync: r, Source: source, View: view}
	must(w.Run(t.Context(), false))
	var path, state string
	var pending bool
	must(st.DB().QueryRow("SELECT link_path,ai_status,route_pending FROM virtual_links JOIN source_files ON source_file_id=source_files.id").Scan(&path, &state, &pending))
	if pending || state != "INDEXED" || path != filepath.Join(view, "Documents", "lecture.pptx") {
		t.Fatal(path, state, pending)
	}
}

type novel struct{ fake }

func (novel) ProposeRoutes(context.Context, *pb.Query, ...grpc.CallOption) (*pb.Proposals, error) {
	return &pb.Proposals{DocumentType: "academic", Routes: []*pb.Route{{Parent: "Engineering", Topic: "Communications", Shared: true}}}, nil
}
func TestNewSemanticFolderAndPreview(t *testing.T) {
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	source, view := t.TempDir(), t.TempDir()
	st, e := store.NewStore(filepath.Join(t.TempDir(), "db"))
	must(e)
	defer st.Close()
	name := "lecture.pptx"
	must(os.WriteFile(filepath.Join(source, name), []byte("slides"), 0600))
	r := syncer.NewReconciler(st)
	must(r.Sync(t.Context(), source, view))
	w := ai.Worker{DB: st.DB(), Client: novel{}, Sync: r, Source: source, View: view}
	must(w.Run(t.Context(), false))
	dest := filepath.Join(view, "Documents", "Engineering", "Communications", name)
	if _, e := os.Lstat(filepath.Dir(dest)); !os.IsNotExist(e) {
		t.Fatal("single file generated a folder", e)
	}
	must(os.WriteFile(filepath.Join(source, "duplicate.pptx"), []byte("slides"), 0600))
	must(r.Sync(t.Context(), source, view))
	must(w.Run(t.Context(), false))
	if _, e := os.Lstat(filepath.Dir(dest)); !os.IsNotExist(e) {
		t.Fatal("duplicate counted as peer", e)
	}
	must(os.WriteFile(filepath.Join(source, "second.pptx"), []byte("other content"), 0600))
	must(r.Sync(t.Context(), source, view))
	must(w.Run(t.Context(), false))
	other, e := os.ReadFile(filepath.Join(filepath.Dir(dest), "second.pptx"))
	must(e)
	if string(other) != "other content" {
		t.Fatal("incorrect second link")
	}
	data, e := os.ReadFile(dest)
	must(e)
	if string(data) != "slides" {
		t.Fatal(string(data))
	}
	must(w.PreviewRoutes(t.Context(), ""))
	var count int
	must(st.DB().QueryRow("SELECT count(*) FROM routing_decisions").Scan(&count))
	if count != 2 {
		t.Fatal(count)
	}
	_, e = st.DB().Exec("DELETE FROM file_chunks")
	must(e)
	must(st.DB().QueryRow("SELECT count(*) FROM document_vectors").Scan(&count))
	if count != 0 {
		t.Fatal("stale centroid")
	}
}

type batch struct {
	fake
	groups *[][]string
}

func (b batch) ProposeRoutes(_ context.Context, q *pb.Query, _ ...grpc.CallOption) (*pb.Proposals, error) {
	*b.groups = append(*b.groups, q.Passages)
	return &pb.Proposals{DocumentType: "academic", Routes: []*pb.Route{{Parent: "Academics", Topic: "Networking", Shared: true}}}, nil
}

func TestFirstRouteSeesPeersWithoutExistingFolders(t *testing.T) {
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	src, view := t.TempDir(), t.TempDir()
	st, err := store.NewStore(filepath.Join(t.TempDir(), "db"))
	must(err)
	defer st.Close()
	for _, name := range []string{"first.pdf", "second.pdf"} {
		must(os.WriteFile(filepath.Join(src, name), []byte(name), 0600))
	}
	r := syncer.NewReconciler(st)
	must(r.Sync(t.Context(), src, view))
	var groups [][]string
	w := ai.Worker{DB: st.DB(), Client: batch{groups: &groups}, Sync: r, Source: src, View: view}
	must(w.Run(t.Context(), false))
	if len(groups) != 2 || len(groups[0]) != 2 || groups[0][0] != groups[1][0] || groups[0][1] != groups[1][1] {
		t.Fatal(groups)
	}
	for _, name := range []string{"first.pdf", "second.pdf"} {
		data, e := os.ReadFile(filepath.Join(view, "Documents", "Academics", "Networking", name))
		must(e)
		if string(data) != name {
			t.Fatal(name)
		}
	}
}
