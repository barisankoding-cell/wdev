//go:build windows

package windev

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"wdev/internal/auth"
	"wdev/internal/cloudflare"
	"wdev/internal/config"
	"wdev/internal/runner"
	"wdev/internal/store"
)

// Engine coordinates all Windows developer environment, webstack, database, and Cloudflare services.
type Engine struct {
	cfg             *config.Config
	store           *store.Store
	runner          *runner.Runner
	paths           *Paths
	procMgr         *ProcessManager
	cfMgr           *cloudflare.Manager
	authMgr         *auth.Manager
	ctx             context.Context
	cancel          context.CancelFunc
	lifecycleMu     sync.Mutex
	closed          bool
	bgWg            sync.WaitGroup
	startingMu      sync.Mutex
	startingSvc     map[string]bool
	skipUserEnvSync bool
	installGitFn    func(ctx context.Context, cb LogCallback, ver string) error
}

// NewEngine initializes the Windows developer engine and wires platform hooks into shared managers.
func NewEngine(cfg *config.Config, s *store.Store, r *runner.Runner) *Engine {
	paths := NewPaths(cfg)
	_ = paths.EnsureBaseDirs()
	if strings.TrimSpace(os.Getenv("WDEV_WIN_ROOT")) == "" {
		ApplyProcessEnv(paths)
	}

	procMgr := NewProcessManager()
	cfMgr := cloudflare.New(cfg, s)
	authMgr := auth.New(cfg, s)
	ctx, cancel := context.WithCancel(context.Background())

	e := &Engine{
		cfg:         cfg,
		store:       s,
		runner:      r,
		paths:       paths,
		procMgr:     procMgr,
		cfMgr:       cfMgr,
		authMgr:     authMgr,
		ctx:         ctx,
		cancel:      cancel,
		startingSvc: make(map[string]bool),
	}

	e.wireCloudflareHooks()
	return e
}

func (e *Engine) isClosing() bool {
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	return e.closed
}

func (e *Engine) setServiceStarting(name string, active bool) {
	e.startingMu.Lock()
	if e.startingSvc == nil {
		e.startingSvc = make(map[string]bool)
	}
	if active {
		e.startingSvc[name] = true
	} else {
		delete(e.startingSvc, name)
	}
	e.startingMu.Unlock()
}

func (e *Engine) isServiceStarting(name string) bool {
	e.startingMu.Lock()
	defer e.startingMu.Unlock()
	return e.startingSvc[name]
}

// StopAllServices gracefully shuts down all local core services (Nginx, PostgreSQL, Redis,
// PHP-CGI, Managed Apps, and Cloudflare Tunnels) managed by wdev-win.
func (e *Engine) StopAllServices() {
	e.lifecycleMu.Lock()
	e.closed = true
	if e.cancel != nil {
		e.cancel()
	}
	e.lifecycleMu.Unlock()

	// Ensure any in-flight StartCoreServices / StartAutoStartApps finishes before stopping.
	e.bgWg.Wait()

	var wg sync.WaitGroup
	stopAsync := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}

	stopAsync(func() {
		_ = e.StopNginx()
	})

	pgVers := make(map[string]bool)
	if activePG := e.ActivePostgresVersion(); activePG != "" {
		pgVers[activePG] = true
	}
	for _, pgVer := range e.listInstalledDirs("postgres") {
		if pgVer != "" {
			pgVers[pgVer] = true
		}
	}
	for pgVer := range pgVers {
		v := pgVer
		stopAsync(func() {
			_ = e.StopPostgres(v)
		})
	}

	stopAsync(func() {
		_ = e.StopRedis()
	})

	if e.procMgr != nil {
		stopAsync(func() { e.procMgr.StopPrefix("php-cgi:") })
		stopAsync(func() { e.procMgr.StopPrefix("cf:") })
		stopAsync(func() { e.procMgr.StopPrefix("app:") })
	}

	wg.Wait()

	if e.procMgr != nil {
		e.procMgr.Close()
	}

	// Safety sweep: ensure no orphaned wdev-managed core daemon processes remain.
	terminateProcessesInDir(e.paths.NginxDir, "nginx.exe")
	terminateProcessesInDir(filepath.Join(e.paths.ToolsDir, "php"), "php-cgi.exe")
	terminateProcessesInDir(e.redisDir(), "redis-server.exe")
	terminateProcessesInDir(filepath.Join(e.paths.ToolsDir, "postgres"), "postgres.exe")
	terminateProcessesInDir(e.paths.BinDir, "cloudflared.exe")
}

// Close terminates all managed background services and child processes cleanly.
func (e *Engine) Close() {
	e.StopAllServices()
}

func (e *Engine) Paths() *Paths                  { return e.paths }
func (e *Engine) Store() *store.Store            { return e.store }
func (e *Engine) Runner() *runner.Runner         { return e.runner }
func (e *Engine) CFManager() *cloudflare.Manager { return e.cfMgr }
func (e *Engine) AuthManager() *auth.Manager     { return e.authMgr }

