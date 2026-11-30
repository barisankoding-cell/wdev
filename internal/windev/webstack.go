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
    include       {{.MimeTypes}};
    default_type  application/octet-stream;
    sendfile      on;
    keepalive_timeout  65;
    client_max_body_size 260m;
    server_tokens off;

    access_log  {{.AccessLog}};
    error_log   {{.ErrorLog}} error;

    include {{.SitesGlob}};
}
`

const nginxWinVHostTpl = `server {
    listen 80;
    server_name {{.ServerNames}};
    {{if .SSLEnabled}}
    return 301 https://$host$request_uri;
}

server {
    listen 443 ssl;
    server_name {{.ServerNames}};

    ssl_certificate {{.CertFile}};
    ssl_certificate_key {{.KeyFile}};
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_ciphers HIGH:!aNULL:!MD5;
    {{end}}

    access_log {{.AccessLog}};
    error_log  {{.ErrorLog}} error;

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

	rootPath := filepath.Clean(strings.TrimSpace(opts.RootPath))
	if rootPath == "" || rootPath == "." {
		rootPath = filepath.Join(e.paths.WebRootBase, domain)
	}
	effectiveRoot := rootPath
	if fw == "laravel" || fw == "symfony" || fw == "ci4" {
		effectiveRoot = filepath.Join(rootPath, "public")
	}
	if fw != "proxy" {
		_ = os.MkdirAll(effectiveRoot, 0755)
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
	useReverseProxy := fw == "proxy" || fw == "nodejs" || fw == "go" || fw == "rust"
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
	for _, a := range opts.ServerAliases {
		cleanA := strings.ToLower(strings.TrimSpace(a))
		if cleanA != "" && cleanA != domain {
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
	if err := os.WriteFile(availPath, buf.Bytes(), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(enablePath, buf.Bytes(), 0644); err != nil {
		return err
	}

	if e.paths.FindTool("nginx") != "" {
		if err := e.TestNginxConfig(); err != nil {
			_ = os.Remove(enablePath)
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
	clean := strings.ToLower(strings.TrimSpace(domain))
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
		if a, ok := appMap[strings.ToLower(r.Domain)]; ok {
			appCopy := a
			v.App = &appCopy
			snap := e.procMgr.Snapshot("app:" + strings.ToLower(r.Domain))
			state := "inactive"
			sub := "dead"
			if snap.Running {
				state = "active"
				sub = "running"
			}
			v.AppStatus = &SiteAppRuntimeSnapshot{
				ServiceName: a.ServiceName,
				UnitExists:  true,
				ActiveState: state,
				SubState:    sub,
				Enabled:     a.AutoStart,
				MainPID:     snap.PID,
				MemoryBytes: snap.MemoryBytes,
				StartedAt:   snap.StartedAt,
			}
		}
		out = append(out, v)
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

// SuggestFreePort delegates to shared siteapp.SuggestFreePort excluding stored app ports.
func (e *Engine) SuggestFreePort() (int, error) {
	used := make(map[int]bool)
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
	return siteapp.SuggestFreePort(used, nil)
}

// UpsertManagedApp saves Managed App config and starts/builds it inside a Windows Job Object.
func (e *Engine) UpsertManagedApp(domain, runtime, workingDir, buildCmd, startCmd string, port int, autoStart, useProjEnv bool, initialEnv map[string]string) (*store.SiteAppRecord, error) {
	clean := strings.ToLower(strings.TrimSpace(domain))
	if err := site.ValidateDomain(clean); err != nil {
		return nil, err
	}
	if port <= 0 {
		p, err := e.SuggestFreePort()
		if err != nil {
			return nil, err
		}
		port = p
	}
	envPath := filepath.Join(e.cfg.WdevEtc, "apps", clean+".env")
	if useProjEnv {
		envPath = filepath.Join(workingDir, ".env")
	} else if len(initialEnv) > 0 {
		_ = os.MkdirAll(filepath.Dir(envPath), 0755)
		var entries []siteapp.EnvEntry
		for k, v := range initialEnv {
			entries = append(entries, siteapp.EnvEntry{Key: k, Value: v})
		}
		if serialized, sErr := siteapp.SerializeEnvEntries(entries); sErr == nil {
			_ = os.WriteFile(envPath, []byte(serialized), 0600)
		}
	}

	rec := store.SiteAppRecord{
		Domain:        clean,
		Runtime:       strings.ToLower(strings.TrimSpace(runtime)),
		WorkingDir:    filepath.Clean(workingDir),
		BuildCommand:  strings.TrimSpace(buildCmd),
		StartCommand:  strings.TrimSpace(startCmd),
		Port:          port,
		RunUser:       "local",
		AutoStart:     autoStart,
		ServiceName:   "wdev-app-" + clean,
		EnvFile:       envPath,
		UseProjectEnv: useProjEnv,
	}
	if err := e.store.SaveSiteApp(rec); err != nil {
		return nil, err
	}
	if autoStart {
		_ = e.StartApp(clean)
	}
	stored, err := e.store.GetSiteApp(clean)
	return stored, err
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

func normalizeWindowsCommand(rawCmd, workDir string) string {
	trimmed := strings.TrimSpace(rawCmd)
	if !strings.HasPrefix(trimmed, "./") {
		return trimmed
	}
	parts := strings.SplitN(trimmed, " ", 2)
	head := parts[0]
	winRel := filepath.FromSlash(head)
	if strings.TrimSpace(workDir) != "" {
		candidateExe := filepath.Join(workDir, winRel+".exe")
		candidateRaw := filepath.Join(workDir, winRel)
		if fileExists(candidateExe) && !strings.HasSuffix(strings.ToLower(winRel), ".exe") {
			winRel += ".exe"
		} else if !fileExists(candidateRaw) && !strings.HasSuffix(strings.ToLower(winRel), ".exe") &&
			(strings.HasPrefix(head, "./target/") || strings.HasPrefix(head, "./bin/")) {
			winRel += ".exe"
		}
	}
	if len(parts) == 2 {
		return winRel + " " + parts[1]
	}
	return winRel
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
	clean := strings.ToLower(strings.TrimSpace(domain))
	app, err := e.store.GetSiteApp(clean)
	if err != nil {
		return err
	}
	env := e.buildManagedAppEnv(app)
	startCmd := normalizeWindowsCommand(app.StartCommand, app.WorkingDir)
	logPath := filepath.Join(e.paths.LogsDir, "apps", clean+".log")
	return e.procMgr.Start("app:"+clean, "cmd.exe", []string{"/c", startCmd}, app.WorkingDir, env, logPath)
}

func (e *Engine) StopApp(domain string) error {
	return e.procMgr.Stop("app:" + strings.ToLower(strings.TrimSpace(domain)))
}

func (e *Engine) RestartApp(domain string) error {
	_ = e.StopApp(domain)
	return e.StartApp(domain)
}

func (e *Engine) BuildApp(ctx context.Context, cb LogCallback, domain string) error {
	if cb == nil {
		cb = func(string) {}
	}
	clean := strings.ToLower(strings.TrimSpace(domain))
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
	cb("==> Menjalankan build: " + app.BuildCommand)
	cmd := exec.CommandContext(ctx, "cmd.exe", "/c", app.BuildCommand)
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
