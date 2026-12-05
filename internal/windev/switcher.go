//go:build windows

package windev

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RuntimeInfo matches frontend RuntimeInfo schema.
type RuntimeInfo struct {
	Name              string   `json:"name"`
	ActiveVersion     string   `json:"active_version"`
	ActiveMajor       string   `json:"active_major"`
	AvailableVersions []string `json:"available_versions"`
	InstalledVersions []string `json:"installed_versions,omitempty"`
}

// GetSwitchers lists installed and selectable versions plus active version for Go, Node, PHP, Python, PostgreSQL, Java, and Android SDK.
func (e *Engine) GetSwitchers() map[string]RuntimeInfo {
	goActive := e.ActiveGoVersion()
	nodeActive := e.ActiveNodeVersion()
	phpActive := e.ActivePHPVersion()
	pyActive := e.ActivePythonVersion()
	pgActive := e.ActivePostgresVersion()
	javaActive := e.ActiveJavaVersion()

	goInstalled := e.listInstalledDirs("go")
	nodeInstalled := e.listInstalledDirs("node")
	phpInstalled := e.listInstalledDirs("php")
	pyInstalled := e.listInstalledDirs("python")
	pgInstalled := e.listInstalledDirs("postgres")
	javaInstalled := e.listInstalledDirs("java")

	return map[string]RuntimeInfo{
		"go": {
			Name:              "Go",
			ActiveVersion:     activeOrNone(goActive),
			ActiveMajor:       majorMinorOrNone(goActive),
			AvailableVersions: mergeCandidateVersions(goInstalled, defaultGoVersions...),
			InstalledVersions: goInstalled,
		},
		"node": {
			Name:              "Node.js",
			ActiveVersion:     activeOrNone(nodeActive),
			ActiveMajor:       majorPartOrNone(nodeActive),
			AvailableVersions: mergeCandidateVersions(nodeInstalled, defaultNodeVersions...),
			InstalledVersions: nodeInstalled,
		},
		"php": {
			Name:              "PHP",
			ActiveVersion:     activeOrNone(phpActive),
			ActiveMajor:       activeOrNone(phpActive),
			AvailableVersions: mergeCandidateVersions(phpInstalled, defaultPHPVersions...),
			InstalledVersions: phpInstalled,
		},
		"python": {
			Name:              "Python",
			ActiveVersion:     activeOrNone(pyActive),
			ActiveMajor:       majorMinorOrNone(pyActive),
			AvailableVersions: mergeCandidateVersions(pyInstalled, defaultPythonVersions...),
			InstalledVersions: pyInstalled,
		},
		"pg": {
			Name:              "PostgreSQL",
			ActiveVersion:     activeOrNone(pgActive),
			ActiveMajor:       activeOrNone(pgActive),
			AvailableVersions: mergeCandidateVersions(pgInstalled, defaultPostgresVersions...),
			InstalledVersions: pgInstalled,
		},
		"java": {
			Name:              "Java (OpenJDK)",
			ActiveVersion:     activeOrNone(javaActive),
			ActiveMajor:       majorPartOrNone(javaActive),
			AvailableVersions: mergeCandidateVersions(javaInstalled, defaultJavaVersions...),
			InstalledVersions: javaInstalled,
		},
		"sdkmanager": e.getSDKManagerRuntimeInfo(),
	}
}

func (e *Engine) getSDKManagerRuntimeInfo() RuntimeInfo {
	sdkDir := filepath.Join(e.paths.ToolsDir, "android-sdk")
	installed := scanAndroidPlatforms(sdkDir)
	if installed == nil {
		installed = []string{}
	}
	activeAPI := e.activeAndroidSDKAPI(sdkDir)
	hasSDKMgr := fileExists(filepath.Join(sdkDir, "cmdline-tools", "latest", "bin", "sdkmanager.bat")) || e.paths.FindTool("sdkmanager") != ""

	active := "None"
	if activeAPI != "" {
		if bt := matchingAndroidBuildTools(sdkDir, activeAPI); bt != "" {
			active = fmt.Sprintf("API %s (Build-Tools %s)", activeAPI, bt)
		} else {
			active = "API " + activeAPI
		}
	} else if hasSDKMgr {
		active = "cmdline-tools"
	}

	return RuntimeInfo{
		Name:              "Android SDK (sdkmanager)",
		ActiveVersion:     active,
		ActiveMajor:       activeAPI,
		AvailableVersions: mergeCandidateVersions(installed, defaultAndroidAPIVersions...),
		InstalledVersions: installed,
	}
}

