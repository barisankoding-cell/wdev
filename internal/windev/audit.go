//go:build windows

package windev

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"wdev/internal/config"

	"golang.org/x/sys/windows/registry"
)

// AuditSeverity indicates how critical a toolchain audit finding is.
type AuditSeverity string

const (
	AuditOK    AuditSeverity = "ok"
	AuditWarn  AuditSeverity = "warn"
	AuditError AuditSeverity = "error"
)

// AuditFinding represents one detected conflict, foreign toolchain, or env drift on Windows.
type AuditFinding struct {
	Severity AuditSeverity `json:"severity"`
	Kind     string        `json:"kind"` // foreign-binary | foreign-dir | foreign-env | path-foreign | path-dupe | winget-pkg | clean
	Tool     string        `json:"tool"`
	Detail   string        `json:"detail"`
	Fixable  bool          `json:"fixable"`
	Paths    []string      `json:"paths,omitempty"`
	WingetID string        `json:"winget_id,omitempty"`
}

func (f AuditFinding) String() string {
	tag := "[OK]"
	switch f.Severity {
	case AuditWarn:
		tag = "[!]"
	case AuditError:
		tag = "[x]"
	}
	label := f.Tool
	if label == "" {
		label = f.Kind
	}
	return fmt.Sprintf(" %s %-14s %s", tag, label, f.Detail)
}

type winManagedTool struct {
	Name      string
	Exes      []string
	WingetIDs []string
}

var winManagedTools = []winManagedTool{
	{Name: "go", Exes: []string{"go.exe", "gofmt.exe"}, WingetIDs: []string{"Golang.Go"}},
	{Name: "node", Exes: []string{"node.exe", "npm.cmd", "npx.cmd", "corepack.cmd"}, WingetIDs: []string{"OpenJS.NodeJS", "OpenJS.NodeJS.LTS"}},
	{Name: "php", Exes: []string{"php.exe", "php-cgi.exe", "composer.bat", "composer.phar"}, WingetIDs: []string{"PHP.PHP"}},
	{Name: "python", Exes: []string{"python.exe", "python3.exe", "pip.exe", "pip3.exe"}, WingetIDs: []string{"Python.Python.3.15", "Python.Python.3.14", "Python.Python.3.13", "Python.Python.3.12", "Python.Python.3.11", "Python.Python.3.10", "Python.Python.3.9"}},
	{Name: "rust", Exes: []string{"rustc.exe", "cargo.exe", "rustup.exe"}, WingetIDs: []string{"Rustlang.Rustup", "Rustlang.Rust.MSVC", "Rustlang.Rust.GNU"}},
	{Name: "nasm", Exes: []string{"nasm.exe", "ndisasm.exe"}, WingetIDs: []string{"NASM.NASM"}},
	{Name: "java", Exes: []string{"java.exe", "javac.exe"}, WingetIDs: []string{"EclipseAdoptium.Temurin.21.JDK", "EclipseAdoptium.Temurin.17.JDK", "EclipseAdoptium.Temurin.25.JDK", "Oracle.JDK.21", "Microsoft.OpenJDK.21"}},
	{Name: "bun", Exes: []string{"bun.exe"}, WingetIDs: []string{"Oven-sh.Bun"}},
	{Name: "flutter", Exes: []string{"flutter.bat", "dart.exe"}},
	{Name: "android-sdk", Exes: []string{"adb.exe", "sdkmanager.bat"}},
	{Name: "nginx", Exes: []string{"nginx.exe"}},
	{Name: "mkcert", Exes: []string{"mkcert.exe"}, WingetIDs: []string{"FiloSottile.mkcert"}},
	{Name: "cloudflared", Exes: []string{"cloudflared.exe"}, WingetIDs: []string{"Cloudflare.cloudflared"}},
	{Name: "postgres", Exes: []string{"postgres.exe", "psql.exe", "pg_ctl.exe"}},
	{Name: "redis", Exes: []string{"redis-server.exe", "redis-cli.exe"}},
}

