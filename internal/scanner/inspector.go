package scanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
)

type ScannedFile struct {
	FileID   string // OS Inode or Windows FileIndex
	Path     string
	Size     int64
	ModTime  int64
	SHA256   string
	MimeType string
}

// CachedMeta holds previously persisted metadata used to skip re-hashing.
type CachedMeta struct {
	FileID   string
	Size     int64
	ModTime  int64
	SHA256   string
	MimeType string
}

// ScanDirectory concurrently inspects top-level files, reusing cached hashes when unchanged.
func ScanDirectory(ctx context.Context, sourceDir string, workers int, cacheByFileID map[string]CachedMeta) ([]ScannedFile, error) {
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		return nil, err
	}

	jobs := make(chan string, len(entries))
	results := make(chan ScannedFile, len(entries))
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range jobs {
				select {
				case <-ctx.Done():
					return
				default:
					if meta, err := inspectSingleFile(path, cacheByFileID); err == nil {
						results <- meta
					}
				}
			}
		}()
	}

	for _, entry := range entries {
		if entry.IsDir() || ShouldIgnore(entry.Name()) {
			continue
		}
		jobs <- filepath.Join(sourceDir, entry.Name())
	}
	close(jobs)

	wg.Wait()
	close(results)

	var files []ScannedFile
	for f := range results {
		files = append(files, f)
	}
	return files, ctx.Err()
}

func inspectSingleFile(path string, cacheByFileID map[string]CachedMeta) (ScannedFile, error) {
	// 1. Cheap metadata lookup (no file content read)
	info, err := os.Stat(path)
	if err != nil {
		return ScannedFile{}, err
	}

	fileID := getOSFileID(info, path)
	size := info.Size()
	modTime := info.ModTime().UnixNano()

	// 2. Fast-path: reuse cached SHA-256 & MIME if (file_id, size, mod_time) all match
	if fileID != "" && cacheByFileID != nil {
		if cached, ok := cacheByFileID[fileID]; ok &&
			cached.Size == size &&
			cached.ModTime == modTime &&
			cached.ModTime != 0 {
			return ScannedFile{
				FileID:   fileID,
				Path:     path,
				Size:     size,
				ModTime:  modTime,
				SHA256:   cached.SHA256,
				MimeType: cached.MimeType,
			}, nil
		}
	}

	// 3. Slow-path (new or modified file): open, detect MIME, and stream SHA-256
	f, err := os.Open(path)
	if err != nil {
		return ScannedFile{}, err
	}
	defer f.Close()

	header := make([]byte, 512)
	n, _ := f.Read(header)
	mimeType := http.DetectContentType(header[:n])

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return ScannedFile{}, err
	}

	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		return ScannedFile{}, err
	}

	return ScannedFile{
		FileID:   fileID,
		Path:     path,
		Size:     size,
		ModTime:  modTime,
		SHA256:   hex.EncodeToString(hasher.Sum(nil)),
		MimeType: mimeType,
	}, nil
}
