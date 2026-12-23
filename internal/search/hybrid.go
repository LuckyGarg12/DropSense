package search

import (
	"context"
	"database/sql"

	"github.com/LuckyGarg12/dropsense/internal/ai"
	"github.com/LuckyGarg12/dropsense/internal/pb"

	"regexp"
	"sort"

	"strings"
	"time"
)

type Hit struct {
	ID                      int64
	Path, Location, Content string
	score                   float64
}

func rank(h []Hit) {
	sort.Slice(h, func(i, j int) bool {
		if h[i].score == h[j].score {
			return h[i].ID < h[j].ID
		}
		return h[i].score > h[j].score
	})
}
func fuse(lists ...[]Hit) []Hit {
	m := map[int64]Hit{}
	for _, list := range lists {
		for i, h := range list {
			h.score = m[h.ID].score + 1/float64(61+i)
			m[h.ID] = h
		}
	}
	var out []Hit
	for _, h := range m {
		out = append(out, h)
	}
	rank(out)
	return out
}
func Find(ctx context.Context, db *sql.DB, c pb.AIServiceClient, q, source string) ([]Hit, error) {
	var words, semantic []Hit
	terms := regexp.MustCompile(`[\pL\pN]+`).FindAllString(q, 64)
	for i, t := range terms {
		terms[i] = `"` + t + `"`
	}
	const fields = "c.id,s.source_path,c.location,c.content"
	const join = " FROM file_chunks c JOIN source_files s ON c.source_file_id=s.id "
	const scope = " AND (?='' OR source_dir=?) AND ai_status='INDEXED' "
	if len(terms) > 0 {
		rows, e := db.QueryContext(ctx, "SELECT "+fields+join+"JOIN file_chunks_fts ON file_chunks_fts.rowid=c.id WHERE file_chunks_fts MATCH ?"+scope+" ORDER BY rank,c.id LIMIT 50", strings.Join(terms, " OR "), source, source)
		if e != nil {
			return nil, e
		}
		defer rows.Close()
		for rows.Next() {
			var h Hit
			if e = rows.Scan(&h.ID, &h.Path, &h.Location, &h.Content); e != nil {
				return nil, e
			}
			words = append(words, h)
		}
		if e = rows.Err(); e != nil {
			return nil, e
		}
	}
	short, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	v, e := c.EmbedQuery(short, &pb.Query{Text: q})
	if e != nil {
		return words, nil
	}
	b, e := ai.Pack(v)
	if e != nil {
		return nil, e
	}
	var last int64
	for {
		rows, e := db.QueryContext(ctx, "SELECT "+fields+",embedding"+join+"WHERE c.id>? AND embedding_model=?"+scope+" ORDER BY c.id LIMIT 256", last, v.Model, source, source)
		if e != nil {
			return nil, e
		}
		count := 0
		for rows.Next() {
			var h Hit
			var data []byte
			if e = rows.Scan(&h.ID, &h.Path, &h.Location, &h.Content, &data); e != nil {
				rows.Close()
				return nil, e
			}
			last = h.ID
			count++
			h.score = ai.Cos(data, b)
			if h.score >= .5 {
				semantic = append(semantic, h)
			}
		}
		if e = rows.Err(); e != nil {
			return nil, e
		}
		rank(semantic)
		semantic = semantic[:min(len(semantic), 50)]
		if count < 256 {
			break
		}
	}
	return fuse(words, semantic), nil
}
