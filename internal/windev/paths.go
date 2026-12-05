//go:build windows

package windev

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"wdev/internal/config"
)

// Paths holds all canonical Windows developer environment directories.
type Paths struct {
	BaseDir          string
	ToolsDir         string
	BinDir           string
	DataDir          string
	CertsDir         string
	CARootDir        string
	LogsDir          string
	NginxDir         string
	NginxConfDir     string
	NginxConfPath    string
	NginxSitesAvail  string
	NginxSitesEnable string
	WebRootBase      string
	HostsFile        string
}

// NewPaths initializes the standard Windows workspace directory layout from config.
func NewPaths(cfg *config.Config) *Paths {
	base := config.WindowsBaseDir()
	tools := filepath.Join(base, "tools")
	nginxDir := filepath.Join(tools, "nginx")
	nginxConfDir := filepath.Join(base, "nginx", "conf")
	certsDir := filepath.Join(base, "certs")

	avail := cfg.NginxSitesAvail
	if strings.TrimSpace(avail) == "" {
		avail = filepath.Join(nginxConfDir, "sites-available")
	}
	enable := cfg.NginxSitesEnable
	if strings.TrimSpace(enable) == "" {
		enable = filepath.Join(nginxConfDir, "sites-enabled")
	}
	wwwRoot := cfg.WebRootBase
	if strings.TrimSpace(wwwRoot) == "" {
		wwwRoot = filepath.Join(base, "www")
	}

	return &Paths{
		BaseDir:          base,
		ToolsDir:         tools,
		BinDir:           filepath.Join(tools, "bin"),
		DataDir:          filepath.Join(base, "data"),
		CertsDir:         certsDir,
		CARootDir:        filepath.Join(certsDir, "ca"),
		LogsDir:          filepath.Join(base, "logs"),
		NginxDir:         nginxDir,
		NginxConfDir:     nginxConfDir,
		NginxConfPath:    filepath.Join(nginxConfDir, "nginx.conf"),
		NginxSitesAvail:  avail,
		NginxSitesEnable: enable,
		WebRootBase:      wwwRoot,
		HostsFile:        cfg.HostsFile,
	}
}

// EnsureBaseDirs creates the standard directory hierarchy for wdev-win.
func (p *Paths) EnsureBaseDirs() error {
	dirs := []string{
		p.BaseDir,
		p.ToolsDir,
		p.BinDir,
		p.DataDir,
		p.CertsDir,
		p.CARootDir,
		p.LogsDir,
		p.NginxDir,
		filepath.Join(p.NginxDir, "logs"),
		filepath.Join(p.NginxDir, "temp"),
		p.NginxConfDir,
		p.NginxSitesAvail,
		p.NginxSitesEnable,
		filepath.Join(p.LogsDir, "nginx"),
		filepath.Join(p.LogsDir, "cloudflare"),
		filepath.Join(p.LogsDir, "apps"),
		filepath.Join(p.DataDir, "postgres"),
		filepath.Join(p.DataDir, "redis"),
		p.WebRootBase,
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0755); err != nil {
			return err
		}
	}
	return nil
}

// ToolDir returns the installation folder for a specific tool under C:\wdev\tools.
func (p *Paths) ToolDir(name string) string {
	return filepath.Join(p.ToolsDir, name)
}

// GoRoot returns the active Go installation directory, preferring tools/go/current over legacy tools/go.
func (p *Paths) GoRoot() string {
	cur := filepath.Join(p.ToolsDir, "go", "current")
	if dirExists(cur) {
		return cur
	}
	legacy := filepath.Join(p.ToolsDir, "go")
	if dirExists(filepath.Join(legacy, "bin")) {
		return legacy
	}
	return ""
}

// FindTool locates an executable prioritizing wdev's canonical tool folders before system PATH.
func (p *Paths) FindTool(names ...string) string {
	for _, raw := range names {
		candidates := []string{raw}
		if !strings.HasSuffix(strings.ToLower(raw), ".exe") &&
			!strings.HasSuffix(strings.ToLower(raw), ".cmd") &&
			!strings.HasSuffix(strings.ToLower(raw), ".bat") {
			candidates = []string{raw + ".exe", raw + ".cmd", raw + ".bat", raw}
		}

		for _, name := range candidates {
			canonical := []string{
				filepath.Join(p.BinDir, name),
				filepath.Join(p.ToolsDir, "git", "cmd", name),
				filepath.Join(p.ToolsDir, "git", "bin", name),
				filepath.Join(p.ToolsDir, "go", "current", "bin", name),
				filepath.Join(p.ToolsDir, "go", "bin", name),
				filepath.Join(p.ToolsDir, "node", "current", name),
				filepath.Join(p.ToolsDir, "pnpm", name),
				filepath.Join(p.ToolsDir, "php", "current", name),
				filepath.Join(p.ToolsDir, "python", "current", name),
				filepath.Join(p.ToolsDir, "python", "current", "Scripts", name),
				filepath.Join(p.ToolsDir, "java", "current", "bin", name),
				filepath.Join(p.ToolsDir, "postgres", "current", "bin", name),
				filepath.Join(p.ToolsDir, "redis", name),
				filepath.Join(p.ToolsDir, "nginx", name),
				filepath.Join(p.ToolsDir, "flutter", "bin", name),
				filepath.Join(p.ToolsDir, "cargo", "bin", name),
				filepath.Join(p.ToolsDir, "bun", name),
				filepath.Join(p.ToolsDir, "android-sdk", "cmdline-tools", "latest", "bin", name),
				filepath.Join(p.ToolsDir, "android-sdk", "platform-tools", name),
			}
			for _, c := range canonical {
				if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
					return c
				}
			}
		}

		for _, name := range candidates {
			if found, err := exec.LookPath(name); err == nil {
				if isPythonCLI(raw) && isWindowsAppsAlias(found) {
					continue
				}
				return found
			}
		}
	}
	return ""
}

func isPythonCLI(name string) bool {
	base := strings.ToLower(strings.TrimSpace(name))
	base = strings.TrimSuffix(base, ".exe")
	base = strings.TrimSuffix(base, ".cmd")
	base = strings.TrimSuffix(base, ".bat")
	return base == "python" || base == "python3" || base == "pip" || base == "pip3"
}

func isWindowsAppsAlias(p string) bool {
	clean := strings.ToLower(filepath.Clean(p))
	return strings.Contains(clean, `\microsoft\windowsapps\`) || strings.HasSuffix(clean, `\microsoft\windowsapps`)
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}