var (
	defaultGoVersions         = []string{"1.24", "1.23", "1.22"}
	defaultNodeVersions       = []string{"24", "22", "20"}
	defaultPHPVersions        = []string{"8.4", "8.3", "8.2", "8.1"}
	defaultPythonVersions     = []string{"3.15", "3.14", "3.13", "3.12", "3.11"}
	defaultPostgresVersions   = []string{"17", "16", "15", "14"}
	defaultJavaVersions       = []string{"25", "21", "17"}
	defaultAndroidAPIVersions = []string{"36", "35", "34", "33"}
)

func isVersionDirName(name string) bool {
	s := strings.TrimPrefix(strings.TrimSpace(name), "v")
	return s != "" && s[0] >= '0' && s[0] <= '9'
}

func (e *Engine) listInstalledDirs(tool string) []string {
	base := filepath.Join(e.paths.ToolsDir, tool)
	entries, err := os.ReadDir(base)
	if err != nil {
		return []string{}
	}
	var out []string
	for _, ent := range entries {
		if !ent.IsDir() || strings.EqualFold(ent.Name(), "current") || !isVersionDirName(ent.Name()) {
			continue
		}
		out = append(out, ent.Name())
	}
	sortVersionsDesc(out)
	return out
}

func (e *Engine) activeDirName(tool string) string {
	cur := filepath.Join(e.paths.ToolsDir, tool, "current")
	target := ReadJunctionTarget(cur)
	if target == "" {
		return ""
	}
	return filepath.Base(target)
}

func (e *Engine) ActiveGoVersion() string       { return e.activeDirName("go") }
func (e *Engine) ActiveNodeVersion() string     { return e.activeDirName("node") }
func (e *Engine) ActivePHPVersion() string      { return e.activeDirName("php") }
func (e *Engine) ActivePythonVersion() string   { return e.activeDirName("python") }
func (e *Engine) ActivePostgresVersion() string { return e.activeDirName("postgres") }
func (e *Engine) ActiveJavaVersion() string     { return e.activeDirName("java") }

func activeOrNone(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "None"
	}
	return v
}

func majorPart(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexByte(v, '.'); idx > 0 {
		return v[:idx]
	}
	return v
}

func majorPartOrNone(v string) string {
	m := majorPart(v)
	if m == "" {
		return "None"
	}
	return m
}

func majorMinorOrNone(v string) string {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return "None"
	}
	parts := strings.Split(v, ".")
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return v
}

func matchVersionPrefix(installedDir, target string) bool {
	a := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(installedDir), "v"))
	b := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(target), "v"))
	return a != "" && b != "" && (a == b || strings.HasPrefix(a, b+"."))
}

func mergeCandidateVersions(installed []string, defaults ...string) []string {
	out := make([]string, 0, len(installed)+len(defaults))
	seen := make(map[string]bool)
	for _, inst := range installed {
		key := strings.ToLower(inst)
		if !seen[key] {
			seen[key] = true
			out = append(out, inst)
		}
	}
	for _, d := range defaults {
		covered := false
		for _, inst := range installed {
			if matchVersionPrefix(inst, d) {
				covered = true
				break
			}
		}
		if !covered && !seen[strings.ToLower(d)] {
			seen[strings.ToLower(d)] = true
			out = append(out, d)
		}
	}
	sortVersionsDesc(out)
	return out
}

