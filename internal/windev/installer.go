//go:build windows

package windev

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"wdev/internal/config"
)

// ToolchainStatus matches frontend ToolchainStatus schema.
type ToolchainStatus struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Category          string   `json:"category"`
	Description       string   `json:"description"`
	Installed         bool     `json:"installed"`
	InstalledVersion  string   `json:"installed_version"`
	ExtraInfo         string   `json:"extra_info,omitempty"`
	LatestVersion     string   `json:"latest_version"`
	HasUpdate         bool     `json:"has_update"`
	InstallComponent  string   `json:"install_component"`
	AvailableVersions []string `json:"available_versions,omitempty"`
}

// SetupComponentStatus matches frontend SetupComponentStatus schema.
type SetupComponentStatus struct {
	Component string `json:"component"`
	Installed bool   `json:"installed"`
	Version   string `json:"version,omitempty"`
}

type LogCallback func(string)

var latestCache struct {
	mu      sync.Mutex
	fetched time.Time
	vers    map[string]string
}

var (
	semverRe       = regexp.MustCompile(`(\d+\.\d+(?:\.\d+)?)`)
	numericTokenRe = regexp.MustCompile(`(\d+(?:\.\d+)*)`)
)

func extractVersionNumber(raw string) string {
	m := semverRe.FindString(raw)
	return m
}

func compareVersions(a, b string) int {
	norm := func(s string) string {
		if v := extractVersionNumber(s); v != "" {
			return v
		}
		return numericTokenRe.FindString(s)
	}
	pa := strings.Split(norm(a), ".")
	pb := strings.Split(norm(b), ".")
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		var va, vb int
		if i < len(pa) {
			_, _ = fmt.Sscanf(pa[i], "%d", &va)
		}
		if i < len(pb) {
			_, _ = fmt.Sscanf(pb[i], "%d", &vb)
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	return 0
}

func hasNewerVersion(installed, latest string) bool {
	if strings.TrimSpace(installed) == "" || strings.TrimSpace(latest) == "" {
		return false
	}
	return compareVersions(installed, latest) < 0
}

func (e *Engine) fetchLatestVersions(ctx context.Context, force bool) map[string]string {
	latestCache.mu.Lock()
	if !force && latestCache.vers != nil && time.Since(latestCache.fetched) < 15*time.Minute {
		cp := make(map[string]string, len(latestCache.vers))
		for k, v := range latestCache.vers {
			cp[k] = v
		}
		latestCache.mu.Unlock()
		return cp
	}
	latestCache.mu.Unlock()

	res := make(map[string]string)
	var mu sync.Mutex
	set := func(k, v string) {
		if v == "" {
			return
		}
		mu.Lock()
		res[k] = v
		mu.Unlock()
	}

	client := &http.Client{Timeout: 6 * time.Second}
	fetchJSON := func(url string, dst any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "wdev-win")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(dst)
	}

	var wg sync.WaitGroup
	goFetch := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}

	goFetch(func() {
		var list []struct {
			Version string `json:"version"`
			Stable  bool   `json:"stable"`
		}
		if fetchJSON("https://go.dev/dl/?mode=json&include=all", &list) == nil {
			for _, item := range list {
				raw := strings.TrimPrefix(item.Version, "go")
				if strings.Contains(raw, "rc") || strings.Contains(raw, "beta") {
					continue
				}
				if item.Stable {
					resMuSet(&mu, res, "go", raw)
				}
				if mm := majorMinorOrNone(raw); mm != "" && mm != "None" {
					key := "go:" + mm
					mu.Lock()
					if _, exists := res[key]; !exists {
						res[key] = raw
					}
					mu.Unlock()
				}
			}
			// Fallback overall Go version if no entry had Stable=true
			mu.Lock()
			if res["go"] == "" && len(list) > 0 {
				for _, item := range list {
					raw := strings.TrimPrefix(item.Version, "go")
					if !strings.Contains(raw, "rc") && !strings.Contains(raw, "beta") {
						res["go"] = raw
						break
					}
				}
			}
			mu.Unlock()
		}
	})

	goFetch(func() {
		var list []struct {
			Version string `json:"version"`
			LTS     any    `json:"lts"`
		}
		if fetchJSON("https://nodejs.org/dist/index.json", &list) == nil {
			for _, item := range list {
				raw := strings.TrimPrefix(item.Version, "v")
				if maj := majorPartOrNone(raw); maj != "" && maj != "None" {
					key := "node:" + maj
					mu.Lock()
					if _, exists := res[key]; !exists {
						res[key] = raw
					}
					mu.Unlock()
				}
				if s, ok := item.LTS.(string); ok && s != "" {
					mu.Lock()
					if _, exists := res["node"]; !exists {
						res["node"] = raw
					}
					mu.Unlock()
				}
			}
		}
	})

	goFetch(func() {
		var releases map[string]struct {
			Version string `json:"version"`
		}
		if fetchJSON("https://windows.php.net/downloads/releases/releases.json", &releases) == nil {
			bestPHP := ""
			for branch, info := range releases {
				if info.Version == "" || !isVersionDirName(branch) {
					continue
				}
				set("php:"+branch, info.Version)
				if bestPHP == "" || compareVersions(info.Version, bestPHP) > 0 {
					bestPHP = info.Version
				}
			}
			set("php", bestPHP)
		}
	})

	goFetch(func() {
		pkg := pythonNuGetPackage()
		var idx struct {
			Versions []string `json:"versions"`
		}
		if fetchJSON(fmt.Sprintf("https://api.nuget.org/v3-flatcontainer/%s/index.json", pkg), &idx) == nil {
			overall, branches := parseNuGetPythonVersions(idx.Versions)
			set("python", overall)
			for branch, v := range branches {
				set("python:"+branch, v)
			}
		}
	})

	goFetch(func() {
		if tag := fetchGitHubLatestTagRedirect(ctx, client, "cloudflare/cloudflared"); tag != "" {
			set("cloudflared", strings.TrimPrefix(tag, "v"))
		}
	})

	goFetch(func() {
		if tag := fetchGitHubLatestTagRedirect(ctx, client, "FiloSottile/mkcert"); tag != "" {
			set("mkcert", strings.TrimPrefix(tag, "v"))
		}
	})

	goFetch(func() {
		if tag := fetchGitHubLatestTagRedirect(ctx, client, "oven-sh/bun"); tag != "" {
			set("bun", strings.TrimPrefix(tag, "bun-v"))
		}
	})

	goFetch(func() {
		if tag := fetchGitHubLatestTagRedirect(ctx, client, "redis-windows/redis-windows"); tag != "" {
			set("redis", strings.TrimPrefix(tag, "v"))
		}
	})

	goFetch(func() {
		if ver := fetchNginxLatestWindows(ctx, client); ver != "" {
			set("nginx", ver)
			return
		}
		var tags []struct {
			Name string `json:"name"`
		}
		if fetchJSON("https://api.github.com/repos/nginx/nginx/tags?per_page=5", &tags) == nil {
			for _, t := range tags {
				if strings.HasPrefix(t.Name, "release-") {
					set("nginx", strings.TrimPrefix(t.Name, "release-"))
					break
				}
			}
		}
	})

	goFetch(func() {
		if ver := fetchLatestNasmVersion(ctx, client, nasmReleaseBuildsURL); ver != "" {
			set("nasm", ver)
		}
	})

	goFetch(func() {
		if tag := fetchGitHubLatestTagRedirect(ctx, client, gitReleaseRepo); tag != "" {
			if ver := extractVersionNumber(tag); ver != "" {
				set("git", ver)
			}
		}
	})

	goFetch(func() {
		if rel, err := fetchAndroidSDKReleaseInfo(ctx, client, defaultAndroidRepoURL); err == nil {
			if rel.CmdlineToolsVersion != "" {
				set("android-sdk", rel.CmdlineToolsVersion)
			}
		}
	})

	wg.Wait()

	if len(res) > 0 {
		latestCache.mu.Lock()
		latestCache.fetched = time.Now()
		latestCache.vers = res
		latestCache.mu.Unlock()
	}
	return res
}

