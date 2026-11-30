//go:build windows

package siteapp

import (
	"path/filepath"
	"strings"
	"wdev/internal/config"
)

func canonicalToolDirs() []string {
	toolsDir := filepath.Join(config.WindowsBaseDir(), "tools")
	return []string{
		filepath.Join(toolsDir, "bin"),
		filepath.Join(toolsDir, "go", "current", "bin"),
		filepath.Join(toolsDir, "go", "bin"),
		filepath.Join(toolsDir, "node", "current"),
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
