package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/LuckyGarg12/dropsense/internal/rules"
)

type peer struct {
	id            int64
	label, folder string
	score         float64
	vector        []byte
}

// Look at already indexed content, independent of routing order or folder names.
func (w Worker) related(ctx context.Context, j job, base, model string, doc []byte) ([]peer, error) {
	rows, e := w.DB.QueryContext(ctx, `SELECT s.id,s.source_path,s.mime_type,coalesce(s.ai_tags,''),d.vector,v.link_path
 FROM document_vectors d JOIN source_files s ON s.id=d.source_file_id JOIN virtual_links v ON v.source_file_id=s.id AND v.status='ACTIVE' AND v.is_user_modified=0
 WHERE s.source_dir=? AND d.model=? AND s.ai_status='INDEXED' AND s.sha256<>?
 ORDER BY s.source_path`, w.Source, model, j.sha)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var near []peer
	for rows.Next() {
		var path, mime, tags, link string
		var id int64
		var b []byte
		if e = rows.Scan(&id, &path, &mime, &tags, &b, &link); e != nil {
			return nil, e
		}
		if rules.Classify(path, mime) != base {
			continue
		}
		s := Cos(doc, b)
		if s >= .84 {
			folder, err := filepath.Rel(w.View, filepath.Dir(link))
			if err != nil || !filepath.IsLocal(folder) {
				continue
			}
			near = append(near, peer{id, subjectHint(path, tags), folder, s, b})
			sort.SliceStable(near, func(i, k int) bool { return near[i].score > near[k].score })
			near = near[:min(2, len(near))]
		}
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	var out []peer
	for _, m := range near {
		if m.score >= near[0].score-.045 {
			out = append(out, m)
		}
	}
	return out, nil
}

func subjectHint(path, tags string) string {
	var labels []string
	if json.Unmarshal([]byte(tags), &labels) != nil {
		labels = nil
	}
	s := []rune(fmt.Sprintf("%s: %s", filepath.Base(path), strings.Join(labels[:min(len(labels), 3)], ", ")))
	return string(s[:min(len(s), 200)])
}

// A new folder should have another potential member. If close neighbors
// have already been filed, prefer evaluating their existing folders.
func supportedByPeer(c candidate, peers []peer, base string) bool {
	for _, p := range peers {
		if p.folder == base && Cos(c.vector, p.vector) >= reuseFloor {
			return true
		}
	}
	return false
}
