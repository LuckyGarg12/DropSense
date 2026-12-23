package search

import (
	"bytes"
	"context"
	"github.com/LuckyGarg12/dropsense/internal/pb"
	"github.com/LuckyGarg12/dropsense/internal/store"
	"google.golang.org/grpc"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

type testClient struct {
	pb.AIServiceClient
	req *pb.Query
}

func (c *testClient) EmbedQuery(context.Context, *pb.Query, ...grpc.CallOption) (*pb.Vector, error) {
	return nil, context.DeadlineExceeded
}
func (c *testClient) AnswerQuestion(_ context.Context, req *pb.Query, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.Token], error) {
	c.req = req
	return &answerStream{tokens: []string{"Use port ", "47123. [", "2]"}}, nil
}

type answerStream struct {
	grpc.ClientStream
	tokens []string
}

func (s *answerStream) Recv() (*pb.Token, error) {
	if len(s.tokens) == 0 {
		return nil, io.EOF
	}
	text := s.tokens[0]
	s.tokens = s.tokens[1:]
	return &pb.Token{Text: text}, nil
}

func TestAnswerStreamsOnlyCitedSources(t *testing.T) {
	c := &testClient{}
	var out bytes.Buffer
	hits := []Hit{{Path: "unused.pdf", Location: "Page 2", Content: "First excerpt"}, {Path: "lab.pptx", Location: "Slide 3", Content: "The lab port is 47123."}}
	if err := Answer(t.Context(), c, "What port?", hits, 6, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "Use port 47123. [2]") || !strings.Contains(out.String(), "lab.pptx — Slide 3") || strings.Contains(out.String(), "unused.pdf") {
		t.Fatal(out.String())
	}
	if c.req.Text != "What port?" || len(c.req.Passages) != 2 || !strings.Contains(c.req.Passages[1], "47123") {
		t.Fatal(c.req)
	}
}

func TestSearchListsFilesWithoutExtracts(t *testing.T) {
	st, err := store.NewStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "lecture.pdf")
	_, err = st.DB().Exec(`INSERT INTO source_files(id,source_dir,source_path,file_id,sha256,mime_type,file_size,ai_status)
 VALUES(1,?,?,'a','a','application/pdf',1,'INDEXED'),(2,?,?,'b','b','binary',1,'SKIPPED')`, dir, path, dir, filepath.Join(dir, "driver.exe"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.DB().Exec(`INSERT INTO file_chunks(source_file_id,chunk_index,location,content) VALUES(1,0,'Page 1','network secret'),(1,1,'Page 2','network notes')`)
	if err != nil {
		t.Fatal(err)
	}
	c := &testClient{}
	for q, file := range map[string]string{"network": "lecture.pdf", "DRIVER.exe": "driver.exe"} {
		var out bytes.Buffer
		if err = Files(t.Context(), st.DB(), c, q, dir, 10, &out); err != nil {
			t.Fatal(err)
		}
		if out.String() != "1. "+file+"\n   "+filepath.Join(dir, file)+"\n" || c.req != nil {
			t.Fatal(out.String())
		}
	}
}
