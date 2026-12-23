package rules

import (
	"path/filepath"
	"strings"
)

func Classify(path string, mimeType string) string {
	ext := strings.ToLower(filepath.Ext(path))

	switch ext {
	case ".ppt", ".pptx", ".pdf":
		return "Documents"
	case ".dmg", ".exe", ".msi", ".deb", ".appimage", ".pkg":
		return "Installers"
	case ".zip", ".tar", ".gz", ".rar", ".7z", ".bz2":
		return "Archives"
	case ".csv", ".xlsx", ".xls", ".parquet", ".json":
		return "Data"
	case ".mp3", ".wav", ".flac", ".mp4", ".mkv", ".mov":
		return "Media"
	}

	if strings.HasPrefix(mimeType, "image/") {
		return "Images"
	}
	if strings.HasPrefix(mimeType, "application/pdf") || ext == ".docx" || ext == ".txt" || ext == ".md" {
		return "Documents"
	}

	return "Other"
}
