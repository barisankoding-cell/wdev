//go:build !windows

package siteapp

import "wdev/internal/site"

// ValidateProjectDir memvalidasi path direktori proyek pada sistem Unix.
func ValidateProjectDir(dir string) (string, error) {
	return site.ValidateRootPath(dir)
}

func canonicalToolDirs() []string {
	return []string{
		"/usr/local/bin",
		"/usr/local/go/bin",
		"/usr/local/cargo/bin",
		"/usr/local/lib/nodejs/current/bin",
		"/usr/local/lib/nodejs/pnpm/bin",
		"/usr/bin",
		"/bin",
	}
}

func toolNameCandidates(raw string) []string {
	return []string{raw}
}
