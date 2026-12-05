//go:build windows

package windev

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/template"
	"time"
	"wdev/internal/site"
	"wdev/internal/siteapp"
	"wdev/internal/store"
)

var portPlaceholderRe = regexp.MustCompile(`\$\{PORT\}|\$PORT\b`)

// CreateSiteOptions describes parameters to create or update a local VHost.
type CreateSiteOptions struct {
	Domain        string   `json:"domain"`
	ServerAliases []string `json:"server_aliases,omitempty"`
	RootPath      string   `json:"root_path"`
	PHPVersion    string   `json:"php_version"`
	Framework     string   `json:"framework"`
	ProxyPort     int      `json:"proxy_port"`
	SSLEnabled    bool     `json:"ssl_enabled"`
	SkipHosts     bool     `json:"skip_hosts,omitempty"`
	AddHosts      bool     `json:"add_hosts,omitempty"`
}

// SiteView represents a virtual host returned to the Web UI (matching SiteRecord).
type SiteView struct {
	Domain       string                  `json:"domain"`
	RootPath     string                  `json:"root_path"`
	PHPVersion   string                  `json:"php_version"`
	Framework    string                  `json:"framework"`
	ProxyPort    int                     `json:"proxy_port"`
	SSLEnabled   bool                    `json:"ssl_enabled"`
	SSLProvider  string                  `json:"ssl_provider,omitempty"`
	SSLExpiresAt *time.Time              `json:"ssl_expires_at,omitempty"`
	SSLDaysLeft  *int                    `json:"ssl_days_left,omitempty"`
	ExposedTo    string                  `json:"exposed_to"`
	CreatedAt    string                  `json:"created_at"`
	App          *store.SiteAppRecord    `json:"app,omitempty"`
	AppStatus    *SiteAppRuntimeSnapshot `json:"app_status,omitempty"`
}

// SiteAppRuntimeSnapshot matches frontend SiteAppRuntimeStatus.
type SiteAppRuntimeSnapshot struct {
	ServiceName string `json:"service_name"`
	UnitExists  bool   `json:"unit_exists"`
	ActiveState string `json:"active_state"`
	SubState    string `json:"sub_state"`
	Enabled     bool   `json:"enabled"`
	MainPID     int    `json:"main_pid"`
	MemoryBytes uint64 `json:"memory_bytes"`
	StartedAt   string `json:"started_at,omitempty"`
}

const nginxWinMainConf = `worker_processes  1;

events {
    worker_connections  1024;
}

http {
    include       "{{.MimeTypes}}";
    default_type  application/octet-stream;
    sendfile      on;
    keepalive_timeout  65;
    client_max_body_size 260m;
    server_tokens off;

    access_log  "{{.AccessLog}}";
    error_log   "{{.ErrorLog}}" error;

    include "{{.SitesGlob}}";
}
`

const nginxWinVHostTpl = `server {
    listen 80;
    {{if .IPv6Enabled}}listen [::]:80;
    {{end}}server_name {{.ServerNames}};
    {{if .SSLEnabled}}
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl;
    {{if .IPv6Enabled}}listen [::]:443 ssl;
    {{end}}server_name {{.ServerNames}};

    ssl_certificate "{{.CertFile}}";
    ssl_certificate_key "{{.KeyFile}}";
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_ciphers HIGH:!aNULL:!MD5;
    {{end}}

    access_log "{{.AccessLog}}";
    error_log  "{{.ErrorLog}}" error;

    {{if or .UseReverseProxy (eq .Framework "proxy")}}
    client_max_body_size 260m;

    location / {
        set $fe_proto $scheme;
        if ($http_x_forwarded_proto ~* "^https(,|$)") {
            set $fe_proto https;
        }
        proxy_pass http://127.0.0.1:{{.ProxyPort}};
        proxy_http_version 1.1;
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $fe_proto;
    }
    {{else if eq .Framework "static"}}
    root "{{.EffectiveRoot}}";
    index index.html index.htm;
    charset utf-8;

    location / {
        try_files $uri $uri/ =404;
    }
    {{else}}
    root "{{.EffectiveRoot}}";
    index index.php index.html index.htm;
    charset utf-8;

    location / {
        {{if or (eq .Framework "laravel") (eq .Framework "ci4")}}
        try_files $uri $uri/ /index.php?$query_string;
        {{else if eq .Framework "wordpress"}}
        try_files $uri $uri/ /index.php?$args;
        {{else if eq .Framework "ci3"}}
        try_files $uri $uri/ /index.php/$args;
        {{else if eq .Framework "symfony"}}
        try_files $uri /index.php$is_args$args;
        {{else}}
        try_files $uri $uri/ /index.php?$query_string;
        {{end}}
    }

    location ~ \.php$ {
        fastcgi_split_path_info ^(.+?\.php)(/.*)$;
        set $path_info $fastcgi_path_info;
        try_files $fastcgi_script_name =404;
        fastcgi_index index.php;
        set $fe_https $https;
        set $fe_scheme $scheme;
        set $fe_port $server_port;
        if ($http_x_forwarded_proto ~* "^https(,|$)") {
            set $fe_https on;
            set $fe_scheme https;
            set $fe_port 443;
        }
        include "{{.FastCGIParams}}";
        fastcgi_param SERVER_NAME $host;
        fastcgi_param HTTPS $fe_https if_not_empty;
        fastcgi_param REQUEST_SCHEME $fe_scheme;
        fastcgi_param SERVER_PORT $fe_port;
        fastcgi_param PATH_INFO $path_info;
        fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;
        fastcgi_pass {{.PHPFastCGIPass}};
    }
    {{end}}
}
`

func (e *Engine) probeNginxVersion() string {
	bin := e.paths.FindTool("nginx")
	if bin == "" {
		return ""
	}
	out, _ := runHiddenCmd(bin, "-v")
	return extractVersionNumber(out)
}

func (e *Engine) nginxPIDFiles() []string {
	return []string{
		filepath.Join(e.paths.NginxDir, "logs", "nginx.pid"),
		filepath.Join(e.paths.LogsDir, "nginx", "nginx.pid"),
	}
}

func (e *Engine) isNginxRunning() bool {
	if e.procMgr.IsRunning("nginx") {
		return true
	}
	for _, pidFile := range e.nginxPIDFiles() {
		if data, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(data)) != "" {
			if out, err := runHiddenCmd("tasklist", "/FI", "PID eq "+strings.TrimSpace(string(data)), "/NH"); err == nil {
				if strings.Contains(strings.ToLower(out), "nginx.exe") {
					return true
				}
			}
		}
	}
	return isProcessRunningInDir(e.paths.NginxDir, "nginx.exe")
}

// EnsureNginxBaseConfig creates nginx.conf and copies fastcgi_params/mime.types if missing.
func (e *Engine) EnsureNginxBaseConfig() error {
	if err := e.paths.EnsureBaseDirs(); err != nil {
		return err
	}
	_ = os.MkdirAll(filepath.Join(e.paths.NginxDir, "logs"), 0755)
	_ = os.MkdirAll(filepath.Join(e.paths.NginxDir, "temp"), 0755)
	// Copy mime.types & fastcgi_params from tools\nginx\conf (or active nginx.exe dir) if present
	nginxBinDir := ""
	if bin := e.paths.FindTool("nginx"); bin != "" {
		nginxBinDir = filepath.Dir(bin)
	}
	for _, fname := range []string{"mime.types", "fastcgi_params"} {
		dst := filepath.Join(e.paths.NginxConfDir, fname)
		if !fileExists(dst) {
			candidates := []string{filepath.Join(e.paths.NginxDir, "conf", fname)}
			if nginxBinDir != "" && nginxBinDir != e.paths.NginxDir {
				candidates = append(candidates, filepath.Join(nginxBinDir, "conf", fname))
			}
			for _, src := range candidates {
				if data, err := os.ReadFile(src); err == nil {
					_ = os.WriteFile(dst, data, 0644)
					break
				}
			}
		}
	}

	if !fileExists(e.paths.NginxConfPath) {
		tpl, err := template.New("nginxmain").Parse(nginxWinMainConf)
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		err = tpl.Execute(&buf, map[string]string{
			"MimeTypes": filepath.ToSlash(filepath.Join(e.paths.NginxConfDir, "mime.types")),
			"AccessLog": filepath.ToSlash(filepath.Join(e.paths.LogsDir, "nginx", "access.log")),
			"ErrorLog":  filepath.ToSlash(filepath.Join(e.paths.LogsDir, "nginx", "error.log")),
			"SitesGlob": filepath.ToSlash(filepath.Join(e.paths.NginxSitesEnable, "*.conf")),
		})
		if err != nil {
			return err
		}
		if err := os.WriteFile(e.paths.NginxConfPath, buf.Bytes(), 0644); err != nil {
			return err
		}
	}
	return nil
}

