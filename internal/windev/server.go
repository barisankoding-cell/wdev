//go:build windows

package windev

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"wdev/internal/cloudflare"
	"wdev/internal/runner"
	"wdev/internal/site"
	"wdev/internal/siteapp"
	"wdev/internal/store"
	"wdev/web"
)

// Server exposes the embedded SvelteKit dashboard API for Windows Developer Edition.
type Server struct {
	engine       *Engine
	mux          *http.ServeMux
	shutdownOnce sync.Once
	shutdownCh   chan struct{}
}

// NewServer initializes routes and returns an http.Handler ready to serve.
func NewServer(engine *Engine) *Server {
	s := &Server{
		engine:     engine,
		mux:        http.NewServeMux(),
		shutdownCh: make(chan struct{}),
	}
	s.routes()
	return s
}

// Close notifies long-lived SSE streams to exit immediately during server shutdown.
func (s *Server) Close() {
	s.shutdownOnce.Do(func() {
		if s.shutdownCh != nil {
			close(s.shutdownCh)
		}
	})
}

func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) routes() {
	s.mux.HandleFunc("/api/status", s.handleStatus)
	s.mux.HandleFunc("/api/auth/me", s.handleAuthMe)
	s.mux.HandleFunc("/api/mode", s.handleMode)
	s.mux.HandleFunc("/api/sudo/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"required": false, "verified": true})
	})

	s.mux.HandleFunc("/api/service/", s.handleServiceControl)
	s.mux.HandleFunc("/api/service-config/", s.handleServiceConfig)

	s.mux.HandleFunc("/api/sites", s.handleSites)
	s.mux.HandleFunc("/api/sites/ssl", s.handleSiteSSL)
	s.mux.HandleFunc("/api/sites/inspect-dir", s.handleInspectSiteDir)
	s.mux.HandleFunc("/api/sites/suggest-port", s.handleSuggestSitePort)
	s.mux.HandleFunc("/api/sites/run-users", s.handleSiteRunUsers)
	s.mux.HandleFunc("/api/sites/app/action", s.handleSiteAppAction)
	s.mux.HandleFunc("/api/sites/app/build", s.handleSiteAppBuild)
	s.mux.HandleFunc("/api/sites/app/env", s.handleSiteAppEnv)
	s.mux.HandleFunc("/api/sites/app/logs", s.handleSiteAppLogs)
	s.mux.HandleFunc("/api/sites/app/logs/stream", s.handleSiteAppLogsStream)
	s.mux.HandleFunc("/api/sites/", s.handleSiteByDomain)

	s.mux.HandleFunc("/api/switchers", s.handleSwitchers)
	s.mux.HandleFunc("/api/switchers/", s.handleSwitchersAction)

	s.mux.HandleFunc("/api/toolchains", s.handleToolchains)
	s.mux.HandleFunc("/api/setup/components", s.handleSetupComponents)
	s.mux.HandleFunc("/api/install", s.handleInstall)

	s.mux.HandleFunc("/api/tasks", s.handleTasks)
	s.mux.HandleFunc("/api/tasks/events", s.handleSSEEvents)

	s.mux.HandleFunc("/api/env", s.handleEnv)
	s.mux.HandleFunc("/api/env/sync", s.handleEnvSync)

	s.mux.HandleFunc("/api/updater/status", s.handleUpdaterStatus)
	s.mux.HandleFunc("/api/updater/apply", s.handleUpdaterApply)

	// Cloudflare Tunnel (full parity)
	s.mux.HandleFunc("/api/cloudflare/status", s.handleCFStatus)
	s.mux.HandleFunc("/api/cloudflare/zones", s.handleCFZones)
	s.mux.HandleFunc("/api/cloudflare/check-host", s.handleCFCheckHost)
	s.mux.HandleFunc("/api/cloudflare/expose", s.handleCFExpose)
	s.mux.HandleFunc("/api/cloudflare/unexpose", s.handleCFUnexpose)
	s.mux.HandleFunc("/api/cloudflare/profiles/token", s.handleCFRegisterToken)
	s.mux.HandleFunc("/api/cloudflare/profiles/cert", s.handleCFRegisterCert)
	s.mux.HandleFunc("/api/cloudflare/profiles/api-token", s.handleCFSetAPIToken)
	s.mux.HandleFunc("/api/cloudflare/profiles/login/start", s.handleCFLoginStart)
	s.mux.HandleFunc("/api/cloudflare/profiles/login/status", s.handleCFLoginStatus)
	s.mux.HandleFunc("/api/cloudflare/profiles/login/cancel", s.handleCFLoginCancel)
	s.mux.HandleFunc("/api/cloudflare/profiles/control", s.handleCFControl)
	s.mux.HandleFunc("/api/cloudflare/profiles/logs", s.handleCFLogs)
	s.mux.HandleFunc("/api/cloudflare/profiles/delete", s.handleCFDelete)

	// Minimal directory-only folder picker support for VHost/App creation modals
	s.mux.HandleFunc("/api/files/list", s.handleFolderPickerList)
	s.mux.HandleFunc("/api/files/mkdir", s.handleFolderPickerMkdir)

	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "endpoint tidak tersedia di Windows Dev Edition")
	})

	s.mux.Handle("/", web.Handler())
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.engine.CollectSystemStats())
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":    true,
		"username":         "developer",
		"auth_enabled":     false,
		"entrance_enabled": false,
		"totp_enabled":     false,
	})
}

