//go:build windows

package windev

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
	"wdev/internal/config"
	"wdev/internal/runner"
	"wdev/internal/site"
	"wdev/internal/store"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func toLongPath(p string) string {
	p16, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return p
	}
	buf := make([]uint16, 1024)
	n, err := windows.GetLongPathName(p16, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) >= len(buf) {
		return p
	}
	return windows.UTF16ToString(buf[:n])
}

func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	tmp := toLongPath(t.TempDir())
	t.Setenv("WDEV_WIN_ROOT", tmp)
	t.Setenv("WDEV_ETC", filepath.Join(tmp, "etc"))
	t.Setenv("WDEV_DB", filepath.Join(tmp, "etc", "wdev.db"))
	t.Setenv("WDEV_WWW_ROOT", filepath.Join(tmp, "www"))

	cfg := config.Load()
	st, err := store.New(cfg.DBPath)
	if err != nil {
		t.Fatalf("store.New failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	run := runner.New(st)
	eng := NewEngine(cfg, st, run)
	eng.skipUserEnvSync = true
	t.Cleanup(func() { eng.Close() })
	return eng
}

func TestJunctionCreateAndSwitch(t *testing.T) {
	tmp := t.TempDir()
	v1 := filepath.Join(tmp, "php", "8.3")
	v2 := filepath.Join(tmp, "php", "8.4")
	link := filepath.Join(tmp, "php", "current")
	if err := os.MkdirAll(v1, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(v2, 0755); err != nil {
		t.Fatal(err)
	}

	if err := CreateJunction(link, v1); err != nil {
		t.Fatalf("CreateJunction v1 failed: %v", err)
	}
	if got := filepath.Base(ReadJunctionTarget(link)); got != "8.3" {
		t.Fatalf("expected junction target 8.3, got %q", got)
	}

	if err := CreateJunction(link, v2); err != nil {
		t.Fatalf("CreateJunction v2 failed: %v", err)
	}
	if got := filepath.Base(ReadJunctionTarget(link)); got != "8.4" {
		t.Fatalf("expected junction target 8.4, got %q", got)
	}
}

func TestGenerateLocalSSLPureGoFallback(t *testing.T) {
	eng := newTestEngine(t)
	if err := eng.GenerateLocalSSL("myapp.localhost", "api.myapp.localhost"); err != nil {
		t.Fatalf("GenerateLocalSSL failed: %v", err)
	}
	certPath := filepath.Join(eng.paths.CertsDir, "myapp.localhost.pem")
	keyPath := filepath.Join(eng.paths.CertsDir, "myapp.localhost-key.pem")
	data, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatalf("missing cert file: %v", err)
	}
	if !fileExists(keyPath) {
		t.Fatalf("missing key file")
	}
	exp, err := site.ParseCertificateExpiry(data)
	if err != nil {
		t.Fatalf("ParseCertificateExpiry failed: %v", err)
	}
	if exp.IsZero() {
		t.Fatalf("expected valid expiry timestamp")
	}
}

func TestCreateAndDeleteLocalVHost(t *testing.T) {
	eng := newTestEngine(t)
	err := eng.CreateSite(CreateSiteOptions{
		Domain:     "demo.localhost",
		Framework:  "laravel",
		PHPVersion: "8.4",
		SSLEnabled: true,
		SkipHosts:  true,
	})
	if err != nil {
		t.Fatalf("CreateSite failed: %v", err)
	}

	confPath := filepath.Join(eng.paths.NginxSitesEnable, "demo.localhost.conf")
	raw, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatalf("expected vhost conf at %s: %v", confPath, err)
	}
	confStr := string(raw)
	if !strings.Contains(confStr, "fastcgi_pass 127.0.0.1:9084;") {
		t.Fatalf("expected TCP fastcgi_pass for PHP 8.4, got:\n%s", confStr)
	}
	if strings.Contains(confStr, `C:\`) || strings.Contains(confStr, `\certs\`) {
		t.Fatalf("expected forward-slash paths in Nginx config, got:\n%s", confStr)
	}

	sites, err := eng.ListSites()
	if err != nil || len(sites) != 1 || sites[0].Domain != "demo.localhost" || !sites[0].SSLEnabled {
		t.Fatalf("unexpected ListSites result: %+v, err=%v", sites, err)
	}

	if err := eng.DeleteSite("demo.localhost"); err != nil {
		t.Fatalf("DeleteSite failed: %v", err)
	}
	if fileExists(confPath) {
		t.Fatalf("expected vhost conf deleted")
	}
}

func TestServerEndpointsSmoke(t *testing.T) {
	eng := newTestEngine(t)
	srv := NewServer(eng)

	endpoints := []string{
		"/api/status",
		"/api/auth/me",
		"/api/mode",
		"/api/sites",
		"/api/switchers",
		"/api/setup/components",
		"/api/cloudflare/status",
		"/api/env",
	}
	for _, ep := range endpoints {
		req := httptest.NewRequest(http.MethodGet, ep, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", ep, rec.Code, rec.Body.String())
		}
	}

	// Verify /api/status advertises edition=win-dev
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	var st SystemStats
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("unmarshal /api/status: %v", err)
	}
	if st.Edition != "win-dev" || st.OSPlatform != "windows" {
		t.Fatalf("unexpected platform identity: %+v", st)
	}
}

func TestLoadTrayIcon(t *testing.T) {
	h := loadTrayIcon()
	if h == 0 {
		t.Fatalf("expected non-zero HICON from embedded favicon or fallback")
	}
	_, _, _ = procDestroyIcon.Call(uintptr(h))
}

func TestTrayRunAndClose(t *testing.T) {
	shellClass, _ := syscall.UTF16PtrFromString("Shell_TrayWnd")
	trayWnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(shellClass)), 0)
	if trayWnd == 0 {
		t.Skip("Shell_TrayWnd tidak tersedia di desktop terisolasi/headless saat ini")
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunTray("wdev-win test tray", func() {}, func() {})
	}()
	deadline := make(chan struct{})
	go func() {
		defer close(deadline)
		for i := 0; i < 100; i++ {
			activeTrayMu.Lock()
			ready := activeTray != nil && activeTray.ready && activeTray.hwnd != 0
			activeTrayMu.Unlock()
			if ready {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		CloseActiveTray()
	}()
	<-deadline
	if err := <-errCh; err != nil {
		t.Fatalf("RunTray failed: %v", err)
	}
}

func TestSingleInstanceMutex(t *testing.T) {
	name := fmt.Sprintf(`Local\WdevWinTestSingleInstance_%d`, os.Getpid())
	h1, primary1, err1 := acquireNamedMutex(name)
	if err1 != nil || !primary1 || h1 == 0 {
		t.Fatalf("expected primary mutex acquisition, got h=%v primary=%v err=%v", h1, primary1, err1)
	}
	defer ReleaseSingleInstanceMutex(h1)

	h2, primary2, err2 := acquireNamedMutex(name)
	if err2 != nil || primary2 || h2 != 0 {
		t.Fatalf("expected secondary mutex to report primary=false, got h=%v primary=%v err=%v", h2, primary2, err2)
	}
}

func TestGetSwitchersDefaultsAndMultiVersionSwitching(t *testing.T) {
	eng := newTestEngine(t)

	sw := eng.GetSwitchers()
	for _, key := range []string{"go", "node", "php", "python", "pg", "java"} {
		info, ok := sw[key]
		if !ok {
			t.Fatalf("missing switcher key %q in GetSwitchers()", key)
		}
		if info.ActiveVersion != "None" {
			t.Fatalf("expected %s ActiveVersion=None when empty, got %q", key, info.ActiveVersion)
		}
		if len(info.AvailableVersions) == 0 {
			t.Fatalf("expected %s AvailableVersions to be pre-populated, got empty", key)
		}
	}

	services := eng.collectServiceStatuses()
	svcMap := make(map[string]ServiceStatus, len(services))
	for _, svc := range services {
		svcMap[svc.Name] = svc
	}
	if phpSvc := svcMap["php-fpm"]; phpSvc.DefaultVersion != "8.4" || len(phpSvc.AvailableVersions) < 4 {
		t.Fatalf("unexpected windev php-fpm service version metadata: %+v", phpSvc)
	}
	if pgSvc := svcMap["postgresql"]; pgSvc.DefaultVersion != "17" || len(pgSvc.AvailableVersions) < 4 {
		t.Fatalf("unexpected windev postgresql service version metadata: %+v", pgSvc)
	}

	// Simulate two local Go versions and verify junction switching + prefix matching
	go123 := filepath.Join(eng.paths.ToolsDir, "go", "1.23.6", "bin")
	go124 := filepath.Join(eng.paths.ToolsDir, "go", "1.24.2", "bin")
	for _, dir := range []string{go123, go124} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "go.exe"), []byte("stub"), 0644); err != nil {
			t.Fatalf("write go.exe: %v", err)
		}
	}

	if err := eng.switchJunctionTool(func(string) {}, "go", "1.23"); err != nil {
		t.Fatalf("switchJunctionTool go 1.23 failed: %v", err)
	}
	if got := eng.ActiveGoVersion(); got != "1.23.6" {
		t.Fatalf("expected ActiveGoVersion=1.23.6, got %q", got)
	}
	if found := eng.paths.FindTool("go"); !strings.Contains(strings.ToLower(found), filepath.Join("go", "current", "bin", "go.exe")) {
		t.Fatalf("expected FindTool(go) via go/current/bin, got %q", found)
	}

	swAfter := eng.GetSwitchers()
	if swAfter["go"].ActiveVersion != "1.23.6" || swAfter["go"].ActiveMajor != "1.23" {
		t.Fatalf("unexpected go switcher state after switch: %+v", swAfter["go"])
	}

	// Simulate two local Python versions and verify junction switching, Scripts lookup, and prefix matching
	py312 := filepath.Join(eng.paths.ToolsDir, "python", "3.12.10")
	py313 := filepath.Join(eng.paths.ToolsDir, "python", "3.13.17")
	for _, dir := range []string{py312, py313} {
		scriptsDir := filepath.Join(dir, "Scripts")
		if err := os.MkdirAll(scriptsDir, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", scriptsDir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "python.exe"), []byte("stub"), 0644); err != nil {
			t.Fatalf("write python.exe: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "python3.exe"), []byte("stub"), 0644); err != nil {
			t.Fatalf("write python3.exe: %v", err)
		}
		if err := os.WriteFile(filepath.Join(scriptsDir, "pip.exe"), []byte("stub"), 0644); err != nil {
			t.Fatalf("write pip.exe: %v", err)
		}
	}

	if err := eng.switchJunctionTool(func(string) {}, "python", "3.13"); err != nil {
		t.Fatalf("switchJunctionTool python 3.13 failed: %v", err)
	}
	if got := eng.ActivePythonVersion(); got != "3.13.17" {
		t.Fatalf("expected ActivePythonVersion=3.13.17, got %q", got)
	}
	if found := eng.paths.FindTool("python"); !strings.Contains(strings.ToLower(found), filepath.Join("python", "current", "python.exe")) {
		t.Fatalf("expected FindTool(python) via python/current, got %q", found)
	}
	if found := eng.paths.FindTool("pip"); !strings.Contains(strings.ToLower(found), filepath.Join("python", "current", "scripts", "pip.exe")) {
		t.Fatalf("expected FindTool(pip) via python/current/Scripts, got %q", found)
	}

	swPy := eng.GetSwitchers()
	if swPy["python"].ActiveVersion != "3.13.17" || swPy["python"].ActiveMajor != "3.13" {
		t.Fatalf("unexpected python switcher state after switch: %+v", swPy["python"])
	}
	if len(swPy["python"].InstalledVersions) != 2 || swPy["python"].InstalledVersions[0] != "3.13.17" || swPy["python"].InstalledVersions[1] != "3.12.10" {
		t.Fatalf("unexpected python InstalledVersions: %+v", swPy["python"].InstalledVersions)
	}

	// Switch back to 3.12 via SwitchRuntime (should use local junction without downloading)
	if err := eng.SwitchRuntime(t.Context(), nil, "python", "3.12"); err != nil {
		t.Fatalf("SwitchRuntime python 3.12 failed: %v", err)
	}
	if got := eng.ActivePythonVersion(); got != "3.12.10" {
		t.Fatalf("expected ActivePythonVersion=3.12.10 after SwitchRuntime, got %q", got)
	}
}

func TestStoreConcurrentTaskAndSiteAccessNoIOError(t *testing.T) {
	eng := newTestEngine(t)
	errCh := make(chan error, 32)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 15; i++ {
			id, err := eng.store.CreateTask("switch test")
			if err != nil {
				errCh <- err
				return
			}
			if err := eng.store.FinishTask(id, "success", "ok"); err != nil {
				errCh <- err
				return
			}
		}
	}()
	for i := 0; i < 15; i++ {
		if _, err := eng.store.ListRecentTasks(10); err != nil {
			t.Fatalf("ListRecentTasks failed: %v", err)
		}
		if _, err := eng.store.ListSites(); err != nil {
			t.Fatalf("ListSites failed: %v", err)
		}
	}
	<-done
	select {
	case err := <-errCh:
		t.Fatalf("concurrent Store write failed: %v", err)
	default:
	}
}

func TestResolveLatestForInstalledBranch(t *testing.T) {
	latest := map[string]string{
		"node":        "26.13.1",
		"node:24":     "24.22.3",
		"node:22":     "22.23.5",
		"go":          "1.27.4",
		"go:1.24":     "1.24.13",
		"go:1.23":     "1.23.12",
		"php":         "8.4.28",
		"php:8.3":     "8.3.37",
		"python":      "3.15.2",
		"python:3.13": "3.13.17",
	}

	// Node v24.22.3 installed -> check against v24 branch (no bogus upgrade to 26.13.1)
	nodeLat := resolveLatestForInstalled(latest, "node", "v24.22.3", false)
	if nodeLat != "24.22.3" || hasNewerVersion("v24.22.3", nodeLat) {
		t.Fatalf("unexpected v24 node update check: latest=%q hasUpdate=%v", nodeLat, hasNewerVersion("v24.22.3", nodeLat))
	}
	// Older v24.20.0 -> updates within v24 to 24.22.3
	if !hasNewerVersion("v24.20.0", resolveLatestForInstalled(latest, "node", "v24.20.0", false)) {
		t.Fatalf("expected v24.20.0 to update to 24.22.3")
	}
	// Not installed -> global LTS latest 26.13.1
	if got := resolveLatestForInstalled(latest, "node", "", false); got != "26.13.1" {
		t.Fatalf("expected global node latest 26.13.1 when uninstalled, got %q", got)
	}
	// Go 1.23.10 -> latest in 1.23 branch is 1.23.12 (not 1.27.4)
	if got := resolveLatestForInstalled(latest, "go", "1.23.10", true); got != "1.23.12" {
		t.Fatalf("expected go:1.23 latest 1.23.12, got %q", got)
	}
	// PHP 8.3.30 -> latest in 8.3 branch is 8.3.37 (not 8.4.28)
	if got := resolveLatestForInstalled(latest, "php", "8.3.30", true); got != "8.3.37" {
		t.Fatalf("expected php:8.3 latest 8.3.37, got %q", got)
	}
	// Python 3.13.16 -> latest in 3.13 branch is 3.13.17 (not 3.15.2)
	if got := resolveLatestForInstalled(latest, "python", "3.13.16", true); got != "3.13.17" {
		t.Fatalf("expected python:3.13 latest 3.13.17, got %q", got)
	}
}

func TestPythonNuGetVersionResolution(t *testing.T) {
	versions := []string{
		"3.11.8", "3.11.9",
		"3.12.10",
		"3.13.15", "3.13.17",
		"3.14.9", "3.14.10",
		"3.15.0-rc3", "3.15.2",
		"3.16.0-a2",
	}

	overall, branches := parseNuGetPythonVersions(versions)
	if overall != "3.15.2" {
		t.Fatalf("expected overall latest 3.15.2 (ignoring 3.16.0-a2), got %q", overall)
	}
	if branches["3.13"] != "3.13.17" || branches["3.11"] != "3.11.9" {
		t.Fatalf("unexpected branch map: %+v", branches)
	}

	cases := []struct {
		req  string
		want string
	}{
		{"", "3.15.2"},
		{"3.13", "3.13.17"},
		{"v3.14", "3.14.10"},
		{"python3.11", "3.11.9"},
		{"3.13.15", "3.13.15"},
		{"3.16.0-a2", "3.16.0-a2"},
	}
	for _, tc := range cases {
		got, err := resolvePythonNuGetVersion(versions, tc.req)
		if err != nil {
			t.Fatalf("resolvePythonNuGetVersion(%q) unexpected error: %v", tc.req, err)
		}
		if got != tc.want {
			t.Fatalf("resolvePythonNuGetVersion(%q) = %q, want %q", tc.req, got, tc.want)
		}
	}

	if _, err := resolvePythonNuGetVersion(versions, "3.99"); err == nil {
		t.Fatalf("expected error for unknown Python version 3.99")
	}
}

func TestInstallPythonArchiveCreatesMultiVersionLayoutAndAliases(t *testing.T) {
	eng := newTestEngine(t)

	nupkgPath := filepath.Join(t.TempDir(), "python.3.14.10.nupkg")
	zf, err := os.Create(nupkgPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for name, body := range map[string]string{
		"tools/python.exe":      "stub-python",
		"tools/Scripts/pip.exe": "stub-pip",
		"python.nuspec":         "<package/>",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}

	if err := eng.installPythonArchive(t.Context(), nil, nupkgPath, "3.14.10"); err != nil {
		t.Fatalf("installPythonArchive failed: %v", err)
	}

	pyDir := filepath.Join(eng.paths.ToolsDir, "python", "3.14.10")
	if !fileExists(filepath.Join(pyDir, "python.exe")) {
		t.Fatalf("expected python.exe in %s", pyDir)
	}
	if !fileExists(filepath.Join(pyDir, "python3.exe")) {
		t.Fatalf("expected python3.exe alias copied in %s", pyDir)
	}
	if got := eng.ActivePythonVersion(); got != "3.14.10" {
		t.Fatalf("expected ActivePythonVersion=3.14.10, got %q", got)
	}
	sw := eng.GetSwitchers()["python"]
	if sw.ActiveVersion != "3.14.10" || sw.ActiveMajor != "3.14" {
		t.Fatalf("unexpected python switcher state: %+v", sw)
	}
}

func TestWithEnvOverridesAndRustupEnvIsolation(t *testing.T) {
	eng := newTestEngine(t)
	cargoDir := filepath.Join(eng.paths.ToolsDir, "cargo")
	rustupDir := filepath.Join(eng.paths.ToolsDir, "rustup")
	if err := os.MkdirAll(cargoDir, 0755); err != nil {
		t.Fatalf("mkdir cargo: %v", err)
	}
	if err := os.MkdirAll(rustupDir, 0755); err != nil {
		t.Fatalf("mkdir rustup: %v", err)
	}

	envMap := canonicalProcessEnvMap(eng.paths)
	if envMap["CARGO_HOME"] != cargoDir || envMap["RUSTUP_HOME"] != rustupDir {
		t.Fatalf("expected canonical cargo/rustup env vars, got %+v", envMap)
	}

	merged := withEnvOverrides(
		[]string{`rustup_home=C:\Foreign\.rustup`, `CARGO_HOME=C:\Foreign\.cargo`, `SystemRoot=C:\Windows`},
		map[string]string{"RUSTUP_HOME": rustupDir, "CARGO_HOME": cargoDir},
	)
	joined := strings.Join(merged, "\n")
	if strings.Contains(joined, `C:\Foreign`) {
		t.Fatalf("expected foreign env entries to be replaced case-insensitively, got:\n%s", joined)
	}
	if !strings.Contains(joined, "RUSTUP_HOME="+rustupDir) || !strings.Contains(joined, "CARGO_HOME="+cargoDir) {
		t.Fatalf("expected canonical RUSTUP_HOME and CARGO_HOME in merged env, got:\n%s", joined)
	}
}

func TestParseLatestNginxWindowsFromHTML(t *testing.T) {
	sample := `<a href="/download/nginx-1.30.8.zip">nginx/Windows-1.30.8</a> <a href="/download/nginx-1.31.10.zip">nginx/Windows-1.31.10</a>`
	if got := parseLatestNginxWindowsFromHTML(sample); got != "1.31.10" {
		t.Fatalf("expected 1.31.10, got %q", got)
	}
}

func TestCertPEMSHA1Thumbprint(t *testing.T) {
	eng := newTestEngine(t)
	if err := eng.GenerateLocalSSL("test.localhost"); err != nil {
		t.Fatalf("GenerateLocalSSL failed: %v", err)
	}
	thumb := certPEMSHA1Thumbprint(filepath.Join(eng.paths.CertsDir, "test.localhost.pem"))
	if len(thumb) != 40 {
		t.Fatalf("expected 40-char hex SHA-1 thumbprint, got %q", thumb)
	}
}

func TestStartCoreServicesSafeWhenEmpty(t *testing.T) {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Join(sysRoot, "System32"))
	eng := newTestEngine(t)
	eng.StartCoreServices()
	stats := eng.CollectSystemStats()
	if len(stats.Services) == 0 {
		t.Fatalf("expected non-empty core service list")
	}
}

func TestRedisStartSpecUsesRelativeConfigPath(t *testing.T) {
	eng := newTestEngine(t)
	workDir, confArg := eng.redisStartSpec()
	expectedDir := filepath.Join(eng.paths.DataDir, "redis")
	if workDir != expectedDir || confArg != "redis.windows.conf" {
		t.Fatalf("expected workDir=%q confArg=redis.windows.conf, got workDir=%q confArg=%q", expectedDir, workDir, confArg)
	}
}

func TestServiceConfigEndpointsEnvelope(t *testing.T) {
	eng := newTestEngine(t)
	srv := NewServer(eng)

	for _, ep := range []string{"/api/service-config/nginx", "/api/service-config/redis"} {
		req := httptest.NewRequest(http.MethodGet, ep, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", ep, rec.Code, rec.Body.String())
		}
		var env map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal %s: %v", ep, err)
		}
		if env["status"] != "ok" || env["config"] == nil {
			t.Fatalf("expected wrapped {status:ok, config:...} for %s, got %s", ep, rec.Body.String())
		}
	}

	postReq := httptest.NewRequest(http.MethodPost, "/api/service-config/nginx", strings.NewReader(`{"worker_processes":"2","worker_connections":2048,"client_max_body_size":"128m","keepalive_timeout":75,"gzip":true,"server_tokens":false,"restart":false}`))
	postRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /api/service-config/nginx = %d: %s", postRec.Code, postRec.Body.String())
	}
	var saveEnv struct {
		Status string      `json:"status"`
		Config NginxConfig `json:"config"`
	}
	if err := json.Unmarshal(postRec.Body.Bytes(), &saveEnv); err != nil {
		t.Fatalf("unmarshal saveEnv: %v", err)
	}
	if saveEnv.Status != "saved" || saveEnv.Config.WorkerProcesses != "2" || !saveEnv.Config.Gzip {
		t.Fatalf("unexpected POST /api/service-config/nginx response: %+v", saveEnv)
	}
}

func TestServiceConfigPresetRoundTrip(t *testing.T) {
	eng := newTestEngine(t)
	srv := NewServer(eng)

	// Redis Cache preset round-trip
	rReq := httptest.NewRequest(http.MethodPost, "/api/service-config/redis", strings.NewReader(`{"port":6379,"bind":"127.0.0.1","protected_mode":"no","maxmemory":"256mb","maxmemory_policy":"allkeys-lru","persistence_mode":"none","maxclients":4096,"databases":16,"restart":false}`))
	rRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rRec, rReq)
	if rRec.Code != http.StatusOK {
		t.Fatalf("POST redis = %d: %s", rRec.Code, rRec.Body.String())
	}
	var rEnv struct {
		Status string      `json:"status"`
		Config RedisConfig `json:"config"`
	}
	if err := json.Unmarshal(rRec.Body.Bytes(), &rEnv); err != nil {
		t.Fatalf("unmarshal redis: %v", err)
	}
	if rEnv.Config.MaxMemory != "256mb" || rEnv.Config.MaxMemoryPolicy != "allkeys-lru" || rEnv.Config.PersistenceMode != "none" || rEnv.Config.ProtectedMode != "no" || rEnv.Config.MaxClients != 4096 {
		t.Fatalf("redis preset did not persist all fields: %+v", rEnv.Config)
	}

	// PHP Production preset round-trip
	phpDir := filepath.Join(eng.paths.ToolsDir, "php", "8.4")
	if err := os.MkdirAll(phpDir, 0755); err != nil {
		t.Fatalf("mkdir php: %v", err)
	}
	_ = os.WriteFile(filepath.Join(phpDir, "php.ini"), []byte("[PHP]\nmemory_limit = 128M\n"), 0644)
	pReq := httptest.NewRequest(http.MethodPost, "/api/service-config/php-fpm", strings.NewReader(`{"version":"8.4","timezone":"Asia/Jakarta","memory_limit":"512M","upload_max_filesize":"64M","post_max_size":"64M","max_execution_time":120,"max_input_vars":5000,"display_errors":false,"opcache_enable":true,"opcache_memory_consumption":256,"pm":"dynamic","pm_max_children":20,"pm_start_servers":4,"pm_min_spare_servers":2,"pm_max_spare_servers":6,"pm_max_requests":500,"restart":false}`))
	pRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("POST php-fpm = %d: %s", pRec.Code, pRec.Body.String())
	}
	var pEnv struct {
		Status string    `json:"status"`
		Config PHPConfig `json:"config"`
	}
	if err := json.Unmarshal(pRec.Body.Bytes(), &pEnv); err != nil {
		t.Fatalf("unmarshal php: %v", err)
	}
	if pEnv.Config.MaxInputVars != 5000 || pEnv.Config.OpcacheMemoryConsumption != 256 || pEnv.Config.PM != "dynamic" || pEnv.Config.PMMaxChildren != 20 || pEnv.Config.Timezone != "Asia/Jakarta" {
		t.Fatalf("php preset did not persist all fields: %+v", pEnv.Config)
	}

	// Postgres High preset round-trip
	pgToolsDir := filepath.Join(eng.paths.ToolsDir, "postgres", "16", "bin")
	if err := os.MkdirAll(pgToolsDir, 0755); err != nil {
		t.Fatalf("mkdir pg tools: %v", err)
	}
	pgDir := eng.pgDataDir("16")
	if err := os.MkdirAll(pgDir, 0755); err != nil {
		t.Fatalf("mkdir pg: %v", err)
	}
	_ = os.WriteFile(filepath.Join(pgDir, "PG_VERSION"), []byte("16\n"), 0644)
	_ = os.WriteFile(filepath.Join(pgDir, "postgresql.conf"), []byte("port = 5432\n"), 0644)
	_ = os.WriteFile(filepath.Join(pgDir, "pg_hba.conf"), []byte("host all all 127.0.0.1/32 trust\n"), 0644)
	pgReq := httptest.NewRequest(http.MethodPost, "/api/service-config/postgresql", strings.NewReader(`{"version":"16","port":5432,"listen_addresses":"*","max_connections":300,"shared_buffers":"1GB","effective_cache_size":"4GB","work_mem":"32MB","maintenance_work_mem":"256MB","password_encryption":"scram-sha-256","timezone":"Asia/Jakarta","log_min_duration_statement":1000,"remote_access_mode":"private_vpn","restart":false}`))
	pgRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pgRec, pgReq)
	if pgRec.Code != http.StatusOK {
		t.Fatalf("POST postgresql = %d: %s", pgRec.Code, pgRec.Body.String())
	}
	var pgEnv struct {
		Status string         `json:"status"`
		Config PostgresConfig `json:"config"`
	}
	if err := json.Unmarshal(pgRec.Body.Bytes(), &pgEnv); err != nil {
		t.Fatalf("unmarshal postgresql: %v", err)
	}
	if pgEnv.Config.EffectiveCacheSize != "4GB" || pgEnv.Config.LogMinDurationStatement != 1000 || pgEnv.Config.RemoteAccessMode != "private_vpn" || pgEnv.Config.Timezone != "Asia/Jakarta" {
		t.Fatalf("postgres preset did not persist all fields: %+v", pgEnv.Config)
	}

	// Verify detectServicePreset reflects saved presets instead of hardcoded service names
	if got := eng.detectServicePreset("redis"); got != "Cache LRU (256MB)" {
		t.Fatalf("expected redis preset 'Cache LRU (256MB)', got %q", got)
	}
	if got := eng.detectServicePreset("postgresql"); got != "High Throughput" {
		t.Fatalf("expected postgresql preset 'High Throughput', got %q", got)
	}
	// PHP saved with max_input_vars=5000, display_errors=false -> Custom
	if got := eng.detectServicePreset("php-fpm"); got != "Custom" {
		t.Fatalf("expected php-fpm preset 'Custom', got %q", got)
	}
	// Save Laravel / WordPress Optimal preset -> detected accurately
	pOptReq := httptest.NewRequest(http.MethodPost, "/api/service-config/php-fpm", strings.NewReader(`{"version":"8.4","timezone":"Asia/Jakarta","memory_limit":"512M","upload_max_filesize":"64M","post_max_size":"64M","max_execution_time":120,"max_input_vars":3000,"display_errors":false,"opcache_enable":true,"opcache_memory_consumption":256,"pm":"dynamic","pm_max_children":20,"pm_start_servers":4,"pm_min_spare_servers":2,"pm_max_spare_servers":6,"pm_max_requests":500,"restart":false}`))
	pOptRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pOptRec, pOptReq)
	if pOptRec.Code != http.StatusOK {
		t.Fatalf("POST php-fpm optimal = %d: %s", pOptRec.Code, pOptRec.Body.String())
	}
	if got := eng.detectServicePreset("php-fpm"); got != "Laravel / WordPress Optimal" {
		t.Fatalf("expected php-fpm preset 'Laravel / WordPress Optimal', got %q", got)
	}
}

func TestCloseStopsAllManagedProcesses(t *testing.T) {
	eng := newTestEngine(t)
	logPath := filepath.Join(eng.paths.LogsDir, "dummy-app.log")
	if err := eng.procMgr.Start("app:dummy", "cmd", []string{"/c", "ping -n 30 127.0.0.1 >nul"}, eng.paths.BaseDir, nil, logPath); err != nil {
		t.Fatalf("start dummy process: %v", err)
	}
	if !eng.procMgr.IsRunning("app:dummy") {
		t.Fatalf("expected dummy process running before Close")
	}
	eng.Close()
	if eng.procMgr.IsRunning("app:dummy") {
		t.Fatalf("expected dummy process stopped after Engine.Close()")
	}
}

func TestStartCoreServicesAndStopAllLifecycle(t *testing.T) {
	eng := newTestEngine(t)
	if !dirExists(filepath.Join(eng.paths.NginxDir, "logs")) {
		t.Fatalf("expected nginx logs dir created by EnsureBaseDirs")
	}
	if !dirExists(filepath.Join(eng.paths.NginxDir, "temp")) {
		t.Fatalf("expected nginx temp dir created by EnsureBaseDirs")
	}

	// Simulate an enabled Cloudflare profile and verify cfIsServiceEnabled reads store setting.
	if err := eng.store.SetSetting("cf_autostart:prod", "1"); err != nil {
		t.Fatalf("SetSetting failed: %v", err)
	}
	if !eng.cfIsServiceEnabled("cloudflared@prod.service") {
		t.Fatalf("expected cfIsServiceEnabled=true when cf_autostart:prod=1")
	}
	if err := eng.store.SetSetting("cf_autostart:prod", "0"); err != nil {
		t.Fatalf("SetSetting failed: %v", err)
	}
	if eng.cfIsServiceEnabled("cloudflared@prod.service") {
		t.Fatalf("expected cfIsServiceEnabled=false when cf_autostart:prod=0")
	}

	// Verify StopAllServices stops managed core services & blocks subsequent StartCoreServices.
	logPath := filepath.Join(eng.paths.LogsDir, "core-dummy.log")
	if err := eng.procMgr.Start("nginx", "cmd", []string{"/c", "ping -n 30 127.0.0.1 >nul"}, eng.paths.BaseDir, nil, logPath); err != nil {
		t.Fatalf("start dummy nginx: %v", err)
	}
	if err := eng.procMgr.Start("php-cgi:8.4", "cmd", []string{"/c", "ping -n 30 127.0.0.1 >nul"}, eng.paths.BaseDir, nil, logPath); err != nil {
		t.Fatalf("start dummy php-cgi: %v", err)
	}
	if err := eng.procMgr.Start("redis", "cmd", []string{"/c", "ping -n 30 127.0.0.1 >nul"}, eng.paths.BaseDir, nil, logPath); err != nil {
		t.Fatalf("start dummy redis: %v", err)
	}
	if err := eng.procMgr.Start("cf:prod", "cmd", []string{"/c", "ping -n 30 127.0.0.1 >nul"}, eng.paths.BaseDir, nil, logPath); err != nil {
		t.Fatalf("start dummy cf: %v", err)
	}

	eng.StopAllServices()

	for _, key := range []string{"nginx", "php-cgi:8.4", "redis", "cf:prod"} {
		if eng.procMgr.IsRunning(key) {
			t.Fatalf("expected %s stopped after StopAllServices", key)
		}
	}
	eng.StartCoreServices()
	if !eng.isClosing() {
		t.Fatalf("expected engine to remain closed after StopAllServices")
	}
}

func TestServerCloseUnblocksSSE(t *testing.T) {
	eng := newTestEngine(t)
	srv := NewServer(eng)
	srv.Close()
	req := httptest.NewRequest(http.MethodGet, "/api/tasks/events", nil)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.Handler().ServeHTTP(rec, req)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("SSE handler did not exit after Server.Close()")
	}
}

func TestAttachParentConsolePreservesPipeAndHideConsoleSafe(t *testing.T) {
	// Ensure AttachParentConsole does not panic or break redirected test stdout.
	AttachParentConsole()
	_ = HideConsoleIfStandalone("")
}

func TestAutoStartAtLoginRegistryLifecycle(t *testing.T) {
	testSubkey := fmt.Sprintf(`Software\wdev-win-test-%d`, os.Getpid())
	defer registry.DeleteKey(registry.CURRENT_USER, testSubkey)

	if isAutoStartAtLoginInstalledIn(registry.CURRENT_USER, testSubkey, winRunValueName) {
		t.Fatalf("expected auto-start not installed initially")
	}
	if err := installAutoStartAtLoginIn(registry.CURRENT_USER, testSubkey, winRunValueName, `C:\wdev\wdev-win.exe`); err != nil {
		t.Fatalf("installAutoStartAtLoginIn failed: %v", err)
	}
	if !isAutoStartAtLoginInstalledIn(registry.CURRENT_USER, testSubkey, winRunValueName) {
		t.Fatalf("expected auto-start installed after installAutoStartAtLoginIn")
	}
	if err := uninstallAutoStartAtLoginIn(registry.CURRENT_USER, testSubkey, winRunValueName); err != nil {
		t.Fatalf("uninstallAutoStartAtLoginIn failed: %v", err)
	}
	if isAutoStartAtLoginInstalledIn(registry.CURRENT_USER, testSubkey, winRunValueName) {
		t.Fatalf("expected auto-start removed after uninstallAutoStartAtLoginIn")
	}
	// Idempotent uninstall when already missing
	if err := uninstallAutoStartAtLoginIn(registry.CURRENT_USER, testSubkey, winRunValueName); err != nil {
		t.Fatalf("expected idempotent uninstall, got %v", err)
	}
}

func TestFolderPickerWindowsDriveAndSubdir(t *testing.T) {
	eng := newTestEngine(t)
	srv := NewServer(eng)

	sub := filepath.Join(eng.paths.WebRootBase, "myproject")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/files/list?path="+strings.ReplaceAll(sub, `\`, `%5C`), nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/files/list subdir = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Path    string `json:"path"`
		Parent  string `json:"parent"`
		CanGoUp bool   `json:"can_go_up"`
		Entries []any  `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal folder picker: %v", err)
	}
	if payload.Path != sub || payload.Parent != eng.paths.WebRootBase || !payload.CanGoUp {
		t.Fatalf("unexpected folder picker response: %+v", payload)
	}

	// Drive root with colon only (e.g. C:) should normalize cleanly to C:\
	vol := filepath.VolumeName(eng.paths.WebRootBase)
	if vol != "" {
		reqDrive := httptest.NewRequest(http.MethodGet, "/api/files/list?path="+vol, nil)
		recDrive := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recDrive, reqDrive)
		if recDrive.Code != http.StatusOK {
			t.Fatalf("GET /api/files/list drive = %d: %s", recDrive.Code, recDrive.Body.String())
		}
		var drivePayload struct {
			Path    string `json:"path"`
			CanGoUp bool   `json:"can_go_up"`
		}
		if err := json.Unmarshal(recDrive.Body.Bytes(), &drivePayload); err != nil {
			t.Fatalf("unmarshal drive response: %v", err)
		}
		if drivePayload.Path != vol+`\` || drivePayload.CanGoUp {
			t.Fatalf("expected %s\\ with can_go_up=false, got %+v", vol, drivePayload)
		}
	}
}

func TestPHPExtensionDiscoveryAndIniToggle(t *testing.T) {
	eng := newTestEngine(t)
	srv := NewServer(eng)

	phpDir := filepath.Join(eng.paths.ToolsDir, "php", "8.4")
	extDir := filepath.Join(phpDir, "ext")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	iniPath := filepath.Join(phpDir, "php.ini")
	if err := os.WriteFile(iniPath, []byte("[PHP]\nextension_dir = \"ext\"\nextension=curl\n;extension=sockets\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, dll := range []string{"php_curl.dll", "php_sockets.dll", "php_opcache.dll"} {
		if err := os.WriteFile(filepath.Join(extDir, dll), []byte("dll"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := eng.GetPHPConfig("8.4")
	if err != nil {
		t.Fatalf("GetPHPConfig failed: %v", err)
	}
	var sawRedis, sawCurl, sawSockets bool
	for _, ext := range cfg.Extensions {
		switch ext.Name {
		case "redis":
			sawRedis = true
			if ext.Source != "pecl" || ext.DLLPresent || ext.Enabled {
				t.Fatalf("unexpected redis item: %+v", ext)
			}
		case "curl":
			sawCurl = true
			if !ext.DLLPresent || !ext.Enabled {
				t.Fatalf("expected curl enabled & dll_present: %+v", ext)
			}
		case "sockets":
			sawSockets = true
			if !ext.DLLPresent || ext.Enabled {
				t.Fatalf("expected sockets dll_present=true enabled=false: %+v", ext)
			}
		case "opcache":
			t.Fatalf("did not expect opcache in toggleable extension list")
		}
	}
	if !sawRedis || !sawCurl || !sawSockets {
		t.Fatalf("missing expected extensions: redis=%v curl=%v sockets=%v", sawRedis, sawCurl, sawSockets)
	}

	// Enable sockets via HTTP endpoint
	req := httptest.NewRequest(http.MethodPost, "/api/service-config/php-fpm/extension", strings.NewReader(`{"version":"8.4","name":"sockets","action":"enable","restart":false}`))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST extension enable = %d: %s", rec.Code, rec.Body.String())
	}
	iniAfter, _ := os.ReadFile(iniPath)
	if !parseEnabledPHPExtensions(string(iniAfter))["sockets"] {
		t.Fatalf("expected sockets enabled in php.ini, got:\n%s", string(iniAfter))
	}

	// Disable sockets via HTTP endpoint
	req2 := httptest.NewRequest(http.MethodPost, "/api/service-config/php-fpm/extension", strings.NewReader(`{"version":"8.4","name":"sockets","action":"disable","restart":false}`))
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST extension disable = %d: %s", rec2.Code, rec2.Body.String())
	}
	iniAfter2, _ := os.ReadFile(iniPath)
	if parseEnabledPHPExtensions(string(iniAfter2))["sockets"] {
		t.Fatalf("expected sockets disabled in php.ini, got:\n%s", string(iniAfter2))
	}
}

func TestCloudflareStatusNoRecursionAndExposeDeferred(t *testing.T) {
	eng := newTestEngine(t)
	srv := NewServer(eng)

	// Guard against recursive GetStatus -> cfIsServiceActive("cloudflared") -> cfAnyProcActive -> GetStatus
	if eng.cfIsServiceActive("cloudflared") {
		t.Fatalf("expected cfIsServiceActive(cloudflared) to be false when no cf process is running")
	}

	routesDir := filepath.Join(eng.cfg.WdevEtc, "cloudflare", "routes")
	accountsDir := filepath.Join(eng.cfg.WdevEtc, "cloudflare", "accounts")
	if err := os.MkdirAll(routesDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(accountsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(routesDir, "kantor.yml"), []byte("ingress:\n  - service: http_status:404\n"), 0644); err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(accountsDir, "kantor.cert")
	if err := os.WriteFile(certPath, []byte("cert"), 0600); err != nil {
		t.Fatal(err)
	}
	args, err := eng.cfBuildArgsForProfile("kantor")
	if err != nil {
		t.Fatalf("cfBuildArgsForProfile: %v", err)
	}
	if !strings.Contains(strings.Join(args, " "), certPath) {
		t.Fatalf("expected --origincert %s in args, got %v", certPath, args)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/cloudflare/status", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/cloudflare/status = %d: %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("expected Cache-Control no-store, got %q", cc)
	}
	if !strings.Contains(rec.Body.String(), `"exposures":[]`) {
		t.Fatalf("expected normalized empty exposures slice, got %s", rec.Body.String())
	}
}

func TestBuildAndStartAppInjectsCanonicalRustupEnvAndNormalizesWinPath(t *testing.T) {
	eng := newTestEngine(t)

	cargoDir := filepath.Join(eng.paths.ToolsDir, "cargo")
	cargoBinDir := filepath.Join(cargoDir, "bin")
	rustupDir := filepath.Join(eng.paths.ToolsDir, "rustup")
	if err := os.MkdirAll(cargoBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rustupDir, 0755); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(rustupDir, "default-configured.txt")
	rustupBat := filepath.Join(cargoBinDir, "rustup.bat")
	rustupScript := "@echo off\r\n" +
		"if \"%1\"==\"show\" (\r\n" +
		"  if exist \"" + marker + "\" (\r\n" +
		"    echo stable-x86_64-pc-windows-msvc ^(default^)\r\n" +
		"    exit /b 0\r\n" +
		"  )\r\n" +
		"  echo error: rustup could not choose a version of cargo to run, because one wasn't specified explicitly, and no default is configured.\r\n" +
		"  exit /b 1\r\n" +
		")\r\n" +
		"if \"%1\"==\"default\" (\r\n" +
		"  echo %2> \"" + marker + "\"\r\n" +
		"  echo info: default toolchain set to '%2'\r\n" +
		"  exit /b 0\r\n" +
		")\r\n" +
		"exit /b 0\r\n"
	if err := os.WriteFile(rustupBat, []byte(rustupScript), 0644); err != nil {
		t.Fatal(err)
	}

	cargoBat := filepath.Join(cargoBinDir, "cargo.bat")
	cargoScript := "@echo off\r\n" +
		"if not exist \"" + marker + "\" (\r\n" +
		"  echo error: no default toolchain configured\r\n" +
		"  exit /b 1\r\n" +
		")\r\n" +
		"echo CARGO_HOME=%CARGO_HOME%\r\n" +
		"echo RUSTUP_HOME=%RUSTUP_HOME%\r\n" +
		"echo PORT=%PORT%\r\n" +
		"echo APP_TOKEN=%APP_TOKEN%\r\n" +
		"echo RUSTUP_TOOLCHAIN=%RUSTUP_TOOLCHAIN%\r\n" +
		"exit /b 0\r\n"
	if err := os.WriteFile(cargoBat, []byte(cargoScript), 0644); err != nil {
		t.Fatal(err)
	}

	// Simulate stale/foreign process environment inside running wdev-win daemon.
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Join(sysRoot, "System32"))
	t.Setenv("RUSTUP_HOME", `C:\Foreign\.rustup`)
	t.Setenv("CARGO_HOME", `C:\Foreign\.cargo`)
	t.Setenv("RUSTUP_TOOLCHAIN", "foreign-toolchain")

	appDir := filepath.Join(eng.paths.WebRootBase, "rust-demo")
	if err := os.MkdirAll(filepath.Join(appDir, "target", "release"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, ".env"), []byte("PORT=9999\nAPP_TOKEN=secret123\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "target", "release", "rust-demo.exe"), []byte("exe"), 0644); err != nil {
		t.Fatal(err)
	}

	rec, err := eng.UpsertManagedApp(
		"rust-demo.localhost",
		"rust",
		appDir,
		"cargo build --release",
		"./target/release/rust-demo",
		3456,
		false,
		true,
		nil,
	)
	if err != nil {
		t.Fatalf("UpsertManagedApp failed: %v", err)
	}

	var logs []string
	if err := eng.BuildApp(t.Context(), func(line string) {
		logs = append(logs, line)
	}, rec.Domain); err != nil {
		t.Fatalf("BuildApp failed: %v\nlogs:\n%s", err, strings.Join(logs, "\n"))
	}

	joined := strings.Join(logs, "\n")
	for _, want := range []string{
		"CARGO_HOME=" + cargoDir,
		"RUSTUP_HOME=" + rustupDir,
		"PORT=3456",
		"APP_TOKEN=secret123",
		"RUSTUP_TOOLCHAIN=",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in BuildApp output, got:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "RUSTUP_TOOLCHAIN=foreign-toolchain") || strings.Contains(joined, `C:\Foreign`) {
		t.Fatalf("foreign env leaked into BuildApp:\n%s", joined)
	}

	normCmd := normalizeWindowsCommand("./target/release/rust-demo --serve", appDir)
	if normCmd != `.\target\release\rust-demo.exe --serve` {
		t.Fatalf("expected normalized Windows start command, got %q", normCmd)
	}
}

func TestParseLatestNasmVersionFromHTML(t *testing.T) {
	dirHTML := `
<html><body>
<a href="3.02rc13/">3.02rc13/</a>
<a href="3.02/">3.02/</a>
<a href="3.01rc9/">3.01rc9/</a>
<a href="2.16.03/">2.16.03/</a>
</body></html>`
	if got := parseLatestNasmVersionFromHTML(dirHTML); got != "3.02" {
		t.Fatalf("expected latest stable NASM 3.02 from dir HTML, got %q", got)
	}

	homeHTML := `<a href="/pub/nasm/releasebuilds/3.02">3.02</a><a href="/pub/nasm/releasebuilds/3.03rc1">3.03rc1</a>`
	if got := parseLatestNasmVersionFromHTML(homeHTML); got != "3.02" {
		t.Fatalf("expected latest stable NASM 3.02 from home HTML, got %q", got)
	}
}

func TestInstallNasmFromBaseURLAndFindTool(t *testing.T) {
	eng := newTestEngine(t)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for name, body := range map[string]string{
		"nasm-3.02/LICENSE":     "BSD-2-Clause",
		"nasm-3.02/nasm.exe":    "stub-nasm-exe",
		"nasm-3.02/ndisasm.exe": "stub-ndisasm-exe",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()

	archDir := nasmArchDir()
	wantArchivePath := "/3.02/" + archDir + "/nasm-3.02-" + archDir + ".zip"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`<a href="3.02rc1/">3.02rc1/</a><a href="3.02/">3.02/</a><a href="2.16.03/">2.16.03/</a>`))
		case wantArchivePath:
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var logs []string
	if err := eng.installNasmFromBaseURL(t.Context(), func(line string) {
		logs = append(logs, line)
	}, "", srv.URL); err != nil {
		t.Fatalf("installNasmFromBaseURL failed: %v", err)
	}

	nasmDst := filepath.Join(eng.paths.BinDir, "nasm.exe")
	ndisasmDst := filepath.Join(eng.paths.BinDir, "ndisasm.exe")
	if got, err := os.ReadFile(nasmDst); err != nil || string(got) != "stub-nasm-exe" {
		t.Fatalf("expected installed nasm.exe in BinDir, got %q err=%v", string(got), err)
	}
	if got, err := os.ReadFile(ndisasmDst); err != nil || string(got) != "stub-ndisasm-exe" {
		t.Fatalf("expected installed ndisasm.exe in BinDir, got %q err=%v", string(got), err)
	}
	if found := eng.paths.FindTool("nasm"); !strings.EqualFold(found, nasmDst) {
		t.Fatalf("expected FindTool(nasm) = %q, got %q", nasmDst, found)
	}
	if joined := strings.Join(logs, "\n"); !strings.Contains(joined, "NASM 3.02") {
		t.Fatalf("expected NASM 3.02 install confirmation log, got:\n%s", joined)
	}
}

func TestBuildAppRustNasmFallbackAndOverride(t *testing.T) {
	eng := newTestEngine(t)

	cargoBinDir := filepath.Join(eng.paths.ToolsDir, "cargo", "bin")
	rustupDir := filepath.Join(eng.paths.ToolsDir, "rustup")
	if err := os.MkdirAll(cargoBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rustupDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cargoBinDir, "rustup.bat"), []byte("@echo off\r\necho stable-x86_64-pc-windows-msvc ^(default^)\r\nexit /b 0\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cargoBinDir, "cargo.bat"), []byte("@echo off\r\necho PREBUILT=%AWS_LC_SYS_PREBUILT_NASM%\r\nexit /b 0\r\n"), 0644); err != nil {
		t.Fatal(err)
	}

	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Join(sysRoot, "System32"))
	t.Setenv("AWS_LC_SYS_PREBUILT_NASM", "")

	appDir := filepath.Join(eng.paths.WebRootBase, "rust-nasm-test")
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatal(err)
	}
	rec, err := eng.UpsertManagedApp("rust-nasm.localhost", "rust", appDir, "cargo build --release", "./target/release/app", 3460, false, true, nil)
	if err != nil {
		t.Fatalf("UpsertManagedApp failed: %v", err)
	}

	// 1. Without nasm.exe, BuildApp warns and injects AWS_LC_SYS_PREBUILT_NASM=1
	var logsMissing []string
	if err := eng.BuildApp(t.Context(), func(line string) { logsMissing = append(logsMissing, line) }, rec.Domain); err != nil {
		t.Fatalf("BuildApp (missing nasm) failed: %v", err)
	}
	joinedMissing := strings.Join(logsMissing, "\n")
	if !strings.Contains(joinedMissing, "PREBUILT=1") || !strings.Contains(joinedMissing, "wdev-win.exe install nasm") {
		t.Fatalf("expected fallback PREBUILT=1 and NASM warning, got:\n%s", joinedMissing)
	}

	// 2. Explicit .env override wins over fallback
	if err := os.WriteFile(filepath.Join(appDir, ".env"), []byte("AWS_LC_SYS_PREBUILT_NASM=0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var logsOverride []string
	if err := eng.BuildApp(t.Context(), func(line string) { logsOverride = append(logsOverride, line) }, rec.Domain); err != nil {
		t.Fatalf("BuildApp (env override) failed: %v", err)
	}
	if !strings.Contains(strings.Join(logsOverride, "\n"), "PREBUILT=0") {
		t.Fatalf("expected .env AWS_LC_SYS_PREBUILT_NASM=0 to override fallback, got:\n%s", strings.Join(logsOverride, "\n"))
	}

	// 3. When canonical nasm.exe exists, fallback is NOT injected and no warning is emitted
	_ = os.Remove(filepath.Join(appDir, ".env"))
	if err := os.MkdirAll(eng.paths.BinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(eng.paths.BinDir, "nasm.exe"), []byte("stub"), 0644); err != nil {
		t.Fatal(err)
	}
	var logsPresent []string
	if err := eng.BuildApp(t.Context(), func(line string) { logsPresent = append(logsPresent, line) }, rec.Domain); err != nil {
		t.Fatalf("BuildApp (with nasm) failed: %v", err)
	}
	joinedPresent := strings.Join(logsPresent, "\n")
	if strings.Contains(joinedPresent, "PREBUILT=1") || strings.Contains(joinedPresent, "NASM (nasm.exe) tidak ditemukan") {
		t.Fatalf("did not expect NASM fallback/warning when nasm.exe is installed, got:\n%s", joinedPresent)
	}
}

func TestInstallGitFromBaseURLAndFilenameResolution(t *testing.T) {
	if got := constructMinGitFilename("v2.49.0.windows.1", "64-bit"); got != "MinGit-2.49.0-64-bit.zip" {
		t.Fatalf("unexpected .windows.1 filename: %q", got)
	}
	if got := constructMinGitFilename("v2.56.1.windows.2", "64-bit"); got != "MinGit-2.56.1.2-64-bit.zip" {
		t.Fatalf("unexpected .windows.2 filename: %q", got)
	}
	htmlSample := `<a href="/git-for-windows/git/releases/download/v2.56.1.windows.2/MinGit-2.56.1.2-busybox-64-bit.zip">busybox</a><a href="/git-for-windows/git/releases/download/v2.56.1.windows.2/MinGit-2.56.1.2-64-bit.zip">standard</a>`
	if got := parseMinGitAssetName(htmlSample, "64-bit"); got != "MinGit-2.56.1.2-64-bit.zip" {
		t.Fatalf("expected standard MinGit zip over busybox, got %q", got)
	}

	eng := newTestEngine(t)
	archSuffix := minGitArchSuffix()
	assetName := "MinGit-2.56.1.2-" + archSuffix + ".zip"

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for name, body := range map[string]string{
		"cmd/git.exe":        "stub-git-cmd-exe",
		"mingw64/bin/git.exe": "stub-git-mingw-exe",
		"LICENSE.txt":        "GPL-2.0",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			http.Redirect(w, r, "/releases/tag/v2.56.1.windows.2", http.StatusFound)
		case "/expanded_assets/v2.56.1.windows.2":
			_, _ = w.Write([]byte(`<a href="/releases/download/v2.56.1.windows.2/` + assetName + `">` + assetName + `</a>`))
		case "/download/v2.56.1.windows.2/" + assetName:
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var logs []string
	if err := eng.installGitFromBaseURL(t.Context(), func(line string) {
		logs = append(logs, line)
	}, "", srv.URL); err != nil {
		t.Fatalf("installGitFromBaseURL failed: %v", err)
	}

	gitDst := filepath.Join(eng.paths.ToolsDir, "git", "cmd", "git.exe")
	if got, err := os.ReadFile(gitDst); err != nil || string(got) != "stub-git-cmd-exe" {
		t.Fatalf("expected installed git.exe at %s, got %q err=%v", gitDst, string(got), err)
	}
	if found := eng.paths.FindTool("git"); !strings.EqualFold(found, gitDst) {
		t.Fatalf("expected FindTool(git) = %q, got %q", gitDst, found)
	}
	if joined := strings.Join(logs, "\n"); !strings.Contains(joined, "Git berhasil dipasang") {
		t.Fatalf("expected Git install confirmation log, got:\n%s", joined)
	}
}

func buildTestZipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseAndroidSDKRepoXML(t *testing.T) {
	sample := `<?xml version="1.0" encoding="UTF-8"?>
<sdk-repository>
  <remotePackage path="cmdline-tools;19.0-alpha01">
    <revision><major>19</major><minor>0</minor></revision>
    <channelRef ref="channel-0"/>
    <archives><archive><complete><url>commandlinetools-win-alpha.zip</url></complete><host-os>windows</host-os></archive></archives>
  </remotePackage>
  <remotePackage path="cmdline-tools;25.0" obsolete="true">
    <revision><major>25</major><minor>0</minor></revision>
    <channelRef ref="channel-0"/>
    <archives><archive><complete><url>commandlinetools-win-obsolete.zip</url></complete><host-os>windows</host-os></archive></archives>
  </remotePackage>
  <remotePackage path="cmdline-tools;latest">
    <revision><major>24</major><minor>0</minor></revision>
    <channelRef ref="channel-0"/>
    <archives>
      <archive><complete><url>commandlinetools-linux-17093898_latest.zip</url></complete><host-os>linux</host-os></archive>
      <archive><complete><url>commandlinetools-win-17093898_latest.zip</url></complete><host-os>windows</host-os></archive>
    </archives>
  </remotePackage>
  <remotePackage path="platform-tools">
    <revision><major>37</major><minor>0</minor><micro>3</micro></revision>
    <channelRef ref="channel-0"/>
    <archives>
      <archive><complete><url>platform-tools_r37.0.3-linux.zip</url></complete><host-os>linux</host-os></archive>
      <archive><complete><url>platform-tools_r37.0.3-win.zip</url></complete><host-os>windows</host-os></archive>
    </archives>
  </remotePackage>
</sdk-repository>`

	info, err := parseAndroidSDKRepoXML([]byte(sample), "https://dl.google.com/android/repository/repository2-3.xml")
	if err != nil {
		t.Fatalf("parseAndroidSDKRepoXML failed: %v", err)
	}
	if info.CmdlineToolsVersion != "24.0" {
		t.Fatalf("expected CmdlineToolsVersion=24.0, got %q", info.CmdlineToolsVersion)
	}
	wantCmdlineURL := "https://dl.google.com/android/repository/commandlinetools-win-17093898_latest.zip"
	if info.CmdlineToolsWinURL != wantCmdlineURL {
		t.Fatalf("expected CmdlineToolsWinURL=%q, got %q", wantCmdlineURL, info.CmdlineToolsWinURL)
	}
	if info.PlatformToolsVersion != "37.0.3" {
		t.Fatalf("expected PlatformToolsVersion=37.0.3, got %q", info.PlatformToolsVersion)
	}
	wantPtURL := "https://dl.google.com/android/repository/platform-tools_r37.0.3-win.zip"
	if info.PlatformToolsWinURL != wantPtURL {
		t.Fatalf("expected PlatformToolsWinURL=%q, got %q", wantPtURL, info.PlatformToolsWinURL)
	}
}

func TestAndroidSDKStatusDetectionAndVersionCheck(t *testing.T) {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Join(sysRoot, "System32"))

	latestCache.mu.Lock()
	prevFetched := latestCache.fetched
	prevVers := latestCache.vers
	latestCache.fetched = time.Now()
	latestCache.vers = map[string]string{"android-sdk": "24.0"}
	latestCache.mu.Unlock()
	t.Cleanup(func() {
		latestCache.mu.Lock()
		latestCache.fetched = prevFetched
		latestCache.vers = prevVers
		latestCache.mu.Unlock()
	})

	findAndroidItem := func(items []ToolchainStatus) ToolchainStatus {
		for _, it := range items {
			if it.ID == "android-sdk" {
				return it
			}
		}
		t.Fatalf("missing android-sdk item in GetToolchainStatuses")
		return ToolchainStatus{}
	}

	// 1. Empty tools/android-sdk directory must NOT report Installed=true
	eng := newTestEngine(t)
	sdkDir := filepath.Join(eng.paths.ToolsDir, "android-sdk")
	if err := os.MkdirAll(sdkDir, 0755); err != nil {
		t.Fatal(err)
	}
	tcEmpty := findAndroidItem(eng.GetToolchainStatuses(false))
	if tcEmpty.Installed || tcEmpty.InstalledVersion != "" || tcEmpty.HasUpdate {
		t.Fatalf("expected empty android-sdk dir to report Installed=false, got %+v", tcEmpty)
	}
	if tcEmpty.LatestVersion != "24.0" {
		t.Fatalf("expected LatestVersion=24.0, got %q", tcEmpty.LatestVersion)
	}

	// 2. Partial install (cmdline-tools 12.0 only, no adb.exe) must report InstalledVersion=12.0 + HasUpdate=true
	cmdlineDir := filepath.Join(sdkDir, "cmdline-tools", "latest")
	if err := os.MkdirAll(filepath.Join(cmdlineDir, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdlineDir, "bin", "sdkmanager.bat"), []byte("@echo off\r\necho 12.0\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdlineDir, "source.properties"), []byte("Pkg.Revision=12.0\r\nPkg.Path=cmdline-tools;12.0\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	tcPartial := findAndroidItem(eng.GetToolchainStatuses(false))
	if !tcPartial.Installed || tcPartial.InstalledVersion != "12.0" || !tcPartial.HasUpdate {
		t.Fatalf("expected partial install Installed=true InstalledVersion=12.0 HasUpdate=true, got %+v", tcPartial)
	}
	if !strings.Contains(tcPartial.ExtraInfo, "adb") {
		t.Fatalf("expected ExtraInfo to note missing adb, got %q", tcPartial.ExtraInfo)
	}
	setupMap := eng.GetComponentStatuses()
	if !setupMap["android"].Installed || setupMap["android"].Version != "12.0" {
		t.Fatalf("expected setup android status version=12.0, got %+v", setupMap["android"])
	}

	// 3. Complete install (cmdline-tools 24.0 + platform-tools 37.0.3 + API 35, 36)
	if err := os.WriteFile(filepath.Join(cmdlineDir, "source.properties"), []byte("Pkg.Revision=24.0\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ptDir := filepath.Join(sdkDir, "platform-tools")
	if err := os.MkdirAll(ptDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ptDir, "adb.exe"), []byte("stub"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ptDir, "source.properties"), []byte("Pkg.Revision=37.0.3\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, apiDir := range []string{"android-35", "android-36"} {
		if err := os.MkdirAll(filepath.Join(sdkDir, "platforms", apiDir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	tcFull := findAndroidItem(eng.GetToolchainStatuses(false))
	if !tcFull.Installed || tcFull.InstalledVersion != "24.0 (API 36)" || tcFull.HasUpdate {
		t.Fatalf("expected full install Installed=true InstalledVersion='24.0 (API 36)' HasUpdate=false, got %+v", tcFull)
	}
	if tcFull.ExtraInfo != "adb 37.0.3 • SDK API: 35, 36" {
		t.Fatalf("unexpected ExtraInfo for full install: %q", tcFull.ExtraInfo)
	}

	// 4. adb-only without cmdline-tools and without source.properties parses Version line (not 1.0.41)
	engAdbOnly := newTestEngine(t)
	adbBatDir := filepath.Join(engAdbOnly.paths.ToolsDir, "android-sdk", "platform-tools")
	if err := os.MkdirAll(adbBatDir, 0755); err != nil {
		t.Fatal(err)
	}
	adbScript := "@echo off\r\necho Android Debug Bridge version 1.0.41\r\necho Version 36.0.0-123456\r\n"
	if err := os.WriteFile(filepath.Join(adbBatDir, "adb.bat"), []byte(adbScript), 0644); err != nil {
		t.Fatal(err)
	}
	tcAdbOnly := findAndroidItem(engAdbOnly.GetToolchainStatuses(false))
	if !tcAdbOnly.Installed || tcAdbOnly.InstalledVersion != "36.0.0" || tcAdbOnly.HasUpdate {
		t.Fatalf("expected adb-only InstalledVersion=36.0.0 HasUpdate=false, got %+v", tcAdbOnly)
	}
}

func TestInstallAndroidSDKFromRepoWithSDKManagerAndFallback(t *testing.T) {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Join(sysRoot, "System32"))

	// Case 1: Java present + sdkmanager.bat runs with quoted batch args (semicolons preserved)
	eng1 := newTestEngine(t)
	javaBinDir := filepath.Join(eng1.paths.ToolsDir, "java", "21", "bin")
	if err := os.MkdirAll(javaBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(javaBinDir, "java.exe"), []byte("stub"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := CreateJunction(filepath.Join(eng1.paths.ToolsDir, "java", "current"), filepath.Join(eng1.paths.ToolsDir, "java", "21")); err != nil {
		t.Fatal(err)
	}

	sdkArgsLog := filepath.Join(t.TempDir(), "sdkmanager-args.txt")
	mockSDKManagerBat := "@echo off\r\n" +
		"echo %*>> \"" + sdkArgsLog + "\"\r\n" +
		"if \"%~2\"==\"--licenses\" (\r\n" +
		"  echo All SDK package licenses accepted.\r\n" +
		"  exit /b 0\r\n" +
		")\r\n" +
		"mkdir \"%ANDROID_HOME%\\platform-tools\" 2>nul\r\n" +
		"echo stub-adb> \"%ANDROID_HOME%\\platform-tools\\adb.exe\"\r\n" +
		"echo Pkg.Revision=37.0.3> \"%ANDROID_HOME%\\platform-tools\\source.properties\"\r\n" +
		"mkdir \"%ANDROID_HOME%\\platforms\\android-35\" 2>nul\r\n" +
		"exit /b 0\r\n"

	cmdlineZip := buildTestZipBytes(t, map[string]string{
		"cmdline-tools/bin/sdkmanager.bat": mockSDKManagerBat,
		"cmdline-tools/source.properties":  "Pkg.Revision=24.0\r\n",
	})
	ptZip := buildTestZipBytes(t, map[string]string{
		"platform-tools/adb.exe":           "stub-adb-fallback",
		"platform-tools/source.properties": "Pkg.Revision=37.0.3\r\n",
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repository2-3.xml":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<sdk-repository>
  <remotePackage path="cmdline-tools;latest">
    <revision><major>24</major><minor>0</minor></revision>
    <channelRef ref="channel-0"/>
    <archives><archive><complete><url>commandlinetools-win.zip</url></complete><host-os>windows</host-os></archive></archives>
  </remotePackage>
  <remotePackage path="platform-tools">
    <revision><major>37</major><minor>0</minor><micro>3</micro></revision>
    <channelRef ref="channel-0"/>
    <archives><archive><complete><url>platform-tools-win.zip</url></complete><host-os>windows</host-os></archive></archives>
  </remotePackage>
</sdk-repository>`))
		case "/commandlinetools-win.zip":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(cmdlineZip)
		case "/platform-tools-win.zip":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(ptZip)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var logs1 []string
	if err := eng1.installAndroidSDKFromRepo(t.Context(), func(line string) {
		logs1 = append(logs1, line)
	}, srv.URL+"/repository2-3.xml"); err != nil {
		t.Fatalf("installAndroidSDKFromRepo (sdkmanager) failed: %v", err)
	}

	argsBytes, err := os.ReadFile(sdkArgsLog)
	if err != nil {
		t.Fatalf("expected sdkmanager args log written: %v", err)
	}
	argsStr := string(argsBytes)
	for _, want := range []string{"--licenses", "platform-tools", "platforms;android-35", "build-tools;35.0.0"} {
		if !strings.Contains(argsStr, want) {
			t.Fatalf("expected sdkmanager args to contain %q without batch semicolon splitting, got:\n%s", want, argsStr)
		}
	}
	ok1, ver1, extra1, _ := eng1.probeAndroidSDKStatus()
	if !ok1 || ver1 != "24.0 (API 35)" || !strings.Contains(extra1, "adb 37.0.3") || !strings.Contains(extra1, "SDK API: 35") {
		t.Fatalf("unexpected status after sdkmanager install: ok=%v ver=%q extra=%q logs=%v", ok1, ver1, extra1, logs1)
	}

	// Case 2: No Java available -> direct platform-tools fallback ensures adb.exe is still installed
	eng2 := newTestEngine(t)
	var logs2 []string
	if err := eng2.installAndroidSDKFromRepo(t.Context(), func(line string) {
		logs2 = append(logs2, line)
	}, srv.URL+"/repository2-3.xml"); err != nil {
		t.Fatalf("installAndroidSDKFromRepo (fallback) failed: %v", err)
	}
	adbDst := filepath.Join(eng2.paths.ToolsDir, "android-sdk", "platform-tools", "adb.exe")
	if got, err := os.ReadFile(adbDst); err != nil || string(got) != "stub-adb-fallback" {
		t.Fatalf("expected fallback adb.exe at %s, got %q err=%v", adbDst, string(got), err)
	}
	ok2, ver2, extra2, _ := eng2.probeAndroidSDKStatus()
	if !ok2 || ver2 != "24.0" || !strings.Contains(extra2, "adb 37.0.3") {
		t.Fatalf("unexpected status after fallback install: ok=%v ver=%q extra=%q logs=%v", ok2, ver2, extra2, logs2)
	}
}

