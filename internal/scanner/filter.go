package scanner

import (
	"path/filepath"
	"strings"
)

// ShouldIgnore returns true for hidden, lock, and temporary files.
func ShouldIgnore(name string) bool {
	base := filepath.Base(name)
	lower := strings.ToLower(base)

	// Unix hidden files, MS Office lock files (~$), and LibreOffice lock files (.~lock.)
	if strings.HasPrefix(base, ".") ||
		strings.HasPrefix(base, "~$") ||
		strings.HasPrefix(base, ".~lock.") {
		return true
	}

	// Backup files ending with ~ (Vim, gedit, macOS editors)
	if strings.HasSuffix(base, "~") {
		return true
	}

	// Incomplete downloads and editor swap/temp extensions
	switch filepath.Ext(lower) {
	case ".crdownload", ".part", ".tmp", ".download", ".swp", ".swx", ".bak":
		return true
	}

	return false
}