func (s *Server) handleMode(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":   "local",
		"is_set": true,
	})
}

func (s *Server) handleServiceControl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/service/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 2 {
		writeErr(w, http.StatusBadRequest, "format: /api/service/{name}/{action}")
		return
	}
	name, action := parts[0], parts[1]
	var err error
	switch name {
	case "nginx":
		switch action {
		case "start":
			err = s.engine.StartNginx()
		case "stop":
			err = s.engine.StopNginx()
		case "restart", "reload":
			err = s.engine.ReloadOrStartNginx()
		}
	case "php", "php-fpm":
		ver := s.engine.ActivePHPVersion()
		switch action {
		case "start", "restart", "reload":
			_ = s.engine.procMgr.Stop(phpProcKey(ver))
			_, err = s.engine.EnsurePHPCGIRunning(ver)
		case "stop":
			err = s.engine.procMgr.Stop(phpProcKey(ver))
		}
	case "postgres", "postgresql":
		ver := s.engine.ActivePostgresVersion()
		switch action {
		case "start":
			err = s.engine.StartPostgres(ver)
		case "stop":
			err = s.engine.StopPostgres(ver)
		case "restart":
			_ = s.engine.StopPostgres(ver)
			err = s.engine.StartPostgres(ver)
		}
	case "redis":
		switch action {
		case "start":
			err = s.engine.StartRedis()
		case "stop":
			err = s.engine.StopRedis()
		case "restart":
			_ = s.engine.StopRedis()
			err = s.engine.StartRedis()
		}
	default:
		writeErr(w, http.StatusBadRequest, "layanan tidak dikenal: "+name)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleServiceConfig(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/service-config/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusBadRequest, "service wajib diisi")
		return
	}
	svc := parts[0]
	sub := ""
	if len(parts) > 1 {
		sub = parts[1]
	}

	switch svc {
	case "postgresql", "postgres":
		switch sub {
		case "":
			if r.Method == http.MethodGet {
				cfg, err := s.engine.GetPostgresConfig(r.URL.Query().Get("version"))
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "config": cfg})
				return
			}
			if r.Method == http.MethodPost {
				var req PostgresConfig
				if err := decodeJSON(r, &req); err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				cfg, err := s.engine.SavePostgresConfig(req)
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"status": "saved", "config": cfg})
				return
			}
		case "inspect":
			res, err := s.engine.InspectPostgres(r.Context(), r.URL.Query().Get("version"))
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "inspect": res})
			return
		case "create-db":
			var req struct {
				Version  string `json:"version"`
				Database string `json:"database"`
				Owner    string `json:"owner"`
				Password string `json:"password"`
			}
			if err := decodeJSON(r, &req); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			if err := s.engine.CreatePostgresDatabase(r.Context(), req.Version, req.Database, req.Owner, req.Password); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "created", "database": req.Database})
			return
		case "save-role":
			var req struct {
				Version    string `json:"version"`
				Role       string `json:"role"`
				Password   string `json:"password"`
				CanLogin   bool   `json:"can_login"`
				Superuser  bool   `json:"superuser"`
				CreateDB   bool   `json:"create_db"`
				CreateRole bool   `json:"create_role"`
				ConnLimit  int    `json:"conn_limit"`
			}
			if err := decodeJSON(r, &req); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			if err := s.engine.SavePostgresRole(r.Context(), req.Version, req.Role, req.Password, req.CanLogin, req.Superuser, req.CreateDB, req.CreateRole, req.ConnLimit); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "role": strings.TrimSpace(req.Role)})
			return
		case "delete-role":
			var req struct {
				Version string `json:"version"`
				Role    string `json:"role"`
			}
			if err := decodeJSON(r, &req); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			if err := s.engine.DeletePostgresRole(r.Context(), req.Version, req.Role); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "role": strings.TrimSpace(req.Role)})
			return
		case "logs":
			ver := r.URL.Query().Get("version")
			if ver == "" {
				ver = s.engine.ActivePostgresVersion()
			}
			logs := s.engine.procMgr.ReadLogs("", filepath.Join(s.engine.paths.LogsDir, "postgres-"+ver+".log"), 100)
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "unit": "postgresql-" + ver, "logs": logs})
			return
		}
	case "redis":
		switch sub {
		case "":
			if r.Method == http.MethodGet {
				cfg, err := s.engine.GetRedisConfig()
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "config": cfg})
				return
			}
			if r.Method == http.MethodPost {
				var req RedisConfig
				if err := decodeJSON(r, &req); err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				cfg, err := s.engine.SaveRedisConfig(req)
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"status": "saved", "config": cfg})
				return
			}
		case "inspect":
			res, err := s.engine.InspectRedis()
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "inspect": res})
			return
		case "flush":
			var req struct {
				DB int `json:"db"`
			}
			_ = decodeJSON(r, &req)
			if err := s.engine.FlushRedisDB(req.DB); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "flushed", "db": req.DB})
			return
		case "logs":
			logs := s.engine.procMgr.ReadLogs("redis", filepath.Join(s.engine.paths.LogsDir, "redis.log"), 100)
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "unit": "redis", "logs": logs})
			return
		}
	case "php-fpm", "php":
		switch sub {
		case "":
			if r.Method == http.MethodGet {
				cfg, err := s.engine.GetPHPConfig(r.URL.Query().Get("version"))
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "config": cfg})
				return
			}
			if r.Method == http.MethodPost {
				var req PHPConfig
				if err := decodeJSON(r, &req); err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				cfg, err := s.engine.SavePHPConfig(req)
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"status": "saved", "config": cfg})
				return
			}
		case "inspect":
			res, err := s.engine.InspectPHP(r.URL.Query().Get("version"))
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "inspect": res})
			return
		case "extension":
			if r.Method != http.MethodPost {
				writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			var req struct {
				Version string `json:"version"`
				Name    string `json:"name"`
				Action  string `json:"action"`
				Restart *bool  `json:"restart,omitempty"`
			}
			if err := decodeJSON(r, &req); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			doRestart := true
			if req.Restart != nil {
				doRestart = *req.Restart
			}
			cfg, err := s.engine.ManagePHPExtension(r.Context(), req.Version, req.Name, req.Action, doRestart)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "config": cfg})
			return
		case "logs":
			ver := r.URL.Query().Get("version")
			if ver == "" {
				ver = s.engine.ActivePHPVersion()
			}
			logs := s.engine.procMgr.ReadLogs(phpProcKey(ver), filepath.Join(s.engine.paths.LogsDir, "php-cgi-"+ver+".log"), 100)
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "unit": phpProcKey(ver), "logs": logs})
			return
		}
	case "nginx":
		switch sub {
		case "":
			if r.Method == http.MethodGet {
				cfg, err := s.engine.GetNginxConfig()
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "config": cfg})
				return
			}
			if r.Method == http.MethodPost {
				var req NginxConfig
				if err := decodeJSON(r, &req); err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				cfg, err := s.engine.SaveNginxConfig(req)
				if err != nil {
					writeErr(w, http.StatusBadRequest, err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"status": "saved", "config": cfg})
				return
			}
		case "logs":
			logs := s.engine.procMgr.ReadLogs("nginx", filepath.Join(s.engine.paths.LogsDir, "nginx", "error.log"), 100)
			writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "unit": "nginx", "logs": logs})
			return
		}
	}
	writeErr(w, http.StatusNotFound, "endpoint service-config tidak ditemukan")
}

