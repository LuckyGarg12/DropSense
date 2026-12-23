package store

import (
	"database/sql"
	"strings"
)

func migrateAI(db *sql.DB) error {
	tx, e := db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, col := range []string{"ai_status TEXT DEFAULT 'PENDING'", "ai_summary TEXT", "ai_tags TEXT", "ai_error TEXT", "ai_attempts INTEGER DEFAULT 0", "ai_next_retry INTEGER DEFAULT 0", "ai_indexed_at INTEGER", "ai_model TEXT", "embedding_model TEXT", "ai_partial INTEGER", "ai_version INTEGER", "ai_category TEXT", "ai_confidence REAL", "route_pending INTEGER DEFAULT 0", "lease INTEGER DEFAULT 0"} {
		if _, e = tx.Exec("ALTER TABLE source_files ADD COLUMN " + col); e != nil && !strings.Contains(e.Error(), "duplicate column name") {
			return e
		}
	}
	_, e = tx.Exec(`
 CREATE TABLE IF NOT EXISTS file_chunks(id INTEGER PRIMARY KEY,source_file_id INTEGER REFERENCES source_files ON DELETE CASCADE,chunk_index INTEGER,location TEXT,content TEXT,embedding BLOB,UNIQUE(source_file_id,chunk_index));
 CREATE TABLE IF NOT EXISTS document_vectors(source_file_id INTEGER PRIMARY KEY REFERENCES source_files ON DELETE CASCADE, model TEXT NOT NULL,vector BLOB NOT NULL);
 CREATE TRIGGER IF NOT EXISTS centroid_insert AFTER INSERT ON file_chunks BEGIN DELETE FROM document_vectors WHERE source_file_id=new.source_file_id; END;
 CREATE TRIGGER IF NOT EXISTS centroid_delete AFTER DELETE ON file_chunks BEGIN DELETE FROM document_vectors WHERE source_file_id=old.source_file_id; END;
 CREATE TRIGGER IF NOT EXISTS centroid_update AFTER UPDATE ON file_chunks BEGIN DELETE FROM document_vectors WHERE source_file_id IN (old.source_file_id,new.source_file_id); END;
 CREATE TABLE IF NOT EXISTS route_profiles(path TEXT,model TEXT,description TEXT,aliases TEXT,vector BLOB,PRIMARY KEY(path,model));
 CREATE VIRTUAL TABLE IF NOT EXISTS file_chunks_fts USING fts5(content,content='file_chunks',content_rowid='id');
 CREATE TRIGGER IF NOT EXISTS chunks_add AFTER INSERT ON file_chunks BEGIN INSERT INTO file_chunks_fts(rowid,content) VALUES(new.id,new.content); END;
 CREATE TRIGGER IF NOT EXISTS chunks_delete AFTER DELETE ON file_chunks BEGIN INSERT INTO file_chunks_fts(file_chunks_fts,rowid,content) VALUES('delete',old.id,old.content); END;
 CREATE TRIGGER IF NOT EXISTS chunks_update AFTER UPDATE OF content ON file_chunks BEGIN
 INSERT INTO file_chunks_fts(file_chunks_fts,rowid,content) VALUES('delete',old.id,old.content);
 INSERT INTO file_chunks_fts(rowid,content) VALUES(new.id,new.content); END;
 CREATE TABLE IF NOT EXISTS pending_moves(source_file_id INTEGER PRIMARY KEY REFERENCES source_files ON DELETE CASCADE,view_dir TEXT,destination TEXT);
 CREATE TABLE IF NOT EXISTS folders(id INTEGER PRIMARY KEY AUTOINCREMENT,view_dir TEXT,relative_path TEXT,profile_input TEXT,description TEXT,aliases TEXT,embedding BLOB,embedding_model TEXT, UNIQUE(view_dir,relative_path));
 CREATE TABLE IF NOT EXISTS folder_assignments(source_file_id INTEGER PRIMARY KEY REFERENCES source_files ON DELETE CASCADE,folder_id INTEGER REFERENCES folders ON DELETE CASCADE,assignment_type TEXT);
 CREATE TABLE IF NOT EXISTS routing_decisions(id INTEGER PRIMARY KEY,source_file_id INTEGER REFERENCES source_files ON DELETE CASCADE,previous_path TEXT,selected_path TEXT,confidence REAL,reason TEXT,created_at INTEGER DEFAULT(unixepoch()));
 CREATE TRIGGER IF NOT EXISTS invalidate_ai AFTER UPDATE OF sha256 ON source_files WHEN old.sha256<>new.sha256 BEGIN
 DELETE FROM file_chunks WHERE source_file_id=new.id;
 UPDATE source_files SET ai_status='PENDING',ai_summary=NULL,ai_tags=NULL,ai_attempts=0,ai_next_retry=0,lease=0,ai_category=NULL,ai_confidence=NULL,ai_partial=NULL,ai_error=NULL,ai_indexed_at=NULL,embedding_model=NULL,ai_model=NULL,route_pending=0 WHERE id=new.id;
 END;`)
	if e != nil {
		return e
	}
	return tx.Commit()
}
