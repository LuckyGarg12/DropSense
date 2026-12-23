package syncer

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func transfer(q DBTX, from, to int64) error {
	const cols = "ai_status,ai_summary,ai_tags,ai_indexed_at,ai_model,embedding_model,ai_partial,ai_version,ai_category,ai_confidence,route_pending"
	res, e := q.Exec("UPDATE source_files SET ("+cols+")=(SELECT "+cols+" FROM source_files WHERE id=?) WHERE id=? AND ai_status!='INDEXED' AND EXISTS(SELECT 1 FROM source_files WHERE id=? AND ai_status='INDEXED')", from, to, from)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil || n == 0 {
		return e
	}
	_, e = q.Exec("UPDATE file_chunks SET source_file_id=? WHERE source_file_id=?", to, from)
	return e
}

// Tree includes empty directories and excludes symlinks. Compare again after inference.
func Tree(view, base string) ([]string, error) {
	var paths []string
	e := filepath.WalkDir(filepath.Join(view, base), func(path string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if !d.IsDir() {
			return nil
		}
		rel, e := filepath.Rel(view, path)
		if e != nil {
			return e
		}
		paths = append(paths, rel)
		if strings.Count(rel, string(os.PathSeparator)) >= 2 {
			return filepath.SkipDir
		}
		return nil
	})
	return paths, e
}

func (r *Reconciler) Organize(id int64, sha, source, view, base, dest, reason string, score float64, snapshot []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	tree, e := Tree(view, base)
	if e != nil {
		return e
	}
	if strings.Join(tree, "\x00") != strings.Join(snapshot, "\x00") {
		return fmt.Errorf("folder tree changed")
	}
	if !filepath.IsLocal(dest) || !strings.HasPrefix(dest, base+string(os.PathSeparator)) || strings.Count(dest, string(os.PathSeparator)) > 2 {
		return fmt.Errorf("invalid destination")
	}
	if _, e = r.store.DB().Exec("INSERT OR REPLACE INTO pending_moves VALUES(?,?,?)", id, view, dest); e != nil {
		return e
	}
	tx, e := r.store.DB().Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var old string
	e = tx.QueryRow(`SELECT link_path FROM virtual_links v JOIN source_files s ON s.id=v.source_file_id WHERE s.id=? AND sha256=? AND source_path=? AND status='ACTIVE' AND is_user_modified=0 AND route_pending=1`, id, sha, source).Scan(&old)
	if e == sql.ErrNoRows {
		return nil
	}
	if e != nil {
		return e
	}
	rel, e := filepath.Rel(view, old)
	if e != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("link outside view")
	}
	root, e := os.OpenRoot(view)
	if e != nil {
		return e
	}
	defer root.Close()
	if target, e := root.Readlink(rel); e != nil || target != source {
		return fmt.Errorf("manual link change pending reconciliation")
	}
	for _, p := range []string{filepath.Dir(dest), dest} {
		info, err := root.Lstat(p)
		if os.IsNotExist(err) {
			if err = root.Mkdir(p, 0755); err != nil {
				return err
			}
		} else if err != nil || !info.IsDir() {
			return fmt.Errorf("unsafe directory %s", p)
		}
	}
	next := rel
	if filepath.Dir(rel) != dest {
		name := filepath.Base(source)
		ext := filepath.Ext(name)
		for i := 0; ; i++ {
			next = filepath.Join(dest, name)
			if t, err := root.Readlink(next); err == nil && t == source {
				break
			}
			// Use the same Windows absolute-target encoding as the Phase 1 links.
			err := os.Symlink(source, filepath.Join(view, next))
			if err == nil {
				break
			}
			if !os.IsExist(err) {
				return err
			}
			name = fmt.Sprintf("%s_%d%s", strings.TrimSuffix(filepath.Base(source), ext), i+1, ext)
		}
		if err := verifyTarget(filepath.Join(view, next), source); err != nil {
			return err
		}
		if t, err := root.Readlink(rel); err != nil || t != source {
			return fmt.Errorf("link changed")
		}
		if e = root.Remove(rel); e != nil {
			return e
		}
	}
	path := filepath.Join(view, next)
	if _, e = tx.Exec("UPDATE virtual_links SET link_path=?,category=? WHERE source_file_id=?", path, dest, id); e != nil {
		return e
	}
	if _, e = tx.Exec("UPDATE source_files SET ai_category=?,ai_confidence=?,route_pending=0 WHERE id=?", dest, score, id); e != nil {
		return e
	}
	if _, e = tx.Exec("INSERT INTO routing_decisions(source_file_id,previous_path,selected_path,confidence,reason) VALUES(?,?,?,?,?)", id, old, path, score, reason); e != nil {
		return e
	}
	if _, e = tx.Exec("INSERT OR IGNORE INTO folders(view_dir,relative_path) VALUES(?,?)", view, dest); e != nil {
		return e
	}
	if _, e = tx.Exec("INSERT OR REPLACE INTO folder_assignments SELECT ?,id,'AI' FROM folders WHERE view_dir=? AND relative_path=?", id, view, dest); e != nil {
		return e
	}
	if _, e = tx.Exec("DELETE FROM pending_moves WHERE source_file_id=?", id); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	if strings.HasPrefix(reason, "Topic rule: ") {
		fmt.Printf("[AI ROUTE] %s -> %s (%s)\n", rel, next, reason)
	} else {
		fmt.Printf("[AI ROUTE] %s -> %s (routing score %.3f)\n", rel, next, score)
	}
	return nil
}

func verifyTarget(link, source string) error {
	want, err := os.Stat(source)
	if err != nil {
		return err
	}
	got, err := os.Stat(link)
	if err != nil {
		return fmt.Errorf("cannot follow new link %s: %w", link, err)
	}
	if !os.SameFile(want, got) {
		return fmt.Errorf("link target mismatch: %s", link)
	}
	return nil
}