type siteAppRequestPayload struct {
	BuildCommand     string `json:"build_command"`
	StartCommand     string `json:"start_command"`
	AutoStart        *bool  `json:"auto_start"`
	RunBuildNow      *bool  `json:"run_build_now"`
	UseProjectEnv    *bool  `json:"use_project_env"`
	ImportProjectEnv bool   `json:"import_project_env"`
	InitialEnvRaw    string `json:"initial_env_raw"`
}

func (s *Server) handleSites(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		sites, err := s.engine.ListSites()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, sites)
	case http.MethodPost:
		var req struct {
			CreateSiteOptions
			AppConfig *siteAppRequestPayload `json:"app_config"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		cleanDom := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(req.Domain), "."))
		req.Domain = cleanDom
		fw := strings.ToLower(strings.TrimSpace(req.Framework))
		if fw == "" {
			fw = "laravel"
			req.Framework = fw
		}

		isManagedApp := store.IsManagedAppFramework(fw)
		var autoStart, runBuildNow, useProjEnv bool
		if isManagedApp {
			if req.AppConfig == nil || strings.TrimSpace(req.AppConfig.StartCommand) == "" {
				writeErr(w, http.StatusBadRequest, "start_command wajib diisi untuk Managed App")
				return
			}
			if req.ProxyPort <= 0 {
				if envPort := s.engine.DetectProjectEnvPort(req.RootPath); envPort > 0 && s.engine.ValidateSiteProxyTarget(fw, envPort, "") == nil {
					req.ProxyPort = envPort
				} else if p, err := s.engine.SuggestFreePort(); err == nil {
					req.ProxyPort = p
				} else {
					writeErr(w, http.StatusInternalServerError, err.Error())
					return
				}
			}
			autoStart = true
			if req.AppConfig.AutoStart != nil {
				autoStart = *req.AppConfig.AutoStart
			}
			runBuildNow = strings.TrimSpace(req.AppConfig.BuildCommand) != "" &&
				(req.AppConfig.RunBuildNow == nil || *req.AppConfig.RunBuildNow)
			if req.AppConfig.UseProjectEnv != nil {
				useProjEnv = *req.AppConfig.UseProjectEnv
			} else if cleanDir := strings.TrimSpace(req.RootPath); cleanDir != "" {
				if fi, err := os.Stat(filepath.Join(filepath.Clean(cleanDir), ".env")); err == nil && !fi.IsDir() {
					useProjEnv = true
				}
			}
		}

		if err := s.engine.CreateSite(req.CreateSiteOptions); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}

		resp := map[string]any{"status": "created"}
		if isManagedApp {
			app, err := s.engine.UpsertManagedAppWithOptions(ManagedAppOptions{
				Domain:           cleanDom,
				Runtime:          fw,
				WorkingDir:       req.RootPath,
				BuildCommand:     req.AppConfig.BuildCommand,
				StartCommand:     req.AppConfig.StartCommand,
				Port:             req.ProxyPort,
				AutoStart:        autoStart,
				UseProjectEnv:    useProjEnv,
				ImportProjectEnv: req.AppConfig.ImportProjectEnv,
				InitialEnvRaw:    req.AppConfig.InitialEnvRaw,
				StartNow:         !runBuildNow && autoStart,
			})
			if err != nil {
				_ = s.engine.DeleteSite(cleanDom)
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			resp["app"] = app
			if runBuildNow {
				tid, bErr := s.engine.runner.StartNativeTask("build "+cleanDom, func(ctx context.Context, cb func(string)) error {
					return s.engine.BuildAndRestartApp(ctx, cb, cleanDom, true)
				})
				if bErr != nil {
					resp["build_error"] = bErr.Error()
				} else {
					resp["build_task_id"] = tid
				}
			}
		}
		writeJSON(w, http.StatusOK, resp)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleSiteByDomain(w http.ResponseWriter, r *http.Request) {
	domain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/sites/"), "/")), "."))
	if domain == "" {
		writeErr(w, http.StatusBadRequest, "domain wajib diisi")
		return
	}
	switch r.Method {
	case http.MethodGet:
		siteView, ok := s.engine.GetSiteView(domain)
		if !ok {
			writeErr(w, http.StatusNotFound, "virtual host tidak ditemukan")
			return
		}
		writeJSON(w, http.StatusOK, siteView)
	case http.MethodPut, http.MethodPatch:
		var req struct {
			CreateSiteOptions
			AppConfig *siteAppRequestPayload `json:"app_config"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		prevSite, hasPrevSite := s.engine.findStoredSite(domain)
		prevApp, _ := s.engine.store.GetSiteApp(domain)
		if !hasPrevSite && prevApp == nil {
			writeErr(w, http.StatusNotFound, "virtual host tidak ditemukan")
			return
		}

		req.Domain = domain
		if len(req.ServerAliases) == 0 {
			req.ServerAliases = s.engine.existingSiteAliases(domain)
		}

		effectiveFramework := strings.ToLower(strings.TrimSpace(req.Framework))
		if effectiveFramework == "" && hasPrevSite {
			effectiveFramework = strings.ToLower(strings.TrimSpace(prevSite.Framework))
		}
		req.Framework = effectiveFramework

		effectivePort := req.ProxyPort
		if effectivePort <= 0 && site.UsesReverseProxy(effectiveFramework) {
			if prevApp != nil && prevApp.Port > 0 {
				effectivePort = prevApp.Port
			} else if hasPrevSite && prevSite.ProxyPort > 0 {
				effectivePort = prevSite.ProxyPort
			} else if store.IsManagedAppFramework(effectiveFramework) {
				candidateDir := strings.TrimSpace(req.RootPath)
				if candidateDir == "" && hasPrevSite {
					candidateDir = prevSite.RootPath
				}
				if envPort := s.engine.DetectProjectEnvPort(candidateDir); envPort > 0 && s.engine.ValidateSiteProxyTarget(effectiveFramework, envPort, domain) == nil {
					effectivePort = envPort
				} else if freePort, pErr := s.engine.SuggestFreePort(); pErr == nil {
					effectivePort = freePort
				}
			}
			req.ProxyPort = effectivePort
		}
		if err := s.engine.ValidateSiteProxyTarget(effectiveFramework, effectivePort, domain); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}

		isNextManagedApp := store.IsManagedAppFramework(effectiveFramework)
		var nextAppOpts ManagedAppOptions
		var runBuildAfter bool
		var appChanged bool
		wasRunning := s.engine.procMgr.IsRunning("app:" + domain)

		if isNextManagedApp {
			workingDir := strings.TrimSpace(req.RootPath)
			if workingDir == "" && prevApp != nil {
				workingDir = prevApp.WorkingDir
			}
			if workingDir == "" && hasPrevSite {
				workingDir = prevSite.RootPath
			}
			req.RootPath = workingDir

			buildCmd := ""
			startCmd := ""
			autoStart := true
			useProjectEnv := false
			if prevApp != nil {
				buildCmd = prevApp.BuildCommand
				startCmd = prevApp.StartCommand
				autoStart = prevApp.AutoStart
				useProjectEnv = prevApp.UseProjectEnv
			} else if workingDir != "" {
				if fi, err := os.Stat(filepath.Join(filepath.Clean(workingDir), ".env")); err == nil && !fi.IsDir() {
					useProjectEnv = true
				}
			}
			var importProjEnv bool
			var initialEnvRaw string
			if req.AppConfig != nil {
				buildCmd = req.AppConfig.BuildCommand
				if strings.TrimSpace(req.AppConfig.StartCommand) != "" || prevApp == nil {
					startCmd = req.AppConfig.StartCommand
				}
				if req.AppConfig.AutoStart != nil {
					autoStart = *req.AppConfig.AutoStart
				}
				if req.AppConfig.UseProjectEnv != nil {
					useProjectEnv = *req.AppConfig.UseProjectEnv
				}
				if req.AppConfig.RunBuildNow != nil {
					runBuildAfter = *req.AppConfig.RunBuildNow && strings.TrimSpace(buildCmd) != ""
				}
				importProjEnv = req.AppConfig.ImportProjectEnv
				initialEnvRaw = req.AppConfig.InitialEnvRaw
			}

			if strings.TrimSpace(startCmd) == "" {
				writeErr(w, http.StatusBadRequest, "start_command wajib diisi untuk Managed App")
				return
			}
			cleanDir, err := siteapp.ValidateProjectDir(workingDir)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "working_dir tidak valid: "+err.Error())
				return
			}
			if fi, err := os.Stat(cleanDir); err != nil || !fi.IsDir() {
				writeErr(w, http.StatusBadRequest, "direktori proyek tidak ditemukan: "+cleanDir)
				return
			}

			appChanged = prevApp == nil ||
				filepath.Clean(prevApp.WorkingDir) != cleanDir ||
				strings.TrimSpace(prevApp.StartCommand) != strings.TrimSpace(startCmd) ||
				prevApp.Port != effectivePort ||
				!strings.EqualFold(prevApp.Runtime, effectiveFramework) ||
				prevApp.UseProjectEnv != useProjectEnv

			nextAppOpts = ManagedAppOptions{
				Domain:           domain,
				Runtime:          effectiveFramework,
				WorkingDir:       cleanDir,
				BuildCommand:     buildCmd,
				StartCommand:     startCmd,
				Port:             effectivePort,
				AutoStart:        autoStart,
				UseProjectEnv:    useProjectEnv,
				ImportProjectEnv: importProjEnv,
				InitialEnvRaw:    initialEnvRaw,
				StartNow:         !runBuildAfter && ((appChanged && wasRunning) || (prevApp == nil && autoStart)),
			}
		}

		wasManagedApp := prevApp != nil || (hasPrevSite && store.IsManagedAppFramework(prevSite.Framework))
		if wasManagedApp && !isNextManagedApp {
			_ = s.engine.StopApp(domain)
			_ = s.engine.store.DeleteSiteApp(domain)
		}

		req.SkipHosts = true
		if err := s.engine.CreateSite(req.CreateSiteOptions); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}

		resp := map[string]any{"status": "updated"}
		if isNextManagedApp {
			if _, err := s.engine.UpsertManagedAppWithOptions(nextAppOpts); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			if runBuildAfter {
				tid, bErr := s.engine.runner.StartNativeTask("build "+domain, func(ctx context.Context, cb func(string)) error {
					return s.engine.BuildAndRestartApp(ctx, cb, domain, true)
				})
				if bErr != nil {
					resp["build_error"] = bErr.Error()
				} else {
					resp["build_task_id"] = tid
				}
			}
		}

		if s.engine.cfMgr != nil {
			_ = s.engine.cfMgr.SyncSiteExposure(domain)
		}
		if view, ok := s.engine.GetSiteView(domain); ok {
			resp["site"] = view
		}
		writeJSON(w, http.StatusOK, resp)
	case http.MethodDelete:
		if err := s.engine.DeleteSite(domain); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleSiteSSL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Domain string `json:"domain"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rec, ok := s.engine.findStoredSite(req.Domain)
	if !ok {
		writeErr(w, http.StatusNotFound, "site tidak ditemukan")
		return
	}
	err := s.engine.CreateSite(CreateSiteOptions{
		Domain:     rec.Domain,
		RootPath:   rec.RootPath,
		PHPVersion: rec.PHPVersion,
		Framework:  rec.Framework,
		ProxyPort:  rec.ProxyPort,
		SSLEnabled: true,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "domain": rec.Domain})
}

func (s *Server) handleInspectSiteDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Path       string `json:"path"`
		WorkingDir string `json:"working_dir"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	target := strings.TrimSpace(req.Path)
	if target == "" {
		target = strings.TrimSpace(req.WorkingDir)
	}
	res, err := siteapp.InspectDirectory(target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !res.ToolchainInstalled {
		var toolCandidates []string
		switch res.Runtime {
		case siteapp.RuntimeRust:
			toolCandidates = []string{"cargo", "rustc"}
		case siteapp.RuntimeGo:
			toolCandidates = []string{"go"}
		case siteapp.RuntimeNodeJS:
			if res.PackageManager != "" {
				toolCandidates = append(toolCandidates, res.PackageManager)
			}
			toolCandidates = append(toolCandidates, "node")
		}
		if len(toolCandidates) > 0 {
			if bin := s.engine.paths.FindTool(toolCandidates...); bin != "" {
				res.ToolchainInstalled = true
				res.ToolchainBinary = bin
			}
		}
	}
	suggestedPort := res.DetectedPortHint
	portConflictHint := ""
	if suggestedPort > 0 {
		if vErr := s.engine.ValidateSiteProxyTarget("nodejs", suggestedPort, ""); vErr != nil {
			portConflictHint = vErr.Error()
			suggestedPort = 0
		}
	}
	if suggestedPort <= 0 {
		if p, pErr := s.engine.SuggestFreePort(); pErr == nil {
			suggestedPort = p
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"inspect":            res,
		"suggested_port":     suggestedPort,
		"suggested_run_user": "local",
		"port_conflict_hint": portConflictHint,
	})
}