func TestAndroidSDKSwitcherAndActiveAPIPersistence(t *testing.T) {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Join(sysRoot, "System32"))

	eng := newTestEngine(t)
	sdkDir := filepath.Join(eng.paths.ToolsDir, "android-sdk")
	for _, dir := range []string{
		filepath.Join(sdkDir, "cmdline-tools", "latest", "bin"),
		filepath.Join(sdkDir, "platform-tools"),
		filepath.Join(sdkDir, "platforms", "android-35"),
		filepath.Join(sdkDir, "platforms", "android-36"),
		filepath.Join(sdkDir, "build-tools", "35.0.0"),
		filepath.Join(sdkDir, "build-tools", "36.0.0"),
	} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sdkDir, "cmdline-tools", "latest", "bin", "sdkmanager.bat"), []byte("@echo off\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdkDir, "cmdline-tools", "latest", "source.properties"), []byte("Pkg.Revision=24.0\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdkDir, "platform-tools", "adb.exe"), []byte("stub"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdkDir, "platform-tools", "source.properties"), []byte("Pkg.Revision=37.0.3\r\n"), 0644); err != nil {
		t.Fatal(err)
	}

	swBefore := eng.GetSwitchers()["sdkmanager"]
	if swBefore.ActiveMajor != "36" || swBefore.ActiveVersion != "API 36 (Build-Tools 36.0.0)" {
		t.Fatalf("unexpected default sdkmanager switcher state: %+v", swBefore)
	}
	if len(swBefore.AvailableVersions) < 4 || swBefore.AvailableVersions[0] != "36" || swBefore.AvailableVersions[1] != "35" {
		t.Fatalf("expected AvailableVersions sorted descending starting with 36, 35; got %v", swBefore.AvailableVersions)
	}
	if norm37, err := normalizeAndroidSDKAPIVersion("37.0"); err != nil || norm37 != "37.0" {
		t.Fatalf("expected 37.0 preserved by normalizeAndroidSDKAPIVersion, got %q err=%v", norm37, err)
	}

	if err := eng.SwitchRuntime(t.Context(), nil, "sdkmanager", "35"); err != nil {
		t.Fatalf("SwitchRuntime sdkmanager 35 failed: %v", err)
	}
	swAfter := eng.GetSwitchers()["sdkmanager"]
	if swAfter.ActiveMajor != "35" || swAfter.ActiveVersion != "API 35 (Build-Tools 35.0.0)" {
		t.Fatalf("unexpected sdkmanager switcher state after switch: %+v", swAfter)
	}
	_, ver, extra, _ := eng.probeAndroidSDKStatus()
	if ver != "24.0 (API 35)" || extra != "adb 37.0.3 • SDK API: 35, 36" {
		t.Fatalf("unexpected toolchain status after switching to API 35: ver=%q extra=%q", ver, extra)
	}

	// Verify desiredUserPathDirs includes platform-tools when it exists
	pathDirs := desiredUserPathDirs(eng.paths)
	joinedPaths := strings.ToLower(strings.Join(pathDirs, ";"))
	if !strings.Contains(joinedPaths, strings.ToLower(filepath.Join(sdkDir, "platform-tools"))) {
		t.Fatalf("expected desiredUserPathDirs to include platform-tools, got %v", pathDirs)
	}
}

func testFreeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestInspectSiteDirAcceptsFrontendPathAndWindowsDirs(t *testing.T) {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Join(sysRoot, "System32"))

	eng := newTestEngine(t)
	srv := NewServer(eng)

	appDir := filepath.Join(eng.paths.WebRootBase, "my node app")
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "package.json"), []byte(`{"name":"demo-node","scripts":{"start":"node server.js","build":"echo ok"}}`), 0644); err != nil {
		t.Fatal(err)
	}
	hintPort := testFreeLocalPort(t)
	if err := os.WriteFile(filepath.Join(appDir, ".env"), []byte(fmt.Sprintf("PORT=%d\nNODE_ENV=development\n", hintPort)), 0600); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]string{"path": appDir})
	req := httptest.NewRequest(http.MethodPost, "/api/sites/inspect-dir", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect-dir failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Inspect struct {
			Detected         bool   `json:"detected"`
			Runtime          string `json:"runtime"`
			HasDotEnv        bool   `json:"has_dot_env"`
			DetectedPortHint int    `json:"detected_port_hint"`
		} `json:"inspect"`
		SuggestedPort    int    `json:"suggested_port"`
		PortConflictHint string `json:"port_conflict_hint"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal inspect resp: %v", err)
	}
	if !resp.Inspect.Detected || resp.Inspect.Runtime != "nodejs" || !resp.Inspect.HasDotEnv {
		t.Fatalf("unexpected inspect payload: %+v", resp.Inspect)
	}
	if resp.SuggestedPort != hintPort || resp.PortConflictHint != "" {
		t.Fatalf("expected suggested_port=%d without conflict, got port=%d hint=%q", hintPort, resp.SuggestedPort, resp.PortConflictHint)
	}

	// Reserved port in .env (e.g. 3200 panel port) must produce port_conflict_hint and fallback free port.
	if err := os.WriteFile(filepath.Join(appDir, ".env"), []byte("PORT=3200\n"), 0600); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/sites/inspect-dir", bytes.NewReader(body))
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("inspect-dir reserved check failed: %d %s", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		SuggestedPort    int    `json:"suggested_port"`
		PortConflictHint string `json:"port_conflict_hint"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if resp2.SuggestedPort == 3200 || resp2.SuggestedPort <= 0 || resp2.PortConflictHint == "" {
		t.Fatalf("expected conflict hint and fallback port for 3200, got %+v", resp2)
	}
}

