package syncer

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Finish a recorded relocation only when its new link still points to the expected source.
func recoverMoves(q DBTX, view string) error {
	type move struct {
		id                int64
		dest, source, old string
	}
	rows, e := q.Query(`SELECT s.id,m.destination,s.source_path,v.link_path FROM pending_moves m JOIN source_files s ON m.source_file_id=s.id JOIN virtual_links v ON v.source_file_id=s.id WHERE m.view_dir=? AND v.status='ACTIVE' AND v.is_user_modified=0`, view)
	if e != nil {
		return e
	}
	defer rows.Close()
	var moves []move
	for rows.Next() {
		var m move
		if e = rows.Scan(&m.id, &m.dest, &m.source, &m.old); e != nil {
			return e
		}
		moves = append(moves, m)
	}
	if e = rows.Err(); e != nil {
		return e
	}
	if len(moves) == 0 {
		return nil
	}
	root, e := os.OpenRoot(view)
	if e != nil {
		return e
	}
	defer root.Close()
	for _, m := range moves {
		rel, err := filepath.Rel(view, m.old)
		if err != nil || !filepath.IsLocal(rel) || !filepath.IsLocal(m.dest) {
			continue
		}
		dir, err := root.Open(m.dest)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil {
			entries, err := dir.ReadDir(-1)
			dir.Close()
			if err != nil {
				return err
			}
			name := filepath.Base(m.source)
			ext := filepath.Ext(name)
			for _, entry := range entries {
				file := entry.Name()
				if file != name {
					prefix := strings.TrimSuffix(name, ext) + "_"
					if !strings.HasPrefix(file, prefix) || filepath.Ext(file) != ext {
						continue
					}
					if _, err = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(file, prefix), ext)); err != nil {
						continue
					}
				}
				next := filepath.Join(m.dest, file)
				if t, err := root.Readlink(next); err != nil || t != m.source || next == rel {
					continue
				}
				if verifyTarget(filepath.Join(view, next), m.source) != nil {
					continue
				}
				if t, err := root.Readlink(rel); err == nil && t == m.source {
					if err = root.Remove(rel); err != nil {
						return err
					}
				}
				if _, err = q.Exec("UPDATE virtual_links SET link_path=?,category=? WHERE source_file_id=?", filepath.Join(view, next), m.dest, m.id); err != nil {
					return err
				}
				if _, err = q.Exec("UPDATE source_files SET route_pending=0,lease=0 WHERE id=?", m.id); err != nil {
					return err
				}
				break
			}
		}
		if _, err = q.Exec("DELETE FROM pending_moves WHERE source_file_id=?", m.id); err != nil {
			return err
		}
	}
	return nil
}
