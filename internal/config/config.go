package config

import (
	"os"
	"os/user"
)

type Config struct {
	WdevEtc          string
	DBPath           string
	NginxSitesAvail  string
	NginxSitesEnable string
	WebRootBase      string
	HostsFile        string
	HTTPPort         string
	HTTPHost         string
	TLSCert          string
	TLSKey           string
}

func Load() *Config {
	return loadPlatformConfig()
}

// IsRoot checks if running with administrative privileges (root on Unix, elevated Admin on Windows).
func IsRoot() bool {
	return isElevated()
}

// CurrentUsername returns the non-root or sudo username
func CurrentUsername() string {
	if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
		return sudoUser
	}
	u, err := user.Current()
	if err == nil {
		return u.Username
	}
	return "root"
}