func TestManagedAppPortValidationNoPlaceholderAndProxyVHost(t *testing.T) {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Join(sysRoot, "System32"))

	eng := newTestEngine(t)
	srv := NewServer(eng)

	// 1. Plain reverse proxy VHost (for manual Node/Go/Rust server) rejects port 0 or reserved port.
	badProxy, _ := json.Marshal(map[string]any{
		"domain":     "manual.localhost",
		"framework":  "proxy",
		"proxy_port": 3200,
	})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/sites", bytes.NewReader(badProxy))
	recBad := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBad, reqBad)
	if recBad.Code == http.StatusOK {
		t.Fatalf("expected reserved port 3200 to be rejected, got 200")
	}

	p1 := testFreeLocalPort(t)
	goodProxy, _ := json.Marshal(map[string]any{
		"domain":     "manual.localhost",
		"framework":  "proxy",
		"proxy_port": p1,
	})
	reqGood := httptest.NewRequest(http.MethodPost, "/api/sites", bytes.NewReader(goodProxy))
	recGood := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recGood, reqGood)
	if recGood.Code != http.StatusOK {
		t.Fatalf("expected proxy VHost create 200, got %d: %s", recGood.Code, recGood.Body.String())
	}
	confBytes, err := os.ReadFile(filepath.Join(eng.paths.NginxSitesEnable, "manual.localhost.conf"))
	if err != nil {
		t.Fatalf("read proxy conf: %v", err)
	}
	if !strings.Contains(string(confBytes), fmt.Sprintf("proxy_pass http://127.0.0.1:%d;", p1)) {
		t.Fatalf("expected proxy_pass for port %d in:\n%s", p1, string(confBytes))
	}

	// 2. Duplicate port across VHosts must be rejected.
	dupDir := filepath.Join(eng.paths.WebRootBase, "node-dup")
	_ = os.MkdirAll(dupDir, 0755)
	dupPayload, _ := json.Marshal(map[string]any{
		"domain":     "dup.localhost",
		"framework":  "nodejs",
		"root_path":  dupDir,
		"proxy_port": p1,
		"app_config": map[string]any{
			"start_command": "node server.js",
			"auto_start":    false,
		},
	})
	reqDup := httptest.NewRequest(http.MethodPost, "/api/sites", bytes.NewReader(dupPayload))
	recDup := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recDup, reqDup)
	if recDup.Code == http.StatusOK {
		t.Fatalf("expected duplicate port %d to be rejected", p1)
	}

	// 3. Port placeholder expansion ($PORT & ${PORT}) must not corrupt $PORTFOLIO.
	gotCmd := expandWindowsPortVars("npm run dev -- --port $PORT --alt=${PORT} --keep=$PORTFOLIO", 3456)
	wantCmd := "npm run dev -- --port 3456 --alt=3456 --keep=$PORTFOLIO"
	if gotCmd != wantCmd {
		t.Fatalf("expandWindowsPortVars = %q, want %q", gotCmd, wantCmd)
	}
}