// GetToolchainStatuses probes installed developer toolchains on Windows.
func (e *Engine) GetToolchainStatuses(forceRefresh bool) []ToolchainStatus {
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()

	var latest map[string]string
	if forceRefresh {
		latest = e.fetchLatestVersions(ctx, true)
	} else {
		latestCache.mu.Lock()
		if latestCache.vers != nil {
			latest = latestCache.vers
		}
		latestCache.mu.Unlock()
		if latest == nil {
			latest = e.fetchLatestVersions(ctx, false)
		}
	}

	probe := func(bin string, args ...string) string {
		if bin == "" {
			return ""
		}
		out, err := e.runCanonicalCmd(bin, args...)
		if err != nil && out == "" {
			return ""
		}
		return extractVersionNumber(out)
	}

	gitBin := e.paths.FindTool("git")
	gitVer := probe(gitBin, "--version")
	gitExtra := ""
	if gitVer != "" && gitBin != "" && !e.paths.isCanonicalWdevPath(gitBin) {
		gitExtra = "eksternal: " + gitBin + " (klik Pasang/Perbarui untuk kelola via wdev)"
	} else if gitVer == "" {
		gitExtra = "git.exe belum tersedia di PATH (berisiko memicu spawn System32\\git ENOENT; jalankan audit --fix)"
	}
	goVer := e.ActiveGoVersion()
	if goVer == "" {
		goVer = probe(e.paths.FindTool("go"), "version")
	}
	nodeVer := e.ActiveNodeVersion()
	if nodeVer == "" {
		nodeVer = probe(e.paths.FindTool("node"), "-v")
	}
	phpVer := probe(e.paths.FindTool("php"), "-v")
	if phpVer == "" {
		phpVer = e.ActivePHPVersion()
	}
	pyVer := e.ActivePythonVersion()
	if pyVer == "" {
		if pyBin := e.paths.FindTool("python"); pyBin != "" && !isWindowsAppsAlias(pyBin) {
			pyVer = probe(pyBin, "--version")
		}
	}
	composerVer := probe(e.paths.FindTool("composer"), "--version")
	rustBin := e.paths.FindTool("rustc")
	rustVer := probe(rustBin, "--version")
	nasmBin := e.paths.FindTool("nasm")
	nasmVer := probe(nasmBin, "-v")
	rustExtra := ""
	if rustVer == "" && e.paths.FindTool("rustup") != "" {
		rustExtra = "rustup ditemukan tanpa toolchain default aktif; klik Pasang atau jalankan audit --fix"
	} else if rustVer != "" {
		var details []string
		if nasmVer != "" {
			details = append(details, "NASM "+nasmVer)
		} else {
			details = append(details, "NASM belum terpasang (jalankan: wdev-win install nasm)")
		}
		if !e.hasWindowsMSVCCompiler(ctx) {
			details = append(details, "MSVC cl.exe belum terdeteksi")
		}
		rustExtra = strings.Join(details, " • ")
	}
	javaVer := e.ActiveJavaVersion()
	if javaVer == "" {
		javaVer = probe(e.paths.FindTool("java"), "-version")
	}
	bunVer := probe(e.paths.FindTool("bun"), "--version")
	flutterVer := probe(e.paths.FindTool("flutter"), "--version")
	androidInstalled, androidVer, androidExtra, androidCmdlineVer := e.probeAndroidSDKStatus()
	nginxVer := e.probeNginxVersion()
	mkcertVer := probe(e.paths.FindTool("mkcert"), "-version")
	pgVer := e.ActivePostgresVersion()
	redisVer := e.probeRedisVersion()
	cfVer := probe(e.paths.FindTool("cloudflared"), "--version")

	goLatest := resolveLatestForInstalled(latest, "go", goVer, true)
	nodeLatest := resolveLatestForInstalled(latest, "node", nodeVer, false)
	phpLatest := resolveLatestForInstalled(latest, "php", phpVer, true)
	pyLatest := resolveLatestForInstalled(latest, "python", pyVer, true)

	goDefaults := append([]string{}, defaultGoVersions...)
	if mm := majorMinorOrNone(latest["go"]); mm != "" && mm != "None" {
		goDefaults = append([]string{mm}, goDefaults...)
	}
	nodeDefaults := append([]string{}, defaultNodeVersions...)
	if maj := majorPartOrNone(latest["node"]); maj != "" && maj != "None" {
		nodeDefaults = append([]string{maj}, nodeDefaults...)
	}
	pyDefaults := append([]string{}, defaultPythonVersions...)
	if mm := majorMinorOrNone(latest["python"]); mm != "" && mm != "None" {
		pyDefaults = append([]string{mm}, pyDefaults...)
	}

	items := []ToolchainStatus{
		{ID: "git", Name: "Git (MinGit)", Category: "vcs", Description: "Version control Git & credential helper", Installed: gitVer != "", InstalledVersion: gitVer, ExtraInfo: gitExtra, LatestVersion: latest["git"], HasUpdate: hasNewerVersion(gitVer, latest["git"]), InstallComponent: "git"},
		{ID: "go", Name: "Go (Golang)", Category: "language", Description: "Compiler & toolchain Go", Installed: goVer != "", InstalledVersion: goVer, LatestVersion: goLatest, HasUpdate: hasNewerVersion(goVer, goLatest), InstallComponent: "go", AvailableVersions: mergeCandidateVersions(e.listInstalledDirs("go"), goDefaults...)},
		{ID: "node", Name: "Node.js", Category: "runtime", Description: "Runtime JavaScript & npm/pnpm/corepack", Installed: nodeVer != "", InstalledVersion: nodeVer, LatestVersion: nodeLatest, HasUpdate: hasNewerVersion(nodeVer, nodeLatest), InstallComponent: "node", AvailableVersions: mergeCandidateVersions(e.listInstalledDirs("node"), nodeDefaults...)},
		{ID: "php", Name: "PHP + FastCGI", Category: "runtime", Description: "PHP NTS Windows + php-cgi.exe", Installed: phpVer != "", InstalledVersion: phpVer, LatestVersion: phpLatest, HasUpdate: hasNewerVersion(phpVer, phpLatest), InstallComponent: "php", AvailableVersions: mergeCandidateVersions(e.listInstalledDirs("php"), defaultPHPVersions...)},
		{ID: "python", Name: "Python", Category: "language", Description: "Interpreter & runtime Python (pip & venv)", Installed: pyVer != "", InstalledVersion: pyVer, LatestVersion: pyLatest, HasUpdate: hasNewerVersion(pyVer, pyLatest), InstallComponent: "python", AvailableVersions: mergeCandidateVersions(e.listInstalledDirs("python"), pyDefaults...)},
		{ID: "composer", Name: "Composer", Category: "package", Description: "Dependency manager PHP", Installed: composerVer != "", InstalledVersion: composerVer, InstallComponent: "composer"},
		{ID: "rust", Name: "Rust (rustup & cargo)", Category: "language", Description: "Toolchain Rust & Cargo", Installed: rustVer != "", InstalledVersion: rustVer, ExtraInfo: rustExtra, InstallComponent: "rust"},
		{ID: "nasm", Name: "NASM (Netwide Assembler)", Category: "compiler", Description: "Assembler x86/x64 untuk crate Rust (aws-lc-sys) & build native C/ASM", Installed: nasmVer != "", InstalledVersion: nasmVer, LatestVersion: latest["nasm"], HasUpdate: hasNewerVersion(nasmVer, latest["nasm"]), InstallComponent: "nasm"},
		{ID: "java", Name: "OpenJDK (Temurin)", Category: "runtime", Description: "JDK & runtime Java", Installed: javaVer != "", InstalledVersion: javaVer, InstallComponent: "java", AvailableVersions: mergeCandidateVersions(e.listInstalledDirs("java"), defaultJavaVersions...)},
		{ID: "bun", Name: "Bun", Category: "runtime", Description: "All-in-one JS/TS runtime", Installed: bunVer != "", InstalledVersion: bunVer, LatestVersion: latest["bun"], HasUpdate: hasNewerVersion(bunVer, latest["bun"]), InstallComponent: "bun"},
		{ID: "flutter", Name: "Flutter SDK", Category: "mobile", Description: "Framework UI lintas platform", Installed: flutterVer != "", InstalledVersion: flutterVer, InstallComponent: "flutter"},
		{ID: "android-sdk", Name: "Android SDK", Category: "mobile", Description: "Android cmdline-tools & adb", Installed: androidInstalled, InstalledVersion: androidVer, ExtraInfo: androidExtra, LatestVersion: latest["android-sdk"], HasUpdate: androidCmdlineVer != "" && hasNewerVersion(androidCmdlineVer, latest["android-sdk"]), InstallComponent: "android"},
		{ID: "nginx", Name: "Nginx", Category: "web", Description: "Reverse proxy & VHost lokal", Installed: nginxVer != "", InstalledVersion: nginxVer, LatestVersion: latest["nginx"], HasUpdate: hasNewerVersion(nginxVer, latest["nginx"]), InstallComponent: "nginx"},
		{ID: "mkcert", Name: "mkcert (Local SSL)", Category: "web", Description: "Sertifikat HTTPS lokal tepercaya", Installed: mkcertVer != "", InstalledVersion: mkcertVer, LatestVersion: latest["mkcert"], HasUpdate: hasNewerVersion(mkcertVer, latest["mkcert"]), InstallComponent: "mkcert"},
		{ID: "postgres", Name: "PostgreSQL", Category: "database", Description: "Database relasional terkelola (pg_ctl.exe)", Installed: pgVer != "", InstalledVersion: pgVer, InstallComponent: "postgres", AvailableVersions: mergeCandidateVersions(e.listInstalledDirs("postgres"), defaultPostgresVersions...)},
		{ID: "redis", Name: "Redis", Category: "database", Description: "In-memory cache & key-value store", Installed: redisVer != "", InstalledVersion: redisVer, LatestVersion: latest["redis"], HasUpdate: hasNewerVersion(redisVer, latest["redis"]), InstallComponent: "redis"},
		{ID: "cloudflared", Name: "Cloudflare Tunnel", Category: "network", Description: "Expose VHost lokal ke publik", Installed: cfVer != "", InstalledVersion: cfVer, LatestVersion: latest["cloudflared"], HasUpdate: hasNewerVersion(cfVer, latest["cloudflared"]), InstallComponent: "cloudflared"},
	}
	return items
}

// GetComponentStatuses returns component status map for the /setup page.
func (e *Engine) GetComponentStatuses() map[string]SetupComponentStatus {
	res := make(map[string]SetupComponentStatus)
	for _, tc := range e.GetToolchainStatuses(false) {
		st := SetupComponentStatus{
			Component: tc.InstallComponent,
			Installed: tc.Installed,
			Version:   tc.InstalledVersion,
		}
		res[tc.InstallComponent] = st
		switch tc.InstallComponent {
		case "mkcert":
			res["ssl"] = SetupComponentStatus{Component: "ssl", Installed: tc.Installed, Version: tc.InstalledVersion}
		case "android", "android-sdk":
			res["android"] = SetupComponentStatus{Component: "android", Installed: tc.Installed, Version: tc.InstalledVersion}
			res["android-sdk"] = SetupComponentStatus{Component: "android-sdk", Installed: tc.Installed, Version: tc.InstalledVersion}
		case "cloudflared":
			res["cloudflare"] = SetupComponentStatus{Component: "cloudflare", Installed: tc.Installed, Version: tc.InstalledVersion}
		}
	}
	return res
}

// InstallComponent installs a developer toolchain, webstack binary, or preset on Windows.
func (e *Engine) InstallComponent(ctx context.Context, cb LogCallback, component, ver string) error {
	if cb == nil {
		cb = func(string) {}
	}
	if err := e.paths.EnsureBaseDirs(); err != nil {
		return err
	}
	comp := strings.ToLower(strings.TrimSpace(component))
	ver = strings.TrimSpace(ver)

	switch comp {
	case "git", "mingit":
		return e.installGit(ctx, cb, ver)
	case "go", "golang":
		return e.installGo(ctx, cb, ver)
	case "node", "nodejs":
		return e.installNode(ctx, cb, ver)
	case "php":
		return e.installPHP(ctx, cb, ver)
	case "python", "py", "python3", "cpython":
		return e.installPython(ctx, cb, ver)
	case "composer":
		return e.installComposer(ctx, cb)
	case "java", "openjdk":
		return e.installJava(ctx, cb, ver)
	case "bun":
		return e.installBun(ctx, cb)
	case "rust":
		return e.installRust(ctx, cb)
	case "nasm":
		return e.installNasm(ctx, cb, ver)
	case "flutter":
		return e.installFlutter(ctx, cb)
	case "android-sdk", "android":
		if ver != "" {
			if api, err := normalizeAndroidSDKAPIVersion(ver); err == nil {
				return e.switchAndroidSDKVersion(ctx, cb, api)
			}
		}
		return e.installAndroidSDK(ctx, cb)
	case "nginx":
		return e.installNginx(ctx, cb, ver)
	case "mkcert", "ssl":
		return e.installMkcert(ctx, cb)
	case "cloudflared", "cloudflare":
		return e.installCloudflared(ctx, cb)
	case "postgres", "postgresql":
		return e.installPostgres(ctx, cb, ver)
	case "redis":
		return e.installRedis(ctx, cb)
	case "audit":
		cb("=== AUDIT TOOLCHAIN, COMPILER & SDK DI LUAR WDEV ===")
		e.AuditToolchain(ctx, cb)
		return nil
	case "audit-fix":
		return e.AuditAndRepairToolchain(ctx, cb)
	case "sync-hosts":
		return e.SyncHostsAndSSL(cb)
	case "php-stack", "webstack":
		for _, fn := range []func() error{
			func() error { return e.installNginx(ctx, cb, "") },
			func() error { return e.installPHP(ctx, cb, ver) },
			func() error { return e.installComposer(ctx, cb) },
			func() error { return e.installMkcert(ctx, cb) },
		} {
			if err := fn(); err != nil {
				return err
			}
		}
		e.syncUserEnv()
		return nil
	case "full-dev":
		for _, fn := range []func() error{
			func() error { return e.installGit(ctx, cb, "") },
			func() error { return e.installNginx(ctx, cb, "") },
			func() error { return e.installPHP(ctx, cb, "") },
			func() error { return e.installComposer(ctx, cb) },
			func() error { return e.installNode(ctx, cb, "") },
			func() error { return e.installGo(ctx, cb, "") },
			func() error { return e.installPostgres(ctx, cb, "") },
			func() error { return e.installRedis(ctx, cb) },
			func() error { return e.installMkcert(ctx, cb) },
			func() error { return e.installCloudflared(ctx, cb) },
		} {
			if err := fn(); err != nil {
				return err
			}
		}
		e.syncUserEnv()
		return nil
	default:
		return fmt.Errorf("komponen tidak didukung di Windows Dev Edition: %s", component)
	}
}

func (e *Engine) installGo(ctx context.Context, cb LogCallback, ver string) error {
	cb("==> Mengunduh & memasang Go...")
	ver = strings.TrimPrefix(strings.TrimSpace(ver), "go")
	if ver == "" {
		vers := e.fetchLatestVersions(ctx, false)
		ver = vers["go"]
	}
	if ver == "" {
		ver = "1.24.0"
	}
	// Resolve partial major.minor (e.g. "1.23" or "1.24") to latest exact release from go.dev
	if strings.Count(ver, ".") <= 1 {
		var list []struct {
			Version string `json:"version"`
		}
		if err := fetchJSONURL(ctx, "https://go.dev/dl/?mode=json&include=all", &list); err == nil {
			prefix := "go" + ver + "."
			for _, item := range list {
				if strings.HasPrefix(item.Version, prefix) && !strings.Contains(item.Version, "rc") && !strings.Contains(item.Version, "beta") {
					ver = strings.TrimPrefix(item.Version, "go")
					break
				}
			}
		}
	}
	arch := "amd64"
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	url := fmt.Sprintf("https://go.dev/dl/go%s.windows-%s.zip", ver, arch)
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-go-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)

	cb("  Mengunduh " + url)
	if err := downloadFile(ctx, url, tmpZip); err != nil {
		return err
	}

	tmpExtract := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-go-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExtract)
	if err := extractZip(tmpZip, tmpExtract); err != nil {
		return err
	}

	// Migrate or clean legacy single-version layout directly under tools/go before placing tools/go/<ver>
	goBase := filepath.Join(e.paths.ToolsDir, "go")
	if fileExists(filepath.Join(goBase, "bin", "go.exe")) {
		legacyVer := ""
		if rawVer, err := os.ReadFile(filepath.Join(goBase, "VERSION")); err == nil {
			legacyVer = extractVersionNumber(strings.SplitN(string(rawVer), "\n", 2)[0])
		}
		if legacyVer != "" && !strings.EqualFold(legacyVer, ver) {
			legacyDst := filepath.Join(goBase, legacyVer)
			if !dirExists(legacyDst) && os.MkdirAll(legacyDst, 0755) == nil {
				if entries, err := os.ReadDir(goBase); err == nil {
					for _, ent := range entries {
						name := ent.Name()
						if strings.EqualFold(name, "current") || (ent.IsDir() && isVersionDirName(name)) {
							continue
						}
						_ = os.Rename(filepath.Join(goBase, name), filepath.Join(legacyDst, name))
					}
				}
			}
		}
		for _, legacy := range []string{"bin", "src", "pkg", "lib", "api", "doc", "misc", "test", "VERSION", "LICENSE", "README.md", "go.env", "CONTRIBUTING.md", "PATENTS", "SECURITY.md", "codereview.cfg"} {
			_ = os.RemoveAll(filepath.Join(goBase, legacy))
		}
	}

	dst := filepath.Join(goBase, ver)
	_ = os.RemoveAll(dst)
	if err := moveDir(filepath.Join(tmpExtract, "go"), dst); err != nil {
		return err
	}
	if err := CreateJunction(filepath.Join(goBase, "current"), dst); err != nil {
		return err
	}
	e.syncUserEnv()
	cb("✓ Go " + ver + " berhasil dipasang & diaktifkan di " + dst)
	return nil
}

