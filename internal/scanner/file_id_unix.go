//go:build unix

package scanner

import (
	"fmt"
	"os"
	"syscall"
)

func getOSFileID(info os.FileInfo, _ string) string {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
	}
	return ""
}
