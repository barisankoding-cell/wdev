//go:build windows

package windev

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	modUser32               = windows.NewLazySystemDLL("user32.dll")
	procSendMessageTimeoutW = modUser32.NewProc("SendMessageTimeoutW")
)

const (
	hwndBroadcast  = 0xffff
	wmSettingChange = 0x001A
	smtoAbortIfHung = 0x0002
)

// EnvAuditResult reports canonical environment variables and active User PATH entries.
type EnvAuditResult struct {
	Report      []string
	PathEntries []string
}

// InspectUserEnv reads HKCU\Environment and builds a diagnostic report.
func InspectUserEnv(paths *Paths) EnvAuditResult {
	var report []string
	k, err := registry.OpenKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE)
	if err != nil {
		return EnvAuditResult{
			Report: []string{"Gagal membaca HKCU\\Environment: " + err.Error()},
		}
	}
	defer k.Close()

	rawPath, _, _ := k.GetStringValue("Path")
	entries := splitWinPath(rawPath)

	desiredVars := desiredUserEnvVars(paths)
	for _, kv := range desiredVars {
		cur, _, gErr := k.GetStringValue(kv[0])
		if gErr == nil && strings.EqualFold(filepath.Clean(cur), filepath.Clean(kv[1])) {
			report = append(report, "✓ "+kv[0]+" = "+cur)
		} else if cur != "" {
			report = append(report, "! "+kv[0]+" saat ini '"+cur+"', rekomendasi '"+kv[1]+"'")
		} else {
			report = append(report, "- "+kv[0]+" belum disetel (akan disetel ke '"+kv[1]+"')")
		}
	}

	desiredPaths := desiredUserPathDirs(paths)
	seen := make(map[string]bool)
	for _, e := range entries {
		seen[strings.ToLower(filepath.Clean(e))] = true
	}
	for _, dp := range desiredPaths {
		if seen[strings.ToLower(filepath.Clean(dp))] {
			report = append(report, "✓ PATH mencakup "+dp)
		} else {
			report = append(report, "- PATH belum mencakup "+dp)
		}
	}

	return EnvAuditResult{
		Report:      report,
		PathEntries: entries,
	}
}

// SyncUserEnv writes canonical toolchain environment variables and deduplicated PATH entries
// to HKCU\Environment (User Space, no Admin required) and notifies running Explorer/shells.
func SyncUserEnv(paths *Paths) (EnvAuditResult, error) {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return EnvAuditResult{}, err
	}
	defer k.Close()

	for _, kv := range desiredUserEnvVars(paths) {
		if err := k.SetStringValue(kv[0], kv[1]); err != nil {
			return EnvAuditResult{}, err
		}
	}

	rawPath, _, _ := k.GetStringValue("Path")
	existing := splitWinPath(rawPath)
	desired := desiredUserPathDirs(paths)

	merged := make([]string, 0, len(desired)+len(existing))
	seen := make(map[string]bool)
	addClean := func(dir string) {
		clean := filepath.Clean(strings.TrimSpace(dir))
		if clean == "" || clean == "." {
			return
		}
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		seen[key] = true
		merged = append(merged, clean)
	}

	for _, d := range desired {
		addClean(d)
	}
	for _, e := range existing {
		addClean(e)
	}

	newPath := strings.Join(merged, ";")
	if err := k.SetExpandStringValue("Path", newPath); err != nil {
		return EnvAuditResult{}, err
	}

	ApplyProcessEnv(paths)
	broadcastEnvChange()
	return InspectUserEnv(paths), nil
}

func canonicalProcessEnvMap(paths *Paths) map[string]string {
	out := make(map[string]string)
	for _, kv := range desiredUserEnvVars(paths) {
		out[kv[0]] = kv[1]
	}
	return out
}

func mergeProcessPath(paths *Paths, currentPath string) string {
	desired := desiredUserPathDirs(paths)
	existing := splitWinPath(currentPath)
	merged := make([]string, 0, len(desired)+len(existing))
	seen := make(map[string]bool)
	addClean := func(dir string) {
		clean := filepath.Clean(strings.TrimSpace(dir))
		if clean == "" || clean == "." {
			return
		}
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		seen[key] = true
		merged = append(merged, clean)
	}
	for _, d := range desired {
		addClean(d)
	}
	for _, e := range existing {
		addClean(e)
	}
	return strings.Join(merged, ";")
}

// ApplyProcessEnv updates the current process environment variables and PATH
// so spawned tool probes (rustc, cargo, flutter, go, etc.) immediately use wdev's canonical dirs.
func ApplyProcessEnv(paths *Paths) {
	if paths == nil {
		return
	}
	for _, kv := range desiredUserEnvVars(paths) {
		_ = os.Setenv(kv[0], kv[1])
	}
	if merged := mergeProcessPath(paths, os.Getenv("PATH")); merged != "" {
		_ = os.Setenv("PATH", merged)
	}
}

