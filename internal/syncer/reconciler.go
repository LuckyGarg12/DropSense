package syncer

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/LuckyGarg12/dropsense/internal/rules"
	"github.com/LuckyGarg12/dropsense/internal/scanner"
	"github.com/LuckyGarg12/dropsense/internal/store"
)

type Reconciler struct {
	store *store.Store
}

func NewReconciler(s *store.Store) *Reconciler {
	return &Reconciler{store: s}
}

// Sync is now a clean orchestrator that executes the three reconciliation phases
func (r *Reconciler) Sync(ctx context.Context, sourceDir, viewDir string) error {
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

	if err := r.reconcileSources(ctx, absSource); err != nil {
		return fmt.Errorf("failed to reconcile sources: %w", err)
	}

	if err := r.reconcileUserEdits(absSource, absView); err != nil {
		return fmt.Errorf("failed to reconcile user edits: %w", err)
	}

	if err := r.materializeNewLinks(absSource, absView); err != nil {
		return fmt.Errorf("failed to materialize links: %w", err)
	}

	return nil
}

// =========================================================================
// PHASE 1: Scan Physical Source Folder & Reconcile Source Renames/Deletions
// =========================================================================
func (r *Reconciler) reconcileSources(ctx context.Context, absSource string) error {
	diskFiles, err := scanner.ScanDirectory(ctx, absSource, 4)
	if err != nil {
		return err
	}

	diskByPath := make(map[string]scanner.ScannedFile)
	for _, f := range diskFiles {
		diskByPath[f.Path] = f
	}

	dbSources, err := r.loadDBSources(absSource)
	if err != nil {
		return err
	}

	var missingDBSources []store.SourceRecord
	seenDiskPaths := make(map[string]bool)

	for _, dbRec := range dbSources {
		if _, exists := diskByPath[dbRec.SourcePath]; exists {
			seenDiskPaths[dbRec.SourcePath] = true
		} else {
			missingDBSources = append(missingDBSources, dbRec)
		}
	}

	for _, diskFile := range diskFiles {
		if seenDiskPaths[diskFile.Path] {
			continue
		}

		matchedID := int64(0)
		for i, missing := range missingDBSources {
			if (diskFile.FileID != "" && diskFile.FileID == missing.FileID) || diskFile.SHA256 == missing.SHA256 {
				matchedID = missing.ID
				missingDBSources = append(missingDBSources[:i], missingDBSources[i+1:]...)
				break
			}
		}

		if matchedID > 0 {
			fmt.Printf("[HEAL] Source file renamed: -> %s\n", filepath.Base(diskFile.Path))
			_, _ = r.store.DB().Exec(`UPDATE source_files SET source_path = ? WHERE id = ?`, diskFile.Path, matchedID)
			r.repointExistingLink(matchedID, diskFile.Path)
		} else {
			_, _ = r.store.DB().Exec(
				`INSERT INTO source_files (source_dir, file_id, source_path, sha256, mime_type, file_size) VALUES (?, ?, ?, ?, ?, ?)`,
				absSource, diskFile.FileID, diskFile.Path, diskFile.SHA256, diskFile.MimeType, diskFile.Size,
			)
		}
	}

	for _, deleted := range missingDBSources {
		var linkPath string
		_ = r.store.DB().QueryRow(`SELECT link_path FROM virtual_links WHERE source_file_id = ?`, deleted.ID).Scan(&linkPath)
		if linkPath != "" {
			_ = os.Remove(linkPath)
			fmt.Printf("[PRUNE] Source deleted, removed symlink: %s\n", filepath.Base(linkPath))
		}
		_, _ = r.store.DB().Exec(`DELETE FROM source_files WHERE id = ?`, deleted.ID)
	}

	return nil
}