func TestManagedAppWindowsGoBuildStartEnvSyncLogsAndEdit(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go binary not in PATH; skipping live Go Managed App test")
	}
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Dir(goBin)+";"+filepath.Join(sysRoot, "System32"))

	eng := newTestEngine(t)
	srv := NewServer(eng)
	defer srv.Close()

	appDir := filepath.Join(eng.paths.WebRootBase, "go-live-app")
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "go.mod"), []byte("module example.com/golive\n\ngo 1.21\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainGo := `package main

import (
	"fmt"
	"net/http"
	"os"
)

func main() {
	port := os.Getenv("PORT")
	greeting := os.Getenv("GREETING")
	if greeting == "" {
		greeting = "OK"
	}
	fmt.Printf("LISTENING port=%s\n", port)
	_ = http.ListenAndServe("127.0.0.1:"+port, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s:%s", greeting, port)
	}))
}
`
	if err := os.WriteFile(filepath.Join(appDir, "main.go"), []byte(mainGo), 0644); err != nil {
		t.Fatal(err)
	}

	port1 := testFreeLocalPort(t)
	createBody, _ := json.Marshal(map[string]any{
		"domain":      "golive.localhost",
		"framework":   "go",
		"root_path":   appDir,
		"proxy_port":  port1,
		"ssl_enabled": false,
		"app_config": map[string]any{
			// Deliberately omit .exe to verify extensionless Go PE execution works on Windows too.
			"build_command":   "go build -o ./bin/app .",
			"start_command":   "./bin/app",
			"auto_start":      true,
			"run_build_now":   true,
			"use_project_env": false,
		},
	})
	recCreate := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCreate, httptest.NewRequest(http.MethodPost, "/api/sites", bytes.NewReader(createBody)))
	if recCreate.Code != http.StatusOK {
		t.Fatalf("create go managed app failed: %d %s", recCreate.Code, recCreate.Body.String())
	}
	var createResp map[string]any
	_ = json.Unmarshal(recCreate.Body.Bytes(), &createResp)
	if createResp["build_task_id"] == nil {
		t.Fatalf("expected build_task_id in create response, got %v", createResp)
	}

	// Managed App creation must NOT create index.php in project folder.
	if fileExists(filepath.Join(appDir, "index.php")) {
		t.Fatalf("did not expect index.php placeholder inside Managed App directory")
	}

	// Wait for background build+start task to finish.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		active, _ := eng.runner.GetActiveTaskSnapshot()
		if active == nil {
			tasks, _ := eng.store.ListRecentTasks(5)
			if len(tasks) > 0 && tasks[0].Status != "running" {
				if tasks[0].Status != "success" {
					t.Fatalf("build task failed: %+v", tasks[0])
				}
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Verify running process responds on port1.
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port1))
	if err != nil {
		t.Fatalf("GET running Go app failed: %v\nlogs:\n%s", err, eng.ReadAppLogs("golive.localhost", 50))
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(bodyBytes) != fmt.Sprintf("OK:%d", port1) {
		t.Fatalf("unexpected Go app response %q", string(bodyBytes))
	}

	// Verify ListSites reports active status, PID, and memory.
	sites, err := eng.ListSites()
	if err != nil || len(sites) != 1 || sites[0].AppStatus == nil || sites[0].AppStatus.ActiveState != "active" || sites[0].AppStatus.MainPID <= 0 {
		t.Fatalf("unexpected ListSites status: %+v err=%v", sites, err)
	}

	// Verify live log stream outputs JSON frames expected by ManageSiteAppModal.
	streamCtx, streamCancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer streamCancel()
	streamReq := httptest.NewRequest(http.MethodGet, "/api/sites/app/logs/stream?domain=golive.localhost", nil).WithContext(streamCtx)
	streamRec := httptest.NewRecorder()
	doneStream := make(chan struct{})
	go func() {
		defer close(doneStream)
		srv.Handler().ServeHTTP(streamRec, streamReq)
	}()
	<-doneStream
	sc := bufio.NewScanner(strings.NewReader(streamRec.Body.String()))
	var sawLogJSON bool
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var evt struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &evt); err != nil {
			t.Fatalf("expected JSON SSE frame in logs stream, got %q: %v", line, err)
		}
		if evt.Type == "log" && strings.Contains(evt.Message, "LISTENING port="+strconv.Itoa(port1)) {
			sawLogJSON = true
		}
	}
	if !sawLogJSON {
		t.Fatalf("expected JSON log frame with LISTENING line, got:\n%s", streamRec.Body.String())
	}

	// Verify enable/disable autostart actions succeed.
	for _, tc := range []struct {
		action string
		want   bool
	}{
		{"disable", false},
		{"enable", true},
	} {
		actBody, _ := json.Marshal(map[string]string{"domain": "golive.localhost", "action": tc.action})
		recAct := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recAct, httptest.NewRequest(http.MethodPost, "/api/sites/app/action", bytes.NewReader(actBody)))
		if recAct.Code != http.StatusOK {
			t.Fatalf("action %s failed: %d %s", tc.action, recAct.Code, recAct.Body.String())
		}
		var actResp struct {
			AppStatus SiteAppRuntimeSnapshot `json:"app_status"`
		}
		_ = json.Unmarshal(recAct.Body.Bytes(), &actResp)
		if actResp.AppStatus.Enabled != tc.want {
			t.Fatalf("after %s expected enabled=%v, got %v", tc.action, tc.want, actResp.AppStatus.Enabled)
		}
	}

	// Verify PUT /api/sites/app/env in raw mode WITHOUT 'mode' field syncs PORT + restarts app!
	port2 := testFreeLocalPort(t)
	envPayload, _ := json.Marshal(map[string]any{
		"domain":  "golive.localhost",
		"raw":     fmt.Sprintf("PORT=%d\nGREETING=HALO\n", port2),
		"restart": true,
	})
	recEnv := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recEnv, httptest.NewRequest(http.MethodPut, "/api/sites/app/env", bytes.NewReader(envPayload)))
	if recEnv.Code != http.StatusOK {
		t.Fatalf("PUT /api/sites/app/env failed: %d %s", recEnv.Code, recEnv.Body.String())
	}
	var envResp map[string]any
	_ = json.Unmarshal(recEnv.Body.Bytes(), &envResp)
	if int(envResp["port_synced"].(float64)) != port2 {
		t.Fatalf("expected port_synced=%d, got %v", port2, envResp)
	}
	resp2, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port2))
	if err != nil {
		t.Fatalf("GET after env port sync failed: %v", err)
	}
	b2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if string(b2) != fmt.Sprintf("HALO:%d", port2) {
		t.Fatalf("expected HALO:%d after env save, got %q", port2, string(b2))
	}

	// Verify rebuild while app is running stops binary first (preventing lock) and restarts cleanly.
	buildBody, _ := json.Marshal(map[string]any{"domain": "golive.localhost", "restart": true})
	recBuild := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBuild, httptest.NewRequest(http.MethodPost, "/api/sites/app/build", bytes.NewReader(buildBody)))
	if recBuild.Code != http.StatusAccepted {
		t.Fatalf("POST /api/sites/app/build failed: %d %s", recBuild.Code, recBuild.Body.String())
	}
	deadline2 := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline2) {
		active, _ := eng.runner.GetActiveTaskSnapshot()
		if active == nil {
			tasks, _ := eng.store.ListRecentTasks(5)
			if len(tasks) > 0 && tasks[0].Status != "running" {
				if tasks[0].Status != "success" {
					t.Fatalf("rebuild while running failed: %+v", tasks[0])
				}
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Verify PUT /api/sites/{domain} updates app port and cleans up when switched to static.
	port3 := testFreeLocalPort(t)
	editBody, _ := json.Marshal(map[string]any{
		"domain":      "golive.localhost",
		"framework":   "go",
		"root_path":   appDir,
		"proxy_port":  port3,
		"ssl_enabled": false,
		"app_config": map[string]any{
			"build_command":   "go build -o ./bin/app .",
			"start_command":   "./bin/app",
			"auto_start":      true,
			"run_build_now":   false,
			"use_project_env": false,
		},
	})
	recEdit := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recEdit, httptest.NewRequest(http.MethodPut, "/api/sites/golive.localhost", bytes.NewReader(editBody)))
	if recEdit.Code != http.StatusOK {
		t.Fatalf("PUT /api/sites/golive.localhost failed: %d %s", recEdit.Code, recEdit.Body.String())
	}
	resp3, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port3))
	if err != nil {
		t.Fatalf("GET after PUT edit port3 failed: %v", err)
	}
	b3, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	if string(b3) != fmt.Sprintf("HALO:%d", port3) {
		t.Fatalf("expected HALO:%d after PUT site edit, got %q", port3, string(b3))
	}

	// Delete site stops process and cleans DB without removing appDir.
	recDel := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recDel, httptest.NewRequest(http.MethodDelete, "/api/sites/golive.localhost", nil))
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE site failed: %d %s", recDel.Code, recDel.Body.String())
	}
	if !dirExists(appDir) {
		t.Fatalf("expected project directory %s preserved after delete", appDir)
	}
	if eng.procMgr.IsRunning("app:golive.localhost") {
		t.Fatalf("expected running app stopped on DeleteSite")
	}
}

func TestManagedAppWindowsNodeJSAndSyncHostsAndSwitchFromApp(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node binary not in PATH; skipping live Node.js Managed App test")
	}
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	t.Setenv("PATH", filepath.Dir(nodeBin)+";"+filepath.Join(sysRoot, "System32"))

	eng := newTestEngine(t)
	hostsTmp := filepath.Join(eng.paths.BaseDir, "hosts.tmp")
	if err := os.WriteFile(hostsTmp, []byte("127.0.0.1\tlocalhost\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	eng.paths.HostsFile = hostsTmp
	srv := NewServer(eng)
	defer srv.Close()

	nodeDir := filepath.Join(eng.paths.WebRootBase, "node app space")
	if err := os.MkdirAll(nodeDir, 0755); err != nil {
		t.Fatal(err)
	}
	serverJS := `const http = require('http');