func (e *Engine) installNode(ctx context.Context, cb LogCallback, ver string) error {
	cb("==> Mengunduh & memasang Node.js...")
	if ver == "" {
		vers := e.fetchLatestVersions(ctx, false)
		ver = vers["node"]
	}
	if ver == "" {
		ver = "22.14.0"
	}
	ver = strings.TrimPrefix(ver, "v")
	// If only major like "22" was passed, resolve latest in that major from nodejs.org
	if !strings.Contains(ver, ".") {
		var list []struct {
			Version string `json:"version"`
		}
		if err := fetchJSONURL(ctx, "https://nodejs.org/dist/index.json", &list); err == nil {
			prefix := "v" + ver + "."
			for _, item := range list {
				if strings.HasPrefix(item.Version, prefix) {
					ver = strings.TrimPrefix(item.Version, "v")
					break
				}
			}
		}
	}
	arch := "x64"
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	folderName := fmt.Sprintf("node-v%s-win-%s", ver, arch)
	url := fmt.Sprintf("https://nodejs.org/dist/v%s/%s.zip", ver, folderName)

	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-node-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh " + url)
	if err := downloadFile(ctx, url, tmpZip); err != nil {
		return err
	}

	tmpExtract := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-node-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExtract)
	if err := extractZip(tmpZip, tmpExtract); err != nil {
		return err
	}

	dst := filepath.Join(e.paths.ToolsDir, "node", "v"+ver)
	_ = os.RemoveAll(dst)
	if err := moveDir(filepath.Join(tmpExtract, folderName), dst); err != nil {
		return err
	}
	if err := CreateJunction(filepath.Join(e.paths.ToolsDir, "node", "current"), dst); err != nil {
		return err
	}
	if err := e.ensurePnpmInstalled(ctx, cb, dst); err != nil {
		return err
	}
	e.syncUserEnv()
	cb("✓ Node.js v" + ver + " & pnpm berhasil dipasang & diaktifkan")
	return nil
}

var installPnpmWithNpmFn = defaultInstallPnpmWithNpm

func (e *Engine) ensurePnpmInstalled(ctx context.Context, cb LogCallback, nodeDir string) error {
	if cb == nil {
		cb = func(string) {}
	}
	if strings.TrimSpace(nodeDir) == "" {
		nodeDir = filepath.Join(e.paths.ToolsDir, "node", "current")
	}
	pnpmDir := filepath.Join(e.paths.ToolsDir, "pnpm")
	if err := os.MkdirAll(pnpmDir, 0755); err != nil {
		return fmt.Errorf("gagal membuat direktori pnpm: %w", err)
	}
	cb("==> Memasang pnpm ke " + pnpmDir + "...")

	alreadyInstalled := fileExists(filepath.Join(pnpmDir, "pnpm.cmd"))
	if err := installPnpmWithNpmFn(ctx, cb, e.paths, nodeDir, pnpmDir); err != nil {
		if !alreadyInstalled {
			return fmt.Errorf("gagal memasang pnpm: %w", err)
		}
		cb(fmt.Sprintf("[WARN] Gagal memperbarui pnpm (%v), mempertahankan instalasi pnpm yang ada.", err))
	}

	if err := ensureWindowsPnpmShims(e.paths, pnpmDir); err != nil {
		return fmt.Errorf("gagal membuat shim pnpm di %s: %w", e.paths.BinDir, err)
	}

	if pnpmBin := e.paths.FindTool("pnpm"); pnpmBin != "" {
		if verOut, vErr := e.runCanonicalCmd(pnpmBin, "-v"); vErr == nil && verOut != "" {
			cb("✓ pnpm v" + strings.TrimPrefix(strings.TrimSpace(verOut), "v") + " siap digunakan")
			return nil
		}
	}
	cb("✓ pnpm berhasil dipasang di " + pnpmDir)
	return nil
}

func defaultInstallPnpmWithNpm(ctx context.Context, cb LogCallback, paths *Paths, nodeDir, pnpmDir string) error {
	nodeExe := filepath.Join(nodeDir, "node.exe")
	if !fileExists(nodeExe) {
		nodeExe = paths.FindTool("node")
	}
	if !fileExists(nodeExe) {
		return fmt.Errorf("node.exe tidak ditemukan")
	}

	cacheDir, _ := os.MkdirTemp("", "wdev-npm-cache-*")
	if cacheDir != "" {
		defer os.RemoveAll(cacheDir)
	}

	npmArgs := []string{"install", "-g", "pnpm", "--prefix", pnpmDir, "--no-audit", "--no-fund", "--loglevel=error"}
	npmCli := filepath.Join(nodeDir, "node_modules", "npm", "bin", "npm-cli.js")
	var cmd *exec.Cmd
	if fileExists(npmCli) {
		cmd = exec.CommandContext(ctx, nodeExe, append([]string{npmCli}, npmArgs...)...)
	} else if npmCmd := filepath.Join(nodeDir, "npm.cmd"); fileExists(npmCmd) {
		cmd = exec.CommandContext(ctx, "cmd.exe", append([]string{"/C", npmCmd}, npmArgs...)...)
	} else {
		return fmt.Errorf("npm tidak ditemukan di %s", nodeDir)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}

	overrides := canonicalProcessEnvMap(paths)
	overrides["PNPM_HOME"] = pnpmDir
	overrides["npm_config_prefix"] = pnpmDir
	overrides["npm_config_update_notifier"] = "false"
	if cacheDir != "" {
		overrides["npm_config_cache"] = cacheDir
	}
	pathList := []string{nodeDir, pnpmDir, paths.BinDir}
	if curPath := strings.TrimSpace(os.Getenv("PATH")); curPath != "" {
		pathList = append(pathList, curPath)
	}
	if merged := mergeProcessPath(paths, strings.Join(pathList, string(os.PathListSeparator))); merged != "" {
		overrides["PATH"] = merged
	}
	cmd.Env = withEnvOverrides(os.Environ(), overrides)

	out, err := cmd.CombinedOutput()
	for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			cb("  " + trimmed)
		}
	}
	return err
}

func ensureWindowsPnpmShims(paths *Paths, pnpmDir string) error {
	if paths == nil || paths.BinDir == "" {
		return nil
	}
	if err := os.MkdirAll(paths.BinDir, 0755); err != nil {
		return err
	}
	nodeCurrentDir := filepath.Join(paths.ToolsDir, "node", "current")
	for _, tool := range []string{"pnpm", "pnpx"} {
		targetCmd := filepath.Join(pnpmDir, tool+".cmd")
		if fileExists(targetCmd) {
			cmdShimPath := filepath.Join(paths.BinDir, tool+".cmd")
			cmdBody := fmt.Sprintf("@echo off\r\nsetlocal\r\nif exist \"%s\\node.exe\" set \"PATH=%s;%%PATH%%\"\r\ncall \"%s\" %%*\r\nexit /b %%errorlevel%%\r\n",
				nodeCurrentDir, nodeCurrentDir, targetCmd)
			if err := os.WriteFile(cmdShimPath, []byte(cmdBody), 0644); err != nil {
				return err
			}
		}
		targetSh := filepath.Join(pnpmDir, tool)
		if fileExists(targetSh) {
			shShimPath := filepath.Join(paths.BinDir, tool)
			shBody := fmt.Sprintf("#!/bin/sh\nDIR=\"$(CDPATH= cd -- \"$(dirname -- \"$0\")\" && pwd)\"\nif [ -d \"$DIR/../node/current\" ]; then\n  PATH=\"$DIR/../node/current:$PATH\"\n  export PATH\nfi\nexec \"$DIR/../pnpm/%s\" \"$@\"\n", tool)
			if err := os.WriteFile(shShimPath, []byte(shBody), 0755); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) installPHP(ctx context.Context, cb LogCallback, ver string) error {
	cb("==> Mengunduh & memasang PHP Windows (NTS)...")
	reqVer := strings.TrimSpace(ver)
	if reqVer == "" {
		reqVer = "8.4"
	}

	// Fetch releases metadata from windows.php.net
	var releases map[string]struct {
		Version string `json:"version"`
		NTSVS17 struct {
			Zip struct {
				Path string `json:"path"`
			} `json:"zip"`
		} `json:"nts-vs17-x64"`
		NTSVS16 struct {
			Zip struct {
				Path string `json:"path"`
			} `json:"zip"`
		} `json:"nts-vs16-x64"`
	}
	zipRelPath := ""
	resolvedVer := reqVer
	if err := fetchJSONURL(ctx, "https://windows.php.net/downloads/releases/releases.json", &releases); err == nil {
		if info, ok := releases[reqVer]; ok {
			if info.Version != "" {
				resolvedVer = info.Version
			}
			if info.NTSVS17.Zip.Path != "" {
				zipRelPath = info.NTSVS17.Zip.Path
			} else if info.NTSVS16.Zip.Path != "" {
				zipRelPath = info.NTSVS16.Zip.Path
			}
		}
	}
	if zipRelPath == "" {
		return fmt.Errorf("paket PHP NTS x64 untuk versi %s tidak ditemukan di windows.php.net", reqVer)
	}

	url := "https://windows.php.net/downloads/releases/" + strings.TrimPrefix(zipRelPath, "/")
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-php-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh " + url)
	if err := downloadFile(ctx, url, tmpZip); err != nil {
		return err
	}

	majorMinor := reqVer
	if parts := strings.Split(resolvedVer, "."); len(parts) >= 2 {
		majorMinor = parts[0] + "." + parts[1]
	}
	dst := filepath.Join(e.paths.ToolsDir, "php", majorMinor)
	_ = os.RemoveAll(dst)
	if err := extractZip(tmpZip, dst); err != nil {
		return err
	}

	// Configure php.ini from php.ini-development
	iniPath := filepath.Join(dst, "php.ini")
	devIni := filepath.Join(dst, "php.ini-development")
	if !fileExists(iniPath) && fileExists(devIni) {
		if data, err := os.ReadFile(devIni); err == nil {
			txt := string(data)
			txt += "\n; Managed by wdev-win\nextension_dir = \"ext\"\n"
			for _, ext := range []string{"curl", "fileinfo", "gd", "intl", "mbstring", "mysqli", "openssl", "pdo_mysql", "pdo_pgsql", "pgsql", "sqlite3", "zip"} {
				txt += "extension=" + ext + "\n"
			}
			rootCA := filepath.Join(e.paths.CARootDir, "rootCA.pem")
			if fileExists(rootCA) {
				caSlash := filepath.ToSlash(rootCA)
				txt += fmt.Sprintf("curl.cainfo = \"%s\"\nopenssl.cafile = \"%s\"\n", caSlash, caSlash)
			}
			_ = os.WriteFile(iniPath, []byte(txt), 0644)
		}
	}

	if err := CreateJunction(filepath.Join(e.paths.ToolsDir, "php", "current"), dst); err != nil {
		return err
	}
	_, _ = e.EnsurePHPCGIRunning(majorMinor)
	e.syncUserEnv()
	cb("✓ PHP " + resolvedVer + " berhasil dipasang di " + dst)
	return nil
}

var stablePythonRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

func pythonNuGetPackage() string {
	if runtime.GOARCH == "arm64" {
		return "pythonarm64"
	}
	return "python"
}

func parseNuGetPythonVersions(versions []string) (overall string, branches map[string]string) {
	branches = make(map[string]string)
	for _, raw := range versions {
		v := strings.TrimSpace(raw)
		if !stablePythonRe.MatchString(v) {
			continue
		}
		if overall == "" || compareVersions(v, overall) > 0 {
			overall = v
		}
		if mm := majorMinorOrNone(v); mm != "" && mm != "None" {
			if cur := branches[mm]; cur == "" || compareVersions(v, cur) > 0 {
				branches[mm] = v
			}
		}
	}
	return overall, branches
}

func resolvePythonNuGetVersion(versions []string, requested string) (string, error) {
	req := strings.TrimSpace(requested)
	req = strings.TrimPrefix(strings.ToLower(req), "python")
	req = strings.TrimPrefix(req, "v")
	req = strings.TrimSpace(req)

	if req == "" {
		overall, _ := parseNuGetPythonVersions(versions)
		if overall == "" {
			return "", fmt.Errorf("tidak menemukan versi stabil Python di NuGet")
		}
		return overall, nil
	}

	for _, raw := range versions {
		if strings.EqualFold(strings.TrimSpace(raw), req) {
			return strings.TrimSpace(raw), nil
		}
	}

	best := ""
	prefix := req + "."
	for _, raw := range versions {
		v := strings.TrimSpace(raw)
		if !stablePythonRe.MatchString(v) {
			continue
		}
		if v == req || strings.HasPrefix(v, prefix) {
			if best == "" || compareVersions(v, best) > 0 {
				best = v
			}
		}
	}
	if best == "" {
		return "", fmt.Errorf("versi Python %s tidak ditemukan di repositori resmi NuGet", requested)
	}
	return best, nil
}

func (e *Engine) installPython(ctx context.Context, cb LogCallback, ver string) error {
	cb("==> Mengunduh & memasang Python Windows...")
	pkg := pythonNuGetPackage()
	indexURL := fmt.Sprintf("https://api.nuget.org/v3-flatcontainer/%s/index.json", pkg)

	var idx struct {
		Versions []string `json:"versions"`
	}
	if err := fetchJSONURL(ctx, indexURL, &idx); err != nil {
		return fmt.Errorf("gagal mengambil daftar rilis Python (%s): %w", pkg, err)
	}
	resolvedVer, err := resolvePythonNuGetVersion(idx.Versions, ver)
	if err != nil {
		return err
	}

	verLower := strings.ToLower(resolvedVer)
	nupkgURL := fmt.Sprintf("https://api.nuget.org/v3-flatcontainer/%s/%s/%s.%s.nupkg", pkg, verLower, pkg, verLower)
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-python-%d.nupkg", time.Now().UnixNano()))
	defer os.Remove(tmpZip)

	cb("  Mengunduh " + nupkgURL)
	if err := downloadFile(ctx, nupkgURL, tmpZip); err != nil {
		return err
	}

	return e.installPythonArchive(ctx, cb, tmpZip, resolvedVer)
}

func (e *Engine) installPythonArchive(ctx context.Context, cb LogCallback, nupkgPath, resolvedVer string) error {
	if cb == nil {
		cb = func(string) {}
	}
	tmpExtract := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-python-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExtract)
	if err := extractZip(nupkgPath, tmpExtract); err != nil {
		return err
	}

	srcTools := filepath.Join(tmpExtract, "tools")
	if !fileExists(filepath.Join(srcTools, "python.exe")) {
		return fmt.Errorf("paket Python %s tidak berisi tools/python.exe", resolvedVer)
	}

	pyBase := filepath.Join(e.paths.ToolsDir, "python")
	dst := filepath.Join(pyBase, resolvedVer)
	_ = os.RemoveAll(dst)
	if err := moveDir(srcTools, dst); err != nil {
		return err
	}

	pyExe := filepath.Join(dst, "python.exe")
	py3Exe := filepath.Join(dst, "python3.exe")
	if fileExists(pyExe) && !fileExists(py3Exe) {
		_ = copySingleFile(pyExe, py3Exe)
	}

	ensurePythonPip(ctx, cb, dst)

	if err := CreateJunction(filepath.Join(pyBase, "current"), dst); err != nil {
		return err
	}
	e.syncUserEnv()
	cb("✓ Python " + resolvedVer + " berhasil dipasang & diaktifkan di " + dst)
	return nil
}

func ensurePythonPip(ctx context.Context, cb LogCallback, dst string) {
	pyExe := filepath.Join(dst, "python.exe")
	pipExe := filepath.Join(dst, "Scripts", "pip.exe")
	if fileExists(pipExe) {
		return
	}

	cleanEnv := withoutEnvKeys(os.Environ(), "PYTHONHOME", "PYTHONPATH")
	bundledDir := filepath.Join(dst, "Lib", "ensurepip", "_bundled")
	if dirExists(bundledDir) {
		cb("  Menyiapkan pip.exe dari paket lokal...")
		cmd := exec.CommandContext(ctx, pyExe, "-m", "pip", "install", "--no-index", "--find-links", bundledDir, "--force-reinstall", "--no-warn-script-location", "pip")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		cmd.Env = cleanEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			cb("  [i] Bootstrap pip lokal catatan: " + strings.TrimSpace(string(out)))
		}
	}
	if !fileExists(pipExe) {
		cb("  Menjalankan ensurepip...")
		cmd := exec.CommandContext(ctx, pyExe, "-m", "ensurepip", "--default-pip", "--upgrade")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		cmd.Env = cleanEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			cb("  [!] ensurepip belum selesai: " + strings.TrimSpace(string(out)))
		}
	}
}

func copySingleFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func withoutEnvKeys(base []string, keys ...string) []string {
	drop := make(map[string]bool, len(keys))
	for _, k := range keys {
		drop[strings.ToLower(strings.TrimSpace(k))] = true
	}
	out := make([]string, 0, len(base))
	for _, entry := range base {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		if drop[strings.ToLower(entry[:idx])] {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func (e *Engine) installComposer(ctx context.Context, cb LogCallback) error {
	cb("==> Memasang Composer...")
	phpBin := e.paths.FindTool("php")
	if phpBin == "" {
		return fmt.Errorf("PHP belum terpasang; pasang PHP terlebih dahulu")
	}
	pharPath := filepath.Join(e.paths.BinDir, "composer.phar")
	if err := downloadFile(ctx, "https://getcomposer.org/download/latest-stable/composer.phar", pharPath); err != nil {
		return err
	}
	batPath := filepath.Join(e.paths.BinDir, "composer.bat")
	batBody := "@echo off\r\n\"" + phpBin + "\" \"" + pharPath + "\" %*\r\n"
	if err := os.WriteFile(batPath, []byte(batBody), 0644); err != nil {
		return err
	}
	cb("✓ Composer terpasang di " + batPath)
	return nil
}

func (e *Engine) installJava(ctx context.Context, cb LogCallback, ver string) error {
	cb("==> Mengunduh & memasang OpenJDK Temurin...")
	if ver == "" {
		ver = "21"
	}
	arch := "x64"
	if runtime.GOARCH == "arm64" {
		arch = "aarch64"
	}
	url := fmt.Sprintf("https://api.adoptium.net/v3/binary/latest/%s/ga/windows/%s/jdk/hotspot/normal/eclipse", ver, arch)
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-jdk-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh " + url)
	if err := downloadFile(ctx, url, tmpZip); err != nil {
		return err
	}
	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-jdk-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}
	entries, err := os.ReadDir(tmpExt)
	if err != nil || len(entries) == 0 {
		return fmt.Errorf("ekstraksi JDK kosong")
	}
	dst := filepath.Join(e.paths.ToolsDir, "java", ver)
	_ = os.RemoveAll(dst)
	if err := moveDir(filepath.Join(tmpExt, entries[0].Name()), dst); err != nil {
		return err
	}
	if err := CreateJunction(filepath.Join(e.paths.ToolsDir, "java", "current"), dst); err != nil {
		return err
	}
	e.syncUserEnv()
	cb("✓ OpenJDK " + ver + " berhasil dipasang")
	return nil
}

func (e *Engine) installBun(ctx context.Context, cb LogCallback) error {
	cb("==> Mengunduh & memasang Bun...")
	url := "https://github.com/oven-sh/bun/releases/latest/download/bun-windows-x64.zip"
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-bun-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	if err := downloadFile(ctx, url, tmpZip); err != nil {
		return err
	}
	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-bun-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}
	dst := filepath.Join(e.paths.ToolsDir, "bun")
	_ = os.RemoveAll(dst)
	if err := moveDir(filepath.Join(tmpExt, "bun-windows-x64"), dst); err != nil {
		return err
	}
	e.syncUserEnv()
	cb("✓ Bun berhasil dipasang di " + dst)
	return nil
}

func (e *Engine) rustCanonicalEnv() []string {
	base := withoutEnvKeys(os.Environ(), "RUSTUP_TOOLCHAIN")
	overrides := canonicalProcessEnvMap(e.paths)
	cargoHome := filepath.Join(e.paths.ToolsDir, "cargo")
	rustupHome := filepath.Join(e.paths.ToolsDir, "rustup")
	if dirExists(cargoHome) {
		overrides["CARGO_HOME"] = cargoHome
		overrides["RUSTUP_HOME"] = rustupHome
	}
	if merged := mergeProcessPath(e.paths, os.Getenv("PATH")); merged != "" {
		overrides["PATH"] = merged
	}
	return withEnvOverrides(base, overrides)
}

func (e *Engine) rustupNeedsDefaultToolchain(ctx context.Context, workDir string) (string, bool) {
	rustupBin := e.paths.FindTool("rustup")
	if rustupBin == "" || !e.paths.isCanonicalWdevPath(rustupBin) {
		return "", false
	}
	cmd := exec.CommandContext(ctx, rustupBin, "show", "active-toolchain")
	if strings.TrimSpace(workDir) != "" {
		cmd.Dir = workDir
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = e.rustCanonicalEnv()
	out, err := cmd.CombinedOutput()
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return rustupBin, false
	}
	msg := strings.ToLower(string(out))
	if strings.Contains(msg, "no default") || strings.Contains(msg, "no active toolchain") {
		return rustupBin, true
	}
	listCmd := exec.CommandContext(ctx, rustupBin, "toolchain", "list")
	listCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	listCmd.Env = e.rustCanonicalEnv()
	listOut, _ := listCmd.CombinedOutput()
	listLower := strings.ToLower(string(listOut))
	if strings.TrimSpace(listLower) == "" || strings.Contains(listLower, "no installed toolchains") || strings.Contains(listLower, "no default") {
		return rustupBin, true
	}
	return rustupBin, false
}

func (e *Engine) ensureRustDefaultToolchain(ctx context.Context, cb LogCallback, workDir string) error {
	if cb == nil {
		cb = func(string) {}
	}
	rustupBin, needsDefault := e.rustupNeedsDefaultToolchain(ctx, workDir)
	if !needsDefault {
		return nil
	}
	rustupHome := filepath.Join(e.paths.ToolsDir, "rustup")
	_ = os.MkdirAll(rustupHome, 0755)
	cb("==> Mengonfigurasi default toolchain Rust (rustup default stable) di " + rustupHome + "...")
	cmd := exec.CommandContext(ctx, rustupBin, "default", "stable")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = e.rustCanonicalEnv()
	out, err := cmd.CombinedOutput()
	for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			cb("  " + line)
		}
	}
	removeEmptyStrayDotRustup()
	if err != nil {
		return fmt.Errorf("rustup default stable gagal: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	cb("✓ Default toolchain Rust (stable) berhasil diatur")
	return nil
}

func removeEmptyStrayDotRustup() {
	if home, hErr := os.UserHomeDir(); hErr == nil && home != "" {
		// Remove empty stray ~/.rustup directory if created before RUSTUP_HOME was applied (never deletes non-empty user dir).
		_ = os.Remove(filepath.Join(home, ".rustup"))
	}
}

func (e *Engine) installRust(ctx context.Context, cb LogCallback) error {
	cb("==> Mengunduh & memasang Rust via rustup-init.exe...")
	arch := "x86_64"
	if runtime.GOARCH == "arm64" {
		arch = "aarch64"
	}
	initExe := filepath.Join(os.TempDir(), fmt.Sprintf("rustup-init-%d.exe", time.Now().UnixNano()))
	defer os.Remove(initExe)
	if err := downloadFile(ctx, "https://win.rustup.rs/"+arch, initExe); err != nil {
		return err
	}
	cargoHome := filepath.Join(e.paths.ToolsDir, "cargo")
	rustupHome := filepath.Join(e.paths.ToolsDir, "rustup")
	_ = os.MkdirAll(cargoHome, 0755)
	_ = os.MkdirAll(rustupHome, 0755)

	cmd := exec.CommandContext(ctx, initExe, "-y", "--no-modify-path", "--default-toolchain", "stable")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = withEnvOverrides(withoutEnvKeys(os.Environ(), "RUSTUP_TOOLCHAIN"), map[string]string{
		"CARGO_HOME":  cargoHome,
		"RUSTUP_HOME": rustupHome,
	})
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("rustup-init gagal: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	if err := e.ensureRustDefaultToolchain(ctx, cb, ""); err != nil {
		return err
	}
	removeEmptyStrayDotRustup()
	if !fileExists(filepath.Join(e.paths.BinDir, "nasm.exe")) {
		cb("==> Memasang NASM (diperlukan crate Rust seperti aws-lc-sys)...")
		if nasmErr := e.installNasm(ctx, cb, ""); nasmErr != nil {
			cb(fmt.Sprintf("[WARN] Pemasangan NASM otomatis gagal (%v); jalankan 'wdev-win.exe install nasm' atau setel AWS_LC_SYS_PREBUILT_NASM=1", nasmErr))
		}
	}
	if !e.hasWindowsMSVCCompiler(ctx) {
		cb("[i] MSVC Build Tools (cl.exe) belum terdeteksi; beberapa crate C/C++ membutuhkan Visual Studio Build Tools (Desktop development with C++).")
	}
	if !e.skipUserEnvSync {
		ApplyProcessEnv(e.paths)
	}
	e.syncUserEnv()
	if rustcBin := e.paths.FindTool("rustc"); rustcBin != "" {
		if verOut, vErr := e.runCanonicalCmd(rustcBin, "--version"); vErr == nil && verOut != "" {
			cb("  ✓ " + verOut)
		}
	}
	cb("✓ Rust & Cargo berhasil dipasang (CARGO_HOME=" + cargoHome + ", RUSTUP_HOME=" + rustupHome + ")")
	return nil
}

const (
	nasmReleaseBuildsURL = "https://www.nasm.us/pub/nasm/releasebuilds"
	defaultNasmVersion   = "3.02"
)

func nasmArchDir() string {
	if runtime.GOARCH == "386" {
		return "win32"
	}
	return "win64"
}

func (e *Engine) installNasm(ctx context.Context, cb LogCallback, ver string) error {
	return e.installNasmFromBaseURL(ctx, cb, ver, nasmReleaseBuildsURL)
}

func (e *Engine) installNasmFromBaseURL(ctx context.Context, cb LogCallback, ver, baseURL string) error {
	if cb == nil {
		cb = func(string) {}
	}
	cb("==> Mengunduh & memasang NASM (Netwide Assembler)...")
	ver = strings.TrimPrefix(strings.TrimSpace(ver), "v")
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if ver == "" {
		if baseURL == nasmReleaseBuildsURL {
			vers := e.fetchLatestVersions(ctx, false)
			ver = vers["nasm"]
		}
		if ver == "" {
			ver = fetchLatestNasmVersion(ctx, &http.Client{Timeout: 8 * time.Second}, baseURL)
		}
	}
	if ver == "" {
		ver = defaultNasmVersion
	}

	archDir := nasmArchDir()
	archiveURL := fmt.Sprintf("%s/%s/%s/nasm-%s-%s.zip", baseURL, ver, archDir, ver, archDir)
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-nasm-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh " + archiveURL)
	if err := downloadFile(ctx, archiveURL, tmpZip); err != nil {
		return err
	}

	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-nasm-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}

	nasmSrc := findFileRecursive(tmpExt, "nasm.exe")
	if nasmSrc == "" {
		return fmt.Errorf("nasm.exe tidak ditemukan dalam arsip %s", archiveURL)
	}
	if err := os.MkdirAll(e.paths.BinDir, 0755); err != nil {
		return err
	}
	nasmDst := filepath.Join(e.paths.BinDir, "nasm.exe")
	if err := copySingleFile(nasmSrc, nasmDst); err != nil {
		return err
	}
	if ndisasmSrc := findFileRecursive(tmpExt, "ndisasm.exe"); ndisasmSrc != "" {
		_ = copySingleFile(ndisasmSrc, filepath.Join(e.paths.BinDir, "ndisasm.exe"))
	}

	if !e.skipUserEnvSync {
		ApplyProcessEnv(e.paths)
	}
	e.syncUserEnv()
	if verOut, vErr := e.runCanonicalCmd(nasmDst, "-v"); vErr == nil && verOut != "" {
		cb("  ✓ " + verOut)
	}
	cb("✓ NASM " + ver + " berhasil dipasang di " + nasmDst)
	return nil
}

