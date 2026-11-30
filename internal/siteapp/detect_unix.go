//go:build !windows

package siteapp

func canonicalToolDirs() []string {
	return []string{
		"/usr/local/bin",
		"/usr/local/go/bin",
		"/usr/local/cargo/bin",
		"/usr/local/lib/nodejs/current/bin",
		"/usr/bin",
		"/bin",
	}
}

func toolNameCandidates(raw string) []string {
	return []string{raw}
}