func (e *Engine) wireCloudflareHooks() {
	if e.cfMgr == nil {
		return
	}
	e.cfMgr.SetLocalCertsDir(e.paths.CertsDir)
	e.cfMgr.SetLookPathFn(func(name string) (string, error) {
		if found := e.paths.FindTool(name); found != "" {
			return found, nil
		}
		return "", exec.ErrNotFound
	})
	e.cfMgr.SetReloadNginxFn(func() error {
		if err := e.TestNginxConfig(); err != nil {
			return err
		}
		return e.ReloadOrStartNginx()
	})
	e.cfMgr.SetServiceRunnerHooks(
		e.cfControlProfile,
		e.cfGetProfileLogs,
		e.cfIsServiceActive,
		e.cfIsServiceEnabled,
		e.cfAnyProcActive,
		e.cfEnsureRunnerReady,
		e.cfIsRunnerReady,
	)
}

func cfProcKey(profile string) string {
	return "cf:" + strings.ToLower(strings.TrimSpace(profile))
}

func extractProfileFromCFUnit(unit string) string {
	u := strings.TrimSpace(unit)
	u = strings.TrimPrefix(u, "cloudflared@")
	u = strings.TrimSuffix(u, ".service")
	return strings.ToLower(u)
}

func (e *Engine) cfEnsureRunnerReady() error {
	if e.paths.FindTool("cloudflared") == "" {
		return fmt.Errorf("cloudflared.exe belum terpasang; pasang dari menu Toolchains atau Setup")
	}
	return nil
}

func (e *Engine) cfIsRunnerReady() bool {
	return e.paths.FindTool("cloudflared") != ""
}

func (e *Engine) cfIsServiceActive(unit string) bool {
	if unit == "cloudflared" {
		return e.cfAnyProcActive()
	}
	prof := extractProfileFromCFUnit(unit)
	return e.procMgr.IsRunning(cfProcKey(prof))
}

func (e *Engine) cfIsServiceEnabled(unit string) bool {
	if e.cfIsServiceActive(unit) {
		return true
	}
	if e.store != nil && unit != "cloudflared" {
		prof := extractProfileFromCFUnit(unit)
		if val, err := e.store.GetSetting("cf_autostart:" + prof); err == nil && val == "1" {
			return true
		}
	}
	return false
}

func (e *Engine) cfAnyProcActive() bool {
	return e.procMgr.IsPrefixRunning("cf:")
}

func (e *Engine) cfControlProfile(profile, unit, action string) (string, error) {
	prof := strings.ToLower(strings.TrimSpace(profile))
	if prof == "" {
		prof = extractProfileFromCFUnit(unit)
	}
	key := cfProcKey(prof)

	switch action {
	case "stop", "disable", "disable-now":
		if e.store != nil {
			_ = e.store.SetSetting("cf_autostart:"+prof, "0")
		}
		return "", e.procMgr.Stop(key)
	case "start", "restart", "enable", "enable-now":
		bin := e.paths.FindTool("cloudflared")
		if bin == "" {
			return "", fmt.Errorf("cloudflared.exe tidak ditemukan; silakan pasang terlebih dahulu")
		}
		args, err := e.cfBuildArgsForProfile(prof)
		if err != nil {
			return "", err
		}
		logPath := filepath.Join(e.paths.LogsDir, "cloudflare", prof+".log")
		if err := e.procMgr.Start(key, bin, args, e.paths.BaseDir, nil, logPath); err != nil {
			return "", err
		}
		if e.store != nil {
			_ = e.store.SetSetting("cf_autostart:"+prof, "1")
		}
		return "started", nil
	default:
		return "", fmt.Errorf("aksi cloudflared tidak dikenal: %s", action)
	}
}

func (e *Engine) cfBuildArgsForProfile(profile string) ([]string, error) {
	tokenFile := filepath.Join(e.cfg.WdevEtc, "cloudflare", "tokens", profile+".token")
	if fileExists(tokenFile) {
		return []string{"tunnel", "--no-autoupdate", "--metrics", "127.0.0.1:0", "run", "--token-file", tokenFile}, nil
	}
	cfgFile := filepath.Join(e.cfg.WdevEtc, "cloudflare", "routes", profile+".yml")
	if !fileExists(cfgFile) {
		return nil, fmt.Errorf("file konfigurasi tunnel untuk profil %q tidak ditemukan", profile)
	}
	args := []string{"tunnel", "--no-autoupdate", "--metrics", "127.0.0.1:0", "--config", cfgFile}
	certFile := filepath.Join(e.cfg.WdevEtc, "cloudflare", "accounts", profile+".cert")
	if !fileExists(certFile) {
		certFile = filepath.Join(e.cfg.WdevEtc, "cloudflare", "accounts", profile+".pem")
	}
	if fileExists(certFile) {
		args = append(args, "--origincert", certFile)
	}
	args = append(args, "run")
	return args, nil
}

func (e *Engine) cfGetProfileLogs(profile string, lines int) (string, error) {
	logPath := filepath.Join(e.paths.LogsDir, "cloudflare", strings.ToLower(profile)+".log")
	return e.procMgr.ReadLogs(cfProcKey(profile), logPath, lines), nil
}

func (e *Engine) syncUserEnv() {
	if e == nil || e.paths == nil {
		return
	}
	if e.skipUserEnvSync {
		return
	}
	_, _ = SyncUserEnv(e.paths)
}

func (e *Engine) runCanonicalCmd(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	overrides := canonicalProcessEnvMap(e.paths)
	if merged := mergeProcessPath(e.paths, os.Getenv("PATH")); merged != "" {
		overrides["PATH"] = merged
	}
	cmd.Env = withEnvOverrides(os.Environ(), overrides)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func runHiddenCmd(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