// =========================================================================
// PHASE 2: Scan Logical View (~/DropSense) & Detect User Edits to Symlinks
// =========================================================================
func (r *Reconciler) reconcileUserEdits(absSource, absView string) error {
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

	dbLinks, err := r.loadDBLinks(absSource)
	if err != nil {
		return err
	}

	for _, linkRec := range dbLinks {
		if linkRec.Status == "REMOVED_BY_USER" {
			if actualLinkPath, exists := diskLinksByTarget[linkRec.SourcePath]; exists {
				cat := filepath.Base(filepath.Dir(actualLinkPath))
				_, _ = r.store.DB().Exec(`UPDATE virtual_links SET link_path=?, category=?, is_user_modified=1, status='ACTIVE' WHERE id=?`, actualLinkPath, cat, linkRec.ID)
			}
			continue
		}

		actualLinkPath, existsOnDisk := diskLinksByTarget[linkRec.SourcePath]
		if !existsOnDisk {
			fmt.Printf("[USER EDIT] User removed symlink from view: %s\n", filepath.Base(linkRec.LinkPath))
			_, _ = r.store.DB().Exec(`UPDATE virtual_links SET status = 'REMOVED_BY_USER' WHERE id = ?`, linkRec.ID)
		} else if actualLinkPath != linkRec.LinkPath {
			newCat := filepath.Base(filepath.Dir(actualLinkPath))
			fmt.Printf("[USER EDIT] User moved symlink to: %s/%s\n", newCat, filepath.Base(actualLinkPath))
			_, _ = r.store.DB().Exec(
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
func (r *Reconciler) materializeNewLinks(absSource, absView string) error {
	unlinkedSources, err := r.loadUnlinkedSources(absSource)
	if err != nil {
		return err
	}

	for _, src := range unlinkedSources {
		category := rules.Classify(src.SourcePath, src.MimeType)
		categoryDir := filepath.Join(absView, category)
		if err := os.MkdirAll(categoryDir, 0755); err != nil {
			return err
		}

		destLinkPath := resolveCollision(categoryDir, filepath.Base(src.SourcePath))
		if err := os.Symlink(src.SourcePath, destLinkPath); err != nil {
			return fmt.Errorf("failed to create symlink %s: %w", destLinkPath, err)
		}

		_, _ = r.store.DB().Exec(
			`INSERT INTO virtual_links (source_file_id, link_path, category, is_user_modified, status) VALUES (?, ?, ?, 0, 'ACTIVE')`,
			src.ID, destLinkPath, category,
		)
		fmt.Printf("[LINKED] %s -> %s/%s\n", filepath.Base(src.SourcePath), category, filepath.Base(destLinkPath))
	}

	return nil
}

func (r *Reconciler) repointExistingLink(sourceID int64, newSourcePath string) {
	var linkPath, status string
	err := r.store.DB().QueryRow(`SELECT link_path, status FROM virtual_links WHERE source_file_id = ?`, sourceID).Scan(&linkPath, &status)
	if err == nil && status == "ACTIVE" {
		_ = os.Remove(linkPath)
		_ = os.Symlink(newSourcePath, linkPath)
	}
}

func resolveCollision(dir, filename string) string {
	ext := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, ext)
	candidate := filepath.Join(dir, filename)

	counter := 1
	for {
		if _, err := os.Lstat(candidate); os.IsNotExist(err) {
			return candidate
		}
		candidate = filepath.Join(dir, fmt.Sprintf("%s_%d%s", base, counter, ext))
		counter++
	}
}

func (r *Reconciler) loadDBSources(sourceDir string) ([]store.SourceRecord, error) {
	rows, err := r.store.DB().Query(`SELECT id, source_dir, file_id, source_path, sha256, mime_type, file_size FROM source_files WHERE source_dir = ?`, sourceDir)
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

	// Final check to ensure the loop didn't exit due to a network/DB error
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return res, nil
}

func (r *Reconciler) loadDBLinks(sourceDir string) ([]store.LinkRecord, error) {
	rows, err := r.store.DB().Query(`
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

func (r *Reconciler) loadUnlinkedSources(sourceDir string) ([]store.SourceRecord, error) {
	rows, err := r.store.DB().Query(`
		SELECT s.id, s.source_dir, s.file_id, s.source_path, s.sha256, s.mime_type, s.file_size
		FROM source_files s
		LEFT JOIN virtual_links v ON s.id = v.source_file_id
		WHERE s.source_dir = ? AND v.id IS NULL`, sourceDir)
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