func (s *Server) handleSuggestSitePort(w http.ResponseWriter, r *http.Request) {
	p, err := s.engine.SuggestFreePort()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"port": p})
}

func (s *Server) handleSiteRunUsers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"users":        []any{},
		"default_user": "local",
	})
}

func (s *Server) handleSiteAppAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Domain string `json:"domain"`
		Action string `json:"action"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	st, err := s.engine.ControlApp(req.Domain, req.Action)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"app_status": st,
	})
}

func (s *Server) handleSiteAppBuild(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Domain  string `json:"domain"`
		Restart *bool  `json:"restart"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	cleanDom := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(req.Domain), "."))
	app, err := s.engine.store.GetSiteApp(cleanDom)
	if err != nil || app == nil {
		writeErr(w, http.StatusNotFound, "aplikasi terkelola tidak ditemukan")
		return
	}
	if strings.TrimSpace(app.BuildCommand) == "" {
		writeErr(w, http.StatusBadRequest, "build_command kosong untuk "+cleanDom)
		return
	}
	restartAfter := true
	if req.Restart != nil {
		restartAfter = *req.Restart
	}
	tid, err := s.engine.runner.StartNativeTask("build "+cleanDom, func(ctx context.Context, cb func(string)) error {
		return s.engine.BuildAndRestartApp(ctx, cb, cleanDom, restartAfter)
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "started", "task_id": tid})
}