// TestNginxConfig runs nginx.exe -t against our isolated configuration.
func (e *Engine) TestNginxConfig() error {
	bin := e.paths.FindTool("nginx")
	if bin == "" {
		return fmt.Errorf("nginx.exe belum terpasang")
	}
	if err := e.EnsureNginxBaseConfig(); err != nil {
		return err
	}
	cmd := exec.Command(bin, "-p", e.paths.NginxDir, "-c", e.paths.NginxConfPath, "-t")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("nginx -t gagal: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// StartNginx launches nginx.exe in foreground-style managed process (daemon off) or master mode.
func (e *Engine) StartNginx() error {
	bin := e.paths.FindTool("nginx")
	if bin == "" {
		return fmt.Errorf("nginx.exe belum terpasang")
	}
	if err := e.EnsureNginxBaseConfig(); err != nil {
		return err
	}
	if err := e.TestNginxConfig(); err != nil {
		return err
	}
	// Clear any orphaned nginx.exe outside procMgr so our managed process binds cleanly.
	if !e.procMgr.IsRunning("nginx") && isProcessRunningInDir(e.paths.NginxDir, "nginx.exe") {
		_ = e.StopNginx()
	}
	logPath := filepath.Join(e.paths.LogsDir, "nginx", "daemon.log")
	if err := e.procMgr.Start(
		"nginx",
		bin,
		[]string{"-p", e.paths.NginxDir, "-c", e.paths.NginxConfPath, "-g", "daemon off;"},
		e.paths.NginxDir,
		nil,
		logPath,
	); err != nil {
		return err
	}
	// Briefly verify nginx stayed alive (did not immediately exit on port conflict or config error).
	deadline := time.Now().Add(450 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !e.procMgr.IsRunning("nginx") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !e.procMgr.IsRunning("nginx") {
		snippet := strings.TrimSpace(e.procMgr.ReadLogs("nginx", logPath, 8))
		if snippet == "" {
			snippet = strings.TrimSpace(e.procMgr.ReadLogs("", filepath.Join(e.paths.LogsDir, "nginx", "error.log"), 8))
		}
		if snippet == "" {
			snippet = "proses nginx.exe langsung berhenti"
		}
		return fmt.Errorf("nginx gagal berjalan: %s", snippet)
	}
	return nil
}

// StopNginx gracefully quits or stops nginx.exe.
func (e *Engine) StopNginx() error {
	bin := e.paths.FindTool("nginx")
	if bin != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		cmd := exec.CommandContext(ctx, bin, "-p", e.paths.NginxDir, "-c", e.paths.NginxConfPath, "-s", "quit")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = cmd.Run()
		cancel()
	}
	err := e.procMgr.Stop("nginx")
	for _, pidFile := range e.nginxPIDFiles() {
		if data, rErr := os.ReadFile(pidFile); rErr == nil {
			if pidStr := strings.TrimSpace(string(data)); pidStr != "" {
				if _, aErr := strconv.Atoi(pidStr); aErr == nil {
					_, _ = runHiddenCmd("taskkill", "/F", "/T", "/PID", pidStr)
				}
			}
			_ = os.Remove(pidFile)
		}
	}
	terminateProcessesInDir(e.paths.NginxDir, "nginx.exe")
	return err
}

// ReloadOrStartNginx reloads nginx.exe if running, or starts it.
func (e *Engine) ReloadOrStartNginx() error {
	if !e.isNginxRunning() {
		return e.StartNginx()
	}
	bin := e.paths.FindTool("nginx")
	if bin == "" {
		return fmt.Errorf("nginx.exe belum terpasang")
	}
	out, err := runHiddenCmd(bin, "-p", e.paths.NginxDir, "-c", e.paths.NginxConfPath, "-s", "reload")
	if err != nil {
		_ = e.StopNginx()
		return e.StartNginx()
	}
	_ = out
	return nil
}

// PHPFastCGIPort maps a PHP minor version to a deterministic local TCP port.
func PHPFastCGIPort(phpVer string) int {
	clean := strings.TrimSpace(phpVer)
	switch clean {
	case "8.5":
		return 9085
	case "8.4":
		return 9084
	case "8.3":
		return 9083
	case "8.2":
		return 9082
	case "8.1":
		return 9081
	case "8.0":
		return 9080
	case "7.4":
		return 9074
	default:
		return 9000
	}
}

func phpProcKey(phpVer string) string {
	v := strings.TrimSpace(phpVer)
	if v == "" {
		v = "default"
	}
	return "php-cgi:" + v
}

// EnsurePHPCGIRunning starts php-cgi.exe -b 127.0.0.1:<port> for the given PHP version.
func (e *Engine) EnsurePHPCGIRunning(phpVer string) (int, error) {
	ver := strings.TrimSpace(phpVer)
	if ver == "" {
		ver = e.ActivePHPVersion()
	}
	if ver == "" {
		avail := e.listInstalledDirs("php")
		if len(avail) > 0 {
			ver = avail[0]
		}
	}
	port := PHPFastCGIPort(ver)
	key := phpProcKey(ver)
	if e.procMgr.IsRunning(key) {
		return port, nil
	}

	var cgiBin string
	if ver != "" {
		cand := filepath.Join(e.paths.ToolsDir, "php", ver, "php-cgi.exe")
		if fileExists(cand) {
			cgiBin = cand
		}
	}
	if cgiBin == "" {
		cgiBin = e.paths.FindTool("php-cgi")
	}
	if cgiBin == "" {
		return port, fmt.Errorf("php-cgi.exe untuk versi %q tidak ditemukan", ver)
	}

	dir := filepath.Dir(cgiBin)
	if isProcessRunningInDir(dir, "php-cgi.exe") {
		terminateProcessesInDir(dir, "php-cgi.exe")
	}
	logPath := filepath.Join(e.paths.LogsDir, "php-cgi-"+ver+".log")
	env := withEnvOverrides(os.Environ(), map[string]string{"PHP_FCGI_MAX_REQUESTS": "0"})
	if err := e.procMgr.Start(key, cgiBin, []string{"-b", fmt.Sprintf("127.0.0.1:%d", port)}, dir, env, logPath); err != nil {
		return port, err
	}
	time.Sleep(150 * time.Millisecond)
	if !e.procMgr.IsRunning(key) {
		snippet := strings.TrimSpace(e.procMgr.ReadLogs(key, logPath, 8))
		if snippet == "" {
			snippet = "proses php-cgi.exe langsung berhenti"
		}
		return port, fmt.Errorf("php-cgi %s gagal berjalan: %s", ver, snippet)
	}
	return port, nil
}

func (e *Engine) isAnyPHPCGIRunning() bool {
	if e.procMgr.IsPrefixRunning("php-cgi:") {
		return true
	}
	if e.procMgr.IsRunning(phpProcKey(e.ActivePHPVersion())) {
		return true
	}
	for _, v := range e.listInstalledDirs("php") {
		if e.procMgr.IsRunning(phpProcKey(v)) {
			return true
		}
	}
	return isProcessRunningInDir(filepath.Join(e.paths.ToolsDir, "php"), "php-cgi.exe")
}

func hasWindowsIPv6() bool {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// CreateSite creates or updates an Nginx VHost, optional php-cgi process, SSL cert, and hosts entry.
func (e *Engine) CreateSite(opts CreateSiteOptions) error {
	domain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(opts.Domain), "."))
	if err := site.ValidateDomain(domain); err != nil {
		return err
	}
	if err := e.paths.EnsureBaseDirs(); err != nil {
		return err
	}

	fw := strings.ToLower(strings.TrimSpace(opts.Framework))
	if fw == "" {
		fw = "laravel"
	}

	useReverseProxy := site.UsesReverseProxy(fw)
	if useReverseProxy {
		if err := e.ValidateSiteProxyTarget(fw, opts.ProxyPort, domain); err != nil {
			return err
		}
	}

	isManagedApp := store.IsManagedAppFramework(fw)
	rawRoot := strings.TrimSpace(opts.RootPath)
	rootPath := ""
	effectiveRoot := ""
	switch {
	case fw == "proxy":
		if rawRoot != "" {
			cleanRoot, err := siteapp.ValidateProjectDir(rawRoot)
			if err != nil {
				return err
			}
			rootPath = cleanRoot
			effectiveRoot = cleanRoot
		}
	case isManagedApp:
		cleanRoot, err := siteapp.ValidateProjectDir(rawRoot)
		if err != nil {
			return fmt.Errorf("direktori proyek tidak valid: %w", err)
		}
		fi, statErr := os.Stat(cleanRoot)
		if statErr != nil || !fi.IsDir() {
			return fmt.Errorf("direktori proyek tidak ditemukan: %s", cleanRoot)
		}
		rootPath = cleanRoot
		effectiveRoot = cleanRoot
	default:
		if rawRoot == "" || rawRoot == "." {
			rootPath = filepath.Join(e.paths.WebRootBase, domain)
		} else {
			cleanRoot, err := siteapp.ValidateProjectDir(rawRoot)
			if err != nil {
				return fmt.Errorf("root_path tidak valid: %w", err)
			}
			rootPath = cleanRoot
		}
		effectiveRoot = rootPath
		if fw == "laravel" || fw == "symfony" || fw == "ci4" {
			effectiveRoot = filepath.Join(rootPath, "public")
		}
		if err := os.MkdirAll(effectiveRoot, 0755); err != nil {
			return fmt.Errorf("gagal membuat direktori root %s: %w", effectiveRoot, err)
		}
		idxPHP := filepath.Join(effectiveRoot, "index.php")
		idxHTML := filepath.Join(effectiveRoot, "index.html")
		if fw == "static" {
			if !fileExists(idxHTML) {
				_ = os.WriteFile(idxHTML, []byte(fmt.Sprintf("<h1>Selamat Datang di %s</h1><p>Ditenagai oleh wdev-win & Nginx.</p>", domain)), 0644)
			}
		} else if !fileExists(idxPHP) && !fileExists(idxHTML) {
			_ = os.WriteFile(idxPHP, []byte(fmt.Sprintf("<?php echo '<h1>Selamat Datang di %s</h1><p>PHP ' . phpversion() . ' via wdev-win</p>';", domain)), 0644)
		}
	}

	phpVer := strings.TrimSpace(opts.PHPVersion)
	if useReverseProxy || fw == "static" {
		phpVer = ""
	}
	fastcgiPass := "127.0.0.1:9000"
	if !useReverseProxy && fw != "static" {
		port, pErr := e.EnsurePHPCGIRunning(phpVer)
		if pErr == nil {
			fastcgiPass = fmt.Sprintf("127.0.0.1:%d", port)
		} else {
			fastcgiPass = fmt.Sprintf("127.0.0.1:%d", PHPFastCGIPort(phpVer))
		}
	}

	certFile := filepath.Join(e.paths.CertsDir, domain+".pem")
	keyFile := filepath.Join(e.paths.CertsDir, domain+"-key.pem")
	sslEnabled := opts.SSLEnabled
	if sslEnabled {
		if err := e.GenerateLocalSSL(domain, opts.ServerAliases...); err != nil {
			sslEnabled = false
		}
	}

	serverNames := domain
	seenAlias := map[string]bool{domain: true}
	for _, a := range opts.ServerAliases {
		cleanA := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(a), "."))
		if cleanA != "" && !seenAlias[cleanA] {
			if err := site.ValidateDomain(cleanA); err != nil {
				return fmt.Errorf("alias domain tidak valid (%s): %w", a, err)
			}
			seenAlias[cleanA] = true
			serverNames += " " + cleanA
		}
	}

	tpl, err := template.New("vhost").Parse(nginxWinVHostTpl)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	err = tpl.Execute(&buf, map[string]any{
		"ServerNames":     serverNames,
		"SSLEnabled":      sslEnabled,
		"IPv6Enabled":     hasWindowsIPv6(),
		"CertFile":        filepath.ToSlash(certFile),
		"KeyFile":         filepath.ToSlash(keyFile),
		"AccessLog":       filepath.ToSlash(filepath.Join(e.paths.LogsDir, "nginx", domain+"-access.log")),
		"ErrorLog":        filepath.ToSlash(filepath.Join(e.paths.LogsDir, "nginx", domain+"-error.log")),
		"UseReverseProxy": useReverseProxy,
		"Framework":       fw,
		"ProxyPort":       opts.ProxyPort,
		"EffectiveRoot":   filepath.ToSlash(effectiveRoot),
		"FastCGIParams":   filepath.ToSlash(filepath.Join(e.paths.NginxConfDir, "fastcgi_params")),
		"PHPFastCGIPass":  fastcgiPass,
	})
	if err != nil {
		return err
	}

	availPath := filepath.Join(e.paths.NginxSitesAvail, domain+".conf")
	enablePath := filepath.Join(e.paths.NginxSitesEnable, domain+".conf")
	prevAvail, prevAvailErr := os.ReadFile(availPath)
	prevEnable, prevEnableErr := os.ReadFile(enablePath)

	if err := os.WriteFile(availPath, buf.Bytes(), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(enablePath, buf.Bytes(), 0644); err != nil {
		return err
	}

	if e.paths.FindTool("nginx") != "" {
		if err := e.TestNginxConfig(); err != nil {
			if prevAvailErr == nil {
				_ = os.WriteFile(availPath, prevAvail, 0644)
			} else {
				_ = os.Remove(availPath)
			}
			if prevEnableErr == nil {
				_ = os.WriteFile(enablePath, prevEnable, 0644)
			} else {
				_ = os.Remove(enablePath)
			}
			return err
		}
		_ = e.ReloadOrStartNginx()
	}

	// *.localhost resolves automatically on Windows 10/11 without modifying hosts.
	if !opts.SkipHosts && (opts.AddHosts || !strings.HasSuffix(domain, ".localhost")) {
		_ = e.AddHostsEntry(domain)
	}

	sslProvider := ""
	if sslEnabled {
		sslProvider = "local"
	}
	return e.store.SaveSite(store.SiteRecord{
		Domain:      domain,
		RootPath:    rootPath,
		PHPVersion:  phpVer,
		Framework:   fw,
		ProxyPort:   opts.ProxyPort,
		SSLEnabled:  sslEnabled,
		SSLProvider: sslProvider,
	})
}

