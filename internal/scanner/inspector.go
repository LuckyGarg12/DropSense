package scanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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

// ScanDirectory concurrently inspects all top-level files in sourceDir
func ScanDirectory(ctx context.Context, sourceDir string, workers int) ([]ScannedFile, error) {
	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		return nil, err
	}

	jobs := make(chan string, len(entries))
	results := make(chan ScannedFile, len(entries))
	var wg sync.WaitGroup

	// 1. Spawn N Worker Goroutines
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for path := range jobs {
				select {
				case <-ctx.Done():
					return
				default:
					if meta, err := inspectSingleFile(path); err == nil {
						results <- meta
					}
				}
			}
		}()
	}

	// 2. Enqueue non-hidden, completed files
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		// Skip incomplete browser downloads
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext == ".crdownload" || ext == ".part" || ext == ".tmp" {
			continue
		}
		jobs <- filepath.Join(sourceDir, entry.Name())
	}
	close(jobs)

	// 3. Wait for workers and close results channel
	wg.Wait()
	close(results)

	var files []ScannedFile
	for f := range results {
		files = append(files, f)
	}
	return files, ctx.Err()
}

func inspectSingleFile(path string) (ScannedFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return ScannedFile{}, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return ScannedFile{}, err
	}

	// Detect MIME via first 512 magic bytes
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
		FileID:   getOSFileID(info, path),
		Path:     path,
		Size:     info.Size(),
		ModTime:  info.ModTime().Unix(),
		SHA256:   hex.EncodeToString(hasher.Sum(nil)),
		MimeType: mimeType,
	}, nil
}