func (s *Server) handleSiteAppEnv(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		dom := strings.TrimSpace(r.URL.Query().Get("domain"))
		if dom == "" {
			writeErr(w, http.StatusBadRequest, "domain wajib diisi")
			return
		}
		envFile, useProjEnv, entries, raw, err := s.engine.GetAppEnv(dom)
		if err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"domain":          dom,
			"env_file":        envFile,
			"use_project_env": useProjEnv,
			"entries":         entries,
			"raw":             raw,
		})
	case http.MethodPut, http.MethodPost:
		var req struct {
			Domain  string             `json:"domain"`
			Entries []siteapp.EnvEntry `json:"entries"`
			Raw     *string            `json:"raw"`
			Mode    string             `json:"mode"`
			Restart bool               `json:"restart"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if strings.TrimSpace(req.Domain) == "" {
			writeErr(w, http.StatusBadRequest, "domain wajib diisi")
			return
		}
		res, err := s.engine.SaveAppEnv(req.Domain, req.Entries, req.Raw, req.Mode, req.Restart)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":      "saved",
			"env_file":    res.EnvFile,
			"entries":     res.Entries,
			"raw":         res.Raw,
			"restarted":   res.Restarted,
			"port_synced": res.PortSynced,
			"app_status":  s.engine.appRuntimeSnapshot(req.Domain, nil),
		})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleSiteAppLogs(w http.ResponseWriter, r *http.Request) {
	dom := strings.TrimSpace(r.URL.Query().Get("domain"))
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	cleanDom := strings.ToLower(strings.TrimSuffix(dom, "."))
	writeJSON(w, http.StatusOK, map[string]any{
		"domain":       cleanDom,
		"service_name": "wdev-app-" + cleanDom,
		"logs":         s.engine.ReadAppLogs(cleanDom, lines),
	})
}

func (s *Server) handleSiteAppLogsStream(w http.ResponseWriter, r *http.Request) {
	dom := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(r.URL.Query().Get("domain")), "."))
	if dom == "" {
		writeErr(w, http.StatusBadRequest, "domain wajib diisi")
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 {
		tail = 120
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, _ := w.(http.Flusher)

	writeEvent := func(typ, msg string) {
		b, _ := json.Marshal(map[string]string{"type": typ, "message": msg})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", string(b))
		if flusher != nil {
			flusher.Flush()
		}
	}

	ch, ok := s.engine.procMgr.SubscribeLogs(r.Context(), "app:"+dom)
	if !ok {
		writeEvent("start", "Log snapshot untuk wdev-app-"+dom+" (proses sedang berhenti)")
		hist := s.engine.ReadAppLogs(dom, tail)
		for _, line := range strings.Split(strings.ReplaceAll(hist, "\r\n", "\n"), "\n") {
			if line != "" {
				writeEvent("log", line)
			}
		}
		writeEvent("finish", "Aplikasi sedang berhenti")
		return
	}

	writeEvent("start", "Terhubung ke live log wdev-app-"+dom)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.shutdownCh:
			return
		case line, open := <-ch:
			if !open {
				writeEvent("finish", "Stream log berakhir")
				return
			}
			writeEvent("log", line)
		}
	}
}

func (s *Server) handleSwitchers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.engine.GetSwitchers())
}

func (s *Server) handleSwitchersAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rt := strings.TrimPrefix(r.URL.Path, "/api/switchers/")
	var req struct {
		Version string `json:"version"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	tid, err := s.engine.runner.StartNativeTask("switch "+rt+" "+req.Version, func(ctx context.Context, cb func(string)) error {
		return s.engine.SwitchRuntime(ctx, cb, rt, req.Version)
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "task_id": tid})
}