func (e *Engine) findStoredSite(domain string) (store.SiteRecord, bool) {
	sites, err := e.store.ListSites()
	if err != nil {
		return store.SiteRecord{}, false
	}
	for _, s := range sites {
		if strings.EqualFold(s.Domain, domain) {
			return s, true
		}
	}
	return store.SiteRecord{}, false
}

// DeleteSite removes a VHost configuration, optional hosts entry, and database record.
func (e *Engine) DeleteSite(domain string) error {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	_ = e.StopApp(clean)
	_ = e.store.DeleteSiteApp(clean)
	_ = os.Remove(filepath.Join(e.paths.NginxSitesEnable, clean+".conf"))
	_ = os.Remove(filepath.Join(e.paths.NginxSitesAvail, clean+".conf"))
	_ = e.RemoveHostsEntry(clean)
	if e.isNginxRunning() {
		_ = e.ReloadOrStartNginx()
	}
	return e.store.DeleteSite(clean)
}

func (e *Engine) appRuntimeSnapshot(domain string, a *store.SiteAppRecord) *SiteAppRuntimeSnapshot {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if a == nil {
		if stored, err := e.store.GetSiteApp(clean); err == nil && stored != nil {
			a = stored
		}
	}
	svcName := "wdev-app-" + clean
	autoStart := false
	if a != nil {
		if strings.TrimSpace(a.ServiceName) != "" {
			svcName = a.ServiceName
		}
		autoStart = a.AutoStart
	}
	snap := e.procMgr.Snapshot("app:" + clean)
	state := "inactive"
	sub := "dead"
	if snap.Running {
		state = "active"
		sub = "running"
	}
	return &SiteAppRuntimeSnapshot{
		ServiceName: svcName,
		UnitExists:  a != nil,
		ActiveState: state,
		SubState:    sub,
		Enabled:     autoStart,
		MainPID:     snap.PID,
		MemoryBytes: snap.MemoryBytes,
		StartedAt:   snap.StartedAt,
	}
}