// SwitchRuntime switches the active runtime version using an NTFS Junction (no Admin required),
// auto-installing the requested version first if it has not been downloaded yet.
func (e *Engine) SwitchRuntime(ctx context.Context, cb LogCallback, runtimeName, version string) error {
	if cb == nil {
		cb = func(string) {}
	}
	rt := strings.ToLower(strings.TrimSpace(runtimeName))
	ver := strings.TrimSpace(version)
	if ver == "" {
		return fmt.Errorf("versi target wajib diisi")
	}

	switch rt {
	case "go", "golang":
		if e.findInstalledMatch("go", ver) == "" {
			cb(fmt.Sprintf("==> Go %s belum terpasang lokal, mengunduh otomatis...", ver))
			return e.installGo(ctx, cb, ver)
		}
		if err := e.switchJunctionTool(cb, "go", ver); err != nil {
			return err
		}
		e.syncUserEnv()
		return nil
	case "node", "nodejs":
		if e.findInstalledMatch("node", ver) == "" {
			cb(fmt.Sprintf("==> Node.js %s belum terpasang lokal, mengunduh otomatis...", ver))
			return e.installNode(ctx, cb, ver)
		}
		if err := e.switchJunctionTool(cb, "node", ver); err != nil {
			return err
		}
		pnpmDir := filepath.Join(e.paths.ToolsDir, "pnpm")
		if !fileExists(filepath.Join(pnpmDir, "pnpm.cmd")) {
			if err := e.ensurePnpmInstalled(ctx, cb, filepath.Join(e.paths.ToolsDir, "node", "current")); err != nil {
				cb(fmt.Sprintf("[WARN] pnpm belum terpasang (%v)", err))
			}
		} else {
			_ = ensureWindowsPnpmShims(e.paths, pnpmDir)
		}
		e.syncUserEnv()
		return nil
	case "php":
		if e.findInstalledMatch("php", ver) == "" {
			cb(fmt.Sprintf("==> PHP %s belum terpasang lokal, mengunduh otomatis...", ver))
			if err := e.installPHP(ctx, cb, ver); err != nil {
				return err
			}
			_, _ = e.EnsurePHPCGIRunning(ver)
			return nil
		}
		if err := e.switchJunctionTool(cb, "php", ver); err != nil {
			return err
		}
		_, _ = e.EnsurePHPCGIRunning(ver)
		e.syncUserEnv()
		return nil
	case "python", "py", "python3", "cpython":
		if e.findInstalledMatch("python", ver) == "" {
			cb(fmt.Sprintf("==> Python %s belum terpasang lokal, mengunduh otomatis...", ver))
			return e.installPython(ctx, cb, ver)
		}
		if err := e.switchJunctionTool(cb, "python", ver); err != nil {
			return err
		}
		e.syncUserEnv()
		return nil
	case "java", "openjdk":
		if e.findInstalledMatch("java", ver) == "" {
			cb(fmt.Sprintf("==> Java %s belum terpasang lokal, mengunduh otomatis...", ver))
			return e.installJava(ctx, cb, ver)
		}
		if err := e.switchJunctionTool(cb, "java", ver); err != nil {
			return err
		}
		e.syncUserEnv()
		return nil
	case "pg", "postgres", "postgresql":
		major := strings.Split(ver, ".")[0]
		targetBin := filepath.Join(e.paths.ToolsDir, "postgres", major, "bin", "postgres.exe")
		if !fileExists(targetBin) {
			cb(fmt.Sprintf("==> PostgreSQL %s belum terpasang lokal, mengunduh otomatis...", major))
			if err := e.installPostgres(ctx, cb, ver); err != nil {
				return err
			}
		}
		return e.switchPostgresVersion(ctx, cb, major)
	case "sdkmanager", "android", "android-sdk":
		return e.switchAndroidSDKVersion(ctx, cb, ver)
	default:
		return fmt.Errorf("runtime switcher tidak dikenal: %s", runtimeName)
	}
}