func (s *Server) handleToolchains(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("refresh") == "1"
	writeJSON(w, http.StatusOK, s.engine.GetToolchainStatuses(force))
}

func (s *Server) handleSetupComponents(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.engine.GetComponentStatuses())
}

func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Component string `json:"component"`
		Version   string `json:"version"`
		Label     string `json:"label"`
		Items     []struct {
			Component string `json:"component"`
			Version   string `json:"version"`
		} `json:"items"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Items) > 0 {
		label := req.Label
		if label == "" {
			label = "batch install"
		}
		tid, err := s.engine.runner.StartNativeTask(label, func(ctx context.Context, cb func(string)) error {
			for _, it := range req.Items {
				if err := s.engine.InstallComponent(ctx, cb, it.Component, it.Version); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "task_id": tid})
		return
	}
	tid, err := s.engine.runner.StartNativeTask("install "+req.Component, func(ctx context.Context, cb func(string)) error {
		return s.engine.InstallComponent(ctx, cb, req.Component, req.Version)
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "task_id": tid})
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 30
	}
	tasks, err := s.engine.store.ListRecentTasks(limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	active, logSnap := s.engine.runner.GetActiveTaskSnapshot()
	var activeObj any
	if active != nil {
		activeObj = map[string]any{
			"id":         active.ID,
			"command":    active.Command,
			"started_at": active.StartedAt,
			"log_output": logSnap,
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active_task": activeObj,
		"tasks":       tasks,
	})
}

func (s *Server) handleSSEEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, _ := w.(http.Flusher)

	lastSeq, _ := strconv.ParseInt(r.URL.Query().Get("last_seq"), 10, 64)
	clientInst := r.URL.Query().Get("instance_id")
	replay, ch := s.engine.runner.SubscribeFrom(clientInst, lastSeq)
	defer s.engine.runner.Unsubscribe(ch)

	sendEvt := func(ev runner.TaskEvent) {
		payload, _ := json.Marshal(map[string]any{
			"seq":         ev.Seq,
			"task_id":     ev.TaskID,
			"type":        ev.Type,
			"message":     ev.Message,
			"status":      ev.Status,
			"replay":      ev.Replay,
			"instance_id": s.engine.runner.InstanceID(),
			"timestamp":   ev.Timestamp,
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
		if flusher != nil {
			flusher.Flush()
		}
	}

	for _, ev := range replay {
		sendEvt(ev)
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.shutdownCh:
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			sendEvt(ev)
		case <-ticker.C:
			ping, _ := json.Marshal(map[string]any{
				"type":        "ping",
				"instance_id": s.engine.runner.InstanceID(),
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ping)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func (s *Server) handleEnv(w http.ResponseWriter, r *http.Request) {
	res := InspectUserEnv(s.engine.paths)
	findings := s.engine.AuditToolchain(r.Context(), nil)
	report := append([]string(nil), res.Report...)
	var foreignCount int
	for _, f := range findings {
		if f.Severity != AuditOK {
			foreignCount++
			report = append(report, f.String())
		}
	}
	if foreignCount == 0 {
		report = append(report, "✓ Audit toolchain: tidak ditemukan compiler/SDK asing di luar wdev")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"report":       report,
		"path_entries": res.PathEntries,
	})
}

func (s *Server) handleEnvSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tid, err := s.engine.runner.StartNativeTask("env sync", func(ctx context.Context, cb func(string)) error {
		cb("==> Menyelaraskan HKCU\\Environment & User PATH...")
		res, err := SyncUserEnv(s.engine.paths)
		if err != nil {
			return err
		}
		for _, line := range res.Report {
			cb("  " + line)
		}
		cb("✓ User Environment berhasil disinkronkan")
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "task_id": tid})
}

func (s *Server) handleUpdaterStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, CheckWindowsUpdate(r.Context()))
}

func (s *Server) handleUpdaterApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tid, err := s.engine.runner.StartNativeTask("wdev self-update", func(ctx context.Context, cb func(string)) error {
		return ApplyWindowsUpdate(ctx, cb)
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "task_id": tid})
}

// --- Cloudflare Tunnel Handlers ---

func (s *Server) handleCFStatus(w http.ResponseWriter, r *http.Request) {
	st := s.engine.cfMgr.GetStatus()
	if st.Profiles == nil {
		st.Profiles = []string{}
	}
	if st.ProfileDetails == nil {
		st.ProfileDetails = []cloudflare.ProfileInfo{}
	}
	if st.Exposures == nil {
		st.Exposures = []cloudflare.Exposure{}
	}
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleCFZones(w http.ResponseWriter, r *http.Request) {
	prof := r.URL.Query().Get("profile")
	zones, err := s.engine.cfMgr.ListProfileZones(prof)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": prof, "zones": zones})
}

func (s *Server) handleCFCheckHost(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := s.engine.cfMgr.CheckPublicHost(q.Get("profile"), q.Get("host"), q.Get("local_domain"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCFExpose(w http.ResponseWriter, r *http.Request) {
	var opts cloudflare.ExposeOptions
	if err := decodeJSON(r, &opts); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	opts.DeferServiceRestart = true
	res, err := s.engine.cfMgr.ExposeWithOptions(opts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	var pendingProfiles []string
	if res.PendingRestartProfile != "" {
		pendingProfiles = []string{res.PendingRestartProfile}
	}
	s.scheduleCFDeferredRestart(pendingProfiles, res.PendingRestartLegacy)
}

func (s *Server) handleCFUnexpose(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LocalDomain string `json:"local_domain"`
		Profile     string `json:"profile"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.engine.cfMgr.UnexposeWithOptions(req.LocalDomain, req.Profile, true)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	s.scheduleCFDeferredRestart(res.PendingRestartProfiles, res.PendingRestartLegacy)
}