func (e *Engine) buildSiteView(r store.SiteRecord, app *store.SiteAppRecord) SiteView {
	v := SiteView{
		Domain:      r.Domain,
		RootPath:    r.RootPath,
		PHPVersion:  r.PHPVersion,
		Framework:   r.Framework,
		ProxyPort:   r.ProxyPort,
		SSLEnabled:  r.SSLEnabled,
		SSLProvider: r.SSLProvider,
		ExposedTo:   r.ExposedTo,
		CreatedAt:   r.CreatedAt.Format(time.RFC3339),
	}
	if r.SSLEnabled {
		certPath := filepath.Join(e.paths.CertsDir, r.Domain+".pem")
		if pemBytes, rErr := os.ReadFile(certPath); rErr == nil {
			if exp, pErr := site.ParseCertificateExpiry(pemBytes); pErr == nil {
				expUTC := exp.UTC()
				days := int(math.Floor(time.Until(expUTC).Hours() / 24))
				v.SSLExpiresAt = &expUTC
				v.SSLDaysLeft = &days
			}
		}
	}
	if app != nil {
		appCopy := *app
		v.App = &appCopy
		v.AppStatus = e.appRuntimeSnapshot(r.Domain, &appCopy)
	}
	return v
}

// GetSiteView returns a single stored VHost enriched with SSL expiry and Managed App runtime metrics.
func (e *Engine) GetSiteView(domain string) (SiteView, bool) {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	r, ok := e.findStoredSite(clean)
	if !ok {
		return SiteView{}, false
	}
	app, _ := e.store.GetSiteApp(clean)
	return e.buildSiteView(r, app), true
}

// ListSites returns all stored VHosts enriched with SSL expiry and Managed App runtime metrics.
func (e *Engine) ListSites() ([]SiteView, error) {
	records, err := e.store.ListSites()
	if err != nil {
		return nil, err
	}
	appMap := make(map[string]store.SiteAppRecord)
	if apps, aErr := e.store.ListSiteApps(); aErr == nil {
		for _, a := range apps {
			appMap[strings.ToLower(a.Domain)] = a
		}
	}

	out := make([]SiteView, 0, len(records))
	for _, r := range records {
		var appPtr *store.SiteAppRecord
		if a, ok := appMap[strings.ToLower(r.Domain)]; ok {
			appCopy := a
			appPtr = &appCopy
		}
		out = append(out, e.buildSiteView(r, appPtr))
	}
	return out, nil
}

// GenerateLocalSSL creates a trusted local certificate via mkcert.exe (with wildcard alias)
// or falls back to a Pure-Go ECDSA self-signed certificate with SANs.
func (e *Engine) GenerateLocalSSL(domain string, aliases ...string) error {
	clean := strings.ToLower(strings.TrimSpace(domain))
	if err := site.ValidateDomain(clean); err != nil {
		return err
	}
	_ = os.MkdirAll(e.paths.CertsDir, 0755)
	certFile := filepath.Join(e.paths.CertsDir, clean+".pem")
	keyFile := filepath.Join(e.paths.CertsDir, clean+"-key.pem")

	domains := []string{clean, "*." + clean}
	for _, a := range aliases {
		ca := strings.ToLower(strings.TrimSpace(a))
		if ca != "" && ca != clean {
			domains = append(domains, ca)
		}
	}

	if mkcertBin := e.paths.FindTool("mkcert"); mkcertBin != "" {
		args := append([]string{"-cert-file", certFile, "-key-file", keyFile, "--"}, domains...)
		cmd := exec.Command(mkcertBin, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		cmd.Env = append(os.Environ(), "CAROOT="+e.paths.CARootDir)
		if err := cmd.Run(); err == nil && fileExists(certFile) && fileExists(keyFile) {
			return nil
		}
	}

	// Pure-Go ECDSA P-256 self-signed fallback with SANs (works without openssl.exe).
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: clean},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     domains,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certFile, certPEM, 0644); err != nil {
		return err
	}
	return os.WriteFile(keyFile, keyPEM, 0600)
}

// AddHostsEntry adds 127.0.0.1 <domain> to Windows hosts file if writable.
func (e *Engine) AddHostsEntry(domain string) error {
	clean := strings.ToLower(strings.TrimSpace(domain))
	if clean == "" || e.paths.HostsFile == "" {
		return nil
	}
	data, err := os.ReadFile(e.paths.HostsFile)
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`(?m)^[ \t]*127\.0\.0\.1[ \t]+.*\b` + regexp.QuoteMeta(clean) + `\b.*$`)
	if re.Match(data) {
		return nil
	}
	line := fmt.Sprintf("127.0.0.1\t%s\t# wdev-win\r\n", clean)
	content := string(data)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\r\n"
	}
	content += line
	return os.WriteFile(e.paths.HostsFile, []byte(content), 0644)
}

// RemoveHostsEntry removes wdev-win entries for domain from Windows hosts file.
func (e *Engine) RemoveHostsEntry(domain string) error {
	clean := strings.ToLower(strings.TrimSpace(domain))
	if clean == "" || e.paths.HostsFile == "" {
		return nil
	}
	data, err := os.ReadFile(e.paths.HostsFile)
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	var kept []string
	for _, l := range lines {
		if strings.Contains(l, "# wdev-win") && strings.Contains(strings.ToLower(l), clean) {
			continue
		}
		kept = append(kept, l)
	}
	return os.WriteFile(e.paths.HostsFile, []byte(strings.Join(kept, "\r\n")), 0644)
}

// SyncHostsAndSSL reconciles Windows hosts entries (for non-.localhost domains), missing SSL certs, and Nginx.
func (e *Engine) SyncHostsAndSSL(cb LogCallback) error {
	if cb == nil {
		cb = func(string) {}
	}
	sites, err := e.store.ListSites()
	if err != nil {
		return err
	}
	cb(fmt.Sprintf("==> Menyelaraskan %d Virtual Host (hosts & SSL)...", len(sites)))
	var hostsErrCount int
	for _, s := range sites {
		if s.SSLEnabled {
			certFile := filepath.Join(e.paths.CertsDir, s.Domain+".pem")
			keyFile := filepath.Join(e.paths.CertsDir, s.Domain+"-key.pem")
			if !fileExists(certFile) || !fileExists(keyFile) {
				if sslErr := e.GenerateLocalSSL(s.Domain); sslErr != nil {
					cb(fmt.Sprintf("  [WARN] SSL %s gagal dibuat: %v", s.Domain, sslErr))
				} else {
					cb(fmt.Sprintf("  ✓ Sertifikat SSL dibuat untuk %s", s.Domain))
				}
			}
		}
		if !strings.HasSuffix(strings.ToLower(s.Domain), ".localhost") {
			if hErr := e.AddHostsEntry(s.Domain); hErr != nil {
				hostsErrCount++
				cb(fmt.Sprintf("  [WARN] Gagal menulis hosts untuk %s (%v) — jalankan sebagai Administrator atau gunakan akhiran .localhost", s.Domain, hErr))
			} else {
				cb(fmt.Sprintf("  ✓ Hosts tersinkron untuk %s", s.Domain))
			}
		}
	}
	if e.paths.FindTool("nginx") != "" {
		if err := e.TestNginxConfig(); err != nil {
			return err
		}
		if err := e.ReloadOrStartNginx(); err != nil {
			cb(fmt.Sprintf("  [WARN] Reload Nginx: %v", err))
		} else {
			cb("  ✓ Konfigurasi Nginx valid & dimuat ulang")
		}
	}
	if hostsErrCount == 0 {
		cb("✓ Sinkronisasi Hosts & SSL selesai")
	}
	return nil
}

// ManagedAppOptions describes parameters to configure a Managed App (Node.js/Go/Rust) on Windows.
type ManagedAppOptions struct {
	Domain           string
	Runtime          string
	WorkingDir       string
	BuildCommand     string
	StartCommand     string
	Port             int
	AutoStart        bool
	UseProjectEnv    bool
	ImportProjectEnv bool
	InitialEnvRaw    string
	InitialEnv       map[string]string
	StartNow         bool
}

