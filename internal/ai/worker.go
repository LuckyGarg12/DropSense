package ai

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"github.com/LuckyGarg12/dropsense/internal/pb"
	"github.com/LuckyGarg12/dropsense/internal/syncer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Worker struct {
	Preview      bool
	DB           *sql.DB
	Client       pb.AIServiceClient
	Sync         *syncer.Reconciler
	Source, View string
}
type job struct {
	id, size, mtime, lease   int64
	path, sha, mime, summary string
	route                    bool
}

func Pack(v *pb.Vector) ([]byte, error) {
	if len(v.GetValues()) != 768 || v.Model == "" {
		return nil, fmt.Errorf("invalid vector")
	}
	b := make([]byte, 3072)
	nonzero := false
	for i, f := range v.Values {
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return nil, fmt.Errorf("nonfinite vector")
		}
		nonzero = nonzero || f != 0
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	if !nonzero {
		return nil, fmt.Errorf("zero vector")
	}
	return b, nil
}
func Cos(a, b []byte) float64 {
	if len(a) != 3072 || len(b) != 3072 {
		return -1
	}
	var dot, x, y float64
	for i := 0; i < len(a); i += 4 {
		u := float64(math.Float32frombits(binary.LittleEndian.Uint32(a[i:])))
		v := float64(math.Float32frombits(binary.LittleEndian.Uint32(b[i:])))
		dot += u * v
		x += u * u
		y += v * v
	}
	if x*y == 0 {
		return -1
	}
	return dot / math.Sqrt(x*y)
}
func (w Worker) Run(ctx context.Context, watch bool) error {
	for ctx.Err() == nil {
		var j job
		e := w.DB.QueryRowContext(ctx, `UPDATE source_files SET lease=unixepoch()+240 WHERE id=(
 SELECT s.id FROM source_files s JOIN virtual_links v ON v.source_file_id=s.id WHERE source_dir=? AND lease<=unixepoch() AND ai_next_retry<=unixepoch() AND
 (ai_status='PENDING' OR (ai_status='FAILED' AND ai_attempts<3) OR (route_pending=1 AND ai_attempts<3 AND ai_status='INDEXED' AND v.status='ACTIVE' AND v.is_user_modified=0))
 ORDER BY route_pending,s.source_path COLLATE NOCASE,s.source_path LIMIT 1)
 RETURNING id,source_path,sha256,mime_type,file_size,mod_time,lease,coalesce(ai_summary,''),route_pending`, w.Source).Scan(&j.id, &j.path, &j.sha, &j.mime, &j.size, &j.mtime, &j.lease, &j.summary, &j.route)
		if e == sql.ErrNoRows {
			if !watch {
				return nil
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(5 * time.Second):
				continue
			}
		}
		if e != nil {
			return e
		}
		task, cancel := context.WithTimeout(ctx, 180*time.Second)
		if j.route {
			log.Printf("[AI ROUTING] %s", filepath.Base(j.path))
			e = w.route(task, j)
		} else {
			log.Printf("[AI ANALYZE] %s", filepath.Base(j.path))
			e = w.analyze(task, j)
		}
		cancel()
		if e != nil && ctx.Err() == nil {
			log.Printf("index %s: %v", j.path, e)
			if status.Code(e) == codes.Unavailable {
				if _, err := w.DB.Exec("UPDATE source_files SET lease=0 WHERE id=? AND lease=?", j.id, j.lease); err != nil {
					return err
				}
				if !watch {
					return e
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(15 * time.Second):
					continue
				}
			}
			_, e = w.DB.Exec(`UPDATE source_files SET lease=0,ai_error=?,ai_status=CASE WHEN route_pending THEN ai_status ELSE 'FAILED' END,ai_attempts=ai_attempts+1,ai_next_retry=unixepoch()+CASE WHEN ai_attempts=0 THEN 30 ELSE 120 END WHERE id=? AND lease=? AND sha256=?`, e.Error(), j.id, j.lease, j.sha)
		} else {
			_, e = w.DB.Exec("UPDATE source_files SET lease=0 WHERE id=? AND lease=?", j.id, j.lease)
		}
		if e != nil {
			return e
		}
	}
	return nil
}
func (w Worker) analyze(ctx context.Context, j job) error {
	a := &pb.Analysis{}
	switch strings.ToLower(filepath.Ext(j.path)) {
	case ".pdf", ".ppt", ".pptx", ".docx", ".txt", ".md", ".csv", ".json", ".png", ".jpg", ".jpeg", ".webp":
		if j.size <= 50<<20 {
			var e error
			a, e = w.Client.AnalyzeFile(ctx, &pb.File{Path: j.path, Sha: j.sha})
			if e != nil {
				return e
			}
		}
	}
	info, e := os.Stat(j.path)
	if e != nil {
		return e
	}
	if info.Size() != j.size || info.ModTime().UnixNano() != j.mtime {
		return fmt.Errorf("file changed")
	}
	state, model := "SKIPPED", ""
	if len(a.Chunks) > 0 {
		state = "INDEXED"
		model = a.Chunks[0].Vector.GetModel()
	}
	tags, e := json.Marshal(a.Tags)
	if e != nil {
		return e
	}
	tx, e := w.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	res, e := tx.Exec(`UPDATE source_files SET ai_status=?,ai_summary=?,ai_tags=?,ai_partial=?,ai_model=?,embedding_model=?,ai_version=1,ai_indexed_at=unixepoch(),ai_attempts=0,ai_error=NULL,route_pending=? WHERE id=? AND lease=? AND sha256=? AND source_path=? AND EXISTS(SELECT 1 FROM virtual_links WHERE source_file_id=?)`, state, a.Summary, string(tags), a.Partial, a.Model, model, state == "INDEXED", j.id, j.lease, j.sha, j.path, j.id)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil || n == 0 {
		return e
	}
	if _, e = tx.Exec("DELETE FROM file_chunks WHERE source_file_id=?", j.id); e != nil {
		return e
	}
	var mean accumulator
	for i, c := range a.Chunks {
		b, e := Pack(c.Vector)
		if e != nil {
			return e
		}
		if e = mean.add(b, 1); e != nil {
			return e
		}
		if model != c.Vector.Model {
			return fmt.Errorf("mixed embeddings")
		}
		if _, e = tx.Exec("INSERT INTO file_chunks(source_file_id,chunk_index,location,content,embedding) VALUES(?,?,?,?,?)", j.id, i, c.Location, c.Content, b); e != nil {
			return e
		}
	}
	if len(a.Chunks) > 0 {
		centroid, err := mean.unit()
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT OR REPLACE INTO document_vectors VALUES(?,?,?)", j.id, model, centroid); err != nil {
			return err
		}
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	log.Printf("[AI %s] %s (%d chunks)", state, filepath.Base(j.path), len(a.Chunks))
	return nil
}