func (e *Engine) hasWindowsMSVCCompiler(ctx context.Context) bool {
	if e != nil && e.paths != nil && e.paths.FindTool("cl") != "" {
		return true
	}
	candidates := []string{
		filepath.Join(defaultStr(os.Getenv("ProgramFiles(x86)"), `C:\Program Files (x86)`), "Microsoft Visual Studio", "Installer", "vswhere.exe"),
		filepath.Join(defaultStr(os.Getenv("ProgramFiles"), `C:\Program Files`), "Microsoft Visual Studio", "Installer", "vswhere.exe"),
	}
	for _, vswhere := range candidates {
		if !fileExists(vswhere) {
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		cmd := exec.CommandContext(probeCtx, vswhere,
			"-latest", "-products", "*",
			"-requiresAny",
			"-requires", "Microsoft.VisualStudio.Component.VC.Tools.x86.x64",
			"-requires", "Microsoft.VisualStudio.Component.VC.Tools.ARM64",
			"-property", "installationPath",
		)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		out, err := cmd.Output()
		cancel()
		if err == nil && strings.TrimSpace(string(out)) != "" {
			return true
		}
	}
	return false
}

func findFileRecursive(root, filename string) string {
	var found string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || found != "" {
			return nil
		}
		if !d.IsDir() && strings.EqualFold(d.Name(), filename) {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

const (
	gitReleaseRepo    = "git-for-windows/git"
	gitReleaseBaseURL = "https://github.com/git-for-windows/git/releases"
	defaultGitTag     = "v2.56.1.windows.2"
)

func minGitArchSuffix() string {
	switch runtime.GOARCH {
	case "arm64":
		return "arm64"
	case "386":
		return "32-bit"
	default:
		return "64-bit"
	}
}

func constructMinGitFilename(tag, archSuffix string) string {
	clean := strings.TrimPrefix(strings.TrimSpace(tag), "v")
	if clean == "" {
		return ""
	}
	if base, winNum, ok := strings.Cut(clean, ".windows."); ok {
		if winNum != "" && winNum != "1" {
			return fmt.Sprintf("MinGit-%s.%s-%s.zip", base, winNum, archSuffix)
		}
		return fmt.Sprintf("MinGit-%s-%s.zip", base, archSuffix)
	}
	return fmt.Sprintf("MinGit-%s-%s.zip", clean, archSuffix)
}

func parseMinGitAssetName(html, archSuffix string) string {
	re := regexp.MustCompile(`MinGit-\d+(?:\.\d+)*-` + regexp.QuoteMeta(archSuffix) + `\.zip`)
	return re.FindString(html)
}

func resolveGitTag(ctx context.Context, client *http.Client, releasesBaseURL, requestedVer string) string {
	req := strings.TrimSpace(requestedVer)
	if req != "" {
		if strings.HasPrefix(req, "v") && strings.Contains(req, ".windows.") {
			return req
		}
		clean := strings.TrimPrefix(req, "v")
		if strings.Contains(clean, ".windows.") {
			return "v" + clean
		}
		return "v" + clean + ".windows.1"
	}
	if tag := fetchLatestTagRedirectURL(ctx, client, releasesBaseURL+"/latest"); tag != "" {
		return tag
	}
	return defaultGitTag
}

func (e *Engine) installGit(ctx context.Context, cb LogCallback, ver string) error {
	return e.installGitFromBaseURL(ctx, cb, ver, gitReleaseBaseURL)
}

func (e *Engine) installGitFromBaseURL(ctx context.Context, cb LogCallback, ver, releasesBaseURL string) error {
	if cb == nil {
		cb = func(string) {}
	}
	cb("==> Mengunduh & memasang Git (MinGit Windows)...")
	releasesBaseURL = strings.TrimRight(strings.TrimSpace(releasesBaseURL), "/")
	client := &http.Client{Timeout: 10 * time.Second}
	tag := resolveGitTag(ctx, client, releasesBaseURL, ver)
	archSuffix := minGitArchSuffix()

	assetName := ""
	expandedURL := fmt.Sprintf("%s/expanded_assets/%s", releasesBaseURL, tag)
	if req, err := http.NewRequestWithContext(ctx, http.MethodGet, expandedURL, nil); err == nil {
		req.Header.Set("User-Agent", "wdev-win")
		if resp, rErr := client.Do(req); rErr == nil {
			if resp.StatusCode < 400 {
				if body, bErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20)); bErr == nil {
					assetName = parseMinGitAssetName(string(body), archSuffix)
				}
			}
			_ = resp.Body.Close()
		}
	}
	if assetName == "" {
		assetName = constructMinGitFilename(tag, archSuffix)
	}
	if assetName == "" {
		return fmt.Errorf("gagal menentukan arsip MinGit untuk tag %s", tag)
	}

	archiveURL := fmt.Sprintf("%s/download/%s/%s", releasesBaseURL, tag, assetName)
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-git-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh " + archiveURL)
	if err := downloadFile(ctx, archiveURL, tmpZip); err != nil {
		return err
	}

	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-git-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}

	srcDir := tmpExt
	if !fileExists(filepath.Join(srcDir, "cmd", "git.exe")) && !fileExists(filepath.Join(srcDir, "bin", "git.exe")) {
		if entries, err := os.ReadDir(tmpExt); err == nil {
			for _, ent := range entries {
				if ent.IsDir() {
					cand := filepath.Join(tmpExt, ent.Name())
					if fileExists(filepath.Join(cand, "cmd", "git.exe")) || fileExists(filepath.Join(cand, "bin", "git.exe")) {
						srcDir = cand
						break
					}
				}
			}
		}
	}
	if !fileExists(filepath.Join(srcDir, "cmd", "git.exe")) && !fileExists(filepath.Join(srcDir, "bin", "git.exe")) {
		return fmt.Errorf("git.exe tidak ditemukan dalam arsip %s", archiveURL)
	}

	dst := filepath.Join(e.paths.ToolsDir, "git")
	if err := os.RemoveAll(dst); err != nil {
		return fmt.Errorf("gagal mengganti direktori %s: %w", dst, err)
	}
	if err := moveDir(srcDir, dst); err != nil {
		return err
	}

	if !e.skipUserEnvSync {
		ApplyProcessEnv(e.paths)
	}
	e.syncUserEnv()

	gitExe := filepath.Join(dst, "cmd", "git.exe")
	if !fileExists(gitExe) {
		gitExe = filepath.Join(dst, "bin", "git.exe")
	}
	if verOut, vErr := e.runCanonicalCmd(gitExe, "--version"); vErr == nil && verOut != "" {
		cb("  ✓ " + verOut)
	}
	cb("✓ Git berhasil dipasang di " + dst)
	return nil
}

func (e *Engine) installFlutter(ctx context.Context, cb LogCallback) error {
	cb("==> Mengambil metadata rilis Flutter Windows...")
	var meta struct {
		BaseURL  string `json:"base_url"`
		Current  struct {
			Stable string `json:"stable"`
		} `json:"current_release"`
		Releases []struct {
			Hash    string `json:"hash"`
			Version string `json:"version"`
			Archive string `json:"archive"`
		} `json:"releases"`
	}
	if err := fetchJSONURL(ctx, "https://storage.googleapis.com/flutter_infra_release/releases/releases_windows.json", &meta); err != nil {
		return err
	}
	archiveURL := ""
	ver := ""
	for _, r := range meta.Releases {
		if r.Hash == meta.Current.Stable {
			archiveURL = strings.TrimSuffix(meta.BaseURL, "/") + "/" + strings.TrimPrefix(r.Archive, "/")
			ver = r.Version
			break
		}
	}
	if archiveURL == "" {
		return fmt.Errorf("tidak menemukan arsip Flutter stable untuk Windows")
	}
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-flutter-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh Flutter " + ver + "...")
	if err := downloadFile(ctx, archiveURL, tmpZip); err != nil {
		return err
	}
	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-flutter-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}
	dst := filepath.Join(e.paths.ToolsDir, "flutter")
	_ = os.RemoveAll(dst)
	if err := moveDir(filepath.Join(tmpExt, "flutter"), dst); err != nil {
		return err
	}
	e.syncUserEnv()
	cb("✓ Flutter " + ver + " berhasil dipasang di " + dst)
	return nil
}

