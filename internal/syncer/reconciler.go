package syncer

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/LuckyGarg12/dropsense/internal/rules"
	"github.com/LuckyGarg12/dropsense/internal/scanner"
	"github.com/LuckyGarg12/dropsense/internal/store"
)

type Reconciler struct {
	mu    sync.Mutex
	store *store.Store
}

// DBTX is satisfied by both *sql.DB and *sql.Tx.
type DBTX interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func NewReconciler(s *store.Store) *Reconciler {
	return &Reconciler{store: s}
}

func (r *Reconciler) Sync(ctx context.Context, sourceDir, viewDir string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	absSource, err := filepath.Abs(sourceDir)
	if err != nil {
		return err
	}
	absView, err := filepath.Abs(viewDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(absView, 0755); err != nil {
		return err
	}

	// 1. Pre-scan OUTSIDE the transaction (avoids holding a DB write lock while hashing)
	cachedSources, err := r.loadDBSources(r.store.DB(), absSource)
	if err != nil {
		return fmt.Errorf("failed to load metadata cache: %w", err)
	}
	cacheByFileID := make(map[string]scanner.CachedMeta, len(cachedSources))
	for _, rec := range cachedSources {
		if rec.FileID != "" && rec.ModTime != 0 {
			cacheByFileID[rec.FileID] = scanner.CachedMeta{
				FileID:   rec.FileID,
				Size:     rec.FileSize,
				ModTime:  rec.ModTime,
				SHA256:   rec.SHA256,
				MimeType: rec.MimeType,
			}
		}
	}

	diskFiles, err := scanner.ScanDirectory(ctx, absSource, 4, cacheByFileID)
	if err != nil {
		return fmt.Errorf("failed to scan source directory: %w", err)
	}

	// 2. Begin atomic SQLite transaction for all state mutations
	tx, err := r.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	// Safe no-op if tx.Commit() succeeds; rolls back automatically on any early error return
	defer tx.Rollback()

	if err := recoverMoves(tx, absView); err != nil {
		return err
	}
	if err := r.reconcileSources(tx, absSource, diskFiles); err != nil {
		return fmt.Errorf("failed to reconcile sources: %w", err)
	}

	if err := r.reconcileUserEdits(tx, absSource, absView); err != nil {
		return fmt.Errorf("failed to reconcile user edits: %w", err)
	}

	if err := r.materializeNewLinks(tx, absSource, absView); err != nil {
		return fmt.Errorf("failed to materialize links: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit reconciliation transaction: %w", err)
	}

	return nil
}

// =========================================================================
// PHASE 1: Scan Physical Source Folder & Reconcile Source Renames/Deletions
// =========================================================================
func (r *Reconciler) reconcileSources(q DBTX, absSource string, diskFiles []scanner.ScannedFile) error {
	dbSources, err := r.loadDBSources(q, absSource)
	if err != nil {
		return err
	}

	// Build fast-path cache keyed by OS FileID
	cacheByFileID := make(map[string]scanner.CachedMeta, len(dbSources))
	for _, rec := range dbSources {
		if rec.FileID != "" && rec.ModTime != 0 {
			cacheByFileID[rec.FileID] = scanner.CachedMeta{
				FileID:   rec.FileID,
				Size:     rec.FileSize,
				ModTime:  rec.ModTime,
				SHA256:   rec.SHA256,
				MimeType: rec.MimeType,
			}
		}
	}

	diskByPath := make(map[string]scanner.ScannedFile, len(diskFiles))
	for _, f := range diskFiles {
		diskByPath[f.Path] = f
	}

	var missingDBSources []store.SourceRecord
	seenDiskPaths := make(map[string]bool)

	for _, dbRec := range dbSources {
		if diskFile, exists := diskByPath[dbRec.SourcePath]; exists {
			seenDiskPaths[dbRec.SourcePath] = true
			if err := r.syncModifiedSource(q, dbRec, diskFile); err != nil {
				return err
			}
		} else {
			missingDBSources = append(missingDBSources, dbRec)
		}
	}

	// Collect all disk files not currently at a known DB path
	var unseenDiskFiles []scanner.ScannedFile
	for _, f := range diskFiles {
		if !seenDiskPaths[f.Path] {
			unseenDiskFiles = append(unseenDiskFiles, f)
		}
	}

	// Pass 1: Match renames strictly by OS FileID (Inode / FileIndex)
	var unmatchedDisk []scanner.ScannedFile
	for _, diskFile := range unseenDiskFiles {
		matchedIdx := -1
		if diskFile.FileID != "" {
			for i, missing := range missingDBSources {
				if diskFile.FileID == missing.FileID {
					matchedIdx = i
					break
				}
			}
		}

		if matchedIdx >= 0 {
			matched := missingDBSources[matchedIdx]
			missingDBSources = append(missingDBSources[:matchedIdx], missingDBSources[matchedIdx+1:]...)
			if err := r.syncModifiedSource(q, matched, diskFile); err != nil {
				return err
			}
			if err := r.healRenamedSource(q, matched.ID, diskFile); err != nil {
				return err
			}
		} else {
			unmatchedDisk = append(unmatchedDisk, diskFile)
		}
	}

	// Pass 2: Fallback match by SHA-256 (for cross-device moves or atomic editor saves)
	for _, diskFile := range unmatchedDisk {
		matchedIdx := -1
		for i, missing := range missingDBSources {
			if diskFile.SHA256 == missing.SHA256 {
				matchedIdx = i
				break
			}
		}

		if matchedIdx >= 0 {
			matched := missingDBSources[matchedIdx]
			missingDBSources = append(missingDBSources[:matchedIdx], missingDBSources[matchedIdx+1:]...)
			if err := r.syncModifiedSource(q, matched, diskFile); err != nil {
				return err
			}
			if err := r.healRenamedSource(q, matched.ID, diskFile); err != nil {
				return err
			}
		} else {
			// Brand new file (could be unique or a duplicate copy)
			if _, err := q.Exec(
				`INSERT INTO source_files (source_dir, file_id, source_path, sha256, mime_type, file_size, mod_time) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				absSource, diskFile.FileID, diskFile.Path, diskFile.SHA256, diskFile.MimeType, diskFile.Size, diskFile.ModTime,
			); err != nil {
				return err
			}
		}
	}

	// Build a set of all IDs being deleted so failover never promotes another deleted file
	missingIDs := make(map[int64]bool, len(missingDBSources))
	for _, m := range missingDBSources {
		missingIDs[m.ID] = true
	}

	// Process deletions with automatic primary-to-backup failover
	for _, deleted := range missingDBSources {
		if err := r.handleDeletedSource(q, deleted, missingIDs); err != nil {
			return err
		}
	}

	return nil
}

// =========================================================================
// PHASE 2: Scan Logical View (~/DropSense) & Detect User Edits to Symlinks
// =========================================================================
func (r *Reconciler) reconcileUserEdits(q DBTX, absSource, absView string) error {
	diskLinksByTarget := make(map[string]string)

	_ = filepath.WalkDir(absView, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return nil
		}
		if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
			_ = os.Remove(path)
			return nil
		}
		diskLinksByTarget[target] = path
		return nil
	})

	dbLinks, err := r.loadDBLinks(q, absSource)
	if err != nil {
		return err
	}

	for _, linkRec := range dbLinks {
		if linkRec.Status == "REMOVED_BY_USER" {
			if actualLinkPath, exists := diskLinksByTarget[linkRec.SourcePath]; exists {
				cat := filepath.Base(filepath.Dir(actualLinkPath))
				_, _ = q.Exec(`UPDATE virtual_links SET link_path=?, category=?, is_user_modified=1, status='ACTIVE' WHERE id=?`, actualLinkPath, cat, linkRec.ID)
			}
			continue
		}

		actualLinkPath, existsOnDisk := diskLinksByTarget[linkRec.SourcePath]
		if !existsOnDisk {
			fmt.Printf("[USER EDIT] User removed symlink from view: %s\n", filepath.Base(linkRec.LinkPath))
			_, _ = q.Exec(`UPDATE virtual_links SET status = 'REMOVED_BY_USER' WHERE id = ?`, linkRec.ID)
		} else if actualLinkPath != linkRec.LinkPath {
			newCat := filepath.Base(filepath.Dir(actualLinkPath))
			fmt.Printf("[USER EDIT] User moved symlink to: %s/%s\n", newCat, filepath.Base(actualLinkPath))
			_, _ = q.Exec(
				`UPDATE virtual_links SET link_path = ?, category = ?, is_user_modified = 1 WHERE id = ?`,
				actualLinkPath, newCat, linkRec.ID,
			)
		}
	}

	return nil
}

// =========================================================================
// PHASE 3: Create Symlinks for Unorganized Source Files
// =========================================================================
func (r *Reconciler) materializeNewLinks(q DBTX, absSource, absView string) error {
	unlinkedSources, err := r.loadUnlinkedSources(q, absSource)
	if err != nil {
		return err
	}

	seenHashes := make(map[string]bool)

	for _, src := range unlinkedSources {
		if seenHashes[src.SHA256] {
			fmt.Printf("[DEDUPE] Hiding duplicate in view: %s\n", filepath.Base(src.SourcePath))
			continue
		}
		seenHashes[src.SHA256] = true

		category := rules.Classify(src.SourcePath, src.MimeType)
		categoryDir := filepath.Join(absView, category)
		if err := os.MkdirAll(categoryDir, 0755); err != nil {
			return err
		}

		if info, err := os.Lstat(categoryDir); err != nil || !info.IsDir() {
			return fmt.Errorf("unsafe category %s", categoryDir)
		}
		destLinkPath, err := ensureLink(categoryDir, src.SourcePath)
		if err != nil {
			return fmt.Errorf("failed to create symlink %s: %w", destLinkPath, err)
		}

		if _, err := q.Exec(
			`INSERT INTO virtual_links (source_file_id, link_path, category, is_user_modified, status) VALUES (?, ?, ?, 0, 'ACTIVE')`,
			src.ID, destLinkPath, category,
		); err != nil {
			return err
		}
		fmt.Printf("[LINKED] %s -> %s/%s\n", filepath.Base(src.SourcePath), category, filepath.Base(destLinkPath))
	}

	return nil
}

func (r *Reconciler) repointExistingLink(q DBTX, sourceID int64, newSourcePath string) error {
	var oldLinkPath, status string
	err := q.QueryRow(
		`SELECT link_path, status FROM virtual_links WHERE source_file_id = ?`,
		sourceID,
	).Scan(&oldLinkPath, &status)
	if err == sql.ErrNoRows {
		return nil // Not linked yet; Phase 3 will handle it
	}
	if err != nil {
		return err
	}

	if status != "ACTIVE" {
		return nil // Respect REMOVED_BY_USER
	}

	if info, err := os.Lstat(oldLinkPath); os.IsNotExist(err) || err == nil && info.Mode()&os.ModeSymlink == 0 {
		return nil
	} else if err != nil {
		return err
	}
	// 1. Remove the old symlink before resolving collisions
	if err := os.Remove(oldLinkPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove old symlink %s: %w", oldLinkPath, err)
	}

	// 2. Keep the symlink in its current folder, but adopt the new source filename
	linkDir := filepath.Dir(oldLinkPath)
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		return err
	}
	newLinkPath, err := ensureLink(linkDir, newSourcePath)

	// 3. Create the renamed symlink pointing to the new source path
	if err != nil {
		return fmt.Errorf("failed to create renamed symlink %s: %w", newLinkPath, err)
	}

	// 4. Update link_path in SQLite so Phase 2 sees the updated state
	if _, err := q.Exec(
		`UPDATE virtual_links SET link_path = ? WHERE source_file_id = ?`,
		newLinkPath, sourceID,
	); err != nil {
		return fmt.Errorf("failed to update link_path in db: %w", err)
	}

	fmt.Printf("[HEAL] Renamed symlink: %s -> %s\n", filepath.Base(oldLinkPath), filepath.Base(newLinkPath))
	return nil
}

func (r *Reconciler) healRenamedSource(q DBTX, sourceID int64, diskFile scanner.ScannedFile) error {
	fmt.Printf("[HEAL] Source file renamed: -> %s\n", filepath.Base(diskFile.Path))
	if _, err := q.Exec(
		`UPDATE source_files SET source_path = ?, file_id = ?, file_size = ?, mod_time = ? WHERE id = ?`,
		diskFile.Path, diskFile.FileID, diskFile.Size, diskFile.ModTime, sourceID,
	); err != nil {
		return err
	}
	return r.repointExistingLink(q, sourceID, diskFile.Path)
}

func (r *Reconciler) handleDeletedSource(q DBTX, deleted store.SourceRecord, missingIDs map[int64]bool) error {
	var linkID int64
	var linkPath, status string
	err := q.QueryRow(
		`SELECT id, link_path, status FROM virtual_links WHERE source_file_id = ?`,
		deleted.ID,
	).Scan(&linkID, &linkPath, &status)

	if err == sql.ErrNoRows {
		// Deleted file was a hidden duplicate copy; remove its DB record only
		_, err = q.Exec(`DELETE FROM source_files WHERE id = ?`, deleted.ID)
		return err
	}
	if err != nil {
		return err
	}

	// Deleted file was the primary; search for a surviving backup with the same SHA-256
	backupID, backupPath, err := r.findSurvivingDuplicate(q, deleted.SourceDir, deleted.SHA256, missingIDs)
	if err != nil {
		return err
	}

	if backupID > 0 {
		if err := transfer(q, deleted.ID, backupID); err != nil {
			return err
		}
		// 1. Transfer ownership BEFORE deleting the old primary to prevent ON DELETE CASCADE
		if _, err := q.Exec(
			`UPDATE virtual_links SET source_file_id = ? WHERE id = ?`,
			backupID, linkID,
		); err != nil {
			return err
		}

		// 2. Repoint & rename the active symlink to match the newly promoted backup
		if err := r.repointExistingLink(q, backupID, backupPath); err != nil {
			return err
		}

		// 3. Delete the old primary row
		if _, err := q.Exec(`DELETE FROM source_files WHERE id = ?`, deleted.ID); err != nil {
			return err
		}

		fmt.Printf("[FAILOVER] Primary deleted; promoted duplicate: %s\n", filepath.Base(backupPath))
		return nil
	}

	// No surviving backups exist: prune the symlink and delete the source record
	if target, err := os.Readlink(linkPath); err == nil && target == deleted.SourcePath && status == "ACTIVE" {
		if err := os.Remove(linkPath); err != nil {
			return err
		}
		fmt.Printf("[PRUNE] Source deleted, removed symlink: %s\n", filepath.Base(linkPath))
	}
	_, err = q.Exec(`DELETE FROM source_files WHERE id = ?`, deleted.ID)
	return err
}

func (r *Reconciler) findSurvivingDuplicate(q DBTX, sourceDir, sha256 string, missingIDs map[int64]bool) (int64, string, error) {
	rows, err := q.Query(
		`SELECT id, source_path FROM source_files WHERE source_dir = ? AND sha256 = ? ORDER BY id ASC`,
		sourceDir, sha256,
	)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()

	for rows.Next() {
		var id int64
		var path string
		if err := rows.Scan(&id, &path); err != nil {
			return 0, "", err
		}
		if !missingIDs[id] {
			return id, path, nil
		}
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	return 0, "", nil
}

func (r *Reconciler) loadDBSources(q DBTX, sourceDir string) ([]store.SourceRecord, error) {
	rows, err := q.Query(
		`SELECT id, source_dir, file_id, source_path, sha256, mime_type, file_size, mod_time
		 FROM source_files WHERE source_dir = ?`, sourceDir)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var res []store.SourceRecord
	for rows.Next() {
		var s store.SourceRecord
		if err := rows.Scan(&s.ID, &s.SourceDir, &s.FileID, &s.SourcePath, &s.SHA256, &s.MimeType, &s.FileSize, &s.ModTime); err != nil {
			return nil, err
		}
		res = append(res, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

func (r *Reconciler) loadDBLinks(q DBTX, sourceDir string) ([]store.LinkRecord, error) {
	rows, err := q.Query(`
		SELECT v.id, v.source_file_id, s.source_path, v.link_path, v.category, v.is_user_modified, v.status
		FROM virtual_links v
		JOIN source_files s ON s.id = v.source_file_id
		WHERE s.source_dir = ?`, sourceDir)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var res []store.LinkRecord
	for rows.Next() {
		var l store.LinkRecord
		if err := rows.Scan(&l.ID, &l.SourceFileID, &l.SourcePath, &l.LinkPath, &l.Category, &l.IsUserModified, &l.Status); err != nil {
			return nil, err
		}
		res = append(res, l)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return res, nil
}

func (r *Reconciler) loadUnlinkedSources(q DBTX, sourceDir string) ([]store.SourceRecord, error) {
	rows, err := q.Query(`
		SELECT s.id, s.source_dir, s.file_id, s.source_path, s.sha256, s.mime_type, s.file_size
		FROM source_files s
		WHERE s.source_dir = ?
		  AND NOT EXISTS (
			SELECT 1
			FROM virtual_links v
			JOIN source_files s2 ON s2.id = v.source_file_id
			WHERE s2.source_dir = s.source_dir
			  AND s2.sha256 = s.sha256
		  )
		ORDER BY s.id ASC`, sourceDir)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var res []store.SourceRecord
	for rows.Next() {
		var s store.SourceRecord
		if err := rows.Scan(&s.ID, &s.SourceDir, &s.FileID, &s.SourcePath, &s.SHA256, &s.MimeType, &s.FileSize); err != nil {
			return nil, err
		}
		res = append(res, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

func (r *Reconciler) syncModifiedSource(q DBTX, dbRec store.SourceRecord, diskFile scanner.ScannedFile) error {
	contentChanged := dbRec.SHA256 != diskFile.SHA256
	metaChanged := dbRec.FileID != diskFile.FileID ||
		dbRec.FileSize != diskFile.Size ||
		dbRec.MimeType != diskFile.MimeType ||
		dbRec.ModTime != diskFile.ModTime

	if contentChanged {
		var backup int64
		err := q.QueryRow("SELECT id FROM source_files WHERE source_dir=? AND sha256=? AND id<>? LIMIT 1", dbRec.SourceDir, dbRec.SHA256, dbRec.ID).Scan(&backup)
		if err == nil {
			if err = transfer(q, dbRec.ID, backup); err != nil {
				return err
			}
		} else if err != sql.ErrNoRows {
			return err
		}
	}
	if !contentChanged && !metaChanged {
		return nil
	}

	if _, err := q.Exec(
		`UPDATE source_files
		 SET file_id = ?, sha256 = ?, mime_type = ?, file_size = ?, mod_time = ?
		 WHERE id = ?`,
		diskFile.FileID, diskFile.SHA256, diskFile.MimeType, diskFile.Size, diskFile.ModTime, dbRec.ID,
	); err != nil {
		return fmt.Errorf("failed to update modified source %s: %w", diskFile.Path, err)
	}

	if contentChanged {
		fmt.Printf("[MODIFIED] Content updated, refreshed SHA-256: %s\n", filepath.Base(diskFile.Path))
	}
	return nil
}

func ensureLink(dir, source string) (string, error) {
	filename := filepath.Base(source)
	ext := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, ext)
	candidate := filepath.Join(dir, filename)

	counter := 1
	for {
		if target, err := os.Readlink(candidate); err == nil && target == source {
			return candidate, nil
		}
		if err := os.Symlink(source, candidate); err == nil {
			return candidate, nil
		} else if !os.IsExist(err) {
			return "", err
		}
		candidate = filepath.Join(dir, fmt.Sprintf("%s_%d%s", base, counter, ext))
		counter++
	}
}