// withEnvOverrides returns a copy of base environment with case-insensitive key replacement.
func withEnvOverrides(base []string, overrides map[string]string) []string {
	overLow := make(map[string][2]string, len(overrides))
	for k, v := range overrides {
		overLow[strings.ToLower(k)] = [2]string{k, v}
	}
	out := make([]string, 0, len(base)+len(overrides))
	seen := make(map[string]bool, len(base)+len(overrides))
	for _, entry := range base {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		k := entry[:idx]
		low := strings.ToLower(k)
		if ov, ok := overLow[low]; ok {
			if !seen[low] {
				seen[low] = true
				out = append(out, ov[0]+"="+ov[1])
			}
			continue
		}
		if !seen[low] {
			seen[low] = true
			out = append(out, entry)
		}
	}
	keys := make([]string, 0, len(overLow))
	for low := range overLow {
		if !seen[low] {
			keys = append(keys, low)
		}
	}
	sort.Strings(keys)
	for _, low := range keys {
		ov := overLow[low]
		out = append(out, ov[0]+"="+ov[1])
	}
	return out
}

func desiredUserEnvVars(paths *Paths) [][2]string {
	var vars [][2]string
	if goRoot := paths.GoRoot(); goRoot != "" {
		vars = append(vars, [2]string{"GOROOT", goRoot})
	}
	cargoDir := filepath.Join(paths.ToolsDir, "cargo")
	rustupDir := filepath.Join(paths.ToolsDir, "rustup")
	if dirExists(cargoDir) {
		vars = append(vars, [2]string{"CARGO_HOME", cargoDir})
	}
	if dirExists(rustupDir) || dirExists(cargoDir) {
		vars = append(vars, [2]string{"RUSTUP_HOME", rustupDir})
	}
	if dirExists(filepath.Join(paths.ToolsDir, "flutter")) {
		vars = append(vars, [2]string{"FLUTTER_ROOT", filepath.Join(paths.ToolsDir, "flutter")})
	}
	if dirExists(filepath.Join(paths.ToolsDir, "android-sdk")) {
		sdk := filepath.Join(paths.ToolsDir, "android-sdk")
		vars = append(vars,
			[2]string{"ANDROID_HOME", sdk},
			[2]string{"ANDROID_SDK_ROOT", sdk},
		)
	}
	if dirExists(filepath.Join(paths.ToolsDir, "java", "current")) {
		vars = append(vars, [2]string{"JAVA_HOME", filepath.Join(paths.ToolsDir, "java", "current")})
	}
	if dirExists(filepath.Join(paths.ToolsDir, "bun")) {
		vars = append(vars, [2]string{"BUN_INSTALL", filepath.Join(paths.ToolsDir, "bun")})
	}
	if dirExists(filepath.Join(paths.ToolsDir, "pnpm")) {
		vars = append(vars, [2]string{"PNPM_HOME", filepath.Join(paths.ToolsDir, "pnpm")})
	}
	if dirExists(paths.CARootDir) {
		vars = append(vars, [2]string{"CAROOT", paths.CARootDir})
		rootCA := filepath.Join(paths.CARootDir, "rootCA.pem")
		if fileExists(rootCA) {
			vars = append(vars, [2]string{"NODE_EXTRA_CA_CERTS", rootCA})
		}
	}
	return vars
}

func desiredUserPathDirs(paths *Paths) []string {
	gitBin := filepath.Join(paths.ToolsDir, "git", "cmd")
	if !dirExists(gitBin) {
		gitBin = filepath.Join(paths.ToolsDir, "git", "bin")
	}
	goBin := filepath.Join(paths.ToolsDir, "go", "current", "bin")
	if !dirExists(goBin) {
		goBin = filepath.Join(paths.ToolsDir, "go", "bin")
	}
	candidates := []string{
		paths.BinDir,
		gitBin,
		goBin,
		filepath.Join(paths.ToolsDir, "node", "current"),
		filepath.Join(paths.ToolsDir, "pnpm"),
		filepath.Join(paths.ToolsDir, "php", "current"),
		filepath.Join(paths.ToolsDir, "python", "current"),
		filepath.Join(paths.ToolsDir, "python", "current", "Scripts"),
		filepath.Join(paths.ToolsDir, "java", "current", "bin"),
		filepath.Join(paths.ToolsDir, "postgres", "current", "bin"),
		filepath.Join(paths.ToolsDir, "redis"),
		filepath.Join(paths.ToolsDir, "nginx"),
		filepath.Join(paths.ToolsDir, "flutter", "bin"),
		filepath.Join(paths.ToolsDir, "cargo", "bin"),
		filepath.Join(paths.ToolsDir, "bun"),
		filepath.Join(paths.ToolsDir, "bun", "bin"),
		filepath.Join(paths.ToolsDir, "android-sdk", "cmdline-tools", "latest", "bin"),
		filepath.Join(paths.ToolsDir, "android-sdk", "platform-tools"),
	}
	var out []string
	for _, c := range candidates {
		if dirExists(c) {
			out = append(out, c)
		}
	}
	return out
}

func splitWinPath(raw string) []string {
	parts := strings.Split(raw, ";")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func broadcastEnvChange() {
	envPtr, err := syscall.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	_, _, _ = procSendMessageTimeoutW.Call(
		hwndBroadcast,
		wmSettingChange,
		0,
		uintptr(unsafe.Pointer(envPtr)),
		smtoAbortIfHung,
		2000,
		0,
	)
}