// SaveAppEnvResult summarizes saved .env state and any port sync performed.
type SaveAppEnvResult struct {
	EnvFile    string             `json:"env_file"`
	Entries    []siteapp.EnvEntry `json:"entries"`
	Raw        string             `json:"raw"`
	Restarted  bool               `json:"restarted"`
	PortSynced int                `json:"port_synced,omitempty"`
}

func (e *Engine) panelPortNumber() int {
	if e != nil && e.cfg != nil {
		if p, err := strconv.Atoi(strings.TrimSpace(e.cfg.HTTPPort)); err == nil && p > 0 && p <= 65535 {
			return p
		}
	}
	return 3200
}

func (e *Engine) reservedSitePortsMap() map[int]string {
	reserved := map[int]string{
		5432: "PostgreSQL",
		6379: "Redis",
	}
	if pgVer := e.ActivePostgresVersion(); pgVer != "" {
		if pgPort := e.PostgresPort(pgVer); pgPort > 0 {
			reserved[pgPort] = "PostgreSQL"
		}
	}
	if redisPort := e.RedisPort(); redisPort > 0 {
		reserved[redisPort] = "Redis"
	}
	if panelPort := e.panelPortNumber(); panelPort > 0 {
		reserved[panelPort] = "Panel wdev"
	}
	return reserved
}

// ValidateSiteProxyTarget ensures reverse-proxy and Managed App ports are valid, non-reserved, and non-conflicting.
func (e *Engine) ValidateSiteProxyTarget(framework string, proxyPort int, existingDomain string) error {
	if !site.UsesReverseProxy(framework) {
		return nil
	}
	if proxyPort <= 0 || proxyPort > 65535 {
		return fmt.Errorf("port proxy tidak valid: %d", proxyPort)
	}
	cleanExisting := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(existingDomain), "."))
	if panelPort := e.panelPortNumber(); panelPort > 0 && proxyPort == panelPort {
		return fmt.Errorf("port %d digunakan oleh panel wdev; pilih port aplikasi lain", proxyPort)
	}
	reserved := e.reservedSitePortsMap()
	if svc, blocked := reserved[proxyPort]; blocked {
		return fmt.Errorf("port proxy %d dicadangkan untuk layanan internal (%s) dan tidak dapat dipakai Virtual Host", proxyPort, svc)
	}
	if e.store != nil {
		if sites, err := e.store.ListSites(); err == nil {
			for _, st := range sites {
				if cleanExisting != "" && strings.EqualFold(st.Domain, cleanExisting) {
					continue
				}
				if site.UsesReverseProxy(st.Framework) && st.ProxyPort == proxyPort {
					return fmt.Errorf("port lokal %d sudah digunakan oleh Virtual Host %s", proxyPort, st.Domain)
				}
			}
		}
		if apps, err := e.store.ListSiteApps(); err == nil {
			for _, a := range apps {
				if cleanExisting != "" && strings.EqualFold(a.Domain, cleanExisting) {
					continue
				}
				if a.Port == proxyPort {
					return fmt.Errorf("port lokal %d sudah digunakan oleh Managed App %s", proxyPort, a.Domain)
				}
			}
		}
	}
	return nil
}

// DetectProjectEnvPort reads PORT from <workingDir>/.env when present and valid.
func (e *Engine) DetectProjectEnvPort(workingDir string) int {
	clean := strings.TrimSpace(workingDir)
	if clean == "" {
		return 0
	}
	entries, _, err := siteapp.ReadEnvFile(filepath.Join(filepath.Clean(clean), ".env"))
	if err != nil {
		return 0
	}
	return siteapp.FindEnvPort(entries)
}

// SuggestFreePort delegates to shared siteapp.SuggestFreePort excluding stored app/site and reserved ports.
func (e *Engine) SuggestFreePort() (int, error) {
	used := make(map[int]bool)
	if e.store != nil {
		if apps, err := e.store.ListSiteApps(); err == nil {
			for _, a := range apps {
				if a.Port > 0 {
					used[a.Port] = true
				}
			}
		}
		if sites, err := e.store.ListSites(); err == nil {
			for _, s := range sites {
				if s.ProxyPort > 0 {
					used[s.ProxyPort] = true
				}
			}
		}
	}
	reserved := make(map[int]bool)
	for p := range e.reservedSitePortsMap() {
		reserved[p] = true
	}
	return siteapp.SuggestFreePort(used, reserved)
}

// UpsertManagedApp saves Managed App config and starts it inside a Windows Job Object when autoStart is true.
func (e *Engine) UpsertManagedApp(domain, runtime, workingDir, buildCmd, startCmd string, port int, autoStart, useProjEnv bool, initialEnv map[string]string) (*store.SiteAppRecord, error) {
	return e.UpsertManagedAppWithOptions(ManagedAppOptions{
		Domain:        domain,
		Runtime:       runtime,
		WorkingDir:    workingDir,
		BuildCommand:  buildCmd,
		StartCommand:  startCmd,
		Port:          port,
		AutoStart:     autoStart,
		UseProjectEnv: useProjEnv,
		InitialEnv:    initialEnv,
		StartNow:      autoStart,
	})
}

// UpsertManagedAppWithOptions validates, persists, syncs .env, and optionally starts a Managed App.
func (e *Engine) UpsertManagedAppWithOptions(opts ManagedAppOptions) (*store.SiteAppRecord, error) {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(opts.Domain), "."))
	if err := site.ValidateDomain(clean); err != nil {
		return nil, err
	}
	rt := strings.ToLower(strings.TrimSpace(opts.Runtime))
	if !store.IsManagedAppFramework(rt) {
		return nil, fmt.Errorf("runtime tidak didukung: %q (gunakan nodejs, go, atau rust)", rt)
	}
	cleanDir, err := siteapp.ValidateProjectDir(opts.WorkingDir)
	if err != nil {
		return nil, fmt.Errorf("working_dir tidak valid: %w", err)
	}
	fi, statErr := os.Stat(cleanDir)
	if statErr != nil || !fi.IsDir() {
		return nil, fmt.Errorf("direktori proyek tidak ditemukan: %s", cleanDir)
	}

	buildCmd := strings.TrimSpace(opts.BuildCommand)
	if len(buildCmd) > 1024 || strings.ContainsAny(buildCmd, "\r\n\x00") {
		return nil, fmt.Errorf("build_command tidak valid")
	}
	startCmd := strings.TrimSpace(opts.StartCommand)
	if startCmd == "" {
		return nil, fmt.Errorf("start_command wajib diisi untuk Managed App")
	}
	if len(startCmd) > 1024 || strings.ContainsAny(startCmd, "\r\n\x00") {
		return nil, fmt.Errorf("start_command tidak valid")
	}

	port := opts.Port
	if port <= 0 {
		if envPort := e.DetectProjectEnvPort(cleanDir); envPort > 0 && e.ValidateSiteProxyTarget(rt, envPort, clean) == nil {
			port = envPort
		} else {
			p, pErr := e.SuggestFreePort()
			if pErr != nil {
				return nil, pErr
			}
			port = p
		}
	}
	if err := e.ValidateSiteProxyTarget(rt, port, clean); err != nil {
		return nil, err
	}

	envPath := filepath.Join(e.cfg.WdevEtc, "apps", clean+".env")
	if opts.UseProjectEnv {
		envPath = filepath.Join(cleanDir, ".env")
		if err := syncWindowsProjectEnvFile(envPath, port, opts.InitialEnvRaw); err != nil {
			return nil, err
		}
	} else {
		if err := syncWindowsManagedEnvFile(envPath, filepath.Join(cleanDir, ".env"), port, opts.ImportProjectEnv, opts.InitialEnvRaw, opts.InitialEnv); err != nil {
			return nil, err
		}
	}

	rec := store.SiteAppRecord{
		Domain:        clean,
		Runtime:       rt,
		WorkingDir:    cleanDir,
		BuildCommand:  buildCmd,
		StartCommand:  startCmd,
		Port:          port,
		RunUser:       "local",
		AutoStart:     opts.AutoStart,
		ServiceName:   "wdev-app-" + clean,
		EnvFile:       envPath,
		UseProjectEnv: opts.UseProjectEnv,
	}
	if err := e.store.SaveSiteApp(rec); err != nil {
		return nil, err
	}
	if opts.StartNow {
		if sErr := e.StartApp(clean); sErr != nil {
			return nil, sErr
		}
	}
	return e.store.GetSiteApp(clean)
}