func (e *Engine) switchAndroidSDKVersion(ctx context.Context, cb LogCallback, ver string) error {
	if cb == nil {
		cb = func(string) {}
	}
	api, err := normalizeAndroidSDKAPIVersion(ver)
	if err != nil {
		return err
	}
	sdkDir := filepath.Join(e.paths.ToolsDir, "android-sdk")
	sdkMgrBat := filepath.Join(sdkDir, "cmdline-tools", "latest", "bin", "sdkmanager.bat")
	if !fileExists(sdkMgrBat) {
		cb("==> Android cmdline-tools belum terpasang, memasang Android SDK terlebih dahulu...")
		if err := e.installAndroidSDK(ctx, cb); err != nil {
			return err
		}
		if !fileExists(sdkMgrBat) {
			return fmt.Errorf("sdkmanager.bat tidak ditemukan di %s", sdkMgrBat)
		}
	}

	platformDir := filepath.Join(sdkDir, "platforms", "android-"+api)
	hasPlatform := dirExists(platformDir)
	btVer := matchingAndroidBuildTools(sdkDir, api)
	hasADB := fileExists(filepath.Join(sdkDir, "platform-tools", "adb.exe"))

	if !hasPlatform || btVer == "" || !hasADB {
		javaBin := e.paths.FindTool("java")
		if javaBin == "" {
			cb("==> Java JDK belum terdeteksi; memasang OpenJDK 21 untuk sdkmanager...")
			if err := e.installJava(ctx, cb, "21"); err != nil {
				return fmt.Errorf("gagal memasang Java JDK untuk sdkmanager: %w", err)
			}
			javaBin = e.paths.FindTool("java")
		}
		e.stopAndroidADB(ctx, sdkDir)
		cb(fmt.Sprintf("==> Menyiapkan Android SDK API %s via sdkmanager...", api))
		_ = e.runAndroidSDKManager(ctx, cb, sdkMgrBat, sdkDir, javaBin, strings.Repeat("y\r\n", 50), "--sdk_root="+sdkDir, "--licenses")

		major := strings.Split(api, ".")[0]
		pkgs := []string{"--sdk_root=" + sdkDir, "platform-tools"}
		if !hasPlatform {
			pkgs = append(pkgs, "platforms;android-"+api)
		}
		if btVer == "" {
			pkgs = append(pkgs, "build-tools;"+major+".0.0")
		}
		if err := e.runAndroidSDKManager(ctx, cb, sdkMgrBat, sdkDir, javaBin, strings.Repeat("y\r\n", 20), pkgs...); err != nil {
			return fmt.Errorf("gagal memasang Android SDK API %s via sdkmanager: %w", api, err)
		}
		if !dirExists(platformDir) {
			return fmt.Errorf("direktori %s tidak ditemukan setelah instalasi sdkmanager", platformDir)
		}
		btVer = matchingAndroidBuildTools(sdkDir, api)
	}

	e.writeAndroidSDKActiveState(api)
	if !e.skipUserEnvSync {
		ApplyProcessEnv(e.paths)
	}
	e.syncUserEnv()

	if btVer != "" {
		cb(fmt.Sprintf("✓ Android SDK aktif pada API %s (Build-Tools %s)", api, btVer))
	} else {
		cb(fmt.Sprintf("✓ Android SDK aktif pada API %s", api))
	}
	return nil
}

func (e *Engine) findInstalledMatch(tool, ver string) string {
	avail := e.listInstalledDirs(tool)
	for _, a := range avail {
		if strings.EqualFold(a, ver) || strings.EqualFold(strings.TrimPrefix(a, "v"), strings.TrimPrefix(ver, "v")) {
			return a
		}
	}
	for _, a := range avail {
		if matchVersionPrefix(a, ver) {
			return a
		}
	}
	return ""
}

func (e *Engine) switchJunctionTool(cb LogCallback, tool, ver string) error {
	matched := e.findInstalledMatch(tool, ver)
	if matched == "" {
		return fmt.Errorf("%s versi %s belum terpasang di %s", tool, ver, filepath.Join(e.paths.ToolsDir, tool))
	}
	target := filepath.Join(e.paths.ToolsDir, tool, matched)
	link := filepath.Join(e.paths.ToolsDir, tool, "current")
	if err := CreateJunction(link, target); err != nil {
		return err
	}
	cb(fmt.Sprintf("✓ %s dialihkan ke versi %s", tool, matched))
	return nil
}

func (e *Engine) switchPostgresVersion(ctx context.Context, cb LogCallback, targetMajor string) error {
	targetBin := filepath.Join(e.paths.ToolsDir, "postgres", targetMajor, "bin", "postgres.exe")
	if !fileExists(targetBin) {
		return fmt.Errorf("PostgreSQL versi %s belum terpasang", targetMajor)
	}

	oldMajor := e.ActivePostgresVersion()
	if oldMajor != "" && oldMajor != targetMajor && e.isPostgresRunning(oldMajor) {
		cb(fmt.Sprintf("==> Menghentikan PostgreSQL %s pada port 5432...", oldMajor))
		_ = e.StopPostgres(oldMajor)
	}

	if err := e.EnsurePostgresClusterInitialized(targetMajor); err != nil {
		return err
	}
	if err := e.setPostgresClusterPort(targetMajor, 5432); err != nil {
		return err
	}
	if err := CreateJunction(filepath.Join(e.paths.ToolsDir, "postgres", "current"), filepath.Join(e.paths.ToolsDir, "postgres", targetMajor)); err != nil {
		return err
	}
	if err := e.StartPostgres(targetMajor); err != nil {
		return err
	}
	e.syncUserEnv()
	cb(fmt.Sprintf("✓ PostgreSQL dialihkan ke versi %s (port 5432)", targetMajor))
	return nil
}
