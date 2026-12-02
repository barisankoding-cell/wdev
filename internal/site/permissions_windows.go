//go:build windows

package site

import (
	"os"
	"wdev/internal/store"
)

func systemUserExists(string) bool        { return false }
func systemGroupExists(string) bool       { return false }
func lookupUserPrimaryGroup(string) string { return "" }

func (m *Manager) ensureCreatedDirOwner(string, string)  {}
func (m *Manager) ensureCreatedFileOwner(string)         {}

// ApplyWebWritableChmod fallback untuk Windows.
func ApplyWebWritableChmod(target string, targetMode os.FileMode, _ bool) error {
	return os.Chmod(target, targetMode)
}

// EnsurePHPSitePermissions adalah no-op pada Windows karena izin UNIX/SELinux tidak berlaku.
func (m *Manager) EnsurePHPSitePermissions(_, _, _ string) (PHPPermissionReport, error) {
	return PHPPermissionReport{}, nil
}

// FixSitePermissions adalah no-op pada Windows.
func (m *Manager) FixSitePermissions(string) ([]PHPPermissionReport, error) {
	return nil, nil
}

// EnsureAllPHPSitePermissions adalah no-op pada Windows.
func (m *Manager) EnsureAllPHPSitePermissions() ([]PHPPermissionReport, error) {
	return nil, nil
}

// AuditPHPSitePermissions tidak memiliki temuan POSIX pada Windows.
func AuditPHPSitePermissions([]store.SiteRecord, string) []PHPPermissionIssue {
	return nil
}