// isCanonicalWdevPath returns true if p resides inside C:\wdev\tools, C:\wdev\certs, etc.
func (p *Paths) isCanonicalWdevPath(target string) bool {
	clean := strings.ToLower(filepath.Clean(target))
	toolsRoot := strings.ToLower(filepath.Clean(p.ToolsDir))
	certsRoot := strings.ToLower(filepath.Clean(p.CertsDir))
	baseRoot := strings.ToLower(filepath.Clean(p.BaseDir))
	return clean == toolsRoot ||
		strings.HasPrefix(clean, toolsRoot+`\`) ||
		clean == certsRoot ||
		strings.HasPrefix(clean, certsRoot+`\`) ||
		strings.HasPrefix(clean, baseRoot+`\`)
}

// isProtectedWindowsSystemPath prevents ever deleting OS files in C:\Windows\*.
func isProtectedWindowsSystemPath(target string) bool {
	clean := strings.ToLower(filepath.Clean(target))
	sysRoot := strings.ToLower(filepath.Clean(defaultStr(os.Getenv("SystemRoot"), `C:\Windows`)))
	if clean == sysRoot || strings.HasPrefix(clean, sysRoot+`\`) {
		return true
	}
	// Never touch root drive itself
	if len(clean) <= 3 && strings.HasSuffix(clean, `:\`) {
		return true
	}
	return false
}

// isManagedForeignRootDir verifies a directory is safe to remove as a foreign toolchain root
// (e.g. contains only a known foreign SDK/tool dir, never C:\Users\<user> or C:\Program Files itself).
func isSafeForeignDirToDelete(dir string) bool {
	if isProtectedWindowsSystemPath(dir) {
		return false
	}
	clean := strings.ToLower(filepath.Clean(dir))
	base := filepath.Base(clean)
	if base == "" || base == "." || base == `\` {
		return false
	}
	// Never delete top-level Program Files, AppData, or User Home roots
	for _, envName := range []string{"USERPROFILE", "HOME", "APPDATA", "LOCALAPPDATA", "ProgramFiles", "ProgramFiles(x86)", "ProgramData"} {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			if clean == strings.ToLower(filepath.Clean(v)) {
				return false
			}
		}
	}
	return true
}

func readRegistryEnvValue(root registry.Key, subkey, name string) string {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, err := k.GetStringValue(name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(v)
}

func collectRegistryPaths() (userEntries, sysEntries []string) {
	userEntries = splitWinPath(readRegistryEnvValue(registry.CURRENT_USER, "Environment", "Path"))
	sysEntries = splitWinPath(readRegistryEnvValue(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, "Path"))
	return userEntries, sysEntries
}

func foreignCandidateSDKDirs(home string) []struct {
	tool string
	path string
} {
	var out []struct {
		tool string
		path string
	}
	add := func(tool, p string) {
		if strings.TrimSpace(p) == "" {
			return
		}
		out = append(out, struct {
			tool string
			path string
		}{tool: tool, path: filepath.Clean(p)})
	}

	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	progFiles := defaultStr(os.Getenv("ProgramFiles"), `C:\Program Files`)
	progFiles86 := defaultStr(os.Getenv("ProgramFiles(x86)"), `C:\Program Files (x86)`)
	progData := defaultStr(os.Getenv("ProgramData"), `C:\ProgramData`)

	if home != "" {
		add("rust", filepath.Join(home, ".cargo"))
		add("rust", filepath.Join(home, ".rustup"))
		add("node", filepath.Join(home, ".nvm"))
		add("node", filepath.Join(home, ".fnm"))
		add("node", filepath.Join(home, ".volta"))
		add("python", filepath.Join(home, ".pyenv"))
		bunHome := filepath.Join(home, ".bun")
		if fileExists(filepath.Join(bunHome, "bin", "bun.exe")) || fileExists(filepath.Join(bunHome, "bun.exe")) {
			add("bun", bunHome)
		}
		for _, scoopTool := range []string{"go", "nodejs", "nodejs-lts", "php", "python", "openjdk", "temurin-jdk", "rustup", "nasm", "flutter", "bun", "mkcert", "cloudflared", "postgresql", "redis"} {
			add(scoopTool, filepath.Join(home, "scoop", "apps", scoopTool))
		}
	}
	if appData != "" {
		add("node", filepath.Join(appData, "npm"))
		add("node", filepath.Join(appData, "nvm"))
		add("php", filepath.Join(appData, "Composer"))
	}
	if localAppData != "" {
		add("android-sdk", filepath.Join(localAppData, "Android", "Sdk"))
		add("nasm", filepath.Join(localAppData, "bin", "NASM"))
		add("node", filepath.Join(localAppData, "Programs", "nodejs"))
		add("node", filepath.Join(localAppData, "fnm_multishells"))
		add("go", filepath.Join(localAppData, "Programs", "Go"))
		add("python", filepath.Join(localAppData, "Programs", "Python"))
	}

	for _, p := range []struct{ t, d string }{
		{"go", `C:\Go`},
		{"go", filepath.Join(progFiles, "Go")},
		{"nasm", filepath.Join(progFiles, "NASM")},
		{"nasm", filepath.Join(progFiles86, "NASM")},
		{"node", filepath.Join(progFiles, "nodejs")},
		{"java", filepath.Join(progFiles, "Java")},
		{"java", filepath.Join(progFiles, "Eclipse Adoptium")},
		{"java", filepath.Join(progFiles, "Microsoft", "jdk")},
		{"java", filepath.Join(progFiles86, "Java")},
		{"python", `C:\Python311`},
		{"python", `C:\Python312`},
		{"python", `C:\Python313`},
		{"python", `C:\Python314`},
		{"python", `C:\Python315`},
		{"python", filepath.Join(progFiles, "Python311")},
		{"python", filepath.Join(progFiles, "Python312")},
		{"python", filepath.Join(progFiles, "Python313")},
		{"python", filepath.Join(progFiles, "Python314")},
		{"python", filepath.Join(progFiles, "Python315")},
		{"postgres", filepath.Join(progFiles, "PostgreSQL")},
		{"redis", filepath.Join(progFiles, "Redis")},
		{"redis", filepath.Join(progFiles, "Memurai")},
		{"php", `C:\php`},
		{"php", `C:\xampp\php`},
		{"flutter", `C:\flutter`},
		{"flutter", `C:\src\flutter`},
		{"android-sdk", `C:\Android\Sdk`},
		{"cloudflared", filepath.Join(progFiles, "cloudflared")},
		{"cloudflared", filepath.Join(progFiles86, "cloudflared")},
		{"chocolatey", filepath.Join(progData, "chocolatey", "lib")},
	} {
		add(p.t, p.d)
	}
	return out
}

// AuditToolchain inspects Windows PATH, Registry env vars, and installed directories
// for compilers, runtimes, and SDKs located outside wdev's canonical C:\wdev\tools workspace.
func (e *Engine) AuditToolchain(ctx context.Context, cb LogCallback) []AuditFinding {
	if cb == nil {
		cb = func(string) {}
	}
	userPath, sysPath := collectRegistryPaths()
	home, _ := os.UserHomeDir()
	return e.auditToolchainWith(ctx, cb, userPath, sysPath, home, true)
}

func (e *Engine) auditToolchainWith(
	ctx context.Context,
	cb LogCallback,
	userPath, sysPath []string,
	home string,
	checkRegistryAndWinget bool,
) []AuditFinding {
	if cb == nil {
		cb = func(string) {}
	}
	var findings []AuditFinding

	// 1. Gather all search directories (User PATH + System PATH + known foreign locations)
	dirSet := make(map[string]bool)
	var searchDirs []string
	addDir := func(d string) {
		clean := filepath.Clean(strings.TrimSpace(d))
		if clean == "" || clean == "." {
			return
		}
		key := strings.ToLower(clean)
		if dirSet[key] {
			return
		}
		dirSet[key] = true
		searchDirs = append(searchDirs, clean)
	}

	for _, d := range userPath {
		addDir(d)
	}
	for _, d := range sysPath {
		addDir(d)
	}
	for _, cand := range foreignCandidateSDKDirs(home) {
		if e.paths.isCanonicalWdevPath(cand.path) {
			continue
		}
		addDir(cand.path)
		addDir(filepath.Join(cand.path, "bin"))
		addDir(filepath.Join(cand.path, "current"))
		addDir(filepath.Join(cand.path, "current", "bin"))
	}

	// 2. Scan for foreign binaries of wdev-managed tools
	seenForeignBin := make(map[string]bool)
	for _, tool := range winManagedTools {
		for _, exe := range tool.Exes {
			for _, d := range searchDirs {
				if e.paths.isCanonicalWdevPath(d) || isProtectedWindowsSystemPath(d) || isWindowsAppsAlias(d) {
					continue
				}
				p := filepath.Join(d, exe)
				fi, err := os.Stat(p)
				if err != nil || fi.IsDir() {
					continue
				}
				real, err := filepath.EvalSymlinks(p)
				if err != nil {
					real = p
				}
				if e.paths.isCanonicalWdevPath(real) {
					continue
				}
				low := strings.ToLower(p)
				if seenForeignBin[low] {
					continue
				}
				seenForeignBin[low] = true
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "foreign-binary",
					Tool:     tool.Name,
					Detail:   "biner di luar wdev ditemukan: " + p,
					Fixable:  true,
					Paths:    []string{p},
				})
			}
		}
	}

	// 3. Scan for foreign SDK/runtime root directories
	seenDir := make(map[string]bool)
	for _, cand := range foreignCandidateSDKDirs(home) {
		if e.paths.isCanonicalWdevPath(cand.path) {
			continue
		}
		low := strings.ToLower(cand.path)
		if seenDir[low] {
			continue
		}
		if dirExists(cand.path) {
			seenDir[low] = true
			findings = append(findings, AuditFinding{
				Severity: AuditWarn,
				Kind:     "foreign-dir",
				Tool:     cand.tool,
				Detail:   "direktori SDK/toolchain di luar wdev: " + cand.path,
				Fixable:  isSafeForeignDirToDelete(cand.path),
				Paths:    []string{cand.path},
			})
		}
	}

	// 4. Inspect Registry environment variables pointing outside wdev or missing/drifted
	if checkRegistryAndWinget {
		desiredVars := desiredUserEnvVars(e.paths)
		desiredMap := make(map[string]string, len(desiredVars))
		for _, kv := range desiredVars {
			desiredMap[strings.ToUpper(kv[0])] = kv[1]
		}
		checkedEnvNames := []string{"GOROOT", "CARGO_HOME", "RUSTUP_HOME", "FLUTTER_ROOT", "ANDROID_HOME", "ANDROID_SDK_ROOT", "JAVA_HOME", "NODE_HOME", "BUN_INSTALL", "CAROOT", "PYTHONHOME"}
		for _, name := range checkedEnvNames {
			uVal := readRegistryEnvValue(registry.CURRENT_USER, "Environment", name)
			want, hasWant := desiredMap[strings.ToUpper(name)]
			if uVal != "" && !e.paths.isCanonicalWdevPath(uVal) {
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "foreign-env",
					Tool:     name,
					Detail:   fmt.Sprintf("HKCU\\%s menunjuk ke luar wdev (%s)", name, uVal),
					Fixable:  true,
				})
			} else if hasWant && uVal == "" {
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "missing-env",
					Tool:     name,
					Detail:   fmt.Sprintf("HKCU\\%s belum disetel (rekomendasi %s)", name, want),
					Fixable:  true,
				})
			} else if hasWant && !strings.EqualFold(filepath.Clean(uVal), filepath.Clean(want)) {
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "drift-env",
					Tool:     name,
					Detail:   fmt.Sprintf("HKCU\\%s saat ini %s, rekomendasi %s", name, uVal, want),
					Fixable:  true,
				})
			}
			sVal := readRegistryEnvValue(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, name)
			if sVal != "" && !e.paths.isCanonicalWdevPath(sVal) {
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "foreign-env",
					Tool:     name,
					Detail:   fmt.Sprintf("HKLM\\%s menunjuk ke luar wdev (%s)", name, sVal),
					Fixable:  config.IsRoot(),
				})
			}
		}

		// 5. Foreign, duplicate, & missing PATH entries in HKCU\Environment
		seenPath := make(map[string]int)
		for _, entry := range userPath {
			clean := filepath.Clean(entry)
			low := strings.ToLower(clean)
			seenPath[low]++
			if seenPath[low] == 2 {
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "path-dupe",
					Tool:     "PATH",
					Detail:   "duplikat entri di User PATH: " + clean,
					Fixable:  true,
					Paths:    []string{clean},
				})
			}
			if isStaleTestTempPath(clean) {
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "path-stale-temp",
					Tool:     "PATH",
					Detail:   "entri User PATH mengarah ke direktori temp test yang sudah tidak ada: " + clean,
					Fixable:  true,
					Paths:    []string{clean},
				})
			} else if !e.paths.isCanonicalWdevPath(clean) && !isProtectedWindowsSystemPath(clean) && !isWindowsAppsAlias(clean) && dirHasManagedBinary(clean) {
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "path-foreign",
					Tool:     "PATH",
					Detail:   "entri User PATH mengarah ke toolchain luar wdev: " + clean,
					Fixable:  true,
					Paths:    []string{clean},
				})
			}
		}
		for _, dp := range desiredUserPathDirs(e.paths) {
			if seenPath[strings.ToLower(filepath.Clean(dp))] == 0 {
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "path-missing",
					Tool:     "PATH",
					Detail:   "entri User PATH belum mencakup " + dp,
					Fixable:  true,
					Paths:    []string{dp},
				})
			}
		}

		// 6. Optional WinGet package check for clean MSI uninstall
		if wingetBin := e.paths.FindTool("winget"); wingetBin != "" {
			for _, id := range e.detectInstalledForeignWingetIDs(ctx, wingetBin) {
				findings = append(findings, AuditFinding{
					Severity: AuditWarn,
					Kind:     "winget-pkg",
					Tool:     id,
					Detail:   "paket WinGet eksternal terdeteksi: " + id,
					Fixable:  true,
					WingetID: id,
				})
			}
		}

		// 7. Verify canonical Rust has canonical NASM available
		if f := e.rustMissingNasmFinding(); f != nil {
			findings = append(findings, *f)
		}
	}

	// 7. Verify canonical rustup installation has an active/default toolchain configured
	if _, needsDefault := e.rustupNeedsDefaultToolchain(ctx, ""); needsDefault {
		findings = append(findings, AuditFinding{
			Severity: AuditWarn,
			Kind:     "rustup-no-default",
			Tool:     "rust",
			Detail:   "rustup terpasang tanpa default toolchain aktif di " + filepath.Join(e.paths.ToolsDir, "rustup"),
			Fixable:  true,
		})
	}

	if len(findings) == 0 {
		findings = append(findings, AuditFinding{
			Severity: AuditOK,
			Kind:     "clean",
			Tool:     "toolchain",
			Detail:   "seluruh toolchain, compiler, dan SDK bersih berasal dari wdev (" + e.paths.ToolsDir + ")",
		})
	}

	for _, f := range findings {
		cb(f.String())
	}
	return findings
}

func dirHasManagedBinary(dir string) bool {
	for _, tool := range winManagedTools {
		for _, exe := range tool.Exes {
			if fileExists(filepath.Join(dir, exe)) {
				return true
			}
		}
	}
	return false
}

func (e *Engine) detectInstalledForeignWingetIDs(ctx context.Context, wingetBin string) []string {
	cmd := exec.CommandContext(ctx, wingetBin, "list", "--accept-source-agreements", "--disable-interactivity")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return nil
	}
	txt := string(out)
	var found []string
	seen := make(map[string]bool)
	for _, tool := range winManagedTools {
		for _, id := range tool.WingetIDs {
			if !seen[id] && strings.Contains(txt, id) {
				seen[id] = true
				found = append(found, id)
			}
		}
	}
	sort.Strings(found)
	return found
}

// RepairToolchain removes foreign binaries/directories/WinGet packages outside wdev,
// strips foreign/duplicate PATH entries, and re-syncs HKCU\Environment so everything comes from wdev.
func (e *Engine) RepairToolchain(ctx context.Context, cb LogCallback, findings []AuditFinding) error {
	if cb == nil {
		cb = func(string) {}
	}
	if len(findings) == 0 || (len(findings) == 1 && findings[0].Kind == "clean") {
		cb("✓ Tidak ada temuan asing; environment sudah berasal dari wdev.")
		return nil
	}

	// 1. Uninstall foreign WinGet packages first (cleans up Program Files + HKLM cleanly)
	if wingetBin := e.paths.FindTool("winget"); wingetBin != "" {
		for _, f := range findings {
			if f.Kind != "winget-pkg" || f.WingetID == "" {
				continue
			}
			cb("==> Menghapus paket WinGet eksternal: " + f.WingetID)
			cmd := exec.CommandContext(ctx, wingetBin, "uninstall", "--silent", "--accept-source-agreements", "--id", f.WingetID)
			cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			if out, err := cmd.CombinedOutput(); err != nil {
				cb(fmt.Sprintf("  [!] WinGet uninstall %s belum selesai (%v): %s", f.WingetID, err, strings.TrimSpace(string(out))))
			} else {
				cb("  ✓ Paket WinGet dihapus: " + f.WingetID)
			}
		}
	}

	// 2. Remove foreign SDK directories outside wdev
	removedDirs := make(map[string]bool)
	for _, f := range findings {
		if f.Kind != "foreign-dir" {
			continue
		}
		for _, p := range f.Paths {
			low := strings.ToLower(filepath.Clean(p))
			if removedDirs[low] || e.paths.isCanonicalWdevPath(p) || !isSafeForeignDirToDelete(p) {
				continue
			}
			removedDirs[low] = true
			if !dirExists(p) {
				continue
			}
			cb("==> Menghapus direktori toolchain asing: " + p)
			if err := os.RemoveAll(p); err != nil {
				cb(fmt.Sprintf("  [!] Gagal menghapus %s (mungkin terkunci atau butuh hak Admin): %v", p, err))
			} else {
				cb("  ✓ Dihapus: " + p)
			}
		}
	}

	// 3. Remove individual foreign binaries outside wdev
	removedBins := make(map[string]bool)
	for _, f := range findings {
		if f.Kind != "foreign-binary" {
			continue
		}
		for _, p := range f.Paths {
			low := strings.ToLower(filepath.Clean(p))
			if removedBins[low] || e.paths.isCanonicalWdevPath(p) || isProtectedWindowsSystemPath(p) {
				continue
			}
			removedBins[low] = true
			if !fileExists(p) {
				continue
			}
			cb("==> Menghapus biner toolchain asing: " + p)
			if err := os.Remove(p); err != nil {
				cb(fmt.Sprintf("  [!] Gagal menghapus %s: %v", p, err))
			} else {
				cb("  ✓ Dihapus: " + p)
			}
		}
	}

	// 4. Clean HKCU\Environment (strip foreign/stale PATH entries + reset foreign env vars)
	foreignPathSet := make(map[string]bool)
	for _, f := range findings {
		if f.Kind == "path-foreign" || f.Kind == "path-stale-temp" {
			for _, p := range f.Paths {
				foreignPathSet[strings.ToLower(filepath.Clean(p))] = true
			}
		}
	}
	if !e.skipUserEnvSync {
		if err := cleanUserRegistryForeignToolchain(e.paths, foreignPathSet, cb); err != nil {
			cb(fmt.Sprintf("  [!] Gagal membersihkan HKCU\\Environment: %v", err))
		}
		if config.IsRoot() {
			if err := cleanSystemRegistryForeignToolchain(e.paths, foreignPathSet, cb); err != nil {
				cb(fmt.Sprintf("  [!] Gagal membersihkan HKLM\\Environment: %v", err))
			}
		}

		// 5. Re-sync canonical wdev environment variables and PATH order
		cb("==> Menyelaraskan ulang HKCU\\Environment agar seluruhnya berasal dari wdev...")
		if _, err := SyncUserEnv(e.paths); err != nil {
			return err
		}
	}

	// 6. Ensure canonical rustup default toolchain if rustup exists without active default
	for _, f := range findings {
		if f.Kind == "rustup-no-default" {
			if err := e.ensureRustDefaultToolchain(ctx, cb, ""); err != nil {
				return err
			}
			break
		}
	}

	// 7. Ensure canonical NASM exists when canonical Rust is installed
	for _, f := range findings {
		if f.Kind == "rust-missing-nasm" {
			if err := e.installNasm(ctx, cb, ""); err != nil {
				return err
			}
			break
		}
	}
	cb("✓ Pembersihan & sinkronisasi toolchain wdev selesai.")
	return nil
}

// AuditAndRepairToolchain runs AuditToolchain, repairs all fixable findings, and re-audits.
func (e *Engine) AuditAndRepairToolchain(ctx context.Context, cb LogCallback) error {
	if cb == nil {
		cb = func(string) {}
	}
	cb("=== [1/3] AUDIT TOOLCHAIN, COMPILER & SDK DI LUAR WDEV ===")
	findings := e.AuditToolchain(ctx, cb)

	cb("\n=== [2/3] PEMBERSIHAN TOOLCHAIN ASING & PENYELARASAN ENV ===")
	if err := e.RepairToolchain(ctx, cb, findings); err != nil {
		return err
	}

	cb("\n=== [3/3] VERIFIKASI ULANG ===")
	remaining := e.AuditToolchain(ctx, cb)
	left := 0
	for _, f := range remaining {
		if f.Severity != AuditOK {
			left++
		}
	}
	if left == 0 {
		cb("✓ Verifikasi bersih: 100% environment toolchain kini berasal dari wdev.")
	} else {
		cb(fmt.Sprintf("[i] %d temuan tersisa (umumnya di HKLM/Program Files yang memerlukan hak Administrator).", left))
	}
	return nil
}

func cleanUserRegistryForeignToolchain(paths *Paths, foreignPathSet map[string]bool, cb LogCallback) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	// Remove foreign env vars in HKCU that point outside wdev
	for _, name := range []string{"GOROOT", "CARGO_HOME", "RUSTUP_HOME", "FLUTTER_ROOT", "ANDROID_HOME", "ANDROID_SDK_ROOT", "JAVA_HOME", "NODE_HOME", "BUN_INSTALL", "CAROOT", "PYTHONHOME"} {
		val, _, gErr := k.GetStringValue(name)
		if gErr == nil && strings.TrimSpace(val) != "" && !paths.isCanonicalWdevPath(val) {
			if dErr := k.DeleteValue(name); dErr == nil && cb != nil {
				cb("  ✓ Menghapus env asing HKCU\\" + name + " (" + val + ")")
			}
		}
	}

	// Clean foreign entries from User PATH
	rawPath, _, _ := k.GetStringValue("Path")
	entries := splitWinPath(rawPath)
	var kept []string
	seen := make(map[string]bool)
	for _, entry := range entries {
		clean := filepath.Clean(entry)
		low := strings.ToLower(clean)
		if seen[low] {
			continue
		}
		if foreignPathSet[low] || isStaleTestTempPath(clean) || (!paths.isCanonicalWdevPath(clean) && !isProtectedWindowsSystemPath(clean) && !isWindowsAppsAlias(clean) && dirHasManagedBinary(clean)) {
			if cb != nil {
				cb("  ✓ Menghapus entri User PATH asing/usang: " + clean)
			}
			continue
		}
		seen[low] = true
		kept = append(kept, clean)
	}

	if err := k.SetExpandStringValue("Path", strings.Join(kept, ";")); err != nil {
		return err
	}
	broadcastEnvChange()
	return nil
}

func cleanSystemRegistryForeignToolchain(paths *Paths, foreignPathSet map[string]bool, cb LogCallback) error {
	const sysEnvKey = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, sysEnvKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	for _, name := range []string{"GOROOT", "CARGO_HOME", "RUSTUP_HOME", "FLUTTER_ROOT", "ANDROID_HOME", "ANDROID_SDK_ROOT", "JAVA_HOME", "NODE_HOME", "BUN_INSTALL", "CAROOT", "PYTHONHOME"} {
		val, _, gErr := k.GetStringValue(name)
		if gErr == nil && strings.TrimSpace(val) != "" && !paths.isCanonicalWdevPath(val) {
			if dErr := k.DeleteValue(name); dErr == nil && cb != nil {
				cb("  ✓ Menghapus env asing HKLM\\" + name + " (" + val + ")")
			}
		}
	}

	rawPath, _, _ := k.GetStringValue("Path")
	entries := splitWinPath(rawPath)
	var kept []string
	seen := make(map[string]bool)
	changed := false
	for _, entry := range entries {
		clean := filepath.Clean(entry)
		low := strings.ToLower(clean)
		if seen[low] {
			changed = true
			continue
		}
		if foreignPathSet[low] || (!paths.isCanonicalWdevPath(clean) && !isProtectedWindowsSystemPath(clean) && !isWindowsAppsAlias(clean) && dirHasManagedBinary(clean)) {
			if cb != nil {
				cb("  ✓ Menghapus entri System PATH asing: " + clean)
			}
			changed = true
			continue
		}
		seen[low] = true
		kept = append(kept, clean)
	}
	if changed {
		if err := k.SetExpandStringValue("Path", strings.Join(kept, ";")); err != nil {
			return err
		}
		broadcastEnvChange()
	}
	return nil
}

func isStaleTestTempPath(p string) bool {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" || clean == "." {
		return false
	}
	low := strings.ToLower(clean)
	if !strings.Contains(low, `\temp\test`) {
		return false
	}
	return !dirExists(clean)
}

func (e *Engine) rustMissingNasmFinding() *AuditFinding {
	if e == nil || e.paths == nil {
		return nil
	}
	rustupBin := e.paths.FindTool("rustup")
	rustcBin := e.paths.FindTool("rustc")
	hasCanonicalRust := (rustupBin != "" && e.paths.isCanonicalWdevPath(rustupBin)) ||
		(rustcBin != "" && e.paths.isCanonicalWdevPath(rustcBin))
	if !hasCanonicalRust {
		return nil
	}
	if fileExists(filepath.Join(e.paths.BinDir, "nasm.exe")) {
		return nil
	}
	return &AuditFinding{
		Severity: AuditWarn,
		Kind:     "rust-missing-nasm",
		Tool:     "nasm",
		Detail:   "Rust terpasang namun NASM (nasm.exe) belum tersedia di " + e.paths.BinDir + " (diperlukan crate seperti aws-lc-sys)",
		Fixable:  true,
	}
}