const (
	defaultAndroidRepoURL             = "https://dl.google.com/android/repository/repository2-3.xml"
	defaultAndroidCmdlineToolsWinURL  = "https://dl.google.com/android/repository/commandlinetools-win-17093898_latest.zip"
	defaultAndroidPlatformToolsWinURL = "https://dl.google.com/android/repository/platform-tools_r37.0.3-win.zip"
)

var adbVersionLineRe = regexp.MustCompile(`(?im)^Version\s+(\d+\.\d+(?:\.\d+)?)`)

type androidSDKReleaseInfo struct {
	CmdlineToolsVersion  string
	CmdlineToolsWinURL   string
	PlatformToolsVersion string
	PlatformToolsWinURL  string
}

type androidRepoXML struct {
	RemotePackages []androidRemotePkgXML `xml:"remotePackage"`
}

type androidRemotePkgXML struct {
	Path     string             `xml:"path,attr"`
	Obsolete string             `xml:"obsolete,attr"`
	Revision androidRevisionXML `xml:"revision"`
	Channel  struct {
		Ref string `xml:"ref,attr"`
	} `xml:"channelRef"`
	Archives struct {
		Archive []androidArchiveXML `xml:"archive"`
	} `xml:"archives"`
}

type androidRevisionXML struct {
	Major string `xml:"major"`
	Minor string `xml:"minor"`
	Micro string `xml:"micro"`
}

func (r androidRevisionXML) String() string {
	maj := strings.TrimSpace(r.Major)
	min := strings.TrimSpace(r.Minor)
	mic := strings.TrimSpace(r.Micro)
	if maj == "" {
		return ""
	}
	if min == "" {
		min = "0"
	}
	if mic != "" {
		return maj + "." + min + "." + mic
	}
	return maj + "." + min
}

type androidArchiveXML struct {
	HostOS   string `xml:"host-os"`
	HostArch string `xml:"host-arch"`
	Complete struct {
		URL string `xml:"url"`
	} `xml:"complete"`
}

func resolveAndroidRepoURL(repoURL, rawArchiveURL string) string {
	trimmed := strings.TrimSpace(rawArchiveURL)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		return trimmed
	}
	base, err := url.Parse(repoURL)
	if err != nil {
		return trimmed
	}
	ref, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	return base.ResolveReference(ref).String()
}

func pickWindowsArchiveURL(archives []androidArchiveXML, repoURL string) string {
	wantArch := "x64"
	if runtime.GOARCH == "arm64" {
		wantArch = "aarch64"
	}
	fallback := ""
	for _, arch := range archives {
		if !strings.EqualFold(strings.TrimSpace(arch.HostOS), "windows") {
			continue
		}
		u := resolveAndroidRepoURL(repoURL, arch.Complete.URL)
		if u == "" {
			continue
		}
		ha := strings.ToLower(strings.TrimSpace(arch.HostArch))
		if ha == "" || ha == wantArch || (wantArch == "x64" && ha == "x86_64") || (wantArch == "aarch64" && ha == "arm64") {
			return u
		}
		if fallback == "" {
			fallback = u
		}
	}
	return fallback
}

func parseAndroidSDKRepoXML(raw []byte, repoURL string) (androidSDKReleaseInfo, error) {
	var doc androidRepoXML
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return androidSDKReleaseInfo{}, err
	}
	var res androidSDKReleaseInfo
	var bestStableCmdlineVer, bestStableCmdlineURL string

	for _, pkg := range doc.RemotePackages {
		if strings.EqualFold(strings.TrimSpace(pkg.Obsolete), "true") {
			continue
		}
		channel := strings.TrimSpace(pkg.Channel.Ref)
		if channel != "" && channel != "channel-0" {
			continue
		}
		rev := pkg.Revision.String()
		winURL := pickWindowsArchiveURL(pkg.Archives.Archive, repoURL)
		if rev == "" || winURL == "" {
			continue
		}

		switch {
		case pkg.Path == "cmdline-tools;latest":
			res.CmdlineToolsVersion = rev
			res.CmdlineToolsWinURL = winURL
		case strings.HasPrefix(pkg.Path, "cmdline-tools;"):
			suffix := strings.TrimPrefix(pkg.Path, "cmdline-tools;")
			if strings.Contains(suffix, "-") {
				continue
			}
			if bestStableCmdlineVer == "" || compareVersions(rev, bestStableCmdlineVer) > 0 {
				bestStableCmdlineVer = rev
				bestStableCmdlineURL = winURL
			}
		case pkg.Path == "platform-tools":
			if res.PlatformToolsVersion == "" || compareVersions(rev, res.PlatformToolsVersion) > 0 {
				res.PlatformToolsVersion = rev
				res.PlatformToolsWinURL = winURL
			}
		}
	}
	if res.CmdlineToolsVersion == "" && bestStableCmdlineVer != "" {
		res.CmdlineToolsVersion = bestStableCmdlineVer
		res.CmdlineToolsWinURL = bestStableCmdlineURL
	}
	return res, nil
}

func fetchAndroidSDKReleaseInfo(ctx context.Context, baseClient *http.Client, repoURL string) (androidSDKReleaseInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, repoURL, nil)
	if err != nil {
		return androidSDKReleaseInfo{}, err
	}
	req.Header.Set("User-Agent", "wdev-win")
	resp, err := baseClient.Do(req)
	if err != nil {
		return androidSDKReleaseInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return androidSDKReleaseInfo{}, fmt.Errorf("HTTP %d dari %s", resp.StatusCode, repoURL)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return androidSDKReleaseInfo{}, err
	}
	return parseAndroidSDKRepoXML(raw, repoURL)
}

func readAndroidSourceProperty(propsPath, key string) string {
	data, err := os.ReadFile(propsPath)
	if err != nil {
		return ""
	}
	prefix := key + "="
	for _, rawLine := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func inferAndroidSDKRootFromBin(sdkMgrBin, adbBin string) string {
	if sdkMgrBin != "" {
		binDir := filepath.Dir(sdkMgrBin)
		verDir := filepath.Dir(binDir)
		cmdlineDir := filepath.Dir(verDir)
		if strings.EqualFold(filepath.Base(cmdlineDir), "cmdline-tools") {
			return filepath.Dir(cmdlineDir)
		}
	}
	if adbBin != "" {
		ptDir := filepath.Dir(adbBin)
		if strings.EqualFold(filepath.Base(ptDir), "platform-tools") {
			return filepath.Dir(ptDir)
		}
	}
	return ""
}

func scanAndroidPlatforms(sdkDir string) []string {
	entries, err := os.ReadDir(filepath.Join(sdkDir, "platforms"))
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, ent := range entries {
		if !ent.IsDir() || !strings.HasPrefix(ent.Name(), "android-") {
			continue
		}
		api := strings.TrimSpace(strings.TrimPrefix(ent.Name(), "android-"))
		if api == "" || strings.HasPrefix(api, ".") || seen[api] {
			continue
		}
		seen[api] = true
		out = append(out, api)
	}
	sort.Slice(out, func(i, j int) bool {
		return compareVersions(out[i], out[j]) < 0
	})
	return out
}

func scanAndroidBuildTools(sdkDir string) []string {
	entries, err := os.ReadDir(filepath.Join(sdkDir, "build-tools"))
	if err != nil {
		return nil
	}
	var out []string
	for _, ent := range entries {
		if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		out = append(out, ent.Name())
	}
	sort.Slice(out, func(i, j int) bool {
		return compareVersions(out[i], out[j]) < 0
	})
	return out
}

func matchingAndroidBuildTools(sdkDir, api string) string {
	major := strings.Split(strings.TrimSpace(api), ".")[0]
	if major == "" {
		return ""
	}
	versions := scanAndroidBuildTools(sdkDir)
	var matched string
	for _, v := range versions {
		if v == api || v == major || strings.HasPrefix(v, major+".") {
			matched = v
		}
	}
	return matched
}

var androidSDKAPIVerRe = regexp.MustCompile(`^(?:3\d|4\d|29)(?:\.\d+)?$`)

func normalizeAndroidSDKAPIVersion(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	lower := strings.ToLower(v)
	lower = strings.TrimPrefix(lower, "android-")
	lower = strings.TrimPrefix(lower, "api-")
	lower = strings.TrimPrefix(lower, "api ")
	lower = strings.TrimPrefix(lower, "v")
	lower = strings.TrimSpace(lower)

	if strings.HasSuffix(lower, ".0.0") {
		cand := strings.TrimSuffix(lower, ".0.0")
		if androidSDKAPIVerRe.MatchString(cand) {
			return cand, nil
		}
	}
	if strings.HasSuffix(lower, ".0") {
		base := strings.TrimSuffix(lower, ".0")
		if androidSDKAPIVerRe.MatchString(base) && compareVersions(base, "36") <= 0 {
			return base, nil
		}
	}
	if !androidSDKAPIVerRe.MatchString(lower) {
		return "", fmt.Errorf("versi Android SDK API tidak valid: %q (contoh: 34, 35, 36)", raw)
	}
	return lower, nil
}

func (e *Engine) androidSDKStatePath() string {
	if e != nil && e.cfg != nil && strings.TrimSpace(e.cfg.WdevEtc) != "" {
		return filepath.Join(e.cfg.WdevEtc, "sdkmanager-active")
	}
	return filepath.Join(e.paths.BaseDir, "etc", "sdkmanager-active")
}

func (e *Engine) writeAndroidSDKActiveState(api string) {
	if api == "" {
		return
	}
	p := e.androidSDKStatePath()
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return
	}
	_ = os.WriteFile(p, []byte(api+"\n"), 0644)
}

func (e *Engine) activeAndroidSDKAPI(sdkDir string) string {
	installed := scanAndroidPlatforms(sdkDir)
	if len(installed) == 0 {
		return ""
	}
	if data, err := os.ReadFile(e.androidSDKStatePath()); err == nil {
		if norm, err := normalizeAndroidSDKAPIVersion(string(data)); err == nil {
			for _, v := range installed {
				if v == norm {
					return norm
				}
			}
		}
	}
	return installed[len(installed)-1]
}

func (e *Engine) probeAndroidSDKStatus() (installed bool, installedVer, extraInfo, cmdlineVer string) {
	sdkDir := filepath.Join(e.paths.ToolsDir, "android-sdk")
	sdkMgrBin := e.paths.FindTool("sdkmanager")
	if sdkMgrBin == "" {
		if matches, _ := filepath.Glob(filepath.Join(sdkDir, "cmdline-tools", "*", "bin", "sdkmanager.bat")); len(matches) > 0 {
			sort.Strings(matches)
			sdkMgrBin = matches[len(matches)-1]
		}
	}
	adbBin := e.paths.FindTool("adb")
	if sdkMgrBin == "" && adbBin == "" {
		return false, "", "", ""
	}

	effectiveSDKDir := sdkDir
	if !dirExists(filepath.Join(sdkDir, "cmdline-tools")) && !dirExists(filepath.Join(sdkDir, "platform-tools")) {
		if inferred := inferAndroidSDKRootFromBin(sdkMgrBin, adbBin); inferred != "" {
			effectiveSDKDir = inferred
		}
	}

	if sdkMgrBin != "" {
		cmdlineVer = readAndroidSourceProperty(filepath.Join(filepath.Dir(filepath.Dir(sdkMgrBin)), "source.properties"), "Pkg.Revision")
		if cmdlineVer == "" {
			cmdlineVer = readAndroidSourceProperty(filepath.Join(effectiveSDKDir, "cmdline-tools", "latest", "source.properties"), "Pkg.Revision")
		}
	}

	platformToolsVer := ""
	if adbBin != "" {
		platformToolsVer = readAndroidSourceProperty(filepath.Join(filepath.Dir(adbBin), "source.properties"), "Pkg.Revision")
		if platformToolsVer == "" {
			if out, err := e.runCanonicalCmd(adbBin, "--version"); err == nil || out != "" {
				if m := adbVersionLineRe.FindStringSubmatch(out); len(m) >= 2 {
					platformToolsVer = m[1]
				} else {
					platformToolsVer = extractVersionNumber(out)
				}
			}
		}
	}

	platforms := scanAndroidPlatforms(effectiveSDKDir)
	buildTools := scanAndroidBuildTools(effectiveSDKDir)
	activeAPI := e.activeAndroidSDKAPI(effectiveSDKDir)

	switch {
	case cmdlineVer != "" && activeAPI != "":
		installedVer = cmdlineVer + " (API " + activeAPI + ")"
	case cmdlineVer != "":
		installedVer = cmdlineVer
	case platformToolsVer != "" && activeAPI != "":
		installedVer = platformToolsVer + " (API " + activeAPI + ")"
	case platformToolsVer != "":
		installedVer = platformToolsVer
	case activeAPI != "":
		installedVer = "API " + activeAPI
	default:
		installedVer = "Terpasang"
	}

	var details []string
	if adbBin == "" && len(platforms) == 0 {
		details = append(details, "adb & SDK API belum terpasang")
	} else {
		if adbBin == "" {
			details = append(details, "adb (platform-tools) belum terpasang")
		} else if platformToolsVer != "" {
			details = append(details, "adb "+platformToolsVer)
		} else {
			details = append(details, "adb tersedia")
		}
		if len(platforms) > 0 {
			details = append(details, "SDK API: "+strings.Join(platforms, ", "))
		} else if len(buildTools) > 0 {
			details = append(details, "build-tools "+buildTools[len(buildTools)-1])
		} else {
			details = append(details, "SDK API belum terpasang")
		}
	}
	if sdkMgrBin == "" {
		details = append(details, "cmdline-tools belum terpasang")
	}
	if (sdkMgrBin != "" && !e.paths.isCanonicalWdevPath(sdkMgrBin)) ||
		(adbBin != "" && !e.paths.isCanonicalWdevPath(adbBin)) {
		details = append(details, "eksternal")
	}
	return true, installedVer, strings.Join(details, " • "), cmdlineVer
}

