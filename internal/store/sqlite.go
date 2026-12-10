package store

import (
	"database/sql"

	_ "modernc.org/sqlite"
)

type SourceRecord struct {
	ID         int64
	SourceDir  string
	FileID     string
	SourcePath string
	SHA256     string
	MimeType   string
	FileSize   int64
}

type LinkRecord struct {
	ID             int64
	SourceFileID   int64
	SourcePath     string // Joined from source_files
	LinkPath       string
	Category       string
	IsUserModified bool
	Status         string // 'ACTIVE' or 'REMOVED_BY_USER'
}

type Store struct {
	db *sql.DB
}

func NewStore(dbPath string) (*Store, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	schema := `
	PRAGMA foreign_keys = ON;

	CREATE TABLE IF NOT EXISTS source_files (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		source_dir TEXT NOT NULL,
		file_id TEXT NOT NULL,
		source_path TEXT UNIQUE NOT NULL,
		sha256 TEXT NOT NULL,
		mime_type TEXT NOT NULL,
		file_size INTEGER NOT NULL
	);

	CREATE TABLE IF NOT EXISTS virtual_links (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		source_file_id INTEGER UNIQUE NOT NULL REFERENCES source_files(id) ON DELETE CASCADE,
		link_path TEXT UNIQUE NOT NULL,
		category TEXT NOT NULL,
		is_user_modified BOOLEAN DEFAULT 0,
		status TEXT DEFAULT 'ACTIVE'
	);
	
	CREATE INDEX IF NOT EXISTS idx_source_dir_sha256
	ON source_files(source_dir, sha256);`

	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) DB() *sql.DB  { return s.db }
func (s *Store) Close() error { return s.db.Close() }