// Refresh claims just one known record. Keep the existing index until analysis succeeds.
func (w Worker) Refresh(ctx context.Context, path string) (err error) {
	var j job
	err = w.DB.QueryRowContext(ctx, `UPDATE source_files SET lease=unixepoch()+480
 WHERE source_dir=? AND source_path=? AND lease<=unixepoch()
 AND EXISTS (SELECT 1 FROM virtual_links WHERE source_file_id=source_files.id AND status='ACTIVE' AND is_user_modified=0)
 RETURNING id,source_path,sha256,mime_type,file_size,mod_time,lease`, w.Source, path).Scan(&j.id, &j.path, &j.sha, &j.mime, &j.size, &j.mtime, &j.lease)
	if err != nil {
		return fmt.Errorf("claim active unmodified link for %s: %w", path, err)
	}
	defer func() {
		_, release := w.DB.Exec("UPDATE source_files SET lease=0 WHERE id=? AND lease=?", j.id, j.lease)
		if err == nil {
			err = release
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 420*time.Second)
	defer cancel()
	if err = w.analyze(ctx, j); err != nil {
		return err
	}
	if err = w.DB.QueryRowContext(ctx, "SELECT coalesce(ai_summary,''),route_pending FROM source_files WHERE id=? AND sha256=? AND lease=?", j.id, j.sha, j.lease).Scan(&j.summary, &j.route); err != nil {
		return err
	}
	if j.route {
		return w.route(ctx, j)
	}
	return nil
}

// PreviewRoutes only populates derived caches. No sync, link edits or job claims.
func (w Worker) PreviewRoutes(ctx context.Context, file string) error {
	w.Preview = true
	rows, e := w.DB.QueryContext(ctx, `SELECT s.id,source_path,sha256,mime_type,coalesce(ai_summary,'') FROM source_files s JOIN virtual_links v ON v.source_file_id=s.id WHERE s.source_dir=? AND ai_status='INDEXED' AND v.status='ACTIVE' AND v.is_user_modified=0 ORDER BY s.id`, w.Source)
	if e != nil {
		return e
	}
	defer rows.Close()
	var jobs []job
	for rows.Next() {
		var j job
		if e = rows.Scan(&j.id, &j.path, &j.sha, &j.mime, &j.summary); e != nil {
			return e
		}
		if file == "" || filepath.Base(j.path) == file {
			jobs = append(jobs, j)
		}
	}
	if e = rows.Err(); e != nil {
		return e
	}
	if len(jobs) == 0 {
		return fmt.Errorf("no eligible indexed files")
	}
	for _, j := range jobs {
		if e = w.route(ctx, j); e != nil {
			return e
		}
	}
	return nil
}
