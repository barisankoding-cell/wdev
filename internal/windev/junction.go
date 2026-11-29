//go:build windows

package windev

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// CreateJunction replaces linkPath with an NTFS directory junction pointing to targetPath.
// Directory junctions work on Windows without Administrator privileges.
func CreateJunction(linkPath, targetPath string) error {
	cleanLink := filepath.Clean(linkPath)
	cleanTarget := filepath.Clean(targetPath)

	if fi, err := os.Stat(cleanTarget); err != nil || !fi.IsDir() {
		return fmt.Errorf("target direktori tidak ditemukan: %s", cleanTarget)
	}
	if err := os.MkdirAll(filepath.Dir(cleanLink), 0755); err != nil {
		return err
	}

	if fi, err := os.Lstat(cleanLink); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(cleanLink); err != nil {
				return fmt.Errorf("gagal menghapus junction lama %s: %w", cleanLink, err)
			}
		} else if fi.IsDir() {
			// Try removing directory entry first (covers NTFS junctions where Lstat shows IsDir).
			if err := os.Remove(cleanLink); err != nil {
				return fmt.Errorf("direktori non-junction sudah ada di %s: %w", cleanLink, err)
			}
		} else {
			_ = os.Remove(cleanLink)
		}
	}

	cmd := exec.Command("cmd", "/c", "mklink", "/J", cleanLink, cleanTarget)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("gagal membuat NTFS junction %s -> %s: %w (%s)", cleanLink, cleanTarget, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ReadJunctionTarget resolves the real target path of an NTFS junction.
func ReadJunctionTarget(linkPath string) string {
	clean := filepath.Clean(linkPath)
	if target, err := os.Readlink(clean); err == nil && target != "" {
		target = strings.TrimPrefix(target, `\??\`)
		target = strings.TrimPrefix(target, `\\?\`)
		return filepath.Clean(target)
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return ""
	}
	return resolved
}