func locateExtractedSubdir(root, relFile string, preferredDirs ...string) string {
	for _, sub := range preferredDirs {
		cand := root
		if sub != "" {
			cand = filepath.Join(root, sub)
		}
		if fileExists(filepath.Join(cand, relFile)) {
			return cand
		}
	}
	if entries, err := os.ReadDir(root); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			cand := filepath.Join(root, ent.Name())
			if fileExists(filepath.Join(cand, relFile)) {
				return cand
			}
		}
	}
	return ""
}

func buildCmdExeBatchLine(batPath string, args ...string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, `"`+strings.ReplaceAll(batPath, `"`, `""`)+`"`)
	for _, a := range args {
		parts = append(parts, `"`+strings.ReplaceAll(a, `"`, `""`)+`"`)
	}
	return `cmd.exe /c "` + strings.Join(parts, " ") + `"`
}

func scanLinesCRLFOrCR(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	for i, b := range data {
		if b == '\n' || b == '\r' {
			advance := i + 1
			if b == '\r' && i+1 < len(data) && data[i+1] == '\n' {
				advance++
			}
			return advance, data[:i], nil
		}
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func (e *Engine) stopAndroidADB(ctx context.Context, sdkDir string) {
	ptDir := filepath.Join(sdkDir, "platform-tools")
	adbExe := filepath.Join(ptDir, "adb.exe")
	if !fileExists(adbExe) {
		return
	}
	killCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	cmd := exec.CommandContext(killCtx, adbExe, "kill-server")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Run()
	cancel()
	terminateProcessesInDir(ptDir, "adb.exe")
}

func (e *Engine) runAndroidSDKManager(ctx context.Context, cb LogCallback, sdkMgrBat, sdkDir, javaBin, stdinText string, args ...string) error {
	overrides := canonicalProcessEnvMap(e.paths)
	overrides["ANDROID_HOME"] = sdkDir
	overrides["ANDROID_SDK_ROOT"] = sdkDir
	if overrides["JAVA_HOME"] == "" && javaBin != "" {
		binDir := filepath.Dir(javaBin)
		if strings.EqualFold(filepath.Base(binDir), "bin") {
			overrides["JAVA_HOME"] = filepath.Dir(binDir)
		}
	}
	pathVal := mergeProcessPath(e.paths, os.Getenv("PATH"))
	if javaBin != "" {
		jDir := filepath.Dir(javaBin)
		if pathVal == "" {
			pathVal = jDir
		} else {
			pathVal = jDir + ";" + pathVal
		}
	}
	if pathVal != "" {
		overrides["PATH"] = pathVal
	}

	cmd := exec.CommandContext(ctx, "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow: true,
		CmdLine:    buildCmdExeBatchLine(sdkMgrBat, args...),
	}
	cmd.Env = withEnvOverrides(os.Environ(), overrides)
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return err
	}

	var scanWg sync.WaitGroup
	var tail []string
	scanWg.Add(1)
	go func() {
		defer scanWg.Done()
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 4096), 256*1024)
		scanner.Split(scanLinesCRLFOrCR)
		lastProgressAt := time.Time{}
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			if len(tail) >= 20 {
				tail = append(tail[1:], line)
			} else {
				tail = append(tail, line)
			}
			isProgress := strings.HasPrefix(line, "[") && strings.Contains(line, "%") && !strings.Contains(line, "100%")
			if isProgress && time.Since(lastProgressAt) < 2*time.Second {
				continue
			}
			if isProgress {
				lastProgressAt = time.Now()
			}
			cb("  " + line)
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	scanWg.Wait()
	_ = pr.Close()
	if waitErr != nil {
		return fmt.Errorf("%w (%s)", waitErr, strings.Join(tail, " | "))
	}
	return nil
}

func (e *Engine) installAndroidPlatformToolsZip(ctx context.Context, sdkDir, platformToolsURL string) error {
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-adb-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	if err := downloadFile(ctx, platformToolsURL, tmpZip); err != nil {
		return err
	}
	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-adb-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}
	src := locateExtractedSubdir(tmpExt, "adb.exe", "platform-tools", "")
	if src == "" {
		return fmt.Errorf("adb.exe tidak ditemukan dalam arsip %s", platformToolsURL)
	}
	dst := filepath.Join(sdkDir, "platform-tools")
	if err := os.RemoveAll(dst); err != nil {
		return fmt.Errorf("gagal mengganti direktori %s: %w", dst, err)
	}
	return moveDir(src, dst)
}

func (e *Engine) installAndroidSDK(ctx context.Context, cb LogCallback) error {
	return e.installAndroidSDKFromRepo(ctx, cb, defaultAndroidRepoURL)
}

func (e *Engine) installAndroidSDKFromRepo(ctx context.Context, cb LogCallback, repoURL string) error {
	if cb == nil {
		cb = func(string) {}
	}
	cb("==> Mengambil metadata rilis Android SDK Windows...")
	repoURL = strings.TrimSpace(repoURL)
	if repoURL == "" {
		repoURL = defaultAndroidRepoURL
	}
	client := &http.Client{Timeout: 15 * time.Second}
	rel, relErr := fetchAndroidSDKReleaseInfo(ctx, client, repoURL)

	cmdlineURL := rel.CmdlineToolsWinURL
	platformToolsURL := rel.PlatformToolsWinURL
	if repoURL == defaultAndroidRepoURL {
		if cmdlineURL == "" {
			cmdlineURL = defaultAndroidCmdlineToolsWinURL
		}
		if platformToolsURL == "" {
			platformToolsURL = defaultAndroidPlatformToolsWinURL
		}
	} else if cmdlineURL == "" {
		if relErr != nil {
			return relErr
		}
		return fmt.Errorf("paket cmdline-tools Windows tidak ditemukan di %s", repoURL)
	}

	sdkDir := filepath.Join(e.paths.ToolsDir, "android-sdk")
	e.stopAndroidADB(ctx, sdkDir)

	cb("==> Mengunduh Android Command-line Tools Windows...")
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-android-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh " + cmdlineURL)
	if err := downloadFile(ctx, cmdlineURL, tmpZip); err != nil {
		return err
	}
	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-android-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}
	srcCmdline := locateExtractedSubdir(tmpExt, filepath.Join("bin", "sdkmanager.bat"), "cmdline-tools", "")
	if srcCmdline == "" {
		return fmt.Errorf("sdkmanager.bat tidak ditemukan dalam arsip %s", cmdlineURL)
	}
	dstCmdline := filepath.Join(sdkDir, "cmdline-tools", "latest")
	if err := os.RemoveAll(dstCmdline); err != nil {
		return fmt.Errorf("gagal mengganti direktori %s: %w", dstCmdline, err)
	}
	if err := moveDir(srcCmdline, dstCmdline); err != nil {
		return err
	}
	sdkMgrBat := filepath.Join(dstCmdline, "bin", "sdkmanager.bat")
	cb("✓ Android cmdline-tools terpasang di " + dstCmdline)

	javaBin := e.paths.FindTool("java")
	if javaBin == "" && repoURL == defaultAndroidRepoURL {
		cb("==> Java JDK belum terdeteksi; memasang OpenJDK 21 untuk sdkmanager...")
		if jErr := e.installJava(ctx, cb, "21"); jErr != nil {
			cb("  [WARN] Pemasangan OpenJDK 21 belum berhasil (" + jErr.Error() + "); melanjutkan pemasangan platform-tools langsung")
		} else {
			javaBin = e.paths.FindTool("java")
		}
	}

	var sdkMgrErr error
	if javaBin != "" {
		cb("==> Menyetujui lisensi Android SDK & menyiapkan platform-tools...")
		_ = e.runAndroidSDKManager(ctx, cb, sdkMgrBat, sdkDir, javaBin, strings.Repeat("y\r\n", 50), "--sdk_root="+sdkDir, "--licenses")

		if fileExists(filepath.Join(sdkDir, "platform-tools", "adb.exe")) {
			_ = e.runAndroidSDKManager(ctx, cb, sdkMgrBat, sdkDir, javaBin, strings.Repeat("y\r\n", 10), "--sdk_root="+sdkDir, "--update")
		}

		pkgs := []string{"--sdk_root=" + sdkDir, "platform-tools"}
		if !dirExists(filepath.Join(sdkDir, "build-tools", "35.0.0")) {
			pkgs = append(pkgs, "build-tools;35.0.0")
		}
		if !dirExists(filepath.Join(sdkDir, "build-tools", "36.0.0")) {
			pkgs = append(pkgs, "build-tools;36.0.0")
		}
		if !dirExists(filepath.Join(sdkDir, "platforms", "android-35")) {
			pkgs = append(pkgs, "platforms;android-35")
		}
		if !dirExists(filepath.Join(sdkDir, "platforms", "android-36")) {
			pkgs = append(pkgs, "platforms;android-36")
		}
		cb("  Menjalankan sdkmanager: " + strings.Join(pkgs[1:], ", "))
		if err := e.runAndroidSDKManager(ctx, cb, sdkMgrBat, sdkDir, javaBin, strings.Repeat("y\r\n", 20), pkgs...); err != nil {
			sdkMgrErr = err
			cb("  [WARN] sdkmanager belum selesai penuh: " + err.Error())
		}
	} else if repoURL == defaultAndroidRepoURL {
		cb("  [WARN] Java JDK tidak tersedia untuk sdkmanager; memasang platform-tools (adb) langsung...")
	}

	if !fileExists(filepath.Join(sdkDir, "platform-tools", "adb.exe")) && platformToolsURL != "" {
		cb("==> Mengunduh Android SDK Platform-Tools (adb)...")
		if ptErr := e.installAndroidPlatformToolsZip(ctx, sdkDir, platformToolsURL); ptErr != nil {
			if sdkMgrErr != nil {
				return fmt.Errorf("gagal memasang platform-tools: %v (sdkmanager: %w)", ptErr, sdkMgrErr)
			}
			return ptErr
		}
		cb("✓ Android SDK platform-tools terpasang di " + filepath.Join(sdkDir, "platform-tools"))
	}

	if !e.skipUserEnvSync {
		ApplyProcessEnv(e.paths)
	}
	e.syncUserEnv()

	if platforms := scanAndroidPlatforms(sdkDir); len(platforms) > 0 {
		if active := e.activeAndroidSDKAPI(sdkDir); active != "" {
			e.writeAndroidSDKActiveState(active)
		}
	}

	if ok, ver, extra, _ := e.probeAndroidSDKStatus(); ok && ver != "" {
		msg := "✓ Android SDK " + ver + " siap di " + sdkDir
		if extra != "" {
			msg += " (" + extra + ")"
		}
		cb(msg)
	} else {
		cb("✓ Android SDK terpasang di " + sdkDir)
	}
	return nil
}

func (e *Engine) installNginx(ctx context.Context, cb LogCallback, ver string) error {
	cb("==> Mengunduh & memasang Nginx Windows...")
	if ver == "" {
		vers := e.fetchLatestVersions(ctx, false)
		ver = vers["nginx"]
	}
	if ver == "" {
		ver = "1.31.10"
	}
	url := fmt.Sprintf("https://nginx.org/download/nginx-%s.zip", ver)
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-nginx-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh " + url)
	if err := downloadFile(ctx, url, tmpZip); err != nil {
		return err
	}
	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-nginx-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}
	_ = e.StopNginx()
	_ = os.RemoveAll(e.paths.NginxDir)
	if err := moveDir(filepath.Join(tmpExt, "nginx-"+ver), e.paths.NginxDir); err != nil {
		return err
	}
	if err := e.EnsureNginxBaseConfig(); err != nil {
		return err
	}
	_ = e.ReloadOrStartNginx()
	e.syncUserEnv()
	cb("✓ Nginx " + ver + " berhasil dipasang di " + e.paths.NginxDir)
	return nil
}

