//go:build windows

package siteapp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"wdev/internal/config"
)

// ValidateProjectDir memvalidasi path direktori proyek absolut yang aman di Windows.
func ValidateProjectDir(dir string) (string, error) {
	p := strings.TrimSpace(dir)
	if p == "" {
		return "", fmt.Errorf("direktori proyek tidak boleh kosong")
	}
	if strings.ContainsAny(p, "\r\n\x00;\"'{}()$`|&<>") {
		return "", fmt.Errorf("path direktori mengandung karakter terlarang")
	}
	p = filepath.FromSlash(p)
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path direktori harus berupa path absolut (mis. C:\\wdev\\www\\app)")
	}
	clean := filepath.Clean(p)
	if sysRoot := strings.TrimSpace(os.Getenv("SystemRoot")); sysRoot != "" {
		sysClean := strings.ToLower(filepath.Clean(sysRoot))
		cleanLow := strings.ToLower(clean)
		if cleanLow == sysClean || strings.HasPrefix(cleanLow, sysClean+`\`) {
			return "", fmt.Errorf("direktori sistem Windows (%s) tidak diizinkan sebagai folder proyek", sysRoot)
		}
	}
	return clean, nil
}

func canonicalToolDirs() []string {
	toolsDir := filepath.Join(config.WindowsBaseDir(), "tools")
	return []string{
		filepath.Join(toolsDir, "bin"),
		filepath.Join(toolsDir, "go", "current", "bin"),
		filepath.Join(toolsDir, "go", "bin"),
		filepath.Join(toolsDir, "node", "current"),
		filepath.Join(toolsDir, "pnpm"),
		filepath.Join(toolsDir, "cargo", "bin"),
		filepath.Join(toolsDir, "bun"),
		filepath.Join(toolsDir, "bun", "bin"),
	}
}

func toolNameCandidates(raw string) []string {
	low := strings.ToLower(raw)
	if strings.HasSuffix(low, ".exe") || strings.HasSuffix(low, ".cmd") || strings.HasSuffix(low, ".bat") {
		return []string{raw}
	}
	return []string{raw + ".exe", raw + ".cmd", raw + ".bat", raw}
}