func (s *Server) scheduleCFDeferredRestart(profiles []string, legacy bool) {
	if (len(profiles) == 0 && !legacy) || s.engine == nil || s.engine.cfMgr == nil {
		return
	}
	go func() {
		time.Sleep(350 * time.Millisecond)
		s.engine.cfMgr.ApplyDeferredRestart(profiles, legacy)
	}()
}

func (s *Server) handleCFRegisterToken(w http.ResponseWriter, r *http.Request) {
	var opts cloudflare.TokenProfileOptions
	if err := decodeJSON(r, &opts); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := s.engine.cfMgr.RegisterTokenProfile(opts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "profile": info})
}

func (s *Server) handleCFRegisterCert(w http.ResponseWriter, r *http.Request) {
	var opts cloudflare.CertProfileOptions
	if err := decodeJSON(r, &opts); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := s.engine.cfMgr.RegisterCertProfile(opts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "profile": info})
}

func (s *Server) handleCFSetAPIToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		APIToken string `json:"api_token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := s.engine.cfMgr.SetProfileAPIToken(req.Name, req.APIToken)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "profile": info})
}

func (s *Server) handleCFLoginStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string `json:"name"`
		TunnelName string `json:"tunnel_name"`
		APIToken   string `json:"api_token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sess, err := s.engine.cfMgr.StartBrowserLoginWithOptions(req.Name, req.TunnelName, req.APIToken)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleCFLoginStatus(w http.ResponseWriter, r *http.Request) {
	sess, err := s.engine.cfMgr.GetLoginSession(r.URL.Query().Get("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleCFLoginCancel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.engine.cfMgr.CancelLoginSession(req.ID); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

func (s *Server) handleCFControl(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Action string `json:"action"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.engine.cfMgr.ControlProfile(req.Name, req.Action); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleCFLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lines, _ := strconv.Atoi(q.Get("lines"))
	logs, err := s.engine.cfMgr.GetProfileLogs(q.Get("name"), lines)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"profile": q.Get("name"), "logs": logs})
}

func (s *Server) handleCFDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name         string `json:"name"`
		DeleteRemote bool   `json:"delete_remote"`
		DeleteDNS    bool   `json:"delete_dns"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.engine.cfMgr.DeleteProfileWithOptions(req.Name, cloudflare.DeleteProfileOptions{
		DeleteRemote: req.DeleteRemote,
		DeleteDNS:    req.DeleteDNS,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- Minimal Directory Picker for CreateVhostModal / ManageSiteAppModal ---

func (s *Server) handleFolderPickerList(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.URL.Query().Get("path"))
	if target == "" {
		target = s.engine.paths.WebRootBase
		_ = os.MkdirAll(target, 0755)
	}
	target = filepath.FromSlash(target)
	if len(target) == 2 && target[1] == ':' {
		target += `\`
	}
	target = filepath.Clean(target)

	var roots []map[string]string
	roots = append(roots, map[string]string{"name": "Web Root", "path": s.engine.paths.WebRootBase, "kind": "webroot"})
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		roots = append(roots, map[string]string{"name": "Home", "path": home, "kind": "home"})
	}
	for _, d := range detectWindowsDrives() {
		roots = append(roots, map[string]string{"name": d.Name, "path": d.MountPoint, "kind": "drive"})
	}

	entries, err := os.ReadDir(target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	out := []map[string]any{}
	for _, ent := range entries {
		isDir := ent.IsDir()
		if !isDir && (ent.Type()&os.ModeSymlink != 0) {
			if fi, sErr := os.Stat(filepath.Join(target, ent.Name())); sErr == nil && fi.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		out = append(out, map[string]any{
			"name":   ent.Name(),
			"path":   filepath.Join(target, ent.Name()),
			"is_dir": true,
		})
	}
	parent := filepath.Dir(target)
	canUp := parent != "" && !strings.EqualFold(parent, target)
	writeJSON(w, http.StatusOK, map[string]any{
		"path":       target,
		"parent":     parent,
		"can_go_up":  canUp,
		"roots":      roots,
		"entries":    out,
		"total_dirs": len(out),
	})
}

func (s *Server) handleFolderPickerMkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		writeErr(w, http.StatusBadRequest, "path wajib diisi")
		return
	}
	if err := os.MkdirAll(filepath.Clean(req.Path), 0755); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return fmt.Errorf("request body kosong")
	}
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