func (e *Engine) installMkcert(ctx context.Context, cb LogCallback) error {
	cb("==> Mengunduh & memasang mkcert.exe...")
	const mkcertVer = "1.4.4"
	arch := "amd64"
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	url := fmt.Sprintf("https://github.com/FiloSottile/mkcert/releases/download/v%s/mkcert-v%s-windows-%s.exe", mkcertVer, mkcertVer, arch)
	dst := filepath.Join(e.paths.BinDir, "mkcert.exe")
	cb("  Mengunduh " + url)
	if err := downloadFile(ctx, url, dst); err != nil {
		return err
	}
	cb("  ✓ mkcert.exe terpasang di " + dst)

	rootCA := filepath.Join(e.paths.CARootDir, "rootCA.pem")
	envOverrides := withEnvOverrides(os.Environ(), map[string]string{"CAROOT": e.paths.CARootDir})

	// Ensure rootCA.pem exists without invoking blocking Windows GUI trust prompts first.
	if !fileExists(rootCA) {
		tmpCrt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-ca-init-%d.pem", time.Now().UnixNano()))
		tmpKey := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-ca-init-key-%d.pem", time.Now().UnixNano()))
		defer os.Remove(tmpCrt)
		defer os.Remove(tmpKey)
		initCtx, initCancel := context.WithTimeout(ctx, 15*time.Second)
		cmd := exec.CommandContext(initCtx, dst, "-cert-file", tmpCrt, "-key-file", tmpKey, "localhost")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		cmd.Env = envOverrides
		_, _ = cmd.CombinedOutput()
		initCancel()
	}

	trusted := isRootCATrustedInWindows(ctx, rootCA)
	if !trusted && config.IsRoot() && fileExists(rootCA) {
		// Administrator can install directly to LocalMachine\Root silently without any GUI Security Warning popup.
		addCtx, addCancel := context.WithTimeout(ctx, 15*time.Second)
		cmd := exec.CommandContext(addCtx, "certutil.exe", "-addstore", "-f", "Root", rootCA)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		out, err := cmd.CombinedOutput()
		addCancel()
		if err == nil {
			trusted = true
		} else {
			cb("  [i] certutil -addstore belum selesai: " + strings.TrimSpace(string(out)))
		}
	}

	if trusted {
		cb("✓ Root CA lokal mkcert terpercaya di Windows Certificate Store")
	} else {
		cb("  Memasang Root CA ke Windows Certificate Store (klik Yes bila dialog keamanan muncul)...")
		caCtx, caCancel := context.WithTimeout(ctx, 20*time.Second)
		cmd := exec.CommandContext(caCtx, dst, "-install")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		cmd.Env = envOverrides
		out, err := cmd.CombinedOutput()
		caCancel()
		if err != nil {
			cb("[WARN] mkcert -install belum selesai/timeout (tetap dapat memakai Pure-Go SSL): " + strings.TrimSpace(string(out)))
		} else {
			cb("✓ Root CA lokal mkcert berhasil dipasang di Windows Certificate Store")
		}
	}

	ApplyProcessEnv(e.paths)
	e.syncUserEnv()
	return nil
}

func certPEMSHA1Thumbprint(pemPath string) string {
	raw, err := os.ReadFile(pemPath)
	if err != nil {
		return ""
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return ""
	}
	sum := sha1.Sum(block.Bytes)
	return hex.EncodeToString(sum[:])
}

func isRootCATrustedInWindows(ctx context.Context, rootCAPath string) bool {
	thumb := certPEMSHA1Thumbprint(rootCAPath)
	if thumb == "" {
		return false
	}
	for _, args := range [][]string{
		{"-user", "-verifystore", "Root", thumb},
		{"-verifystore", "Root", thumb},
	} {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		cmd := exec.CommandContext(checkCtx, "certutil.exe", args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		err := cmd.Run()
		cancel()
		if err == nil {
			return true
		}
	}
	return false
}

func (e *Engine) installCloudflared(ctx context.Context, cb LogCallback) error {
	cb("==> Mengunduh & memasang cloudflared.exe...")
	arch := "amd64"
	if runtime.GOARCH == "386" {
		arch = "386"
	}
	url := fmt.Sprintf("https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-windows-%s.exe", arch)
	dst := filepath.Join(e.paths.BinDir, "cloudflared.exe")
	if err := downloadFile(ctx, url, dst); err != nil {
		return err
	}
	e.syncUserEnv()
	cb("✓ cloudflared.exe berhasil dipasang di " + dst)
	return nil
}

func (e *Engine) installPostgres(ctx context.Context, cb LogCallback, ver string) error {
	cb("==> Mengunduh & memasang PostgreSQL Portable...")
	if ver == "" {
		ver = "17.4-1"
	}
	major := strings.Split(ver, ".")[0]
	if !strings.Contains(ver, "-") {
		// Map major version to known stable EDB binaries zip tag
		known := map[string]string{
			"17": "17.4-1",
			"16": "16.8-1",
			"15": "15.12-1",
			"14": "14.17-1",
		}
		if full, ok := known[major]; ok {
			ver = full
		} else {
			ver = major + ".0-1"
		}
	}
	url := fmt.Sprintf("https://get.enterprisedb.com/postgresql/postgresql-%s-windows-x64-binaries.zip", ver)
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-pg-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh " + url)
	if err := downloadFile(ctx, url, tmpZip); err != nil {
		return err
	}
	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-pg-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}

	dst := filepath.Join(e.paths.ToolsDir, "postgres", major)
	_ = os.RemoveAll(dst)
	if err := moveDir(filepath.Join(tmpExt, "pgsql"), dst); err != nil {
		return err
	}

	if err := e.EnsurePostgresClusterInitialized(major); err != nil {
		return err
	}
	if err := CreateJunction(filepath.Join(e.paths.ToolsDir, "postgres", "current"), dst); err != nil {
		return err
	}
	_ = e.StartPostgres(major)
	e.syncUserEnv()
	cb("✓ PostgreSQL " + major + " berhasil dipasang & diinisialisasi")
	return nil
}

func (e *Engine) installRedis(ctx context.Context, cb LogCallback) error {
	cb("==> Mengunduh & memasang Redis Windows...")
	vers := e.fetchLatestVersions(ctx, false)
	ver := strings.TrimPrefix(strings.TrimSpace(vers["redis"]), "v")
	if ver == "" {
		ver = "8.12.0"
	}
	folderName := fmt.Sprintf("Redis-%s-Windows-x64-msys2", ver)
	url := fmt.Sprintf("https://github.com/redis-windows/redis-windows/releases/download/%s/%s.zip", ver, folderName)
	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-redis-%d.zip", time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	cb("  Mengunduh " + url)
	if err := downloadFile(ctx, url, tmpZip); err != nil {
		return err
	}

	tmpExt := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-redis-ext-%d", time.Now().UnixNano()))
	defer os.RemoveAll(tmpExt)
	if err := extractZip(tmpZip, tmpExt); err != nil {
		return err
	}

	srcDir := filepath.Join(tmpExt, folderName)
	if !fileExists(filepath.Join(srcDir, "redis-server.exe")) {
		if entries, err := os.ReadDir(tmpExt); err == nil {
			for _, ent := range entries {
				if ent.IsDir() && fileExists(filepath.Join(tmpExt, ent.Name(), "redis-server.exe")) {
					srcDir = filepath.Join(tmpExt, ent.Name())
					break
				}
			}
		}
	}
	if !fileExists(filepath.Join(srcDir, "redis-server.exe")) {
		srcDir = tmpExt
	}

	dst := filepath.Join(e.paths.ToolsDir, "redis")
	_ = e.StopRedis()
	_ = os.RemoveAll(dst)
	if err := moveDir(srcDir, dst); err != nil {
		return err
	}
	_ = e.EnsureRedisConf()
	_ = e.StartRedis()
	e.syncUserEnv()
	cb("✓ Redis " + ver + " berhasil dipasang di " + dst)
	return nil
}

func fetchJSONURL(ctx context.Context, url string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "wdev-win")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d dari %s", resp.StatusCode, url)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(dst)
}

func downloadFile(ctx context.Context, url, dstPath string) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0755); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "wdev-win")
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("gagal unduh %s (HTTP %d)", url, resp.StatusCode)
	}

	tmp := dstPath + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return closeErr
	}
	return os.Rename(tmp, dstPath)
}

func extractZip(zipPath, dstDir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()

	cleanDst := filepath.Clean(dstDir)
	if err := os.MkdirAll(cleanDst, 0755); err != nil {
		return err
	}

	for _, f := range r.File {
		target := filepath.Join(cleanDst, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(filepath.Clean(target)+string(filepath.Separator), cleanDst+string(filepath.Separator)) && filepath.Clean(target) != cleanDst {
			return fmt.Errorf("entri zip tidak aman: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		_ = out.Close()
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
	}
	return nil
}

func moveDir(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	// Fallback cross-volume copy
	if err := copyDirRecursive(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

func copyDirRecursive(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		_ = out.Close()
		return copyErr
	})
}

var (
	nginxWinZipRe = regexp.MustCompile(`nginx-(\d+\.\d+\.\d+)\.zip`)
	nasmDirVerRe  = regexp.MustCompile(`href=["'](?:/pub/nasm/releasebuilds/)?(\d+\.\d+(?:\.\d+)*)/?["']`)
)

func fetchLatestNasmVersion(ctx context.Context, baseClient *http.Client, releaseBuildsBaseURL string) string {
	url := strings.TrimRight(strings.TrimSpace(releaseBuildsBaseURL), "/") + "/"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "wdev-win")
	resp, err := baseClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return ""
	}
	return parseLatestNasmVersionFromHTML(string(raw))
}

func parseLatestNasmVersionFromHTML(html string) string {
	matches := nasmDirVerRe.FindAllStringSubmatch(html, -1)
	best := ""
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		if best == "" || compareVersions(m[1], best) > 0 {
			best = m[1]
		}
	}
	return best
}

func fetchNginxLatestWindows(ctx context.Context, baseClient *http.Client) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://nginx.org/en/download.html", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "wdev-win")
	resp, err := baseClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return ""
	}
	return parseLatestNginxWindowsFromHTML(string(raw))
}

func parseLatestNginxWindowsFromHTML(html string) string {
	matches := nginxWinZipRe.FindAllStringSubmatch(html, -1)
	best := ""
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		if best == "" || compareVersions(m[1], best) > 0 {
			best = m[1]
		}
	}
	return best
}

func fetchGitHubLatestTagRedirect(ctx context.Context, baseClient *http.Client, repo string) string {
	return fetchLatestTagRedirectURL(ctx, baseClient, "https://github.com/"+repo+"/releases/latest")
}

func fetchLatestTagRedirectURL(ctx context.Context, baseClient *http.Client, latestURL string) string {
	client := &http.Client{
		Timeout: baseClient.Timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, latestURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "wdev-win")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	loc := resp.Header.Get("Location")
	if idx := strings.LastIndex(loc, "/tag/"); idx >= 0 {
		return strings.TrimSpace(loc[idx+len("/tag/"):])
	}
	return ""
}

func resMuSet(mu *sync.Mutex, m map[string]string, k, v string) {
	if v == "" {
		return
	}
	mu.Lock()
	if _, exists := m[k]; !exists {
		m[k] = v
	}
	mu.Unlock()
}

func resolveLatestForInstalled(latest map[string]string, prefix, installedVer string, majorMinor bool) string {
	if latest == nil {
		return ""
	}
	if strings.TrimSpace(installedVer) != "" {
		var branchKey string
		if majorMinor {
			branchKey = majorMinorOrNone(installedVer)
		} else {
			branchKey = majorPartOrNone(installedVer)
		}
		if branchKey != "" && branchKey != "None" {
			if branchLatest, ok := latest[prefix+":"+branchKey]; ok && branchLatest != "" {
				return branchLatest
			}
		}
	}
	return latest[prefix]
}

func sortVersionsDesc(vers []string) {
	sort.Slice(vers, func(i, j int) bool {
		return compareVersions(vers[i], vers[j]) > 0
	})
}