func syncWindowsProjectEnvFile(envPath string, port int, initialEnvRaw string) error {
	if strings.TrimSpace(initialEnvRaw) != "" {
		if _, err := siteapp.ParseEnvContent(initialEnvRaw); err != nil {
			return fmt.Errorf("isi .env tidak valid: %w", err)
		}
		content := siteapp.EnsurePortInRawEnv(initialEnvRaw, port)
		return os.WriteFile(envPath, []byte(content), 0600)
	}
	if data, err := os.ReadFile(envPath); err == nil {
		updated, changed := siteapp.UpsertPortInRawEnv(string(data), port)
		if !changed {
			return nil
		}
		return os.WriteFile(envPath, []byte(updated), 0600)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("gagal membaca .env proyek %s: %w", envPath, err)
	}
	return os.WriteFile(envPath, []byte(fmt.Sprintf("PORT=%d\n", port)), 0600)
}

func syncWindowsManagedEnvFile(envPath, projectEnvPath string, port int, importProjectEnv bool, initialEnvRaw string, initialEnv map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(envPath), 0755); err != nil {
		return err
	}
	var entries []siteapp.EnvEntry
	switch {
	case strings.TrimSpace(initialEnvRaw) != "":
		parsed, err := siteapp.ParseEnvContent(initialEnvRaw)
		if err != nil {
			return fmt.Errorf("isi .env awal tidak valid: %w", err)
		}
		entries = parsed
	case len(initialEnv) > 0:
		for k, v := range initialEnv {
			entries = append(entries, siteapp.EnvEntry{Key: k, Value: v})
		}
	case importProjectEnv && fileExists(projectEnvPath):
		if parsed, _, err := siteapp.ReadEnvFile(projectEnvPath); err == nil {
			entries = parsed
		}
	case fileExists(envPath):
		if parsed, _, err := siteapp.ReadEnvFile(envPath); err == nil {
			entries = parsed
		}
	}
	entries = siteapp.UpsertPortInEnvEntries(entries, port)
	serialized, err := siteapp.SerializeEnvEntries(entries)
	if err != nil {
		return err
	}
	return os.WriteFile(envPath, []byte(serialized), 0600)
}

func (e *Engine) buildManagedAppEnv(app *store.SiteAppRecord) []string {
	overrides := canonicalProcessEnvMap(e.paths)
	if merged := mergeProcessPath(e.paths, os.Getenv("PATH")); merged != "" {
		overrides["PATH"] = merged
	}
	if app != nil && (strings.EqualFold(app.Runtime, siteapp.RuntimeRust) || commandUsesCargoOrRustup(app.BuildCommand)) {
		if e.paths.FindTool("nasm") == "" && strings.TrimSpace(os.Getenv("AWS_LC_SYS_PREBUILT_NASM")) == "" {
			overrides["AWS_LC_SYS_PREBUILT_NASM"] = "1"
		}
	}
	env := withEnvOverrides(withoutEnvKeys(os.Environ(), "RUSTUP_TOOLCHAIN"), overrides)
	if app != nil {
		if entries, _, rErr := siteapp.ReadEnvFile(app.EnvFile); rErr == nil && len(entries) > 0 {
			dotEnv := make(map[string]string, len(entries))
			for _, ent := range entries {
				if k := strings.TrimSpace(ent.Key); k != "" {
					dotEnv[k] = ent.Value
				}
			}
			if len(dotEnv) > 0 {
				env = withEnvOverrides(env, dotEnv)
			}
		}
		if app.Port > 0 {
			env = withEnvOverrides(env, map[string]string{"PORT": strconv.Itoa(app.Port)})
		}
	}
	return env
}

func expandWindowsPortVars(cmdStr string, port int) string {
	if port <= 0 {
		return cmdStr
	}
	return portPlaceholderRe.ReplaceAllString(cmdStr, strconv.Itoa(port))
}