const idx = process.argv.indexOf('--port');
const port = idx !== -1 ? Number(process.argv[idx + 1]) : Number(process.env.PORT);
http.createServer((req, res) => res.end('NODE_OK:' + port)).listen(port, '127.0.0.1', () => {
  console.log('NODE_READY:' + port);
});
`
	if err := os.WriteFile(filepath.Join(nodeDir, "server.js"), []byte(serverJS), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nodeDir, "package.json"), []byte(`{"name":"node-space","scripts":{"start":"node server.js --port $PORT"}}`), 0644); err != nil {
		t.Fatal(err)
	}

	port1 := testFreeLocalPort(t)
	createBody, _ := json.Marshal(map[string]any{
		"domain":      "nodetest.test",
		"framework":   "nodejs",
		"root_path":   nodeDir,
		"proxy_port":  port1,
		"ssl_enabled": true,
		"app_config": map[string]any{
			"start_command":   "node server.js --port $PORT",
			"auto_start":      true,
			"run_build_now":   false,
			"use_project_env": true,
		},
	})
	recCreate := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCreate, httptest.NewRequest(http.MethodPost, "/api/sites", bytes.NewReader(createBody)))
	if recCreate.Code != http.StatusOK {
		t.Fatalf("create nodejs app failed: %d %s", recCreate.Code, recCreate.Body.String())
	}

	// Wait briefly for node HTTP listener to come up.
	var bodyText string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if resp, gErr := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port1)); gErr == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			bodyText = string(b)
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if bodyText != fmt.Sprintf("NODE_OK:%d", port1) {
		t.Fatalf("expected NODE_OK:%d, got %q (logs=%s)", port1, bodyText, eng.ReadAppLogs("nodetest.test", 30))
	}

	// Verify sync-hosts works via InstallComponent("sync-hosts") and recreates deleted cert + hosts entry.
	_ = os.Remove(filepath.Join(eng.paths.CertsDir, "nodetest.test.pem"))
	_ = os.WriteFile(hostsTmp, []byte("127.0.0.1\tlocalhost\r\n"), 0644)
	var syncLogs []string
	if err := eng.InstallComponent(t.Context(), func(l string) { syncLogs = append(syncLogs, l) }, "sync-hosts", ""); err != nil {
		t.Fatalf("sync-hosts failed: %v", err)
	}
	if !fileExists(filepath.Join(eng.paths.CertsDir, "nodetest.test.pem")) {
		t.Fatalf("expected sync-hosts to regenerate missing SSL cert")
	}
	hostsBytes, _ := os.ReadFile(hostsTmp)
	if !strings.Contains(string(hostsBytes), "nodetest.test") {
		t.Fatalf("expected sync-hosts to write nodetest.test into hosts, got:\n%s", string(hostsBytes))
	}

	// Switching VHost from nodejs to static must stop the app and remove site_apps record.
	switchBody, _ := json.Marshal(map[string]any{
		"domain":      "nodetest.test",
		"framework":   "static",
		"root_path":   nodeDir,
		"ssl_enabled": false,
	})
	recSwitch := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recSwitch, httptest.NewRequest(http.MethodPut, "/api/sites/nodetest.test", bytes.NewReader(switchBody)))
	if recSwitch.Code != http.StatusOK {
		t.Fatalf("switch nodejs -> static failed: %d %s", recSwitch.Code, recSwitch.Body.String())
	}
	if eng.procMgr.IsRunning("app:nodetest.test") {
		t.Fatalf("expected node app stopped after switching framework to static")
	}
	if app, _ := eng.store.GetSiteApp("nodetest.test"); app != nil {
		t.Fatalf("expected site_apps cleaned up after switching to static, got %+v", app)
	}
}

func TestEnsurePnpmInstalledShimsAndSwitch(t *testing.T) {
	eng := newTestEngine(t)
	nodeV20 := filepath.Join(eng.paths.ToolsDir, "node", "v20.19.0")
	nodeV22 := filepath.Join(eng.paths.ToolsDir, "node", "v22.14.0")
	for _, dir := range []string{nodeV20, nodeV22} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "node.exe"), []byte("node"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := CreateJunction(filepath.Join(eng.paths.ToolsDir, "node", "current"), nodeV22); err != nil {
		t.Fatalf("CreateJunction node/current failed: %v", err)
	}

	origFn := installPnpmWithNpmFn
	t.Cleanup(func() { installPnpmWithNpmFn = origFn })

	// 1. Failing installer when pnpm does not exist yet must return an error.
	installPnpmWithNpmFn = func(context.Context, LogCallback, *Paths, string, string) error {
		return fmt.Errorf("registry unreachable")
	}
	if err := eng.ensurePnpmInstalled(t.Context(), nil, nodeV22); err == nil {
		t.Fatalf("expected ensurePnpmInstalled to fail when offline and pnpm is missing")
	}

	// 2. Successful install creates pnpm prefix files + BinDir shims + PNPM_HOME + PATH entry.
	var calls int
	installPnpmWithNpmFn = func(_ context.Context, _ LogCallback, _ *Paths, gotNodeDir, gotPnpmDir string) error {
		calls++
		if !strings.EqualFold(gotNodeDir, nodeV22) {
			t.Fatalf("nodeDir = %q, want %q", gotNodeDir, nodeV22)
		}
		for _, tool := range []string{"pnpm", "pnpx"} {
			if err := os.WriteFile(filepath.Join(gotPnpmDir, tool+".cmd"), []byte("@echo off\r\n"), 0644); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(gotPnpmDir, tool), []byte("#!/bin/sh\n"), 0755); err != nil {
				return err
			}
		}
		return nil
	}
	if err := eng.ensurePnpmInstalled(t.Context(), nil, nodeV22); err != nil {
		t.Fatalf("ensurePnpmInstalled failed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 npm pnpm install call, got %d", calls)
	}

	pnpmDir := filepath.Join(eng.paths.ToolsDir, "pnpm")
	for _, rel := range []string{"pnpm.cmd", "pnpm", "pnpx.cmd", "pnpx"} {
		shimPath := filepath.Join(eng.paths.BinDir, rel)
		if !fileExists(shimPath) {
			t.Fatalf("expected shim %s to exist", shimPath)
		}
	}
	cmdBodyBytes, _ := os.ReadFile(filepath.Join(eng.paths.BinDir, "pnpm.cmd"))
	if !strings.Contains(string(cmdBodyBytes), filepath.Join(pnpmDir, "pnpm.cmd")) {
		t.Fatalf("unexpected pnpm.cmd shim contents:\n%s", string(cmdBodyBytes))
	}

	if got := eng.paths.FindTool("pnpm"); !eng.paths.isCanonicalWdevPath(got) {
		t.Fatalf("expected FindTool(pnpm) inside canonical wdev path, got %q", got)
	}
	if envMap := canonicalProcessEnvMap(eng.paths); envMap["PNPM_HOME"] != pnpmDir {
		t.Fatalf("expected PNPM_HOME=%q, got %q", pnpmDir, envMap["PNPM_HOME"])
	}
	var hasPnpmInPath bool
	for _, d := range desiredUserPathDirs(eng.paths) {
		if strings.EqualFold(d, pnpmDir) {
			hasPnpmInPath = true
			break
		}
	}
	if !hasPnpmInPath {
		t.Fatalf("expected desiredUserPathDirs to contain %q", pnpmDir)
	}

	// 3. Offline fallback when pnpm already exists keeps shims intact and succeeds.
	_ = os.Remove(filepath.Join(eng.paths.BinDir, "pnpm.cmd"))
	installPnpmWithNpmFn = func(context.Context, LogCallback, *Paths, string, string) error {
		return fmt.Errorf("offline")
	}
	if err := eng.ensurePnpmInstalled(t.Context(), nil, nodeV22); err != nil {
		t.Fatalf("expected offline fallback when pnpm already installed, got: %v", err)
	}
	if !fileExists(filepath.Join(eng.paths.BinDir, "pnpm.cmd")) {
		t.Fatalf("expected pnpm.cmd shim restored even when refresh fails")
	}

	// 4. Switching Node version via SwitchRuntime keeps canonical pnpm shims active.
	_ = os.Remove(filepath.Join(eng.paths.BinDir, "pnpm.cmd"))
	if err := eng.SwitchRuntime(t.Context(), nil, "node", "v20.19.0"); err != nil {
		t.Fatalf("SwitchRuntime(node, v20.19.0) failed: %v", err)
	}
	if active := eng.ActiveNodeVersion(); active != "v20.19.0" {
		t.Fatalf("expected active node v20.19.0, got %q", active)
	}
	if !fileExists(filepath.Join(eng.paths.BinDir, "pnpm.cmd")) {
		t.Fatalf("expected pnpm.cmd shim preserved after switching Node version")
	}
}
