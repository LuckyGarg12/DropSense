package search

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LuckyGarg12/dropsense/internal/pb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Files also finds files whose content could not be indexed. Direct filename
// matches come first and each physical path is displayed at most once.
func Files(ctx context.Context, db *sql.DB, c pb.AIServiceClient, q, source string, limit int, out io.Writer) error {
	query := strings.ToLower(strings.TrimSpace(q))
	if query == "" {
		return fmt.Errorf("provide a search query")
	}
	rows, err := db.QueryContext(ctx, "SELECT source_path FROM source_files WHERE (?='' OR source_dir=?) ORDER BY source_path COLLATE NOCASE", source, source)
	if err != nil {
		return err
	}
	defer rows.Close()
	var exact, partial []string
	for rows.Next() {
		var path string
		if err = rows.Scan(&path); err != nil {
			return err
		}
		name := strings.ToLower(filepath.Base(path))
		switch {
		case name == query || strings.TrimSuffix(name, filepath.Ext(name)) == query:
			exact = append(exact, path)
		case strings.Contains(name, query):
			partial = append(partial, path)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	paths := append(exact, partial...)
	if len(exact) == 0 && len(paths) < limit {
		hits, err := Find(ctx, db, c, q, source)
		if err != nil {
			return err
		}
		for _, h := range hits {
			paths = append(paths, h.Path)
		}
	}
	seen := map[string]bool{}
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		fmt.Fprintf(out, "%d. %s\n   %s\n", len(seen), filepath.Base(path), path)
		if len(seen) >= limit {
			break
		}
	}
	if len(seen) == 0 {
		fmt.Fprintln(out, "No matching files.")
	}
	return nil
}

var citation = regexp.MustCompile(`\[(\d+)\]`)

func answerError(err error) error {
	if status.Code(err) == codes.Unavailable {
		return fmt.Errorf("question answering requires the local AI service and Ollama. Check that both are running: %w", err)
	}
	return fmt.Errorf("answer generation failed: %w", err)
}

// Answer sends only numbered evidence to the model. Paths are resolved locally.
func Answer(ctx context.Context, c pb.AIServiceClient, q string, hits []Hit, limit int, out io.Writer) error {
	req := &pb.Query{Text: q}
	var sources []Hit
	counts := map[string]int{}
	used := map[string]bool{}
	for _, h := range hits {
		text := strings.TrimSpace(h.Content)
		if text == "" || used[text] || counts[h.Path] >= 3 {
			continue
		}
		used[text] = true
		counts[h.Path]++
		sources = append(sources, h)
		req.Passages = append(req.Passages, fmt.Sprintf("[%d] %s\n%s", len(sources), filepath.Base(h.Path), text))
		if len(sources) >= min(limit, 6) {
			break
		}
	}
	if len(sources) == 0 {
		fmt.Fprintln(out, "I couldn't find evidence in the indexed files to answer that question.")
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	stream, err := c.AnswerQuestion(ctx, req)
	if err != nil {
		return answerError(err)
	}
	var answer strings.Builder
	for {
		token, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return answerError(err)
		}
		fmt.Fprint(out, token.Text)
		answer.WriteString(token.Text)
	}
	fmt.Fprintln(out)
	if strings.TrimSpace(citation.ReplaceAllString(answer.String(), "")) == "" {
		return fmt.Errorf("the model returned no answer. Try a more specific question")
	}
	cited := map[int]bool{}
	for _, m := range citation.FindAllStringSubmatch(answer.String(), -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n < 1 || n > len(sources) {
			fmt.Fprintln(out, "Unsupported citation", m[0])
			continue
		}
		if cited[n] {
			continue
		}
		if len(cited) == 0 {
			fmt.Fprintln(out, "\nSources")
		}
		cited[n] = true
		h := sources[n-1]
		fmt.Fprintf(out, "[%d] %s — %s\n", n, filepath.Base(h.Path), h.Location)
	}
	return nil
}