func normalizeWindowsCommand(rawCmd, workDir string) string {
	trimmed := strings.TrimSpace(rawCmd)
	if !strings.HasPrefix(trimmed, "./") && !strings.HasPrefix(trimmed, `.\`) {
		return trimmed
	}
	parts := strings.SplitN(trimmed, " ", 2)
	head := parts[0]
	winRel := filepath.FromSlash(head)
	if strings.TrimSpace(workDir) != "" {
		candidateExe := filepath.Join(workDir, winRel+".exe")
		candidateRaw := filepath.Join(workDir, winRel)
		if !strings.HasSuffix(strings.ToLower(winRel), ".exe") {
			rawInfo, rawErr := os.Stat(candidateRaw)
			exeInfo, exeErr := os.Stat(candidateExe)
			switch {
			case exeErr == nil && !exeInfo.IsDir() && (rawErr != nil || rawInfo.IsDir() || exeInfo.ModTime().After(rawInfo.ModTime())):
				winRel += ".exe"
			case rawErr != nil &&
				(strings.HasPrefix(head, "./target/") || strings.HasPrefix(head, "./bin/") ||
					strings.HasPrefix(head, `.\target\`) || strings.HasPrefix(head, `.\bin\`)):
				winRel += ".exe"
			}
		}
	}
	if len(parts) == 2 {
		return winRel + " " + parts[1]
	}
	return winRel
}

func isWindowsPEFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [2]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	return magic[0] == 'M' && magic[1] == 'Z'
}

func ensureWindowsPEExeAlias(cand string) (string, bool) {
	if !isWindowsPEFile(cand) {
		return "", false
	}
	exeCand := cand + ".exe"
	srcInfo, err := os.Stat(cand)
	if err != nil {
		return "", false
	}
	if dstInfo, dErr := os.Stat(exeCand); dErr == nil &&
		dstInfo.Size() == srcInfo.Size() &&
		dstInfo.ModTime().Equal(srcInfo.ModTime()) {
		return exeCand, true
	}
	if err := copySingleFile(cand, exeCand); err != nil {
		return "", false
	}
	_ = os.Chtimes(exeCand, srcInfo.ModTime(), srcInfo.ModTime())
	return exeCand, true
}

func resolveDirectWindowsBinary(cmdStr, workDir string) (string, []string, bool) {
	if strings.ContainsAny(cmdStr, "|&;<>\"'\t\r\n") {
		return "", nil, false
	}
	fields := strings.Fields(cmdStr)
	if len(fields) == 0 {
		return "", nil, false
	}
	head := fields[0]
	if !strings.ContainsAny(head, `/\`) && !filepath.IsAbs(head) {
		return "", nil, false
	}
	cand := filepath.FromSlash(head)
	if !filepath.IsAbs(cand) && strings.TrimSpace(workDir) != "" {
		cand = filepath.Join(workDir, cand)
	}
	cand = filepath.Clean(cand)
	if !fileExists(cand) {
		return "", nil, false
	}
	low := strings.ToLower(cand)
	if strings.HasSuffix(low, ".cmd") || strings.HasSuffix(low, ".bat") {
		return "", nil, false
	}
	if strings.HasSuffix(low, ".exe") {
		return cand, fields[1:], true
	}
	if exeCand, ok := ensureWindowsPEExeAlias(cand); ok {
		return exeCand, fields[1:], true
	}
	return "", nil, false
}

func commandUsesCargoOrRustup(cmdStr string) bool {
	low := strings.ToLower(cmdStr)
	for _, f := range strings.FieldsFunc(low, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '&' || r == '|' || r == ';' || r == '"' || r == '\''
	}) {
		base := strings.TrimSuffix(filepath.Base(f), ".exe")
		if base == "cargo" || base == "rustc" || base == "rustup" {
			return true
		}
	}
	return false
}

func (e *Engine) StartApp(domain string) error {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	app, err := e.store.GetSiteApp(clean)
	if err != nil {
		return err
	}
	env := e.buildManagedAppEnv(app)
	startCmd := expandWindowsPortVars(normalizeWindowsCommand(app.StartCommand, app.WorkingDir), app.Port)
	logPath := filepath.Join(e.paths.LogsDir, "apps", clean+".log")

	key := "app:" + clean
	if binPath, args, ok := resolveDirectWindowsBinary(startCmd, app.WorkingDir); ok {
		err = e.procMgr.Start(key, binPath, args, app.WorkingDir, env, logPath)
	} else {
		err = e.procMgr.Start(key, "cmd.exe", []string{"/c", startCmd}, app.WorkingDir, env, logPath)
	}
	if err != nil {
		return err
	}

	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !e.procMgr.IsRunning(key) {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !e.procMgr.IsRunning(key) {
		snippet := strings.TrimSpace(e.procMgr.ReadLogs(key, logPath, 8))
		if snippet == "" {
			snippet = "proses aplikasi berhenti segera setelah dijalankan"
		}
		return fmt.Errorf("aplikasi %s gagal berjalan: %s", clean, snippet)
	}
	return nil
}

func (e *Engine) StopApp(domain string) error {
	return e.procMgr.Stop("app:" + strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), ".")))
}

func (e *Engine) RestartApp(domain string) error {
	_ = e.StopApp(domain)
	return e.StartApp(domain)
}

// ControlApp applies start/stop/restart/enable/disable actions to a Windows Managed App.
func (e *Engine) ControlApp(domain, action string) (*SiteAppRuntimeSnapshot, error) {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	app, err := e.store.GetSiteApp(clean)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, fmt.Errorf("aplikasi terkelola untuk domain %s tidak ditemukan", clean)
	}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "start":
		err = e.StartApp(clean)
	case "stop":
		err = e.StopApp(clean)
	case "restart":
		err = e.RestartApp(clean)
	case "enable":
		app.AutoStart = true
		err = e.store.SaveSiteApp(*app)
	case "disable":
		app.AutoStart = false
		err = e.store.SaveSiteApp(*app)
	default:
		return nil, fmt.Errorf("aksi app tidak valid: %s", action)
	}
	if err != nil {
		return nil, err
	}
	updated, _ := e.store.GetSiteApp(clean)
	return e.appRuntimeSnapshot(clean, updated), nil
}

// GetAppEnv reads the active .env file for a Managed App (falling back to PORT=<port> if missing).
func (e *Engine) GetAppEnv(domain string) (envFile string, useProjectEnv bool, entries []siteapp.EnvEntry, raw string, err error) {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	app, err := e.store.GetSiteApp(clean)
	if err != nil {
		return "", false, nil, "", err
	}
	if app == nil {
		return "", false, nil, "", fmt.Errorf("aplikasi terkelola %s tidak ditemukan", clean)
	}
	envPath := strings.TrimSpace(app.EnvFile)
	if envPath == "" {
		envPath = filepath.Join(e.cfg.WdevEtc, "apps", clean+".env")
	}
	entries, raw, readErr := siteapp.ReadEnvFile(envPath)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return envPath, app.UseProjectEnv, siteapp.UpsertPortInEnvEntries(nil, app.Port), fmt.Sprintf("PORT=%d\n", app.Port), nil
		}
		return envPath, app.UseProjectEnv, nil, raw, readErr
	}
	return envPath, app.UseProjectEnv, entries, raw, nil
}

// SaveAppEnv saves Managed App .env, syncs any PORT change to VHost & Nginx, and restarts if needed.
func (e *Engine) SaveAppEnv(domain string, entries []siteapp.EnvEntry, raw *string, mode string, restart bool) (*SaveAppEnvResult, error) {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	app, err := e.store.GetSiteApp(clean)
	if err != nil {
		return nil, err
	}
	if app == nil {
		return nil, fmt.Errorf("aplikasi terkelola %s tidak ditemukan", clean)
	}

	isRaw := strings.EqualFold(strings.TrimSpace(mode), "raw") || (raw != nil && len(entries) == 0)
	var finalContent string
	var parsedEntries []siteapp.EnvEntry

	if isRaw {
		rawText := ""
		if raw != nil {
			rawText = *raw
		}
		parsedEntries, err = siteapp.ParseEnvContent(rawText)
		if err != nil {
			return nil, err
		}
		finalContent = strings.ReplaceAll(rawText, "\r\n", "\n")
		if finalContent != "" && !strings.HasSuffix(finalContent, "\n") {
			finalContent += "\n"
		}
		if !app.UseProjectEnv && siteapp.FindEnvPort(parsedEntries) == 0 {
			finalContent = siteapp.EnsurePortInRawEnv(finalContent, app.Port)
			parsedEntries, _ = siteapp.ParseEnvContent(finalContent)
		}
	} else {
		parsedEntries = entries
		if !app.UseProjectEnv || siteapp.FindEnvPort(parsedEntries) == 0 {
			parsedEntries = siteapp.UpsertPortInEnvEntries(parsedEntries, app.Port)
		}
		finalContent, err = siteapp.SerializeEnvEntries(parsedEntries)
		if err != nil {
			return nil, err
		}
	}

	requestedPort := siteapp.FindEnvPort(parsedEntries)
	portChanged := requestedPort > 0 && requestedPort != app.Port
	if portChanged {
		if vErr := e.ValidateSiteProxyTarget(app.Runtime, requestedPort, clean); vErr != nil {
			return nil, vErr
		}
	}

	envPath := strings.TrimSpace(app.EnvFile)
	if envPath == "" {
		envPath = filepath.Join(e.cfg.WdevEtc, "apps", clean+".env")
	}
	if err := os.MkdirAll(filepath.Dir(envPath), 0755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(envPath, []byte(finalContent), 0600); err != nil {
		return nil, err
	}

	portSynced := 0
	if portChanged {
		if prevSite, ok := e.findStoredSite(clean); ok {
			if cErr := e.CreateSite(CreateSiteOptions{
				Domain:        clean,
				ServerAliases: e.existingSiteAliases(clean),
				RootPath:      prevSite.RootPath,
				Framework:     prevSite.Framework,
				ProxyPort:     requestedPort,
				SSLEnabled:    prevSite.SSLEnabled,
				SkipHosts:     true,
			}); cErr != nil {
				return nil, fmt.Errorf("env tersimpan, tetapi gagal menyinkronkan Nginx VHost: %w", cErr)
			}
		}
		updated := *app
		updated.Port = requestedPort
		updated.EnvFile = envPath
		if sErr := e.store.SaveSiteApp(updated); sErr != nil {
			return nil, sErr
		}
		if e.cfMgr != nil {
			_ = e.cfMgr.SyncSiteExposure(clean)
		}
		portSynced = requestedPort
	}

	didRestart := false
	if restart || portChanged {
		if rErr := e.RestartApp(clean); rErr != nil {
			return nil, fmt.Errorf("env tersimpan, tetapi gagal me-restart aplikasi: %w", rErr)
		}
		didRestart = true
	}

	return &SaveAppEnvResult{
		EnvFile:    envPath,
		Entries:    parsedEntries,
		Raw:        finalContent,
		Restarted:  didRestart,
		PortSynced: portSynced,
	}, nil
}

func (e *Engine) existingSiteAliases(domain string) []string {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	var aliases []string
	seen := map[string]bool{clean: true}
	confPath := filepath.Join(e.paths.NginxSitesAvail, clean+".conf")
	if data, err := os.ReadFile(confPath); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "server_name ") {
				continue
			}
			fields := strings.Fields(strings.TrimSuffix(strings.TrimPrefix(trimmed, "server_name "), ";"))
			for _, f := range fields {
				f = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(f), "."))
				if f != "" && !seen[f] && site.ValidateDomain(f) == nil {
					seen[f] = true
					aliases = append(aliases, f)
				}
			}
		}
	}
	if e.store != nil {
		if route, found, err := e.store.GetCFRouteByLocalDomain(clean); err == nil && found {
			pub := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(route.Hostname), "."))
			if pub != "" && !seen[pub] && site.ValidateDomain(pub) == nil {
				seen[pub] = true
				aliases = append(aliases, pub)
			}
		}
	}
	return aliases
}

func (e *Engine) BuildApp(ctx context.Context, cb LogCallback, domain string) error {
	if cb == nil {
		cb = func(string) {}
	}
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	app, err := e.store.GetSiteApp(clean)
	if err != nil {
		return err
	}
	if strings.TrimSpace(app.BuildCommand) == "" {
		return fmt.Errorf("build_command kosong untuk %s", clean)
	}
	if strings.EqualFold(app.Runtime, siteapp.RuntimeRust) || commandUsesCargoOrRustup(app.BuildCommand) {
		if rErr := e.ensureRustDefaultToolchain(ctx, cb, app.WorkingDir); rErr != nil {
			cb("[WARN] " + rErr.Error())
		}
		if e.paths.FindTool("nasm") == "" {
			cb("[WARN] NASM (nasm.exe) tidak ditemukan; memakai fallback AWS_LC_SYS_PREBUILT_NASM=1 (pasang permanen lewat: wdev-win.exe install nasm)")
		}
	}
	buildCmd := expandWindowsPortVars(app.BuildCommand, app.Port)
	cb("==> Menjalankan build: " + buildCmd)
	cmd := exec.CommandContext(ctx, "cmd.exe", "/c", buildCmd)
	cmd.Dir = app.WorkingDir
	cmd.Env = e.buildManagedAppEnv(app)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if startErr := cmd.Start(); startErr != nil {
		_ = pw.Close()
		_ = pr.Close()
		_ = e.store.UpdateSiteAppBuildStatus(clean, "failed", time.Now().UTC())
		return startErr
	}

	waitDone := make(chan error, 1)
	go func() {
		wErr := cmd.Wait()
		_ = pw.Close()
		waitDone <- wErr
	}()

	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) != "" {
			cb(line)
		}
	}
	_ = pr.Close()
	err = <-waitDone
	removeEmptyStrayDotRustup()

	status := "success"
	if err != nil {
		status = "failed"
	}
	_ = e.store.UpdateSiteAppBuildStatus(clean, status, time.Now().UTC())
	return err
}

// BuildAndRestartApp stops any active app binary (preventing Windows file locks), builds it,
// and starts/restarts the Managed App when build succeeds.
func (e *Engine) BuildAndRestartApp(ctx context.Context, cb LogCallback, domain string, restartAfter bool) error {
	if cb == nil {
		cb = func(string) {}
	}
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	wasRunning := e.procMgr.IsRunning("app:" + clean)
	if wasRunning {
		cb("==> Menghentikan aplikasi sementara sebelum build agar binary tidak terkunci...")
		if err := e.StopApp(clean); err != nil {
			cb("[WARN] Gagal menghentikan proses sebelumnya: " + err.Error())
		}
	}
	if err := e.BuildApp(ctx, cb, clean); err != nil {
		return err
	}
	cb("✓ Build selesai")
	if restartAfter || wasRunning {
		cb("==> Menjalankan aplikasi...")
		if err := e.StartApp(clean); err != nil {
			cb("[ERR] " + err.Error())
			return errors.Join(fmt.Errorf("build sukses, namun aplikasi gagal dijalankan"), err)
		}
		snap := e.procMgr.Snapshot("app:" + clean)
		app, _ := e.store.GetSiteApp(clean)
		port := 0
		if app != nil {
			port = app.Port
		}
		cb(fmt.Sprintf("✓ Aplikasi aktif pada 127.0.0.1:%d (PID %d)", port, snap.PID))
	}
	return nil
}

func (e *Engine) ReadAppLogs(domain string, lines int) string {
	clean := strings.ToLower(strings.TrimSpace(domain))
	return e.procMgr.ReadLogs("app:"+clean, filepath.Join(e.paths.LogsDir, "apps", clean+".log"), lines)
}

// StartAutoStartApps launches all Managed Apps marked auto_start on wdev-win startup.
func (e *Engine) StartAutoStartApps() {
	if e.isClosing() {
		return
	}
	e.bgWg.Add(1)
	defer e.bgWg.Done()

	apps, err := e.store.ListSiteApps()
	if err != nil {
		return
	}
	for _, a := range apps {
		if e.isClosing() {
			return
		}
		if a.AutoStart {
			if err := e.StartApp(a.Domain); err != nil {
				fmt.Fprintf(os.Stderr, "[autostart] gagal menjalankan app %s: %v\n", a.Domain, err)
			}
		}
	}
}

// StartCoreServices ensures all installed local core services (Nginx, PHP-CGI, PostgreSQL, Redis,
// and enabled Cloudflare Tunnel profiles) are running when wdev-win starts, mirroring systemd auto-start behavior on Linux.
func (e *Engine) StartCoreServices() {
	if e.isClosing() {
		return
	}
	e.bgWg.Add(1)
	defer e.bgWg.Done()

	var wg sync.WaitGroup
	run := func(serviceName string, fn func()) {
		e.setServiceStarting(serviceName, true)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer e.setServiceStarting(serviceName, false)
			if e.isClosing() {
				return
			}
			fn()
		}()
	}

	run("nginx", func() {
		if e.paths.FindTool("nginx") == "" {
			return
		}
		if !e.procMgr.IsRunning("nginx") {
			if err := e.StartNginx(); err != nil {
				fmt.Fprintf(os.Stderr, "[autostart] nginx gagal dijalankan: %v\n", err)
			}
		}
	})

	run("php-fpm", func() {
		phpStarted := make(map[string]bool)
		ver := e.ActivePHPVersion()
		if ver == "" {
			if avail := e.listInstalledDirs("php"); len(avail) > 0 {
				ver = avail[0]
				_ = CreateJunction(filepath.Join(e.paths.ToolsDir, "php", "current"), filepath.Join(e.paths.ToolsDir, "php", ver))
			}
		}
		if ver != "" && e.paths.FindTool("php-cgi") != "" {
			phpStarted[ver] = true
			if _, err := e.EnsurePHPCGIRunning(ver); err != nil {
				fmt.Fprintf(os.Stderr, "[autostart] php-cgi %s gagal dijalankan: %v\n", ver, err)
			}
		}
		if e.store != nil {
			if sites, err := e.store.ListSites(); err == nil {
				for _, s := range sites {
					if e.isClosing() {
						return
					}
					v := strings.TrimSpace(s.PHPVersion)
					if v != "" && !phpStarted[v] && e.findInstalledMatch("php", v) != "" {
						phpStarted[v] = true
						if _, err := e.EnsurePHPCGIRunning(v); err != nil {
							fmt.Fprintf(os.Stderr, "[autostart] php-cgi %s gagal dijalankan: %v\n", v, err)
						}
					}
				}
			}
		}
	})

	run("postgresql", func() {
		pgVer := e.ActivePostgresVersion()
		if pgVer == "" {
			if avail := e.listInstalledDirs("postgres"); len(avail) > 0 {
				pgVer = avail[0]
				_ = CreateJunction(filepath.Join(e.paths.ToolsDir, "postgres", "current"), filepath.Join(e.paths.ToolsDir, "postgres", pgVer))
			}
		}
		if pgVer != "" && !e.isPostgresRunning(pgVer) {
			if err := e.StartPostgres(pgVer); err != nil {
				fmt.Fprintf(os.Stderr, "[autostart] postgresql %s gagal dijalankan: %v\n", pgVer, err)
			}
		}
	})

	run("redis", func() {
		if e.paths.FindTool("redis-server") == "" {
			return
		}
		if !e.procMgr.IsRunning("redis") {
			if err := e.StartRedis(); err != nil {
				fmt.Fprintf(os.Stderr, "[autostart] redis gagal dijalankan: %v\n", err)
			}
		}
	})

	run("cloudflared", func() {
		if e.cfMgr == nil || e.store == nil || e.paths.FindTool("cloudflared") == "" {
			return
		}
		st := e.cfMgr.GetStatus()
		for _, p := range st.ProfileDetails {
			if e.isClosing() {
				return
			}
			val, err := e.store.GetSetting("cf_autostart:" + strings.ToLower(p.Name))
			if err == nil && val == "1" && !e.procMgr.IsRunning(cfProcKey(p.Name)) {
				if _, cErr := e.cfControlProfile(p.Name, "", "start"); cErr != nil {
					fmt.Fprintf(os.Stderr, "[autostart] cloudflared %s gagal dijalankan: %v\n", p.Name, cErr)
				}
			}
		}
	})

	wg.Wait()
}

func parseIntDefault(raw string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && v > 0 {
		return v
	}
	return def
}
