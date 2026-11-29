//go:build windows

package config

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// WindowsBaseDir returns the default base directory for tools/data on Windows (e.g. C:\wdev).
func WindowsBaseDir() string {
	if custom := strings.TrimSpace(os.Getenv("WDEV_WIN_ROOT")); custom != "" {
		return filepath.Clean(custom)
	}
	sysDrive := strings.TrimSpace(os.Getenv("SystemDrive"))
	if sysDrive == "" {
		sysDrive = "C:"
	}
	return filepath.Join(sysDrive+string(filepath.Separator), "wdev")
}

func loadPlatformConfig() *Config {
	wdevEtc := strings.TrimSpace(os.Getenv("WDEV_ETC"))
	if wdevEtc == "" {
		if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
			wdevEtc = filepath.Join(cfgDir, "wdev")
		} else {
			home, hErr := os.UserHomeDir()
			if hErr != nil || home == "" {
				home = "."
			}
			wdevEtc = filepath.Join(home, ".wdev")
		}
	}
	_ = os.MkdirAll(wdevEtc, 0755)

	dbPath := strings.TrimSpace(os.Getenv("WDEV_DB"))
	if dbPath == "" {
		dbPath = filepath.Join(wdevEtc, "wdev.db")
	}

	port := strings.TrimSpace(os.Getenv("WDEV_PORT"))
	if port == "" {
		port = "3200"
	}

	host := strings.TrimSpace(os.Getenv("WDEV_HOST"))
	if host == "" {
		host = "127.0.0.1"
	}

	baseDir := WindowsBaseDir()
	wwwRoot := strings.TrimSpace(os.Getenv("WDEV_WWW_ROOT"))
	if wwwRoot == "" {
		wwwRoot = filepath.Join(baseDir, "www")
	}

	sysRoot := strings.TrimSpace(os.Getenv("SystemRoot"))
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	hostsFile := filepath.Join(sysRoot, "System32", "drivers", "etc", "hosts")

	nginxConfDir := filepath.Join(baseDir, "nginx", "conf")

	return &Config{
		WdevEtc:          wdevEtc,
		DBPath:           dbPath,
		NginxSitesAvail:  filepath.Join(nginxConfDir, "sites-available"),
		NginxSitesEnable: filepath.Join(nginxConfDir, "sites-enabled"),
		WebRootBase:      wwwRoot,
		HostsFile:        hostsFile,
		HTTPPort:         port,
		HTTPHost:         host,
		TLSCert:          os.Getenv("WDEV_TLS_CERT"),
		TLSKey:           os.Getenv("WDEV_TLS_KEY"),
	}
}

func isElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// DetectDirOwnerUser is a no-op on Windows because POSIX UID ownership does not apply.
func DetectDirOwnerUser(dirPath string) string {
	return ""
}
