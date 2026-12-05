package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wdev/internal/auth"
	"wdev/internal/config"
	"wdev/internal/installer"
	"wdev/internal/mail"
	"wdev/internal/monitor"
	"wdev/internal/pdns"
	"wdev/internal/runner"
	"wdev/internal/serviceconfig"
	"wdev/internal/site"
	"wdev/internal/store"

	"github.com/gorilla/websocket"
)

func newTestServer() *Server {
	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200"}
	inst := installer.New(cfg, nil)
	srv := &Server{
		cfg:       cfg,
		installer: inst,
		svcCfgMgr: serviceconfig.New(inst.GetSudoPassword),
		mux:       http.NewServeMux(),
	}
	srv.mux.HandleFunc("/api/service-config/", srv.handleServiceConfig)
	srv.mux.HandleFunc("/api/tasks", srv.handleTasks)
	srv.mux.HandleFunc("/api/env", srv.handleEnv)
	srv.mux.HandleFunc("/api/updater/status", srv.handleUpdaterStatus)
	srv.mux.HandleFunc("/api/", srv.handleAPINotFound)
	return srv
}

func TestNewControlPlaneEndpoints(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("failed to create test store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200"}
	run := runner.New(db)
	inst := installer.New(cfg, db)
	srv := &Server{
		cfg:       cfg,
		store:     db,
		runner:    run,
		installer: inst,
		svcCfgMgr: serviceconfig.New(inst.GetSudoPassword),
		mux:       http.NewServeMux(),
	}
	srv.mux.HandleFunc("/api/tasks", srv.handleTasks)
	srv.mux.HandleFunc("/api/env", srv.handleEnv)
	srv.mux.HandleFunc("/api/updater/status", srv.handleUpdaterStatus)
	srv.mux.HandleFunc("/api/", srv.handleAPINotFound)

	// GET /api/tasks
	req := httptest.NewRequest(http.MethodGet, "/api/tasks?limit=10", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/tasks, got %d", rec.Code)
	}
	var taskResp struct {
		ActiveTask any                `json:"active_task"`
		Tasks      []store.TaskRecord `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &taskResp); err != nil {
		t.Fatalf("invalid json from /api/tasks: %v", err)
	}
	if taskResp.Tasks == nil {
		t.Fatalf("expected non-nil tasks slice")
	}

	// POST /api/tasks -> 405
	req = httptest.NewRequest(http.MethodPost, "/api/tasks", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /api/tasks, got %d", rec.Code)
	}

	// GET /api/env
	req = httptest.NewRequest(http.MethodGet, "/api/env", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/env, got %d", rec.Code)
	}

	// GET /api/updater/status
	req = httptest.NewRequest(http.MethodGet, "/api/updater/status", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/updater/status, got %d", rec.Code)
	}

	// Unknown /api/ route -> 404 JSON
	req = httptest.NewRequest(http.MethodGet, "/api/does-not-exist", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown /api/ route, got %d", rec.Code)
	}
}

func TestHandleServiceConfigValidation(t *testing.T) {
	srv := newTestServer()

	// Empty service name
	req := httptest.NewRequest(http.MethodGet, "/api/service-config/", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty service, got %d", rec.Code)
	}

	// Unsupported service name
	req = httptest.NewRequest(http.MethodGet, "/api/service-config/unknown", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported service, got %d", rec.Code)
	}

	// Method not allowed
	req = httptest.NewRequest(http.MethodDelete, "/api/service-config/redis", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for DELETE, got %d", rec.Code)
	}

	// Invalid JSON body on POST
	req = httptest.NewRequest(http.MethodPost, "/api/service-config/redis", strings.NewReader("{bad"))
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid json, got %d", rec.Code)
	}

	// Unsupported inspect service
	req = httptest.NewRequest(http.MethodGet, "/api/service-config/nginx/inspect", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported inspect service, got %d", rec.Code)
	}

	// Unknown sub-action
	req = httptest.NewRequest(http.MethodGet, "/api/service-config/redis/unknown-action", nil)
	rec = httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown sub-action, got %d", rec.Code)
	}
}

func TestResolveInstallTaskNetbirdIndependent(t *testing.T) {
	srv := newTestServer()

	taskName, fn, ok := srv.resolveInstallTask("netbird", "")
	if !ok || fn == nil {
		t.Fatalf("expected netbird component to resolve to an install task")
	}
	if taskName != "NetBird Mesh VPN" {
		t.Fatalf("taskName = %q, want %q", taskName, "NetBird Mesh VPN")
	}

	if _, _, ok := srv.resolveInstallTask("does-not-exist", ""); ok {
		t.Fatalf("expected unknown component to return ok=false")
	}

	mailName, mailFn, ok := srv.resolveInstallTask("mail", "")
	if !ok || mailFn == nil || mailName == "" {
		t.Fatalf("expected mail component to resolve to an install task")
	}

	for _, comp := range []string{"pdns", "powerdns"} {
		pdnsName, pdnsFn, ok := srv.resolveInstallTask(comp, "")
		if !ok || pdnsFn == nil || pdnsName != "PowerDNS Authoritative Server" {
			t.Fatalf("expected %q to resolve to PowerDNS Authoritative Server, got (%q, %v)", comp, pdnsName, ok)
		}
	}
}

func TestBatchInstallValidationAndOrdering(t *testing.T) {
	srv := newTestServer()
	srv.mux.HandleFunc("/api/install", srv.handleInstall)

	// 1. Urutan dependensi dan deduplikasi alias (ssl & mkcert, zsh & zsh-agnoster)
	steps, needsSudo, errMsg := srv.resolveInstallSteps([]installItemPayload{
		{Component: "zsh", Version: "powerlevel10k"},
		{Component: "mkcert"},
		{Component: "php", Version: "8.4"},
		{Component: "nginx"},
		{Component: "base"},
		{Component: "ssl"},
		{Component: "node", Version: "22"},
	})
	if errMsg != "" {
		t.Fatalf("unexpected error: %s", errMsg)
	}
	if !needsSudo {
		t.Fatalf("expected needsSudo=true for privileged web/runtime components")
	}
	wantOrder := []string{"base", "node", "nginx", "php", "ssl", "zsh"}
	if len(steps) != len(wantOrder) {
		t.Fatalf("got %d steps, want %d", len(steps), len(wantOrder))
	}
	for i, want := range wantOrder {
		if steps[i].canonical != want {
			t.Fatalf("step[%d] = %q, want %q", i, steps[i].canonical, want)
		}
	}

	// 2. Non-privileged only batch must not force sudo, while pdns requires sudo & runs before mail
	nonPrivSteps, nonPrivSudo, errMsg := srv.resolveInstallSteps([]installItemPayload{
		{Component: "check-updates"},
		{Component: "cf-doctor"},
	})
	if errMsg != "" || len(nonPrivSteps) != 2 || nonPrivSudo {
		t.Fatalf("unexpected non-priv batch result: steps=%d sudo=%v err=%q", len(nonPrivSteps), nonPrivSudo, errMsg)
	}

	dnsMailSteps, dnsMailSudo, errMsg := srv.resolveInstallSteps([]installItemPayload{
		{Component: "mail"},
		{Component: "powerdns"},
	})
	if errMsg != "" || !dnsMailSudo || len(dnsMailSteps) != 2 {
		t.Fatalf("expected pdns+mail batch to require sudo, got steps=%d sudo=%v err=%q", len(dnsMailSteps), dnsMailSudo, errMsg)
	}
	if dnsMailSteps[0].canonical != "pdns" || dnsMailSteps[1].canonical != "mail" {
		t.Fatalf("expected pdns ordered before mail, got %s then %s", dnsMailSteps[0].canonical, dnsMailSteps[1].canonical)
	}

	// 3. Batch label dan single-item label fallback
	batchName, _, _, errMsg := srv.buildInstallBatch([]installItemPayload{
		{Component: "nginx"},
		{Component: "php", Version: "8.3"},
	}, "Preset Hanya Hosting\n")
	if errMsg != "" || batchName != "Preset Hanya Hosting" {
		t.Fatalf("unexpected batchName=%q err=%q", batchName, errMsg)
	}

	// 3b. Prefix 'v' pada versi runtime dinormalisasi agar installer Linux tidak membentuk double 'v'
	comp, normVer, normErr := validateInstallItem("node", "v22.14.0")
	if normErr != "" || comp != "node" || normVer != "22.14.0" {
		t.Fatalf("expected normalized node version 22.14.0, got comp=%q ver=%q err=%q", comp, normVer, normErr)
	}

	// 3c. resolveInstallTask node/java tanpa versi mengikuti mayor aktif (tidak downgrade ke 22 saat 24 aktif)
	wantNodeVer := installer.ActiveNodeMajor()
	if wantNodeVer == "" {
		wantNodeVer = "22"
	}
	if taskName, _, ok := srv.resolveInstallTask("node", ""); !ok || taskName != "Node.js LTS ("+wantNodeVer+")" {
		t.Fatalf("resolveInstallTask(node, empty) = (%q, %v), want %q", taskName, ok, "Node.js LTS ("+wantNodeVer+")")
	}
	if taskName, _, ok := srv.resolveInstallTask("node", "24"); !ok || taskName != "Node.js LTS (24)" {
		t.Fatalf("resolveInstallTask(node, 24) = (%q, %v), want Node.js LTS (24)", taskName, ok)
	}
	wantJavaVer := installer.ActiveJavaMajor()
	if wantJavaVer == "" {
		wantJavaVer = "21"
	}
	if taskName, _, ok := srv.resolveInstallTask("java", ""); !ok || taskName != "OpenJDK Java "+wantJavaVer {
		t.Fatalf("resolveInstallTask(java, empty) = (%q, %v), want %q", taskName, ok, "OpenJDK Java "+wantJavaVer)
	}
	if taskName, _, ok := srv.resolveInstallTask("postgres", "18"); !ok || taskName != "PostgreSQL Server (18)" {
		t.Fatalf("resolveInstallTask(postgres, 18) = (%q, %v), want PostgreSQL Server (18)", taskName, ok)
	}
	if taskName, _, ok := srv.resolveInstallTask("php", "8.3"); !ok || taskName != "PHP & PHP-FPM (8.3)" {
		t.Fatalf("resolveInstallTask(php, 8.3) = (%q, %v), want PHP & PHP-FPM (8.3)", taskName, ok)
	}

	// 4. HTTP POST /api/install menolak batch kosong, komponen asing, atau versi berbahaya
	badBodies := []string{
		`{}`,
		`{"items":[]}`,
		`{"items":[{"component":"nginx"},{"component":"not-exists"}]}`,
		`{"items":[{"component":"php","version":"8.4; rm -rf /"}]}`,
		`{"items":[{"component":"zsh","version":"evil-theme"}]}`,
	}
	for _, body := range badBodies {
		req := httptest.NewRequest(http.MethodPost, "/api/install", strings.NewReader(body))
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/install with %s status = %d, want 400", body, rec.Code)
		}
	}
}

func TestTasksAndSSEReplayMidProcess(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "sse.db"))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200"}
	run := runner.New(db)
	srv := &Server{
		cfg:       cfg,
		store:     db,
		runner:    run,
		installer: installer.New(cfg, db),
		mux:       http.NewServeMux(),
	}
	srv.mux.HandleFunc("/api/tasks", srv.handleTasks)
	srv.mux.HandleFunc("/api/tasks/events", srv.handleSSEEvents)

	started := make(chan struct{})
	release := make(chan struct{})
	_, err = run.StartNativeTask("Simulasi Tugas", func(ctx context.Context, cb func(string)) error {
		cb("langkah-awal")
		close(started)
		<-release
		return nil
	})
	if err != nil {
		t.Fatalf("StartNativeTask failed: %v", err)
	}
	<-started

	// 1. GET /api/tasks must include accumulated active log_output even before FinishTask
	req := httptest.NewRequest(http.MethodGet, "/api/tasks?limit=10", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tasks status = %d, want 200", rec.Code)
	}
	var tasksPayload struct {
		ActiveTask *struct {
			ID        int64  `json:"id"`
			Command   string `json:"command"`
			LogOutput string `json:"log_output"`
		} `json:"active_task"`
		Tasks []store.TaskRecord `json:"tasks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tasksPayload); err != nil {
		t.Fatalf("invalid JSON from /api/tasks: %v", err)
	}
	if tasksPayload.ActiveTask == nil || !strings.Contains(tasksPayload.ActiveTask.LogOutput, "langkah-awal") {
		t.Fatalf("expected active_task.log_output to contain langkah-awal, got %+v", tasksPayload.ActiveTask)
	}
	if len(tasksPayload.Tasks) == 0 || !strings.Contains(tasksPayload.Tasks[0].LogOutput, "langkah-awal") {
		t.Fatalf("expected running task in tasks list to contain langkah-awal, got %+v", tasksPayload.Tasks)
	}

	// 2. Reconnecting to /api/tasks/events must replay missed start + log events immediately
	ts := httptest.NewServer(srv.mux)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/tasks/events", nil)
	resp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE connect failed: %v", err)
	}
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	var seenPing, seenStart, seenLog bool
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		raw := strings.TrimPrefix(line, "data: ")
		var evt struct {
			Type       string `json:"type"`
			Message    string `json:"message"`
			InstanceID string `json:"instance_id"`
			Replay     bool   `json:"replay"`
		}
		if err := json.Unmarshal([]byte(raw), &evt); err != nil {
			continue
		}
		if evt.Type == "ping" && evt.InstanceID != "" {
			seenPing = true
		} else if evt.Type == "start" && evt.Replay {
			seenStart = true
		} else if evt.Type == "log" && evt.Message == "langkah-awal" && evt.Replay {
			seenLog = true
			break
		}
	}
	close(release)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if run.GetActiveTask() == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !seenPing || !seenStart || !seenLog {
		t.Fatalf("missing SSE replay events: ping=%v start=%v log=%v", seenPing, seenStart, seenLog)
	}
}

func TestSecurityHardeningMiddlewaresAndEndpoints(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "sec.db"))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: dir}
	authMgr := auth.New(cfg, db)
	_ = authMgr.SetSecurityEntrance("secret123")
	pdnsMgr := pdns.New(cfg, db)
	inst := installer.New(cfg, db)
	srv := New(cfg, db, runner.New(db), inst, nil, nil, nil, pdnsMgr, nil, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux))))

	// 1. Security Entrance harus tetap memblokir /api/...foo.js (mengembalikan 404, bukan 401)
	req := httptest.NewRequest(http.MethodGet, "/api/sites/evil.js", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /api/sites/evil.js without entrance, got %d", rec.Code)
	}
	// Security headers harus ada
	if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %+v", rec.Header())
	}

	// 2. Halaman denied entrance tidak boleh membocorkan nama panel
	reqRoot := httptest.NewRequest(http.MethodGet, "/", nil)
	recRoot := httptest.NewRecorder()
	handler.ServeHTTP(recRoot, reqRoot)
	if recRoot.Code != http.StatusNotFound || strings.Contains(recRoot.Body.String(), "wdev") {
		t.Fatalf("entrance denied page leaked panel identity or wrong status (%d)", recRoot.Code)
	}

	// Buat sesi valid untuk menguji proteksi endpoint terautentikasi
	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	sessionCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	// 3. CSRF protection menolak cross-origin POST dengan cookie
	reqCSRF := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"vps"}`))
	reqCSRF.Host = "panel.example.com:3200"
	reqCSRF.Header.Set("Origin", "https://evil.example.net")
	reqCSRF.AddCookie(sessionCookie)
	recCSRF := httptest.NewRecorder()
	handler.ServeHTTP(recCSRF, reqCSRF)
	if recCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", recCSRF.Code)
	}

	// 3b. CSRF protection menolak POST ber-cookie tanpa Origin, Referer, dan Sec-Fetch-Site
	reqNoOrigin := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"vps"}`))
	reqNoOrigin.Host = "panel.example.com:3200"
	reqNoOrigin.AddCookie(sessionCookie)
	recNoOrigin := httptest.NewRecorder()
	handler.ServeHTTP(recNoOrigin, reqNoOrigin)
	if recNoOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cookie POST missing Origin/Referer, got %d", recNoOrigin.Code)
	}

	// 3c. CSRF protection menolak POST ber-cookie dengan Origin: null
	reqNullOrigin := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"vps"}`))
	reqNullOrigin.Host = "panel.example.com:3200"
	reqNullOrigin.Header.Set("Origin", "null")
	reqNullOrigin.AddCookie(sessionCookie)
	recNullOrigin := httptest.NewRecorder()
	handler.ServeHTTP(recNullOrigin, reqNullOrigin)
	if recNullOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Origin: null, got %d", recNullOrigin.Code)
	}

	// 3d. CSRF protection menolak POST ber-cookie dengan Referer host berbeda dan menerima Referer cocok
	reqBadRef := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"local"}`))
	reqBadRef.Host = "panel.example.com:3200"
	reqBadRef.Header.Set("Referer", "https://evil.example.net/attack")
	reqBadRef.AddCookie(sessionCookie)
	recBadRef := httptest.NewRecorder()
	handler.ServeHTTP(recBadRef, reqBadRef)
	if recBadRef.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched Referer, got %d", recBadRef.Code)
	}

	reqGoodRef := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"local"}`))
	reqGoodRef.Host = "panel.example.com:3200"
	reqGoodRef.Header.Set("Referer", "https://panel.example.com:3200/settings")
	reqGoodRef.AddCookie(sessionCookie)
	recGoodRef := httptest.NewRecorder()
	handler.ServeHTTP(recGoodRef, reqGoodRef)
	if recGoodRef.Code != http.StatusOK {
		t.Fatalf("expected 200 for matching Referer, got %d (%s)", recGoodRef.Code, recGoodRef.Body.String())
	}

	// 3e. Login pertama via /api/auth/login membersihkan panel_initial_password dari SQLite
	initInfo := authMgr.GetPanelAccessInfo("", "")
	if initInfo.PasswordIsCustom || initInfo.Password == "" {
		t.Fatalf("expected initial password before first login, got %+v", initInfo)
	}
	loginBody, _ := json.Marshal(map[string]string{
		"username": initInfo.Username,
		"password": initInfo.Password,
	})
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	reqLogin.Host = "localhost:3200"
	reqLogin.Header.Set("Origin", "http://localhost:3200")
	reqLogin.AddCookie(&http.Cookie{Name: auth.CookieEntranceName, Value: func() string {
		c, _ := authMgr.GenerateEntranceCookie()
		return c.Value
	}()})
	recLogin := httptest.NewRecorder()
	handler.ServeHTTP(recLogin, reqLogin)
	if recLogin.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/login failed: %d (%s)", recLogin.Code, recLogin.Body.String())
	}
	if cleared, _ := db.GetSetting(auth.SettingInitialPassword); cleared != "" {
		t.Fatalf("expected panel_initial_password cleared after first login, got %q", cleared)
	}

	// 4. /api/updater/apply menolak source_dir lewat Web API
	reqUpd := httptest.NewRequest(http.MethodPost, "/api/updater/apply", strings.NewReader(`{"source_dir":"/tmp/evil"}`))
	reqUpd.Host = "localhost:3200"
	reqUpd.Header.Set("Origin", "http://localhost:3200")
	reqUpd.AddCookie(sessionCookie)
	recUpd := httptest.NewRecorder()
	handler.ServeHTTP(recUpd, reqUpd)
	if recUpd.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for source_dir via HTTP API, got %d (%s)", recUpd.Code, recUpd.Body.String())
	}

	// 5. /api/service/sshd/stop ditolak oleh whitelist layanan
	reqSvc := httptest.NewRequest(http.MethodPost, "/api/service/sshd/stop", nil)
	reqSvc.Host = "localhost:3200"
	reqSvc.Header.Set("Origin", "http://localhost:3200")
	reqSvc.AddCookie(sessionCookie)
	recSvc := httptest.NewRecorder()
	handler.ServeHTTP(recSvc, reqSvc)
	if recSvc.Code != http.StatusInternalServerError {
		t.Fatalf("expected error for non-managed service sshd, got %d", recSvc.Code)
	}

	// 6. /api/install menolak tema zsh dengan karakter injeksi
	reqZsh := httptest.NewRequest(http.MethodPost, "/api/install", strings.NewReader(`{"component":"zsh","version":"x\"; id #"}`))
	reqZsh.Host = "localhost:3200"
	reqZsh.Header.Set("Origin", "http://localhost:3200")
	reqZsh.AddCookie(sessionCookie)
	recZsh := httptest.NewRecorder()
	handler.ServeHTTP(recZsh, reqZsh)
	if recZsh.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malicious zsh theme, got %d (%s)", recZsh.Code, recZsh.Body.String())
	}
}

func TestHandleModeSupportsLocalEdgeVPS(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "wdev.db"))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: dir}
	pdnsMgr := pdns.New(cfg, db)
	inst := installer.New(cfg, db)
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, runner.New(db), inst, nil, nil, nil, pdnsMgr, nil, authMgr)

	for _, tc := range []struct {
		in   string
		want string
		code int
	}{
		{"local", "local", http.StatusOK},
		{"edge", "edge", http.StatusOK},
		{"vps", "vps", http.StatusOK},
		{"invalid", "", http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"`+tc.in+`"}`))
		rec := httptest.NewRecorder()
		srv.handleMode(rec, req)
		if rec.Code != tc.code {
			t.Fatalf("POST /api/mode (%s) code = %d, want %d (body=%s)", tc.in, rec.Code, tc.code, rec.Body.String())
		}
		if tc.want != "" && pdnsMgr.GetMode() != tc.want {
			t.Fatalf("after POST %s, GetMode() = %q, want %q", tc.in, pdnsMgr.GetMode(), tc.want)
		}
	}
}

func TestHandlePDNSZonesPostCreatesStaticVHost(t *testing.T) {
	pdnsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/servers/localhost":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"localhost"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/servers/localhost/zones":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"portal.my.id."}`))
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/servers/localhost/zones/"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/metadata/"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/servers/localhost/zones/"):
			zone := strings.TrimPrefix(r.URL.Path, "/api/v1/servers/localhost/zones/")
			_ = json.NewEncoder(w).Encode(pdns.ZoneInfo{
				ID:     zone,
				Name:   zone,
				Kind:   "Native",
				Serial: 1795239183,
				RRsets: []pdns.RRSet{
					{Name: zone, Type: "SOA", TTL: 3600, Records: []pdns.Record{{Content: "ns1." + zone + " hostmaster." + zone + " 1795239183 10800 3600 604800 3600"}}},
					{Name: zone, Type: "NS", TTL: 3600, Records: []pdns.Record{{Content: "ns1." + zone}, {Content: "ns2." + zone}}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer pdnsSrv.Close()
	u, _ := url.Parse(pdnsSrv.URL)

	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "wdev.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	etcDir := filepath.Join(tmp, "etc")
	_ = os.MkdirAll(etcDir, 0755)
	hostsFile := filepath.Join(tmp, "hosts")
	_ = os.WriteFile(hostsFile, []byte("127.0.0.1 localhost\n"), 0644)

	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         "3200",
		WdevEtc:          etcDir,
		NginxSitesAvail:  filepath.Join(tmp, "sites-available"),
		NginxSitesEnable: filepath.Join(tmp, "sites-enabled"),
		WebRootBase:      filepath.Join(tmp, "www"),
		HostsFile:        hostsFile,
	}

	pdnsMgr := pdns.New(cfg, db)
	_ = pdnsMgr.SetMode("vps")
	confData := "VPS_NETBIRD_IP=\"" + u.Hostname() + "\"\n" +
		"VPS_PUBLIC_IP=\"103.171.85.72\"\n" +
		"API_KEY=\"secret-test-key\"\n" +
		"PDNS_PORT=\"" + u.Port() + "\"\n" +
		"AGENT_PORT=\"8082\"\n"
	if err := os.WriteFile(filepath.Join(etcDir, "edge-dns.conf"), []byte(confData), 0600); err != nil {
		t.Fatal(err)
	}

	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	inst := installer.New(cfg, db)
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, runner.New(db), inst, siteMgr, nil, nil, pdnsMgr, nil, authMgr)

	// 1. Default POST /api/pdns/zones creates zone + static HTML vhost
	req := httptest.NewRequest(http.MethodPost, "/api/pdns/zones", strings.NewReader(`{"zone_name":"portal.my.id"}`))
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/pdns/zones code = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status       string `json:"status"`
		Zone         string `json:"zone"`
		VHostStatus  string `json:"vhost_status"`
		VHostCreated bool   `json:"vhost_created"`
		VHostRoot    string `json:"vhost_root"`
		VHostURL     string `json:"vhost_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "created" || resp.Zone != "portal.my.id" || !resp.VHostCreated || resp.VHostStatus != "created" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if _, err := os.Stat(filepath.Join(cfg.WebRootBase, "portal.my.id", "index.html")); err != nil {
		t.Fatalf("expected index.html to exist: %v", err)
	}

	// 2. Explicit create_vhost:false skips vhost creation
	req2 := httptest.NewRequest(http.MethodPost, "/api/pdns/zones", strings.NewReader(`{"zone_name":"dnsonly.my.id","create_vhost":false}`))
	rec2 := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST /api/pdns/zones (dnsonly) code = %d, body=%s", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		VHostStatus  string `json:"vhost_status"`
		VHostCreated bool   `json:"vhost_created"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.VHostCreated || resp2.VHostStatus != "skipped" {
		t.Fatalf("expected skipped vhost when create_vhost=false, got %+v", resp2)
	}
	if _, err := os.Stat(filepath.Join(cfg.WebRootBase, "dnsonly.my.id", "index.html")); !os.IsNotExist(err) {
		t.Fatalf("did not expect index.html when create_vhost=false")
	}
}

func TestHandleSiteSSLValidationAndStartTask(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "site-ssl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         "3200",
		WdevEtc:          filepath.Join(tmp, "etc"),
		NginxSitesAvail:  filepath.Join(tmp, "sites-available"),
		NginxSitesEnable: filepath.Join(tmp, "sites-enabled"),
		WebRootBase:      filepath.Join(tmp, "www"),
		HostsFile:        filepath.Join(tmp, "hosts"),
	}
	_ = os.WriteFile(cfg.HostsFile, []byte("127.0.0.1 localhost\n"), 0644)

	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	doneCh := make(chan struct{})
	siteMgr.SetCertbotExecFn(func(ctx context.Context, cb func(string), bin string, args []string) error {
		close(doneCh)
		return nil
	})
	if _, err := siteMgr.EnsureDomainStaticVhost("nikaget.my.id"); err != nil {
		t.Fatal(err)
	}

	run := runner.New(db)
	inst := installer.New(cfg, db)
	srv := New(cfg, db, run, inst, siteMgr, nil, nil, nil, nil, auth.New(cfg, db))

	// 1. Reject GET
	reqGet := httptest.NewRequest(http.MethodGet, "/api/sites/ssl", nil)
	recGet := httptest.NewRecorder()
	srv.mux.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/sites/ssl = %d, want 405", recGet.Code)
	}

	// 2. Reject local .test domain
	reqLocal := httptest.NewRequest(http.MethodPost, "/api/sites/ssl", strings.NewReader(`{"domain":"myapp.test"}`))
	recLocal := httptest.NewRecorder()
	srv.mux.ServeHTTP(recLocal, reqLocal)
	if recLocal.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/sites/ssl (.test) = %d, want 400", recLocal.Code)
	}

	// 3. Reject missing vhost
	reqMissing := httptest.NewRequest(http.MethodPost, "/api/sites/ssl", strings.NewReader(`{"domain":"unknown.my.id"}`))
	recMissing := httptest.NewRecorder()
	srv.mux.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("POST /api/sites/ssl (missing) = %d, want 404", recMissing.Code)
	}

	// 4. Valid POST /api/sites/ssl starts native task and executes certbot runner
	if reqSudo, _ := inst.CheckSudoRequired(); !reqSudo {
		reqOK := httptest.NewRequest(http.MethodPost, "/api/sites/ssl", strings.NewReader(`{"domain":"nikaget.my.id"}`))
		recOK := httptest.NewRecorder()
		srv.mux.ServeHTTP(recOK, reqOK)
		if recOK.Code != http.StatusOK {
			t.Fatalf("POST /api/sites/ssl = %d, body=%s", recOK.Code, recOK.Body.String())
		}
		var body struct {
			Status string `json:"status"`
			TaskID int64  `json:"task_id"`
			Domain string `json:"domain"`
		}
		if err := json.Unmarshal(recOK.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Status != "started" || body.TaskID == 0 || body.Domain != "nikaget.my.id" {
			t.Fatalf("unexpected /api/sites/ssl response: %+v", body)
		}
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for certbot task execution")
		}
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			if run.GetActiveTask() == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestHandleSiteFixPermsValidationAndExec(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "fix-perms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{
		NginxSitesAvail:  filepath.Join(dir, "sites-available"),
		NginxSitesEnable: filepath.Join(dir, "sites-enabled"),
		WebRootBase:      filepath.Join(dir, "www"),
		HostsFile:        filepath.Join(dir, "hosts"),
	}
	_ = os.WriteFile(cfg.HostsFile, []byte("127.0.0.1 localhost\n"), 0644)

	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	if _, err := siteMgr.EnsureDomainStaticVhost("statis.test"); err != nil {
		t.Fatal(err)
	}
	laraDir := filepath.Join(cfg.WebRootBase, "lara")
	if err := os.MkdirAll(filepath.Join(laraDir, "public", "temp"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := siteMgr.CreateSite(site.CreateOptions{
		Domain:     "lara.test",
		RootPath:   laraDir,
		PHPVersion: "8.4",
		Framework:  "laravel",
		SkipHosts:  true,
	}); err != nil {
		t.Fatal(err)
	}

	srv := New(cfg, db, runner.New(db), installer.New(cfg, db), siteMgr, nil, nil, nil, nil, auth.New(cfg, db))

	reqGet := httptest.NewRequest(http.MethodGet, "/api/sites/fix-perms", nil)
	recGet := httptest.NewRecorder()
	srv.mux.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/sites/fix-perms = %d, want 405", recGet.Code)
	}

	reqMissing := httptest.NewRequest(http.MethodPost, "/api/sites/fix-perms", strings.NewReader(`{"domain":"tidakada.test"}`))
	recMissing := httptest.NewRecorder()
	srv.mux.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("POST /api/sites/fix-perms missing = %d, want 404", recMissing.Code)
	}

	reqStatic := httptest.NewRequest(http.MethodPost, "/api/sites/fix-perms", strings.NewReader(`{"domain":"statis.test"}`))
	recStatic := httptest.NewRecorder()
	srv.mux.ServeHTTP(recStatic, reqStatic)
	if recStatic.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/sites/fix-perms static = %d, want 400", recStatic.Code)
	}

	// Verify valid PHP site request returns 200 (or sudo_required when non-root needs chown)
	reqOK := httptest.NewRequest(http.MethodPost, "/api/sites/fix-perms", strings.NewReader(`{"domain":"lara.test"}`))
	recOK := httptest.NewRecorder()
	srv.mux.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("POST /api/sites/fix-perms php = %d, body=%s", recOK.Code, recOK.Body.String())
	}
}

func TestHandleSitesPostAutoAddsSubdomainARecordInVPSMode(t *testing.T) {
	var patchedBody string
	pdnsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/servers/localhost/zones":
			_ = json.NewEncoder(w).Encode([]pdns.ZoneInfo{{ID: "nikaget.my.id.", Name: "nikaget.my.id."}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/servers/localhost/zones/nikaget.my.id.":
			_ = json.NewEncoder(w).Encode(pdns.ZoneInfo{
				ID:   "nikaget.my.id.",
				Name: "nikaget.my.id.",
				RRsets: []pdns.RRSet{
					{Name: "nikaget.my.id.", Type: "A", TTL: 300, Records: []pdns.Record{{Content: "103.171.85.72"}}},
				},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/servers/localhost/zones/nikaget.my.id.":
			b, _ := io.ReadAll(r.Body)
			patchedBody = string(b)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer pdnsSrv.Close()
	u, _ := url.Parse(pdnsSrv.URL)

	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "wdev.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	etcDir := filepath.Join(tmp, "etc")
	_ = os.MkdirAll(etcDir, 0755)
	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         "3200",
		WdevEtc:          etcDir,
		NginxSitesAvail:  filepath.Join(tmp, "sites-available"),
		NginxSitesEnable: filepath.Join(tmp, "sites-enabled"),
		WebRootBase:      filepath.Join(tmp, "www"),
	}
	pdnsMgr := pdns.New(cfg, db)
	_ = pdnsMgr.SetMode("vps")
	confData := "VPS_NETBIRD_IP=\"" + u.Hostname() + "\"\n" +
		"VPS_PUBLIC_IP=\"103.171.85.72\"\n" +
		"API_KEY=\"secret-test-key\"\n" +
		"PDNS_PORT=\"" + u.Port() + "\"\n" +
		"AGENT_PORT=\"8082\"\n"
	if err := os.WriteFile(filepath.Join(etcDir, "edge-dns.conf"), []byte(confData), 0600); err != nil {
		t.Fatal(err)
	}

	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	inst := installer.New(cfg, db)
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, runner.New(db), inst, siteMgr, nil, nil, pdnsMgr, nil, authMgr)

	req := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(`{"domain":"app.nikaget.my.id","framework":"static"}`))
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/sites code = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status    string `json:"status"`
		DNSSynced bool   `json:"dns_synced"`
		DNSZone   string `json:"dns_zone"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "created" || !resp.DNSSynced || resp.DNSZone != "nikaget.my.id" {
		t.Fatalf("unexpected POST /api/sites response: %+v", resp)
	}
	if !strings.Contains(patchedBody, `"app.nikaget.my.id."`) || !strings.Contains(patchedBody, `"103.171.85.72"`) {
		t.Fatalf("expected PowerDNS PATCH with A record for app.nikaget.my.id., got: %s", patchedBody)
	}

	// Verifikasi GET dan PUT /api/sites/{domain} (Ubah Virtual Host)
	reqGetSite := httptest.NewRequest(http.MethodGet, "/api/sites/app.nikaget.my.id", nil)
	recGetSite := httptest.NewRecorder()
	srv.mux.ServeHTTP(recGetSite, reqGetSite)
	if recGetSite.Code != http.StatusOK {
		t.Fatalf("GET /api/sites/app.nikaget.my.id code = %d, body=%s", recGetSite.Code, recGetSite.Body.String())
	}

	reqPutSite := httptest.NewRequest(http.MethodPut, "/api/sites/app.nikaget.my.id", strings.NewReader(`{"framework":"ci4","php_version":"8.3"}`))
	recPutSite := httptest.NewRecorder()
	srv.mux.ServeHTTP(recPutSite, reqPutSite)
	if recPutSite.Code != http.StatusOK {
		t.Fatalf("PUT /api/sites/app.nikaget.my.id code = %d, body=%s", recPutSite.Code, recPutSite.Body.String())
	}
	var putResp struct {
		Status string           `json:"status"`
		Site   store.SiteRecord `json:"site"`
	}
	if err := json.Unmarshal(recPutSite.Body.Bytes(), &putResp); err != nil {
		t.Fatal(err)
	}
	if putResp.Status != "updated" || putResp.Site.Framework != "ci4" || putResp.Site.PHPVersion != "8.3" {
		t.Fatalf("unexpected PUT /api/sites response: %+v", putResp)
	}

	// Verifikasi validasi POST /api/mail/account/password dan POST /api/service-config/postgresql/save-role & delete-role
	reqPwd := httptest.NewRequest(http.MethodPost, "/api/mail/account/password", strings.NewReader(`{"email":"invalid","password":"123"}`))
	recPwd := httptest.NewRecorder()
	srv.mux.ServeHTTP(recPwd, reqPwd)
	if recPwd.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/mail/account/password without mailMgr = %d, want 503", recPwd.Code)
	}

	srv.svcCfgMgr = serviceconfig.New(inst.GetSudoPassword)
	reqRole := httptest.NewRequest(http.MethodPost, "/api/service-config/postgresql/save-role", strings.NewReader(`{"role":"bad;drop","can_login":true,"password":"abc"}`))
	recRole := httptest.NewRecorder()
	srv.mux.ServeHTTP(recRole, reqRole)
	if recRole.Code != http.StatusBadRequest && recRole.Code != http.StatusOK {
		t.Fatalf("unexpected POST save-role status %d: %s", recRole.Code, recRole.Body.String())
	}
	if recRole.Code == http.StatusOK && !strings.Contains(recRole.Body.String(), "sudo_required") {
		t.Fatalf("expected sudo_required when code=200, got: %s", recRole.Body.String())
	}

	reqDelRole := httptest.NewRequest(http.MethodPost, "/api/service-config/postgresql/delete-role", strings.NewReader(`{"role":"postgres"}`))
	recDelRole := httptest.NewRecorder()
	srv.mux.ServeHTTP(recDelRole, reqDelRole)
	if recDelRole.Code == http.StatusOK && !strings.Contains(recDelRole.Body.String(), "sudo_required") {
		t.Fatalf("unexpected POST delete-role OK body: %s", recDelRole.Body.String())
	}
}

func TestFileManagerEndpointsSecurityAndCRUD(t *testing.T) {
	tmp := t.TempDir()
	rootDir := filepath.Join(tmp, "www")
	outsideDir := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(rootDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0755); err != nil {
		t.Fatal(err)
	}

	db, err := store.New(filepath.Join(tmp, "wdev.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: filepath.Join(tmp, "etc"), WebRootBase: rootDir}
	inst := installer.New(cfg, db)
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, runner.New(db), inst, nil, nil, nil, nil, nil, authMgr)
	srv.FileManager().SetRoots(rootDir)

	// 1. List root
	recList := httptest.NewRecorder()
	srv.mux.ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/api/files/list?path="+url.QueryEscape(rootDir), nil))
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/files/list = %d, body=%s", recList.Code, recList.Body.String())
	}

	// 2. Write + Read file via API
	targetFile := filepath.Join(rootDir, "hello.txt")
	reqWrite := httptest.NewRequest(http.MethodPost, "/api/files/write", strings.NewReader(`{"path":`+strconvQuote(targetFile)+`,"content":"halo wdev"}`))
	recWrite := httptest.NewRecorder()
	srv.mux.ServeHTTP(recWrite, reqWrite)
	if recWrite.Code != http.StatusOK {
		t.Fatalf("POST /api/files/write = %d, body=%s", recWrite.Code, recWrite.Body.String())
	}

	recRead := httptest.NewRecorder()
	srv.mux.ServeHTTP(recRead, httptest.NewRequest(http.MethodGet, "/api/files/read?path="+url.QueryEscape(targetFile), nil))
	if recRead.Code != http.StatusOK || !strings.Contains(recRead.Body.String(), "halo wdev") {
		t.Fatalf("GET /api/files/read = %d, body=%s", recRead.Code, recRead.Body.String())
	}

	// 3. Traversal outside allowed root must return 403 Forbidden
	recForbidden := httptest.NewRecorder()
	srv.mux.ServeHTTP(recForbidden, httptest.NewRequest(http.MethodGet, "/api/files/list?path="+url.QueryEscape(outsideDir), nil))
	if recForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for outside root, got %d (%s)", recForbidden.Code, recForbidden.Body.String())
	}

	// 4. Multipart Upload preserving rel_paths + Download single file + FetchURL SSRF protection
	var upBuf bytes.Buffer
	mw := multipart.NewWriter(&upBuf)
	_ = mw.WriteField("dir", rootDir)
	_ = mw.WriteField("overwrite", "true")
	_ = mw.WriteField("rel_paths", "assets/app.js")
	pw, _ := mw.CreateFormFile("files", "app.js")
	_, _ = pw.Write([]byte("console.log('wdev');"))
	_ = mw.Close()

	reqUp := httptest.NewRequest(http.MethodPost, "/api/files/upload", &upBuf)
	reqUp.Header.Set("Content-Type", mw.FormDataContentType())
	recUp := httptest.NewRecorder()
	srv.mux.ServeHTTP(recUp, reqUp)
	if recUp.Code != http.StatusOK || !strings.Contains(recUp.Body.String(), `"count":1`) {
		t.Fatalf("POST /api/files/upload = %d, body=%s", recUp.Code, recUp.Body.String())
	}

	uploadedFile := filepath.Join(rootDir, "assets", "app.js")
	recDL := httptest.NewRecorder()
	srv.mux.ServeHTTP(recDL, httptest.NewRequest(http.MethodGet, "/api/files/download?paths="+url.QueryEscape(uploadedFile), nil))
	if recDL.Code != http.StatusOK || recDL.Body.String() != "console.log('wdev');" {
		t.Fatalf("GET /api/files/download = %d, body=%q", recDL.Code, recDL.Body.String())
	}

	reqFetchBad := httptest.NewRequest(http.MethodPost, "/api/files/fetch-url", strings.NewReader(`{"url":"http://127.0.0.1:8080/x","dir":`+strconvQuote(rootDir)+`}`))
	recFetchBad := httptest.NewRecorder()
	srv.mux.ServeHTTP(recFetchBad, reqFetchBad)
	if recFetchBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for loopback fetch-url, got %d (%s)", recFetchBad.Code, recFetchBad.Body.String())
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestTerminalInfoAndWebSocketPTY(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "term.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: filepath.Join(tmp, "etc"), WebRootBase: tmp}
	inst := installer.New(cfg, db)
	authMgr := auth.New(cfg, db)
	_ = authMgr.SetSecurityEntrance("secret-term")
	srv := New(cfg, db, runner.New(db), inst, nil, nil, nil, nil, nil, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux))))

	// 1. Unauthenticated / without entrance must be blocked with 404
	recUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/api/terminal/info", nil))
	if recUnauth.Code != http.StatusNotFound {
		t.Fatalf("expected 404 without entrance cookie, got %d", recUnauth.Code)
	}

	// Create valid session cookie
	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessionCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	// 2. Authenticated GET /api/terminal/info returns system info & shells
	reqInfo := httptest.NewRequest(http.MethodGet, "/api/terminal/info", nil)
	reqInfo.AddCookie(sessionCookie)
	recInfo := httptest.NewRecorder()
	handler.ServeHTTP(recInfo, reqInfo)
	if recInfo.Code != http.StatusOK {
		t.Fatalf("GET /api/terminal/info = %d, body=%s", recInfo.Code, recInfo.Body.String())
	}
	if !strings.Contains(recInfo.Body.String(), `"available_shells"`) {
		t.Fatalf("expected available_shells in /api/terminal/info, got %s", recInfo.Body.String())
	}

	// 3. Spin up HTTP test server to verify real WebSocket PTY upgrade + CSWSH protection
	ts := httptest.NewServer(handler)
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/terminal/ws?shell=" + url.QueryEscape("/bin/sh") + "&cwd=" + url.QueryEscape(tmp)
	tsURL, _ := url.Parse(ts.URL)

	// Cross-origin upgrade must fail
	badHeaders := http.Header{}
	badHeaders.Set("Cookie", sessionCookie.String())
	badHeaders.Set("Origin", "https://evil.example.net")
	if cBad, respBad, err := websocket.DefaultDialer.Dial(wsURL, badHeaders); err == nil {
		_ = cBad.Close()
		t.Fatalf("expected cross-origin WebSocket dial to fail")
	} else if respBad != nil && respBad.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin WebSocket, got %d", respBad.StatusCode)
	}

	// Same-origin authenticated upgrade must succeed
	okHeaders := http.Header{}
	okHeaders.Set("Cookie", sessionCookie.String())
	okHeaders.Set("Origin", "http://"+tsURL.Host)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, okHeaders)
	if err != nil {
		t.Fatalf("authenticated same-origin WebSocket dial failed: %v", err)
	}
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	// Read ready control JSON
	msgType, rawReady, err := conn.ReadMessage()
	if err != nil || msgType != websocket.TextMessage || !strings.Contains(string(rawReady), `"type":"ready"`) {
		t.Fatalf("expected ready text frame, got type=%d payload=%q err=%v", msgType, string(rawReady), err)
	}

	// Send resize JSON frame + shell command over binary frame
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","cols":120,"rows":35}`)); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, []byte("pwd && echo __WS_PTY_PASS__ && exit 0\n")); err != nil {
		t.Fatal(err)
	}

	var combined strings.Builder
	seenExit := false
	for i := 0; i < 64; i++ {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		mt, data, rerr := conn.ReadMessage()
		if rerr != nil {
			break
		}
		if mt == websocket.BinaryMessage {
			combined.Write(data)
		} else if mt == websocket.TextMessage && strings.Contains(string(data), `"type":"exit"`) {
			seenExit = true
			break
		}
	}

	if !strings.Contains(combined.String(), "__WS_PTY_PASS__") || !seenExit {
		t.Fatalf("expected __WS_PTY_PASS__ and exit event, seenExit=%v output=%q", seenExit, combined.String())
	}

	// 4. Audit log must record the session
	reqAudit := httptest.NewRequest(http.MethodGet, "/api/terminal/audit?limit=10", nil)
	reqAudit.AddCookie(sessionCookie)
	recAudit := httptest.NewRecorder()
	handler.ServeHTTP(recAudit, reqAudit)
	if recAudit.Code != http.StatusOK || !strings.Contains(recAudit.Body.String(), `"target_user"`) {
		t.Fatalf("GET /api/terminal/audit = %d, body=%s", recAudit.Code, recAudit.Body.String())
	}

	// 5. Step-Up Verification (/api/terminal/unlock & /api/terminal/lock & single-use ticket)
	_ = authMgr.SetPassword("StrongPass#2026")
	freshToken, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	freshCookie := &http.Cookie{Name: auth.CookieSessionName, Value: freshToken}
	srv.ensureTermSec().requireAll = true

	// Step-up enabled: WS without token/grant must return 403 terminal_unlock_required
	stepHeaders := http.Header{}
	stepHeaders.Set("Cookie", freshCookie.String())
	stepHeaders.Set("Origin", "http://"+tsURL.Host)
	if cLocked, respLocked, err := websocket.DefaultDialer.Dial(wsURL, stepHeaders); err == nil {
		_ = cLocked.Close()
		t.Fatal("expected WS without unlock token to fail with 403")
	} else if respLocked == nil || respLocked.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 terminal_unlock_required, got resp=%+v err=%v", respLocked, err)
	}

	// Even with auth_enabled=false, VerifyAdminPassword stays strict
	_ = authMgr.SetAuthEnabled(false)
	if authMgr.VerifyAdminPassword("wrong-password") {
		t.Fatal("VerifyAdminPassword must reject wrong password even when auth_enabled=false")
	}
	if !authMgr.VerifyAdminPassword("StrongPass#2026") {
		t.Fatal("VerifyAdminPassword must accept valid password")
	}
	_ = authMgr.SetAuthEnabled(true)

	// Wrong unlock password returns 401
	doPOST := func(path, body string, cookie *http.Cookie) (int, []byte) {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Origin", "http://"+tsURL.Host)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, derr := http.DefaultClient.Do(req)
		if derr != nil {
			t.Fatal(derr)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	if code, body := doPOST("/api/terminal/unlock", `{"password":"wrong","user":""}`, freshCookie); code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong unlock password, got %d (%s)", code, string(body))
	}

	// Valid unlock password returns single-use launch token (without remember)
	codeGood, bodyGood := doPOST("/api/terminal/unlock", `{"password":"StrongPass#2026","remember":false}`, freshCookie)
	if codeGood != http.StatusOK {
		t.Fatalf("POST /api/terminal/unlock = %d, body=%s", codeGood, string(bodyGood))
	}
	var unlockResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(bodyGood, &unlockResp); err != nil || unlockResp.Token == "" {
		t.Fatalf("invalid unlock JSON: %v body=%s", err, string(bodyGood))
	}

	// Dialing WITH ticket succeeds once, and replaying the same ticket fails (single-use)
	wsURLWithToken := wsURL + "&token=" + url.QueryEscape(unlockResp.Token)
	cUnlocked, _, err := websocket.DefaultDialer.Dial(wsURLWithToken, stepHeaders)
	if err != nil {
		t.Fatalf("WS dial with single-use unlock token failed: %v", err)
	}
	_ = cUnlocked.Close()

	if cReplay, respReplay, err := websocket.DefaultDialer.Dial(wsURLWithToken, stepHeaders); err == nil {
		_ = cReplay.Close()
		t.Fatal("expected single-use unlock token replay to fail")
	} else if respReplay == nil || respReplay.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on replay, got %+v err=%v", respReplay, err)
	}

	// Unlock with remember=true allows follow-up dial until POST /api/terminal/lock revokes it
	codeRem, bodyRem := doPOST("/api/terminal/unlock", `{"password":"StrongPass#2026","remember":true}`, freshCookie)
	if codeRem != http.StatusOK || !strings.Contains(string(bodyRem), `"root_unlocked":true`) {
		t.Fatalf("remember unlock failed: %d %s", codeRem, string(bodyRem))
	}

	cRem, _, err := websocket.DefaultDialer.Dial(wsURL, stepHeaders)
	if err != nil {
		t.Fatalf("WS dial under active root grant failed: %v", err)
	}
	_ = cRem.Close()

	if codeLock, bodyLock := doPOST("/api/terminal/lock", "", freshCookie); codeLock != http.StatusOK {
		t.Fatalf("POST /api/terminal/lock = %d (%s)", codeLock, string(bodyLock))
	}

	if cAfterLock, respAfterLock, err := websocket.DefaultDialer.Dial(wsURL, stepHeaders); err == nil {
		_ = cAfterLock.Close()
		t.Fatal("expected WS dial to fail after /api/terminal/lock")
	} else if respAfterLock == nil || respAfterLock.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 after lock, got %+v err=%v", respAfterLock, err)
	}
}

func TestTerminalSessionDetachReattachKeepAliveAndAuth(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "term-reattach.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: filepath.Join(tmp, "etc"), WebRootBase: tmp}
	inst := installer.New(cfg, db)
	authMgr := auth.New(cfg, db)
	_ = authMgr.SetPassword("ReattachPass#2026")
	srv := New(cfg, db, runner.New(db), inst, nil, nil, nil, nil, nil, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux))))

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	ts := httptest.NewServer(handler)
	defer ts.Close()
	tsURL, _ := url.Parse(ts.URL)

	headers := http.Header{}
	headers.Set("Cookie", sessCookie.String())
	headers.Set("Origin", "http://"+tsURL.Host)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/terminal/ws?shell=" + url.QueryEscape("/bin/sh") + "&cwd=" + url.QueryEscape(tmp)
	conn1, _, err := websocket.DefaultDialer.Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("initial WS dial failed: %v", err)
	}

	_ = conn1.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, readyRaw, err := conn1.ReadMessage()
	if err != nil {
		t.Fatalf("failed to read ready frame: %v", err)
	}
	var readyMsg struct {
		Type      string `json:"type"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(readyRaw, &readyMsg); err != nil || readyMsg.Type != "ready" || readyMsg.SessionID == "" {
		t.Fatalf("unexpected ready frame: %s (%v)", string(readyRaw), err)
	}

	if err := conn1.WriteMessage(websocket.BinaryMessage, []byte("export WDEV_REATTACH_VAL=alive_ok && echo __FIRST_CONN__\n")); err != nil {
		t.Fatal(err)
	}

	var firstOut strings.Builder
	for i := 0; i < 32 && !strings.Contains(firstOut.String(), "__FIRST_CONN__"); i++ {
		_ = conn1.SetReadDeadline(time.Now().Add(3 * time.Second))
		mt, data, rerr := conn1.ReadMessage()
		if rerr != nil {
			t.Fatalf("read first conn failed: %v", rerr)
		}
		if mt == websocket.BinaryMessage {
			firstOut.Write(data)
		}
	}
	if !strings.Contains(firstOut.String(), "__FIRST_CONN__") {
		t.Fatalf("expected __FIRST_CONN__ output, got %q", firstOut.String())
	}

	// Simulate page refresh / accidental disconnect (close WS without sending exit)
	_ = conn1.Close()
	time.Sleep(80 * time.Millisecond)

	// Verify session remains alive & detached via GET /api/terminal/sessions
	doReq := func(method, path, body string) (int, []byte) {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Origin", "http://"+tsURL.Host)
		req.AddCookie(sessCookie)
		resp, derr := http.DefaultClient.Do(req)
		if derr != nil {
			t.Fatal(derr)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}

	codeList, bodyList := doReq(http.MethodGet, "/api/terminal/sessions", "")
	if codeList != http.StatusOK || !strings.Contains(string(bodyList), readyMsg.SessionID) {
		t.Fatalf("GET /api/terminal/sessions = %d, body=%s", codeList, string(bodyList))
	}

	// Toggle keep-alive and extend idle over HTTP API
	if codeKA, bodyKA := doReq(http.MethodPost, "/api/terminal/sessions/"+readyMsg.SessionID+"/keepalive", `{"enabled":true}`); codeKA != http.StatusOK || !strings.Contains(string(bodyKA), `"keep_alive":true`) {
		t.Fatalf("POST keepalive = %d, body=%s", codeKA, string(bodyKA))
	}
	if codeExt, bodyExt := doReq(http.MethodPost, "/api/terminal/sessions/"+readyMsg.SessionID+"/extend", ""); codeExt != http.StatusOK {
		t.Fatalf("POST extend = %d, body=%s", codeExt, string(bodyExt))
	}

	// Enforce step-up on reattach too
	srv.ensureTermSec().requireAll = true
	reattachURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/terminal/ws?session_id=" + url.QueryEscape(readyMsg.SessionID)
	if cBad, respBad, dialErr := websocket.DefaultDialer.Dial(reattachURL, headers); dialErr == nil {
		_ = cBad.Close()
		t.Fatal("expected step-up enforced on reattach when requireAll=true")
	} else if respBad == nil || respBad.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on locked reattach, got resp=%+v err=%v", respBad, dialErr)
	}

	codeUnlock, bodyUnlock := doReq(http.MethodPost, "/api/terminal/unlock", `{"password":"ReattachPass#2026","remember":false}`)
	if codeUnlock != http.StatusOK {
		t.Fatalf("POST unlock = %d, body=%s", codeUnlock, string(bodyUnlock))
	}
	var unlockRes struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(bodyUnlock, &unlockRes)

	conn2, _, err := websocket.DefaultDialer.Dial(reattachURL+"&token="+url.QueryEscape(unlockRes.Token), headers)
	if err != nil {
		t.Fatalf("reattach WS dial with token failed: %v", err)
	}
	defer conn2.Close()

	_ = conn2.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, ready2Raw, err := conn2.ReadMessage()
	if err != nil {
		t.Fatalf("failed to read reattached ready frame: %v", err)
	}
	if !strings.Contains(string(ready2Raw), `"reattached":true`) || !strings.Contains(string(ready2Raw), `"keep_alive":true`) {
		t.Fatalf("expected reattached=true and keep_alive=true in ready frame, got %s", string(ready2Raw))
	}

	// Verify exported shell variable persisted across disconnect/reattach!
	if err := conn2.WriteMessage(websocket.BinaryMessage, []byte("echo __VAR:$WDEV_REATTACH_VAL\n")); err != nil {
		t.Fatal(err)
	}
	var secondOut strings.Builder
	for i := 0; i < 64 && !strings.Contains(secondOut.String(), "__VAR:alive_ok"); i++ {
		_ = conn2.SetReadDeadline(time.Now().Add(3 * time.Second))
		mt, data, rerr := conn2.ReadMessage()
		if rerr != nil {
			t.Fatalf("read reattached conn failed: %v", rerr)
		}
		if mt == websocket.BinaryMessage {
			secondOut.Write(data)
		}
	}
	if !strings.Contains(secondOut.String(), "__FIRST_CONN__") || !strings.Contains(secondOut.String(), "__VAR:alive_ok") {
		t.Fatalf("expected replayed history + preserved env var, got:\n%s", secondOut.String())
	}

	// Explicit DELETE closes session immediately
	if codeDel, bodyDel := doReq(http.MethodDelete, "/api/terminal/sessions/"+readyMsg.SessionID, ""); codeDel != http.StatusOK {
		t.Fatalf("DELETE session = %d, body=%s", codeDel, string(bodyDel))
	}
	time.Sleep(50 * time.Millisecond)
	_, bodyAfterDel := doReq(http.MethodGet, "/api/terminal/sessions", "")
	if strings.Contains(string(bodyAfterDel), readyMsg.SessionID) {
		t.Fatalf("expected deleted session removed from list, got %s", string(bodyAfterDel))
	}
}

func TestPanelDomainBindingSSLAndBlockIP(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "panel-dom.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	hostsFile := filepath.Join(tmp, "hosts")
	_ = os.WriteFile(hostsFile, []byte("127.0.0.1 localhost\n"), 0644)

	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         "3200",
		WdevEtc:          filepath.Join(tmp, "etc"),
		NginxSitesAvail:  filepath.Join(tmp, "sites-available"),
		NginxSitesEnable: filepath.Join(tmp, "sites-enabled"),
		WebRootBase:      filepath.Join(tmp, "www"),
		HostsFile:        hostsFile,
	}

	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	certbotShouldFail := false
	siteMgr.SetCertbotExecFn(func(ctx context.Context, cb func(string), bin string, args []string) error {
		if certbotShouldFail {
			return io.ErrUnexpectedEOF
		}
		return nil
	})

	// Buat satu situs reguler agar domain konflik terdeteksi & daftar available_domains terisi
	if _, err := siteMgr.EnsureDomainStaticVhost("appsone.id"); err != nil {
		t.Fatal(err)
	}

	run := runner.New(db)
	inst := installer.New(cfg, db)
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, run, inst, siteMgr, nil, nil, nil, nil, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapPanelDomain(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux)))))

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	// 1. GET /api/panel/domain awal -> kosong, available_domains berisi appsone.id
	reqGet := httptest.NewRequest(http.MethodGet, "/api/panel/domain", nil)
	reqGet.Host = "103.171.85.72:3200"
	reqGet.AddCookie(sessCookie)
	recGet := httptest.NewRecorder()
	handler.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK || !strings.Contains(recGet.Body.String(), `"appsone.id"`) {
		t.Fatalf("GET /api/panel/domain = %d, body=%s", recGet.Code, recGet.Body.String())
	}

	// 2. Reject mengikat domain yang sudah dipakai VHost website reguler
	reqConflict := httptest.NewRequest(http.MethodPost, "/api/panel/domain", strings.NewReader(`{"domain":"appsone.id","ssl_mode":"letsencrypt"}`))
	reqConflict.Host = "103.171.85.72:3200"
	reqConflict.Header.Set("Origin", "http://103.171.85.72:3200")
	reqConflict.AddCookie(sessCookie)
	recConflict := httptest.NewRecorder()
	handler.ServeHTTP(recConflict, reqConflict)
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for existing non-panel vhost, got %d (%s)", recConflict.Code, recConflict.Body.String())
	}

	// 2b. Jika bukan root tanpa sudo, endpoint mengembalikan status sudo_required
	if reqSudo, _ := inst.CheckSudoRequired(); reqSudo {
		reqSudoResp := httptest.NewRequest(http.MethodPost, "/api/panel/domain", strings.NewReader(`{"domain":"panel.appsone.id","ssl_mode":"letsencrypt"}`))
		reqSudoResp.Host = "103.171.85.72:3200"
		reqSudoResp.Header.Set("Origin", "http://103.171.85.72:3200")
		reqSudoResp.AddCookie(sessCookie)
		recSudoResp := httptest.NewRecorder()
		handler.ServeHTTP(recSudoResp, reqSudoResp)
		if recSudoResp.Code != http.StatusOK || !strings.Contains(recSudoResp.Body.String(), `"sudo_required"`) {
			t.Fatalf("expected sudo_required when non-root, got %d (%s)", recSudoResp.Code, recSudoResp.Body.String())
		}
	}

	// Nonaktifkan sudo gate installer agar unit test mengeksekusi task Let's Encrypt mock & binding secara deterministik
	srv.installer = nil

	// 3. Jika Let's Encrypt gagal, binding & block IP TIDAK boleh aktif (anti lockout)
	certbotShouldFail = true
	reqFailLE := httptest.NewRequest(http.MethodPost, "/api/panel/domain", strings.NewReader(`{"domain":"panel.appsone.id","ssl_mode":"letsencrypt","block_direct_ip":true}`))
	reqFailLE.Host = "103.171.85.72:3200"
	reqFailLE.Header.Set("Origin", "http://103.171.85.72:3200")
	reqFailLE.AddCookie(sessCookie)
	recFailLE := httptest.NewRecorder()
	handler.ServeHTTP(recFailLE, reqFailLE)
	if recFailLE.Code != http.StatusOK || !strings.Contains(recFailLE.Body.String(), `"started"`) {
		t.Fatalf("expected task start 200, got %d (%s)", recFailLE.Code, recFailLE.Body.String())
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if run.GetActiveTask() == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if authMgr.GetPanelDomain() != "" || authMgr.IsBlockDirectIP() {
		t.Fatalf("panel domain & block IP must stay disabled if certbot failed")
	}

	// 4. Sukses bind subdomain panel.appsone.id dengan HTTPS + Block Direct IP
	certbotShouldFail = false
	reqBind := httptest.NewRequest(http.MethodPost, "/api/panel/domain", strings.NewReader(`{"domain":"panel.appsone.id","ssl_mode":"letsencrypt","block_direct_ip":true}`))
	reqBind.Host = "103.171.85.72:3200"
	reqBind.Header.Set("Origin", "http://103.171.85.72:3200")
	reqBind.AddCookie(sessCookie)
	recBind := httptest.NewRecorder()
	handler.ServeHTTP(recBind, reqBind)
	if recBind.Code != http.StatusOK || !strings.Contains(recBind.Body.String(), `"started"`) {
		t.Fatalf("POST /api/panel/domain = %d, body=%s", recBind.Code, recBind.Body.String())
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if run.GetActiveTask() == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	dom, sslOn, blockIP := authMgr.PanelDomainConfig()
	if dom != "panel.appsone.id" || !sslOn || !blockIP {
		t.Fatalf("unexpected PanelDomainConfig: dom=%q ssl=%v blockIP=%v", dom, sslOn, blockIP)
	}

	// Pastikan config Nginx proxy terbentuk dengan upload limit 260m
	confBytes, err := os.ReadFile(filepath.Join(cfg.NginxSitesAvail, "panel.appsone.id"))
	if err != nil || !strings.Contains(string(confBytes), "proxy_pass http://127.0.0.1:3200") || !strings.Contains(string(confBytes), "client_max_body_size 260m") {
		t.Fatalf("unexpected nginx proxy vhost conf: err=%v body=%s", err, string(confBytes))
	}

	// 5. Setelah domain terikat, akses via nomor IP WAJIB diblokir (403) tanpa membocorkan nama domain
	for _, hostHeader := range []string{"103.171.85.72:3200", "127.0.0.1:3200"} {
		reqIPWeb := httptest.NewRequest(http.MethodGet, "/", nil)
		reqIPWeb.Host = hostHeader
		recIPWeb := httptest.NewRecorder()
		handler.ServeHTTP(recIPWeb, reqIPWeb)
		if recIPWeb.Code != http.StatusForbidden || strings.Contains(recIPWeb.Body.String(), "panel.appsone.id") {
			t.Fatalf("direct IP web access (%s) = %d body=%s", hostHeader, recIPWeb.Code, recIPWeb.Body.String())
		}

		reqIPAPI := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		reqIPAPI.Host = hostHeader
		reqIPAPI.AddCookie(sessCookie)
		recIPAPI := httptest.NewRecorder()
		handler.ServeHTTP(recIPAPI, reqIPAPI)
		if recIPAPI.Code != http.StatusForbidden || !strings.Contains(recIPAPI.Body.String(), "panel_domain_required") {
			t.Fatalf("direct IP API access (%s) = %d body=%s", hostHeader, recIPAPI.Code, recIPAPI.Body.String())
		}
	}

	// 6. Koneksi langsung ke port panel dari IP publik dengan header Host spoofed wajib ditolak 403,
	//    sedangkan HTTP biasa melalui reverse proxy terpercaya (127.0.0.1, tanpa X-Forwarded-Proto) di-redirect 308 ke HTTPS
	reqSpoofHost := httptest.NewRequest(http.MethodGet, "/files", nil)
	reqSpoofHost.Host = "panel.appsone.id:3200"
	reqSpoofHost.RemoteAddr = "103.171.85.72:54321"
	recSpoofHost := httptest.NewRecorder()
	handler.ServeHTTP(recSpoofHost, reqSpoofHost)
	if recSpoofHost.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for untrusted direct peer spoofing panel domain Host, got %d body=%s", recSpoofHost.Code, recSpoofHost.Body.String())
	}

	reqHTTPDom := httptest.NewRequest(http.MethodGet, "/files", nil)
	reqHTTPDom.Host = "panel.appsone.id:3200"
	reqHTTPDom.RemoteAddr = "127.0.0.1:54321"
	recHTTPDom := httptest.NewRecorder()
	handler.ServeHTTP(recHTTPDom, reqHTTPDom)
	if recHTTPDom.Code != http.StatusPermanentRedirect || recHTTPDom.Header().Get("Location") != "https://panel.appsone.id/files" {
		t.Fatalf("expected 308 redirect to https://panel.appsone.id/files via trusted proxy, got %d loc=%q", recHTTPDom.Code, recHTTPDom.Header().Get("Location"))
	}

	// 7. Akses lewat proxy HTTPS Nginx (peer 127.0.0.1 + X-Forwarded-Proto: https + Host: panel.appsone.id) diizinkan
	reqHTTPSDom := httptest.NewRequest(http.MethodGet, "/api/panel/domain", nil)
	reqHTTPSDom.Host = "panel.appsone.id"
	reqHTTPSDom.RemoteAddr = "127.0.0.1:45678"
	reqHTTPSDom.Header.Set("X-Forwarded-Proto", "https")
	reqHTTPSDom.AddCookie(sessCookie)
	recHTTPSDom := httptest.NewRecorder()
	handler.ServeHTTP(recHTTPSDom, reqHTTPSDom)
	if recHTTPSDom.Code != http.StatusOK {
		t.Fatalf("HTTPS domain proxied access = %d, body=%s", recHTTPSDom.Code, recHTTPSDom.Body.String())
	}

	// 8. Unbind domain memulihkan akses via IP
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/panel/domain", strings.NewReader(`{"remove_vhost":true}`))
	reqDel.Host = "panel.appsone.id"
	reqDel.RemoteAddr = "127.0.0.1:45678"
	reqDel.Header.Set("X-Forwarded-Proto", "https")
	reqDel.Header.Set("Origin", "https://panel.appsone.id")
	reqDel.AddCookie(sessCookie)
	recDel := httptest.NewRecorder()
	handler.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/panel/domain = %d, body=%s", recDel.Code, recDel.Body.String())
	}

	reqIPAfter := httptest.NewRequest(http.MethodGet, "/api/panel/domain", nil)
	reqIPAfter.Host = "103.171.85.72:3200"
	reqIPAfter.AddCookie(sessCookie)
	recIPAfter := httptest.NewRecorder()
	handler.ServeHTTP(recIPAfter, reqIPAfter)
	if recIPAfter.Code != http.StatusOK {
		t.Fatalf("expected IP access restored after unbind, got %d", recIPAfter.Code)
	}
}

func TestPanelDirectSSLMultiplexAndRedirect(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "panel-ssl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         portStr,
		WdevEtc:          filepath.Join(tmp, "etc"),
		NginxSitesAvail:  filepath.Join(tmp, "sites-available"),
		NginxSitesEnable: filepath.Join(tmp, "sites-enabled"),
		WebRootBase:      filepath.Join(tmp, "www"),
	}

	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	run := runner.New(db)
	inst := installer.New(cfg, db)
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, run, inst, siteMgr, nil, nil, nil, nil, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapPanelDomain(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux)))))

	go func() {
		_ = srv.listenAndServeMux(ln, handler)
	}()

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}
	baseHTTP := "http://" + ln.Addr().String()
	baseHTTPS := "https://" + ln.Addr().String()

	noRedirectHTTP := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Sebelum Panel SSL diaktifkan, HTTP ke port panel tetap dilayani normal (200 OK)
	reqBefore, _ := http.NewRequest(http.MethodGet, baseHTTP+"/api/panel/domain", nil)
	reqBefore.AddCookie(sessCookie)
	respBefore, err := noRedirectHTTP.Do(reqBefore)
	if err != nil {
		t.Fatalf("HTTP GET before Panel SSL failed: %v", err)
	}
	respBefore.Body.Close()
	if respBefore.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 before Panel SSL, got %d", respBefore.StatusCode)
	}

	// 2. Aktifkan Direct Panel SSL via POST /api/panel/ssl
	reqEnable, _ := http.NewRequest(http.MethodPost, baseHTTP+"/api/panel/ssl", strings.NewReader(`{"enabled":true,"hosts":["103.171.85.72"]}`))
	reqEnable.Header.Set("Origin", baseHTTP)
	reqEnable.AddCookie(sessCookie)
	respEnable, err := noRedirectHTTP.Do(reqEnable)
	if err != nil {
		t.Fatalf("POST /api/panel/ssl failed: %v", err)
	}
	enableBody, _ := io.ReadAll(respEnable.Body)
	respEnable.Body.Close()
	if respEnable.StatusCode != http.StatusOK || !strings.Contains(string(enableBody), `"panel_ssl_enabled":true`) {
		t.Fatalf("POST /api/panel/ssl = %d, body=%s", respEnable.StatusCode, string(enableBody))
	}

	// Verifikasi file sertifikat & private key panel otomatis terbuat
	certPath, keyPath := authMgr.PanelSSLPaths()
	if _, err := os.Stat(certPath); err != nil {
		t.Fatalf("expected panel-ssl.crt at %s: %v", certPath, err)
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("expected panel-ssl.key at %s: %v", keyPath, err)
	}

	// 3. Setelah Panel SSL aktif, request HTTP biasa pada port yang sama wajib dialihkan (308 -> https://...)
	reqHTTPAfter, _ := http.NewRequest(http.MethodGet, baseHTTP+"/api/panel/domain", nil)
	reqHTTPAfter.AddCookie(sessCookie)
	respHTTPAfter, err := noRedirectHTTP.Do(reqHTTPAfter)
	if err != nil {
		t.Fatalf("HTTP GET after Panel SSL failed: %v", err)
	}
	respHTTPAfter.Body.Close()
	if respHTTPAfter.StatusCode != http.StatusPermanentRedirect {
		t.Fatalf("expected 308 Permanent Redirect from HTTP->HTTPS, got %d", respHTTPAfter.StatusCode)
	}
	loc := respHTTPAfter.Header.Get("Location")
	if !strings.HasPrefix(loc, baseHTTPS+"/") {
		t.Fatalf("expected HTTPS redirect Location starting with %s/, got %q", baseHTTPS, loc)
	}

	// 4. Koneksi HTTPS langsung pada port yang sama dilayani dengan TLS ECDSA (200 OK + HSTS)
	httpsClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	reqHTTPS, _ := http.NewRequest(http.MethodGet, baseHTTPS+"/api/panel/domain", nil)
	reqHTTPS.AddCookie(sessCookie)
	respHTTPS, err := httpsClient.Do(reqHTTPS)
	if err != nil {
		t.Fatalf("HTTPS GET failed: %v", err)
	}
	httpsBody, _ := io.ReadAll(respHTTPS.Body)
	respHTTPS.Body.Close()
	if respHTTPS.StatusCode != http.StatusOK || !strings.Contains(string(httpsBody), `"panel_ssl_enabled":true`) {
		t.Fatalf("HTTPS GET /api/panel/domain = %d, body=%s", respHTTPS.StatusCode, string(httpsBody))
	}
	if respHTTPS.Header.Get("Strict-Transport-Security") == "" {
		t.Fatalf("expected Strict-Transport-Security header on HTTPS response")
	}

	// 5. GetPanelAccessInfo (sumber output wdev panel default) mengembalikan https:// untuk IP lokal/publik/NetBird
	info := authMgr.GetPanelAccessInfo("103.171.85.72", "100.64.0.10")
	if !info.PanelSSLEnabled {
		t.Fatalf("expected info.PanelSSLEnabled=true")
	}
	for _, u := range []string{info.LocalURL, info.PublicURL, info.NetbirdURL} {
		if !strings.HasPrefix(u, "https://") {
			t.Fatalf("expected https:// access URL in GetPanelAccessInfo when Panel SSL enabled, got %q", u)
		}
	}
}

func TestHandleMailRelayDNSSyncEndpointValidation(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "mail-sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{
		HTTPHost: "127.0.0.1",
		HTTPPort: "3200",
		WdevEtc:  filepath.Join(tmp, "etc"),
	}
	_ = os.MkdirAll(cfg.WdevEtc, 0755)
	pdnsMgr := pdns.New(cfg, db)
	mailMgr := mail.New(cfg, db, pdnsMgr)
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, runner.New(db), installer.New(cfg, db), nil, nil, nil, pdnsMgr, mailMgr, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapPanelDomain(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux)))))

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	reqMissing := httptest.NewRequest(http.MethodPost, "/api/mail/relay/dns/sync", strings.NewReader(`{"domain":""}`))
	reqMissing.Host = "127.0.0.1:3200"
	reqMissing.Header.Set("Origin", "http://127.0.0.1:3200")
	reqMissing.AddCookie(sessCookie)
	recMissing := httptest.NewRecorder()
	handler.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when domain empty, got %d (%s)", recMissing.Code, recMissing.Body.String())
	}

	reqLocal := httptest.NewRequest(http.MethodPost, "/api/mail/relay/dns/sync", strings.NewReader(`{"domain":"nikaget.my.id","provider":"local"}`))
	reqLocal.Host = "127.0.0.1:3200"
	reqLocal.Header.Set("Origin", "http://127.0.0.1:3200")
	reqLocal.AddCookie(sessCookie)
	recLocal := httptest.NewRecorder()
	handler.ServeHTTP(recLocal, reqLocal)
	if recLocal.Code != http.StatusOK || !strings.Contains(recLocal.Body.String(), `"nikaget.my.id"`) {
		t.Fatalf("expected 200 for non-Resend provider sync report, got %d (%s)", recLocal.Code, recLocal.Body.String())
	}
}

func TestHandleSitesEdgeModeAutoExposesAndDeletesCleanly(t *testing.T) {
	restoreNB := pdns.SetLocalNetbirdIPFn(func() string { return "100.64.0.22" })
	defer restoreNB()

	var pdnsPatches []string
	var proxyCreateBody string
	var proxyDeletedPath string

	pdnsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/servers/localhost/zones":
			_ = json.NewEncoder(w).Encode([]pdns.ZoneInfo{{ID: "nikaget.my.id.", Name: "nikaget.my.id."}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/servers/localhost/zones/nikaget.my.id.":
			_ = json.NewEncoder(w).Encode(pdns.ZoneInfo{
				ID:   "nikaget.my.id.",
				Name: "nikaget.my.id.",
				RRsets: []pdns.RRSet{
					{Name: "nikaget.my.id.", Type: "A", TTL: 300, Records: []pdns.Record{{Content: "174.128.205.124"}}},
				},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/servers/localhost/zones/nikaget.my.id.":
			b, _ := io.ReadAll(r.Body)
			pdnsPatches = append(pdnsPatches, string(b))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/proxies":
			b, _ := io.ReadAll(r.Body)
			proxyCreateBody = string(b)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/proxies/"):
			proxyDeletedPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"deleted"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer pdnsSrv.Close()
	u, _ := url.Parse(pdnsSrv.URL)

	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "edge-sites.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	etcDir := filepath.Join(tmp, "etc")
	_ = os.MkdirAll(etcDir, 0755)
	hostsPath := filepath.Join(tmp, "hosts")
	_ = os.WriteFile(hostsPath, []byte("127.0.0.1 localhost\n"), 0644)

	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         "3200",
		WdevEtc:          etcDir,
		NginxSitesAvail:  filepath.Join(tmp, "sites-available"),
		NginxSitesEnable: filepath.Join(tmp, "sites-enabled"),
		WebRootBase:      filepath.Join(tmp, "www"),
		HostsFile:        hostsPath,
	}
	pdnsMgr := pdns.New(cfg, db)
	_ = pdnsMgr.SetMode("edge")
	confData := "VPS_NETBIRD_IP=\"" + u.Hostname() + "\"\n" +
		"VPS_PUBLIC_IP=\"174.128.205.124\"\n" +
		"API_KEY=\"edge-test-key\"\n" +
		"PDNS_PORT=\"" + u.Port() + "\"\n" +
		"AGENT_PORT=\"" + u.Port() + "\"\n"
	if err := os.WriteFile(filepath.Join(etcDir, "edge-dns.conf"), []byte(confData), 0600); err != nil {
		t.Fatal(err)
	}

	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	inst := installer.New(cfg, db)
	srv := New(cfg, db, runner.New(db), inst, siteMgr, nil, nil, pdnsMgr, nil, auth.New(cfg, db))

	// 1. Create public site in edge mode with expose_edge=true & edge_ssl=true
	reqCreate := httptest.NewRequest(
		http.MethodPost,
		"/api/sites",
		strings.NewReader(`{"domain":"web.nikaget.my.id","framework":"static","ssl_enabled":true,"expose_edge":true,"edge_domain":"web.nikaget.my.id","edge_ssl":true}`),
	)
	recCreate := httptest.NewRecorder()
	srv.mux.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusOK {
		t.Fatalf("POST /api/sites (edge) = %d, body=%s", recCreate.Code, recCreate.Body.String())
	}

	var createResp struct {
		Status      string `json:"status"`
		EdgeExposed bool   `json:"edge_exposed"`
		EdgeDomain  string `json:"edge_domain"`
		EdgeSSL     bool   `json:"edge_ssl"`
		DNSSynced   bool   `json:"dns_synced"`
		EdgeError   string `json:"edge_error"`
	}
	if err := json.Unmarshal(recCreate.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}
	if createResp.Status != "created" || !createResp.EdgeExposed || createResp.EdgeDomain != "web.nikaget.my.id" || !createResp.EdgeSSL || !createResp.DNSSynced {
		t.Fatalf("unexpected edge POST /api/sites response: %+v", createResp)
	}
	if !strings.Contains(proxyCreateBody, `"target_ip":"100.64.0.22"`) || !strings.Contains(proxyCreateBody, `"target_port":80`) || !strings.Contains(proxyCreateBody, `"ssl":true`) {
		t.Fatalf("unexpected edge proxy payload: %s", proxyCreateBody)
	}
	hostsBytes, _ := os.ReadFile(hostsPath)
	if strings.Contains(string(hostsBytes), "web.nikaget.my.id") {
		t.Fatalf("public domain in edge mode should skip /etc/hosts by default, got: %s", string(hostsBytes))
	}

	stored, ok := siteMgr.GetSite("web.nikaget.my.id")
	if !ok || stored.ExposedTo != "web.nikaget.my.id" || stored.SSLEnabled {
		t.Fatalf("unexpected stored site in edge mode: ok=%v rec=%+v", ok, stored)
	}

	// 2. Delete site with unexpose=1&delete_dns=1
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/sites/web.nikaget.my.id?unexpose=1&delete_dns=1", nil)
	recDel := httptest.NewRecorder()
	srv.mux.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/sites (edge) = %d, body=%s", recDel.Code, recDel.Body.String())
	}
	var delResp struct {
		Status     string `json:"status"`
		Unexposed  bool   `json:"unexposed"`
		DNSDeleted bool   `json:"dns_deleted"`
	}
	if err := json.Unmarshal(recDel.Body.Bytes(), &delResp); err != nil {
		t.Fatal(err)
	}
	if delResp.Status != "deleted" || !delResp.Unexposed || !delResp.DNSDeleted {
		t.Fatalf("unexpected DELETE /api/sites response: %+v", delResp)
	}
	if proxyDeletedPath != "/api/v1/proxies/web.nikaget.my.id" {
		t.Fatalf("expected DELETE proxy path /api/v1/proxies/web.nikaget.my.id, got %q", proxyDeletedPath)
	}
	if len(pdnsPatches) < 2 || !strings.Contains(pdnsPatches[1], `"changetype":"DELETE"`) {
		t.Fatalf("expected PowerDNS PATCH DELETE for subdomain A record, got patches=%+v", pdnsPatches)
	}

	// 3. Omitting expose_edge in edge mode with a public domain defaults to exposing via VPS Edge Tunnel
	proxyCreateBody = ""
	reqDefaultExpose := httptest.NewRequest(
		http.MethodPost,
		"/api/sites",
		strings.NewReader(`{"domain":"api.nikaget.my.id","framework":"static"}`),
	)
	recDefaultExpose := httptest.NewRecorder()
	srv.mux.ServeHTTP(recDefaultExpose, reqDefaultExpose)
	if recDefaultExpose.Code != http.StatusOK {
		t.Fatalf("POST /api/sites default edge = %d, body=%s", recDefaultExpose.Code, recDefaultExpose.Body.String())
	}
	var defaultResp struct {
		Status      string `json:"status"`
		EdgeExposed bool   `json:"edge_exposed"`
		EdgeDomain  string `json:"edge_domain"`
		EdgeSSL     bool   `json:"edge_ssl"`
	}
	if err := json.Unmarshal(recDefaultExpose.Body.Bytes(), &defaultResp); err != nil {
		t.Fatal(err)
	}
	if defaultResp.Status != "created" || !defaultResp.EdgeExposed || defaultResp.EdgeDomain != "api.nikaget.my.id" || !defaultResp.EdgeSSL {
		t.Fatalf("expected public domain in edge mode to default-expose, got: %+v", defaultResp)
	}
	if !strings.Contains(proxyCreateBody, `"domain":"api.nikaget.my.id"`) || !strings.Contains(proxyCreateBody, `"ssl":true`) {
		t.Fatalf("unexpected default edge proxy payload: %s", proxyCreateBody)
	}
}

func TestHandleSetupComponentsEndpoint(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "setup.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: filepath.Join(tmp, "etc")}
	_ = os.MkdirAll(cfg.WdevEtc, 0755)
	inst := installer.New(cfg, db)
	srv := New(cfg, db, runner.New(db), inst, nil, nil, nil, nil, nil, auth.New(cfg, db))

	req := httptest.NewRequest(http.MethodGet, "/api/setup/components", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/setup/components = %d, body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]installer.SetupComponentStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"base", "nginx", "php", "pdns", "mail", "netbird", "php-stack", "zsh"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("missing key %q in /api/setup/components response", key)
		}
	}
}

func TestPanelDomainEdgeModeAndDirectSSLProxyFlow(t *testing.T) {
	restoreNB := pdns.SetLocalNetbirdIPFn(func() string { return "100.64.0.22" })
	defer restoreNB()

	var proxyCreateBody string
	var proxyDeletedPath string
	var sslFailMode bool

	pdnsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/servers/localhost/zones":
			_ = json.NewEncoder(w).Encode([]pdns.ZoneInfo{{ID: "nikaget.my.id.", Name: "nikaget.my.id."}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/servers/localhost/zones/nikaget.my.id.":
			_ = json.NewEncoder(w).Encode(pdns.ZoneInfo{
				ID:   "nikaget.my.id.",
				Name: "nikaget.my.id.",
				RRsets: []pdns.RRSet{
					{Name: "nikaget.my.id.", Type: "A", TTL: 300, Records: []pdns.Record{{Content: "174.128.205.124"}}},
				},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/servers/localhost/zones/nikaget.my.id.":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/proxies":
			b, _ := io.ReadAll(r.Body)
			proxyCreateBody = string(b)
			w.WriteHeader(http.StatusOK)
			if sslFailMode {
				_, _ = w.Write([]byte(`{"success":true,"ssl":"failed: DNS problem"}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"ssl":"active"}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/proxies/"):
			proxyDeletedPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer pdnsSrv.Close()
	u, _ := url.Parse(pdnsSrv.URL)

	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "edge-panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	etcDir := filepath.Join(tmp, "etc")
	_ = os.MkdirAll(etcDir, 0755)
	hostsPath := filepath.Join(tmp, "hosts")
	_ = os.WriteFile(hostsPath, []byte("127.0.0.1 localhost\n"), 0644)

	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         "3200",
		WdevEtc:          etcDir,
		NginxSitesAvail:  filepath.Join(tmp, "sites-available"),
		NginxSitesEnable: filepath.Join(tmp, "sites-enabled"),
		WebRootBase:      filepath.Join(tmp, "www"),
		HostsFile:        hostsPath,
	}
	pdnsMgr := pdns.New(cfg, db)
	_ = pdnsMgr.SetMode("edge")
	confData := "VPS_NETBIRD_IP=\"" + u.Hostname() + "\"\n" +
		"VPS_PUBLIC_IP=\"174.128.205.124\"\n" +
		"API_KEY=\"edge-test-key\"\n" +
		"PDNS_PORT=\"" + u.Port() + "\"\n" +
		"AGENT_PORT=\"" + u.Port() + "\"\n"
	if err := os.WriteFile(filepath.Join(etcDir, "edge-dns.conf"), []byte(confData), 0600); err != nil {
		t.Fatal(err)
	}

	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	run := runner.New(db)
	authMgr := auth.New(cfg, db)
	_ = authMgr.SetPanelSSLEnabled(true)
	_, _, _ = authMgr.EnsurePanelSelfSignedCert("127.0.0.1")

	srv := New(cfg, db, run, nil, siteMgr, nil, nil, pdnsMgr, nil, authMgr)
	mainHandler := srv.wrapSecurityHeaders(srv.wrapPanelDomain(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux)))))
	plainHandler := srv.wrapPlainPortHandler(mainHandler)

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	// 1. GET /api/panel/domain reports edge mode + edge_configured
	reqGet := httptest.NewRequest(http.MethodGet, "/api/panel/domain", nil)
	reqGet.Host = "127.0.0.1:3200"
	reqGet.RemoteAddr = "127.0.0.1:50000"
	reqGet.Header.Set("X-Forwarded-Proto", "https")
	reqGet.AddCookie(sessCookie)
	recGet := httptest.NewRecorder()
	plainHandler.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK || !strings.Contains(recGet.Body.String(), `"server_mode":"edge"`) || !strings.Contains(recGet.Body.String(), `"edge_configured":true`) {
		t.Fatalf("GET /api/panel/domain (edge) = %d body=%s", recGet.Code, recGet.Body.String())
	}

	// 2. If Edge SSL issuance fails, binding & block_direct_ip must stay disabled
	sslFailMode = true
	reqFail := httptest.NewRequest(http.MethodPost, "/api/panel/domain", strings.NewReader(`{"domain":"panel.nikaget.my.id","ssl_mode":"edge","block_direct_ip":true}`))
	reqFail.Host = "127.0.0.1:3200"
	reqFail.RemoteAddr = "127.0.0.1:50000"
	reqFail.Header.Set("X-Forwarded-Proto", "https")
	reqFail.Header.Set("Origin", "https://127.0.0.1:3200")
	reqFail.AddCookie(sessCookie)
	recFail := httptest.NewRecorder()
	plainHandler.ServeHTTP(recFail, reqFail)
	if recFail.Code != http.StatusOK {
		t.Fatalf("POST /api/panel/domain (fail ssl) = %d body=%s", recFail.Code, recFail.Body.String())
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if run.GetActiveTask() == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if authMgr.GetPanelDomain() != "" || authMgr.IsBlockDirectIP() {
		t.Fatalf("expected panel domain and block_direct_ip disabled when edge SSL failed")
	}

	// 3. Bind panel domain via ssl_mode: edge succeeds, exposes via Edge, skips /etc/hosts, and serves HTTP without 308 loop when X-Forwarded-Proto=https
	sslFailMode = false
	proxyCreateBody = ""
	reqBind := httptest.NewRequest(http.MethodPost, "/api/panel/domain", strings.NewReader(`{"domain":"panel.nikaget.my.id","ssl_mode":"edge","block_direct_ip":true}`))
	reqBind.Host = "127.0.0.1:3200"
	reqBind.RemoteAddr = "127.0.0.1:50000"
	reqBind.Header.Set("X-Forwarded-Proto", "https")
	reqBind.Header.Set("Origin", "https://127.0.0.1:3200")
	reqBind.AddCookie(sessCookie)
	recBind := httptest.NewRecorder()
	plainHandler.ServeHTTP(recBind, reqBind)
	if recBind.Code != http.StatusOK || !strings.Contains(recBind.Body.String(), `"started"`) {
		t.Fatalf("POST /api/panel/domain (edge) = %d body=%s", recBind.Code, recBind.Body.String())
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if run.GetActiveTask() == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	dom, sslOn, blockIP := authMgr.PanelDomainConfig()
	if dom != "panel.nikaget.my.id" || !sslOn || !blockIP {
		t.Fatalf("unexpected bound config: dom=%q ssl=%v block=%v", dom, sslOn, blockIP)
	}
	if !strings.Contains(proxyCreateBody, `"domain":"panel.nikaget.my.id"`) || !strings.Contains(proxyCreateBody, `"target_port":80`) || !strings.Contains(proxyCreateBody, `"ssl":true`) {
		t.Fatalf("unexpected Edge proxy create payload: %s", proxyCreateBody)
	}
	vhostBytes, err := os.ReadFile(filepath.Join(cfg.NginxSitesAvail, "panel.nikaget.my.id"))
	if err != nil {
		t.Fatal(err)
	}
	vhostText := string(vhostBytes)
	if strings.Contains(vhostText, "ssl_certificate") || !strings.Contains(vhostText, "proxy_set_header X-Forwarded-Proto $fe_proto;") {
		t.Fatalf("expected HTTP Edge local vhost with $fe_proto, got:\n%s", vhostText)
	}
	hostsBytes, _ := os.ReadFile(hostsPath)
	if strings.Contains(string(hostsBytes), "panel.nikaget.my.id") {
		t.Fatalf("expected /etc/hosts skipped for public Edge panel domain")
	}

	// 4. Proxied HTTPS request on plain HTTP listener serves 200 OK (no 308 loop even with panel_ssl_enabled=true) and reports ssl_provider=edge
	reqProxied := httptest.NewRequest(http.MethodGet, "/api/panel/domain", nil)
	reqProxied.Host = "panel.nikaget.my.id"
	reqProxied.RemoteAddr = "127.0.0.1:44444"
	reqProxied.Header.Set("X-Forwarded-Proto", "https")
	reqProxied.AddCookie(sessCookie)
	recProxied := httptest.NewRecorder()
	plainHandler.ServeHTTP(recProxied, reqProxied)
	if recProxied.Code != http.StatusOK || !strings.Contains(recProxied.Body.String(), `"ssl_provider":"edge"`) {
		t.Fatalf("expected 200 OK with ssl_provider=edge (no 308 loop), got %d body=%s", recProxied.Code, recProxied.Body.String())
	}

	// 5. Direct untrusted peer spoofing Host header when block_direct_ip=true is rejected 403;
	//    plain HTTP through trusted local proxy (127.0.0.1) without X-Forwarded-Proto still redirects 308 -> https://panel.nikaget.my.id
	reqDirectSpoof := httptest.NewRequest(http.MethodGet, "/", nil)
	reqDirectSpoof.Host = "panel.nikaget.my.id"
	reqDirectSpoof.RemoteAddr = "203.0.113.10:44444"
	recDirectSpoof := httptest.NewRecorder()
	plainHandler.ServeHTTP(recDirectSpoof, reqDirectSpoof)
	if recDirectSpoof.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for untrusted direct peer when block_direct_ip=true, got %d body=%s", recDirectSpoof.Code, recDirectSpoof.Body.String())
	}

	reqPlain := httptest.NewRequest(http.MethodGet, "/", nil)
	reqPlain.Host = "panel.nikaget.my.id"
	reqPlain.RemoteAddr = "127.0.0.1:44444"
	recPlain := httptest.NewRecorder()
	plainHandler.ServeHTTP(recPlain, reqPlain)
	if recPlain.Code != http.StatusPermanentRedirect || recPlain.Header().Get("Location") != "https://panel.nikaget.my.id/" {
		t.Fatalf("expected 308 redirect, got %d loc=%q", recPlain.Code, recPlain.Header().Get("Location"))
	}

	// 6. Unbind removes Edge proxy & local vhost
	reqUnbind := httptest.NewRequest(http.MethodDelete, "/api/panel/domain", strings.NewReader(`{"remove_vhost":true}`))
	reqUnbind.Host = "panel.nikaget.my.id"
	reqUnbind.RemoteAddr = "127.0.0.1:44444"
	reqUnbind.Header.Set("X-Forwarded-Proto", "https")
	reqUnbind.Header.Set("Origin", "https://panel.nikaget.my.id")
	reqUnbind.AddCookie(sessCookie)
	recUnbind := httptest.NewRecorder()
	plainHandler.ServeHTTP(recUnbind, reqUnbind)
	if recUnbind.Code != http.StatusOK {
		t.Fatalf("DELETE /api/panel/domain = %d body=%s", recUnbind.Code, recUnbind.Body.String())
	}
	if proxyDeletedPath != "/api/v1/proxies/panel.nikaget.my.id" {
		t.Fatalf("expected Edge unexpose DELETE, got %q", proxyDeletedPath)
	}
}

func TestPanelDomainDetectsProxyPortBlocksReplaceAndDeletesDNS(t *testing.T) {
	restoreNB := pdns.SetLocalNetbirdIPFn(func() string { return "100.64.0.22" })
	defer restoreNB()

	var proxyDeletedPath string
	var pdnsDeletePatch string

	pdnsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/servers/localhost/zones":
			_ = json.NewEncoder(w).Encode([]pdns.ZoneInfo{{ID: "erposoft.my.id.", Name: "erposoft.my.id."}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/servers/localhost/zones/erposoft.my.id.":
			_ = json.NewEncoder(w).Encode(pdns.ZoneInfo{
				ID:   "erposoft.my.id.",
				Name: "erposoft.my.id.",
				RRsets: []pdns.RRSet{
					{Name: "erposoft.my.id.", Type: "SOA"},
					{Name: "lara.erposoft.my.id.", Type: "A"},
					{Name: "panel.erposoft.my.id.", Type: "A"},
					{Name: "panel.erposoft.my.id.", Type: "TXT"},
					{Name: "_acme-challenge.panel.erposoft.my.id.", Type: "TXT"},
				},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/servers/localhost/zones/erposoft.my.id.":
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), `"changetype":"DELETE"`) {
				pdnsDeletePatch = string(b)
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/proxies":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true,"ssl":"active"}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/proxies/"):
			proxyDeletedPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"success":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer pdnsSrv.Close()
	u, _ := url.Parse(pdnsSrv.URL)

	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "detect-panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	etcDir := filepath.Join(tmp, "etc")
	_ = os.MkdirAll(etcDir, 0755)
	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         "3200",
		WdevEtc:          etcDir,
		NginxSitesAvail:  filepath.Join(tmp, "sites-available"),
		NginxSitesEnable: filepath.Join(tmp, "sites-enabled"),
		WebRootBase:      filepath.Join(tmp, "www"),
	}
	pdnsMgr := pdns.New(cfg, db)
	_ = pdnsMgr.SetMode("edge")
	confData := "VPS_NETBIRD_IP=\"" + u.Hostname() + "\"\nVPS_PUBLIC_IP=\"174.128.205.124\"\nAPI_KEY=\"edge-test-key\"\nPDNS_PORT=\"" + u.Port() + "\"\nAGENT_PORT=\"" + u.Port() + "\"\n"
	if err := os.WriteFile(filepath.Join(etcDir, "edge-dns.conf"), []byte(confData), 0600); err != nil {
		t.Fatal(err)
	}

	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	run := runner.New(db)
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, run, nil, siteMgr, nil, nil, pdnsMgr, nil, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapPanelDomain(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux)))))

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	// Simulasikan situs proxy yang sudah ada sebelumnya untuk port 3200 (mis. dibuat lewat Webstack)
	if err := siteMgr.CreateSite(site.CreateOptions{
		Domain:     "panel.erposoft.my.id",
		Framework:  "proxy",
		ProxyPort:  3200,
		SSLEnabled: false,
		SkipHosts:  true,
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.SetSiteExposedTo("panel.erposoft.my.id", "panel.erposoft.my.id")

	// 1. GET /api/panel/domain harus mendeteksi domain port 3200 tersebut
	reqGet := httptest.NewRequest(http.MethodGet, "/api/panel/domain", nil)
	reqGet.Host = "127.0.0.1:3200"
	reqGet.AddCookie(sessCookie)
	recGet := httptest.NewRecorder()
	handler.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK ||
		!strings.Contains(recGet.Body.String(), `"detected_proxy_domain":"panel.erposoft.my.id"`) ||
		!strings.Contains(recGet.Body.String(), `"detected_proxy_ssl_provider":"edge"`) ||
		!strings.Contains(recGet.Body.String(), `"bound":false`) {
		t.Fatalf("expected detected proxy domain in GET /api/panel/domain, got %d body=%s", recGet.Code, recGet.Body.String())
	}

	// 2. Mencoba bind atau mengganti sebelum menghapus domain yg ada wajib ditolak 409 Conflict
	reqConflict := httptest.NewRequest(http.MethodPost, "/api/panel/domain", strings.NewReader(`{"domain":"panel2.erposoft.my.id","ssl_mode":"edge","block_direct_ip":true}`))
	reqConflict.Host = "127.0.0.1:3200"
	reqConflict.Header.Set("Origin", "http://127.0.0.1:3200")
	reqConflict.AddCookie(sessCookie)
	recConflict := httptest.NewRecorder()
	handler.ServeHTTP(recConflict, reqConflict)
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict before deleting detected domain, got %d body=%s", recConflict.Code, recConflict.Body.String())
	}

	// 3. DELETE /api/panel/domain menghapus vhost, proxy Edge, DAN semua DNS terkait panel.erposoft.my.id
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/panel/domain", strings.NewReader(`{"remove_vhost":true}`))
	reqDel.Host = "127.0.0.1:3200"
	reqDel.Header.Set("Origin", "http://127.0.0.1:3200")
	reqDel.AddCookie(sessCookie)
	recDel := httptest.NewRecorder()
	handler.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK ||
		!strings.Contains(recDel.Body.String(), `"deleted_domain":"panel.erposoft.my.id"`) ||
		!strings.Contains(recDel.Body.String(), `"dns_records_deleted":3`) {
		t.Fatalf("expected 200 delete with dns_records_deleted=3, got %d body=%s", recDel.Code, recDel.Body.String())
	}
	if proxyDeletedPath != "/api/v1/proxies/panel.erposoft.my.id" {
		t.Fatalf("expected Edge proxy delete, got %q", proxyDeletedPath)
	}
	if !strings.Contains(pdnsDeletePatch, `"name":"panel.erposoft.my.id."`) ||
		!strings.Contains(pdnsDeletePatch, `"name":"_acme-challenge.panel.erposoft.my.id."`) ||
		strings.Contains(pdnsDeletePatch, `"name":"lara.erposoft.my.id."`) {
		t.Fatalf("unexpected PowerDNS delete patch:\n%s", pdnsDeletePatch)
	}
	if _, ok := siteMgr.GetSite("panel.erposoft.my.id"); ok {
		t.Fatalf("expected site panel.erposoft.my.id deleted")
	}

	// 4. Setelah dihapus, domain baru bisa diaktifkan kembali
	reqRebind := httptest.NewRequest(http.MethodPost, "/api/panel/domain", strings.NewReader(`{"domain":"panel2.erposoft.my.id","ssl_mode":"edge","block_direct_ip":true}`))
	reqRebind.Host = "127.0.0.1:3200"
	reqRebind.Header.Set("Origin", "http://127.0.0.1:3200")
	reqRebind.AddCookie(sessCookie)
	recRebind := httptest.NewRecorder()
	handler.ServeHTTP(recRebind, reqRebind)
	if recRebind.Code != http.StatusOK || !strings.Contains(recRebind.Body.String(), `"started"`) {
		t.Fatalf("expected 200 started after delete, got %d body=%s", recRebind.Code, recRebind.Body.String())
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if run.GetActiveTask() == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if authMgr.GetPanelDomain() != "panel2.erposoft.my.id" {
		t.Fatalf("expected panel2.erposoft.my.id bound after rebind, got %q", authMgr.GetPanelDomain())
	}
}

func TestHandleWorkspaceOrcaAIValidation(t *testing.T) {
	srv := newTestServer()
	srv.mux.HandleFunc("/api/workspace/orca-ai", srv.handleWorkspaceOrcaAI)
	srv.mux.HandleFunc("/api/workspace/orca-ai/models", srv.handleWorkspaceOrcaAIModels)

	// GET harus sukses mengembalikan katalog agent & preset
	reqGet := httptest.NewRequest(http.MethodGet, "/api/workspace/orca-ai", nil)
	recGet := httptest.NewRecorder()
	srv.mux.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/workspace/orca-ai = %d, body=%s", recGet.Code, recGet.Body.String())
	}
	if !strings.Contains(recGet.Body.String(), `"available_agents"`) || !strings.Contains(recGet.Body.String(), `"template_presets"`) || !strings.Contains(recGet.Body.String(), `"cached_models_by_agent"`) || !strings.Contains(recGet.Body.String(), `"agent_args"`) {
		t.Fatalf("unexpected GET /api/workspace/orca-ai body: %s", recGet.Body.String())
	}

	// GET /api/workspace/orca-ai/models untuk copilot (static list)
	reqModels := httptest.NewRequest(http.MethodGet, "/api/workspace/orca-ai/models?agent=copilot", nil)
	recModels := httptest.NewRecorder()
	srv.mux.ServeHTTP(recModels, reqModels)
	if recModels.Code != http.StatusOK || !strings.Contains(recModels.Body.String(), `"claude-sonnet-4.6"`) {
		t.Fatalf("GET /api/workspace/orca-ai/models?agent=copilot = %d, body=%s", recModels.Code, recModels.Body.String())
	}

	// GET /api/workspace/orca-ai/models tanpa agent / agent invalid -> 400
	reqBadModelAgent := httptest.NewRequest(http.MethodGet, "/api/workspace/orca-ai/models?agent=invalid", nil)
	recBadModelAgent := httptest.NewRecorder()
	srv.mux.ServeHTTP(recBadModelAgent, reqBadModelAgent)
	if recBadModelAgent.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid model agent, got %d", recBadModelAgent.Code)
	}

	// POST dengan agent tidak valid -> 400
	reqBadAgent := httptest.NewRequest(http.MethodPost, "/api/workspace/orca-ai", strings.NewReader(`{"enabled":true,"agent_id":"invalid-agent"}`))
	recBadAgent := httptest.NewRecorder()
	srv.mux.ServeHTTP(recBadAgent, reqBadAgent)
	if recBadAgent.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid agent, got %d body=%s", recBadAgent.Code, recBadAgent.Body.String())
	}

	// POST custom tanpa command -> 400
	reqBadCustom := httptest.NewRequest(http.MethodPost, "/api/workspace/orca-ai", strings.NewReader(`{"enabled":true,"agent_id":"custom","custom_agent_command":""}`))
	recBadCustom := httptest.NewRecorder()
	srv.mux.ServeHTTP(recBadCustom, reqBadCustom)
	if recBadCustom.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty custom command, got %d body=%s", recBadCustom.Code, recBadCustom.Body.String())
	}

	// POST agent_args dengan tanda kutip tidak tertutup -> 400
	reqBadArgs := httptest.NewRequest(http.MethodPost, "/api/workspace/orca-ai", strings.NewReader(`{"enabled":true,"agent_id":"omp","agent_args":"--model \"unclosed"}`))
	recBadArgs := httptest.NewRecorder()
	srv.mux.ServeHTTP(recBadArgs, reqBadArgs)
	if recBadArgs.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unclosed agent_args quotes, got %d body=%s", recBadArgs.Code, recBadArgs.Body.String())
	}

	// Method DELETE -> 405
	reqMethod := httptest.NewRequest(http.MethodDelete, "/api/workspace/orca-ai", nil)
	recMethod := httptest.NewRecorder()
	srv.mux.ServeHTTP(recMethod, reqMethod)
	if recMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for DELETE, got %d", recMethod.Code)
	}
}

func TestApplyPDNSModeToStatsDoesNotOverwriteNetbirdIP(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("failed to create test store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{WdevEtc: dir, HTTPHost: "127.0.0.1", HTTPPort: "3200"}
	pdnsMgr := pdns.New(cfg, db)
	if err := pdnsMgr.SetMode("vps"); err != nil {
		t.Fatalf("SetMode(vps) failed: %v", err)
	}
	confData := "VPS_NETBIRD_IP=\"127.0.0.1\"\nVPS_PUBLIC_IP=\"174.128.205.124\"\nAPI_KEY=\"test-key\"\nPDNS_PORT=\"8081\"\nAGENT_PORT=\"8082\"\n"
	if err := os.WriteFile(filepath.Join(dir, "edge-dns.conf"), []byte(confData), 0600); err != nil {
		t.Fatalf("write edge-dns.conf failed: %v", err)
	}

	srv := &Server{cfg: cfg, store: db, pdnsMgr: pdnsMgr}
	stats := &monitor.SystemStats{
		NetbirdIP: "-",
		Services: []monitor.ServiceStatus{
			{Name: "netbird", Installed: false},
		},
	}
	srv.applyPDNSModeToStats(stats)

	if stats.ServerMode != "vps" {
		t.Fatalf("ServerMode = %q, want vps", stats.ServerMode)
	}
	if stats.PublicIP != "174.128.205.124" {
		t.Fatalf("PublicIP = %q, want 174.128.205.124", stats.PublicIP)
	}
	if stats.NetbirdIP != "-" {
		t.Fatalf("NetbirdIP = %q, want '-' (must not copy VPS PublicIP when NetBird is not installed)", stats.NetbirdIP)
	}
}

func TestTerminalStepUpEnforcedInVPSMode(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "term-vps.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: filepath.Join(tmp, "etc"), WebRootBase: tmp}
	pdnsMgr := pdns.New(cfg, db)
	_ = pdnsMgr.SetMode("vps")
	authMgr := auth.New(cfg, db)
	_ = authMgr.SetPassword("VpsStrong#2026")
	srv := New(cfg, db, runner.New(db), nil, nil, nil, nil, pdnsMgr, nil, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux))))

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	reqInfo := httptest.NewRequest(http.MethodGet, "/api/terminal/info", nil)
	reqInfo.AddCookie(sessCookie)
	recInfo := httptest.NewRecorder()
	handler.ServeHTTP(recInfo, reqInfo)
	if recInfo.Code != http.StatusOK || !strings.Contains(recInfo.Body.String(), `"step_up_always_required":true`) {
		t.Fatalf("expected step_up_always_required=true in vps mode, got %d body=%s", recInfo.Code, recInfo.Body.String())
	}

	ts := httptest.NewServer(handler)
	defer ts.Close()
	tsURL, _ := url.Parse(ts.URL)
	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/terminal/ws?shell=" + url.QueryEscape("/bin/sh") + "&cwd=" + url.QueryEscape(tmp)

	wsHeaders := http.Header{}
	wsHeaders.Set("Cookie", sessCookie.String())
	wsHeaders.Set("Origin", "http://"+tsURL.Host)
	if cBad, respBad, dialErr := websocket.DefaultDialer.Dial(wsBase, wsHeaders); dialErr == nil {
		_ = cBad.Close()
		t.Fatal("expected terminal WS dial without step-up unlock in VPS mode to be rejected")
	} else if respBad == nil || respBad.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 terminal_unlock_required in VPS mode, got resp=%+v err=%v", respBad, dialErr)
	}

	reqUnlock, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/terminal/unlock", strings.NewReader(`{"password":"VpsStrong#2026"}`))
	reqUnlock.Header.Set("Origin", "http://"+tsURL.Host)
	reqUnlock.AddCookie(sessCookie)
	respUnlock, err := http.DefaultClient.Do(reqUnlock)
	if err != nil {
		t.Fatal(err)
	}
	unlockBody, _ := io.ReadAll(respUnlock.Body)
	respUnlock.Body.Close()
	var unlockRes struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(unlockBody, &unlockRes); err != nil || unlockRes.Token == "" {
		t.Fatalf("expected valid terminal unlock token, code=%d body=%s", respUnlock.StatusCode, string(unlockBody))
	}

	connOK, _, err := websocket.DefaultDialer.Dial(wsBase+"&token="+url.QueryEscape(unlockRes.Token), wsHeaders)
	if err != nil {
		t.Fatalf("expected terminal WS dial with unlock token to succeed in VPS mode: %v", err)
	}
	_ = connOK.Close()
}

func TestSitesProxyRejectsReservedInternalPorts(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.New(filepath.Join(tmp, "sites-proxy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	etcDir := filepath.Join(tmp, "etc")
	_ = os.MkdirAll(etcDir, 0755)
	_ = os.WriteFile(filepath.Join(etcDir, "edge-dns.conf"), []byte("PDNS_PORT=\"8081\"\nAGENT_PORT=\"8082\"\nVPS_NETBIRD_IP=\"127.0.0.1\"\nAPI_KEY=\"k\"\n"), 0600)

	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         "3200",
		WdevEtc:          etcDir,
		NginxSitesAvail:  filepath.Join(tmp, "sites-available"),
		NginxSitesEnable: filepath.Join(tmp, "sites-enabled"),
		WebRootBase:      filepath.Join(tmp, "www"),
	}
	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	pdnsMgr := pdns.New(cfg, db)
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, runner.New(db), nil, siteMgr, nil, nil, pdnsMgr, nil, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux))))

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	// Reserved ports must be rejected on POST /api/sites
	for _, port := range []int{3200, 8081, 8082, 5432, 6379} {
		req := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(
			fmt.Sprintf(`{"domain":"bad-%d.test","framework":"proxy","proxy_port":%d,"skip_hosts":true}`, port, port),
		))
		req.Host = "127.0.0.1:3200"
		req.Header.Set("Origin", "http://127.0.0.1:3200")
		req.AddCookie(sessCookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/sites proxy_port=%d = %d, want 400 body=%s", port, rec.Code, rec.Body.String())
		}
	}

	// Legitimate app port works, but updating it later to reserved port 8081 must fail 400
	reqOK := httptest.NewRequest(http.MethodPost, "/api/sites", strings.NewReader(
		`{"domain":"app.example.test","framework":"proxy","proxy_port":4000,"skip_hosts":true}`,
	))
	reqOK.Host = "127.0.0.1:3200"
	reqOK.Header.Set("Origin", "http://127.0.0.1:3200")
	reqOK.AddCookie(sessCookie)
	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("POST /api/sites proxy_port=4000 = %d, body=%s", recOK.Code, recOK.Body.String())
	}

	reqUpdateBad := httptest.NewRequest(http.MethodPut, "/api/sites/app.example.test", strings.NewReader(`{"proxy_port":8081}`))
	reqUpdateBad.Host = "127.0.0.1:3200"
	reqUpdateBad.Header.Set("Origin", "http://127.0.0.1:3200")
	reqUpdateBad.AddCookie(sessCookie)
	recUpdateBad := httptest.NewRecorder()
	handler.ServeHTTP(recUpdateBad, reqUpdateBad)
	if recUpdateBad.Code != http.StatusBadRequest {
		t.Fatalf("PUT /api/sites/app.example.test proxy_port=8081 = %d, want 400 body=%s", recUpdateBad.Code, recUpdateBad.Body.String())
	}
}

func TestApplyPDNSModeToStatsIsolatesEdgePublicIPInLocalMode(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "mode-stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{WdevEtc: dir, HTTPHost: "127.0.0.1", HTTPPort: "3200"}
	pdnsMgr := pdns.New(cfg, db)
	_ = pdnsMgr.SetMode("edge")
	if err := pdnsMgr.SaveConfig("100.64.0.10", "174.128.205.124", "edge-key", "8081", "8082"); err != nil {
		t.Fatal(err)
	}
	srv := &Server{cfg: cfg, store: db, pdnsMgr: pdnsMgr}

	edgeStats := &monitor.SystemStats{}
	srv.applyPDNSModeToStats(edgeStats)
	if edgeStats.ServerMode != "edge" || edgeStats.PublicIP != "174.128.205.124" {
		t.Fatalf("expected edge stats with VPS IP, got %+v", edgeStats)
	}

	if err := pdnsMgr.SetMode("local"); err != nil {
		t.Fatal(err)
	}
	localStats := &monitor.SystemStats{}
	srv.applyPDNSModeToStats(localStats)
	if localStats.ServerMode != "local" || localStats.PublicIP != "" {
		t.Fatalf("expected local stats not to leak Edge PublicIP, got %+v", localStats)
	}

	// Switch back to edge -> VPS PublicIP returns automatically.
	if err := pdnsMgr.SetMode("edge"); err != nil {
		t.Fatal(err)
	}
	backStats := &monitor.SystemStats{}
	srv.applyPDNSModeToStats(backStats)
	if backStats.ServerMode != "edge" || backStats.PublicIP != "174.128.205.124" {
		t.Fatalf("expected restored edge stats with VPS IP, got %+v", backStats)
	}
}

func TestSudoRateLimitEnforcedAcrossAllEndpoints(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: dir}
	authMgr := auth.New(cfg, db)
	inst := installer.New(cfg, db)
	srv := &Server{
		cfg:       cfg,
		store:     db,
		authMgr:   authMgr,
		installer: inst,
		mux:       http.NewServeMux(),
		sudoVerifyFn: func(pass string) error {
			if pass == "correct-sudo" {
				return nil
			}
			return fmt.Errorf("autentikasi sudo gagal")
		},
	}
	srv.routes()

	sendSudoAttempt := func(method, path, body, ip string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = ip + ":44444"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		switch {
		case path == "/api/sudo/verify":
			srv.handleSudoVerify(rec, req)
		case path == "/api/install":
			srv.handleInstall(rec, req)
		case strings.HasPrefix(path, "/api/switchers/"):
			srv.handleSwitchersAction(rec, req)
		case strings.HasPrefix(path, "/api/sites/"):
			srv.handleSiteUpdate(rec, req)
		case path == "/api/panel/domain":
			srv.handlePanelDomain(rec, req)
		case path == "/api/updater/apply":
			srv.handleUpdaterApply(rec, req)
		}
		return rec.Code
	}

	attackerIP := "198.51.100.77"
	attempts := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/install", `{"component":"node","version":"22","sudo_pass":"guess1"}`},
		{http.MethodPost, "/api/switchers/node", `{"version":"22","sudo_pass":"guess2"}`},
		{http.MethodPut, "/api/sites/app.example.com", `{"framework":"generic","sudo_pass":"guess3"}`},
		{http.MethodPost, "/api/panel/domain", `{"domain":"panel.example.com","sudo_pass":"guess4"}`},
		{http.MethodPost, "/api/updater/apply", `{"sudo_pass":"guess5"}`},
	}
	for i, tc := range attempts {
		if code := sendSudoAttempt(tc.method, tc.path, tc.body, attackerIP); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d (%s) = %d, want 401", i+1, tc.path, code)
		}
	}

	// Subsequent guesses from same IP must now be locked out across /api/sudo/verify AND secondary endpoints.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/sudo/verify", `{"password":"correct-sudo"}`},
		{http.MethodPost, "/api/install", `{"component":"node","version":"22","sudo_pass":"correct-sudo"}`},
		{http.MethodPost, "/api/switchers/node", `{"version":"22","sudo_pass":"correct-sudo"}`},
		{http.MethodPut, "/api/sites/app.example.com", `{"framework":"generic","sudo_pass":"correct-sudo"}`},
		{http.MethodPost, "/api/panel/domain", `{"domain":"panel.example.com","sudo_pass":"correct-sudo"}`},
	} {
		if code := sendSudoAttempt(tc.method, tc.path, tc.body, attackerIP); code != http.StatusTooManyRequests {
			t.Fatalf("locked-out %s returned %d, want 429", tc.path, code)
		}
	}

	// Clean peer IP with valid sudo password succeeds.
	if code := sendSudoAttempt(http.MethodPost, "/api/sudo/verify", `{"password":"correct-sudo"}`, "198.51.100.88"); code != http.StatusOK {
		t.Fatalf("valid sudo verify from clean IP = %d, want 200", code)
	}
}

func TestHTTPAPIInternationalization(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "i18n.db"))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: dir}
	authMgr := auth.New(cfg, db)
	pdnsMgr := pdns.New(cfg, db)
	mailMgr := mail.New(cfg, db, pdnsMgr)
	inst := installer.New(cfg, db)
	srv := New(cfg, db, runner.New(db), inst, nil, nil, nil, pdnsMgr, mailMgr, authMgr)
	authHandler := srv.wrapAuth(srv.wrapCSRF(srv.mux))

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	sessionCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	doReq := func(h http.Handler, method, target, body, acceptLang string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != "" {
			rBody = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, rBody)
		req.Host = "panel.example.com:3200"
		if acceptLang != "" {
			req.Header.Set("Accept-Language", acceptLang)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	assertContains := func(name string, rec *httptest.ResponseRecorder, wantCode int, wantSubstr string) {
		t.Helper()
		if rec.Code != wantCode {
			t.Fatalf("%s: status = %d, want %d (body=%s)", name, rec.Code, wantCode, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), wantSubstr) {
			t.Fatalf("%s: body = %q, expected to contain %q", name, rec.Body.String(), wantSubstr)
		}
	}

	// 1. Default (en), Accept-Language: id, and ?lang=en override on 405 & 404
	assertContains("tasks 405 en default", doReq(srv.mux, http.MethodPost, "/api/tasks", "", ""), http.StatusMethodNotAllowed, "Method not allowed")
	assertContains("tasks 405 id header", doReq(srv.mux, http.MethodPost, "/api/tasks", "", "id-ID,id;q=0.9"), http.StatusMethodNotAllowed, "Method tidak diizinkan")
	assertContains("tasks 405 query en override", doReq(srv.mux, http.MethodPost, "/api/tasks?lang=en", "", "id-ID,id;q=0.9"), http.StatusMethodNotAllowed, "Method not allowed")

	assertContains("not found en default", doReq(srv.mux, http.MethodGet, "/api/does-not-exist", "", ""), http.StatusNotFound, "API endpoint not found")
	assertContains("not found id query", doReq(srv.mux, http.MethodGet, "/api/does-not-exist?lang=id", "", ""), http.StatusNotFound, "Endpoint API tidak ditemukan")

	// 2. PowerDNS zone doctor localization
	assertContains("pdns missing zone en", doReq(srv.mux, http.MethodGet, "/api/pdns/zone/doctor", "", ""), http.StatusBadRequest, "Zone parameter is required")
	assertContains("pdns missing zone id", doReq(srv.mux, http.MethodGet, "/api/pdns/zone/doctor", "", "id"), http.StatusBadRequest, "Parameter zone diperlukan")
	assertContains("pdns bad zone en", doReq(srv.mux, http.MethodGet, "/api/pdns/zone/doctor?zone=bad%20zone!", "", ""), http.StatusOK, "Zone name")
	assertContains("pdns bad zone id", doReq(srv.mux, http.MethodGet, "/api/pdns/zone/doctor?zone=bad%20zone!&lang=id", "", ""), http.StatusOK, "Nama zone")

	// 3. Mail preflight localization (mode-independent invalid domain blocker)
	assertContains("mail preflight invalid domain en", doReq(srv.mux, http.MethodGet, "/api/mail/preflight?domain=invalid..domain", "", ""), http.StatusOK, "invalid domain")
	assertContains("mail preflight invalid domain id", doReq(srv.mux, http.MethodGet, "/api/mail/preflight?domain=invalid..domain&lang=id", "", ""), http.StatusOK, "domain tidak valid")

	// 4. Toolchains localization
	assertContains("toolchains en", doReq(srv.mux, http.MethodGet, "/api/toolchains", "", ""), http.StatusOK, "Modern Rust compiler toolchain")
	assertContains("toolchains id", doReq(srv.mux, http.MethodGet, "/api/toolchains?lang=id", "", ""), http.StatusOK, "Toolchain compiler Rust modern")
	assertContains("sccache stats get", doReq(srv.mux, http.MethodGet, "/api/toolchains/sccache", "", ""), http.StatusOK, `"installed":`)
	assertContains("sccache stats 405", doReq(srv.mux, http.MethodPost, "/api/toolchains/sccache", "", ""), http.StatusMethodNotAllowed, "Method not allowed")
	assertContains("sccache zero 405", doReq(srv.mux, http.MethodGet, "/api/toolchains/sccache/zero", "", ""), http.StatusMethodNotAllowed, "Method not allowed")
	assertContains("avd status get", doReq(srv.mux, http.MethodGet, "/api/avd/status", "", ""), http.StatusOK, `"sdk_dir":`)
	assertContains("avd status 405", doReq(srv.mux, http.MethodPost, "/api/avd/status", "", ""), http.StatusMethodNotAllowed, "Method not allowed")
	assertContains("avd create invalid", doReq(srv.mux, http.MethodPost, "/api/avd/create", `{"name":"../bad","system_image":"x"}`, ""), http.StatusBadRequest, "tidak valid")
	assertContains("avd delete 405", doReq(srv.mux, http.MethodGet, "/api/avd/delete", "", ""), http.StatusMethodNotAllowed, "Method not allowed")

	// 5. Orca Commit AI presets, validation, and model endpoint localization
	assertContains("orca-ai presets en", doReq(srv.mux, http.MethodGet, "/api/workspace/orca-ai", "", ""), http.StatusOK, "Concise Conventional Commits format in Indonesian")
	assertContains("orca-ai presets id", doReq(srv.mux, http.MethodGet, "/api/workspace/orca-ai", "", "id"), http.StatusOK, "Format Conventional Commits ringkas dalam Bahasa Indonesia")
	assertContains("orca-ai invalid agent en", doReq(srv.mux, http.MethodPost, "/api/workspace/orca-ai", `{"enabled":true,"agent_id":"invalid"}`, ""), http.StatusBadRequest, "unknown AI agent")
	assertContains("orca-ai invalid agent id", doReq(srv.mux, http.MethodPost, "/api/workspace/orca-ai?lang=id", `{"enabled":true,"agent_id":"invalid"}`, ""), http.StatusBadRequest, "agent AI tidak dikenal")
	assertContains("orca-ai models missing agent en", doReq(srv.mux, http.MethodGet, "/api/workspace/orca-ai/models", "", ""), http.StatusBadRequest, "Agent parameter is required")
	assertContains("orca-ai models missing agent id", doReq(srv.mux, http.MethodGet, "/api/workspace/orca-ai/models", "", "id"), http.StatusBadRequest, "Parameter agent wajib diisi")

	// 6. Auth & CSRF middlewares localization
	assertContains("auth unauthenticated en", doReq(authHandler, http.MethodGet, "/api/tasks", "", ""), http.StatusUnauthorized, "Authentication required. Please sign in first.")
	assertContains("auth unauthenticated id", doReq(authHandler, http.MethodGet, "/api/tasks", "", "id"), http.StatusUnauthorized, "Autentikasi diperlukan. Silakan login terlebih dahulu.")

	reqCSRFEN := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"vps"}`))
	reqCSRFEN.Host = "panel.example.com:3200"
	reqCSRFEN.Header.Set("Origin", "https://evil.example.net")
	reqCSRFEN.AddCookie(sessionCookie)
	recCSRFEN := httptest.NewRecorder()
	authHandler.ServeHTTP(recCSRFEN, reqCSRFEN)
	assertContains("csrf en", recCSRFEN, http.StatusForbidden, "Origin not allowed (CSRF protection)")

	reqCSRFID := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"vps"}`))
	reqCSRFID.Host = "panel.example.com:3200"
	reqCSRFID.Header.Set("Origin", "https://evil.example.net")
	reqCSRFID.Header.Set("Accept-Language", "id")
	reqCSRFID.AddCookie(sessionCookie)
	recCSRFID := httptest.NewRecorder()
	authHandler.ServeHTTP(recCSRFID, reqCSRFID)
	assertContains("csrf id", recCSRFID, http.StatusForbidden, "Origin tidak diizinkan (CSRF protection)")
}

func TestCSRFCloudflaredAndTrustedProxyOrigins(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "wdev.db"))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: dir}
	pdnsMgr := pdns.New(cfg, db)
	inst := installer.New(cfg, db)
	authMgr := auth.New(cfg, db)
	if err := authMgr.SetAuthEnabled(true); err != nil {
		t.Fatalf("SetAuthEnabled: %v", err)
	}
	if err := authMgr.SetPassword("StrongPass#2026"); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	if err := authMgr.SetSecurityEntrance(""); err != nil {
		t.Fatalf("SetSecurityEntrance: %v", err)
	}
	if err := authMgr.SetBlockDirectIP(false); err != nil {
		t.Fatalf("SetBlockDirectIP: %v", err)
	}

	srv := New(cfg, db, runner.New(db), inst, nil, nil, nil, pdnsMgr, nil, authMgr)
	handler := srv.wrapSecurityHeaders(srv.wrapPanelDomain(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux)))))

	loginBody := `{"username":"admin","password":"StrongPass#2026"}`

	// 1. Login via cloudflared (Host rewritten to localhost:3200 without X-Forwarded-Host,
	//    verified by loopback trusted proxy + Cloudflare headers + Sec-Fetch-Site: same-origin).
	reqCF := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(loginBody))
	reqCF.RemoteAddr = "127.0.0.1:45678"
	reqCF.Host = "localhost:3200"
	reqCF.Header.Set("Origin", "https://panel.rtzedu.uk")
	reqCF.Header.Set("Sec-Fetch-Site", "same-origin")
	reqCF.Header.Set("Cf-Ray", "901234567890abcd-SIN")
	reqCF.Header.Set("Cf-Visitor", `{"scheme":"https"}`)
	recCF := httptest.NewRecorder()
	handler.ServeHTTP(recCF, reqCF)
	if recCF.Code != http.StatusOK {
		t.Fatalf("cloudflared login status = %d, want 200 (body=%s)", recCF.Code, recCF.Body.String())
	}

	var sessionCookie *http.Cookie
	for _, c := range recCF.Result().Cookies() {
		if c.Name == auth.CookieSessionName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("expected session cookie after cloudflared login")
	}
	if !sessionCookie.Secure {
		t.Fatalf("expected Secure session cookie via Cloudflare Cf-Visitor https, got %+v", sessionCookie)
	}

	// 2. Authenticated mutating POST via Referer (when Origin is omitted) behind cloudflared.
	reqRef := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"invalid-test"}`))
	reqRef.RemoteAddr = "127.0.0.1:45678"
	reqRef.Host = "localhost:3200"
	reqRef.Header.Set("Referer", "https://panel.rtzedu.uk/settings")
	reqRef.Header.Set("Sec-Fetch-Site", "same-origin")
	reqRef.Header.Set("Cf-Ray", "901234567890abcd-SIN")
	reqRef.AddCookie(sessionCookie)
	recRef := httptest.NewRecorder()
	handler.ServeHTTP(recRef, reqRef)
	if recRef.Code != http.StatusBadRequest {
		t.Fatalf("expected Referer behind cloudflared to pass CSRF (and fail mode validation with 400), got %d (%s)", recRef.Code, recRef.Body.String())
	}

	// 3. Trusted reverse proxy with X-Forwarded-Host (even without Sec-Fetch-Site) and RFC 7239 Forwarded.
	for _, tc := range []struct {
		name    string
		host    string
		headers map[string]string
	}{
		{
			name: "X-Forwarded-Host match",
			host: "127.0.0.1:3200",
			headers: map[string]string{
				"Origin":            "https://panel.rtzedu.uk",
				"X-Forwarded-Host":  "panel.rtzedu.uk, internal.proxy",
				"X-Forwarded-Proto": "https",
			},
		},
		{
			name: "RFC 7239 Forwarded host match",
			host: "127.0.0.1:3200",
			headers: map[string]string{
				"Origin":    "https://panel.rtzedu.uk",
				"Forwarded": `for=203.0.113.9;proto=https;host="panel.rtzedu.uk"`,
			},
		},
		{
			name: "Default HTTPS port normalized",
			host: "panel.rtzedu.uk:443",
			headers: map[string]string{
				"Origin":            "https://panel.rtzedu.uk",
				"X-Forwarded-Proto": "https",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(loginBody))
			req.RemoteAddr = "127.0.0.1:45678"
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status = %d, want 200 (body=%s)", tc.name, rec.Code, rec.Body.String())
			}
		})
	}

	// 4. Configured PanelDomain allows matching public Origin behind trusted proxy even without X-Forwarded-Host / Sec-Fetch-Site.
	if err := authMgr.BindPanelDomain("panel.rtzedu.uk", true, false); err != nil {
		t.Fatalf("BindPanelDomain: %v", err)
	}
	reqBound := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(loginBody))
	reqBound.RemoteAddr = "[::1]:45678"
	reqBound.Host = "localhost:3200"
	reqBound.Header.Set("Origin", "https://panel.rtzedu.uk")
	reqBound.Header.Set("X-Forwarded-Proto", "https")
	recBound := httptest.NewRecorder()
	handler.ServeHTTP(recBound, reqBound)
	if recBound.Code != http.StatusOK {
		t.Fatalf("bound panel domain login status = %d, want 200 (body=%s)", recBound.Code, recBound.Body.String())
	}
	_ = authMgr.UnbindPanelDomain()

	// 5. Security checks: CSRF attacks MUST still be rejected with 403 Forbidden.
	for _, tc := range []struct {
		name       string
		remoteAddr string
		host       string
		headers    map[string]string
	}{
		{
			name:       "cross-site origin via cloudflared loopback",
			remoteAddr: "127.0.0.1:45678",
			host:       "localhost:3200",
			headers: map[string]string{
				"Origin":         "https://evil.example.net",
				"Sec-Fetch-Site": "cross-site",
				"Cf-Ray":         "901234567890abcd-SIN",
			},
		},
		{
			name:       "same-site subdomain attack via cloudflared loopback",
			remoteAddr: "127.0.0.1:45678",
			host:       "localhost:3200",
			headers: map[string]string{
				"Origin":         "https://evil.rtzedu.uk",
				"Sec-Fetch-Site": "same-site",
				"Cf-Ray":         "901234567890abcd-SIN",
			},
		},
		{
			name:       "mismatched Origin when X-Forwarded-Host explicitly names another host",
			remoteAddr: "127.0.0.1:45678",
			host:       "localhost:3200",
			headers: map[string]string{
				"Origin":           "https://evil.example.net",
				"X-Forwarded-Host": "panel.rtzedu.uk",
				"Sec-Fetch-Site":   "same-origin",
				"Cf-Ray":           "901234567890abcd-SIN",
			},
		},
		{
			name:       "Origin null via cloudflared loopback",
			remoteAddr: "127.0.0.1:45678",
			host:       "localhost:3200",
			headers: map[string]string{
				"Origin":         "null",
				"Sec-Fetch-Site": "same-origin",
				"Cf-Ray":         "901234567890abcd-SIN",
			},
		},
		{
			name:       "Origin userinfo spoofing",
			remoteAddr: "127.0.0.1:45678",
			host:       "panel.rtzedu.uk",
			headers: map[string]string{
				"Origin":         "https://evil.example.net@panel.rtzedu.uk",
				"Sec-Fetch-Site": "same-origin",
			},
		},
		{
			name:       "untrusted remote peer spoofing proxy and Sec-Fetch-Site headers",
			remoteAddr: "198.51.100.10:44444",
			host:       "127.0.0.1:3200",
			headers: map[string]string{
				"Origin":           "https://spoofed.example.net",
				"X-Forwarded-Host": "spoofed.example.net",
				"Sec-Fetch-Site":   "same-origin",
				"Cf-Ray":           "fake",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/mode", strings.NewReader(`{"mode":"vps"}`))
			req.RemoteAddr = tc.remoteAddr
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			req.AddCookie(sessionCookie)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s: expected 403 Forbidden, got %d (%s)", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestWSOriginBehindCloudflared(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "wdev.db"))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: dir}
	authMgr := auth.New(cfg, db)
	srv := New(cfg, db, runner.New(db), installer.New(cfg, db), nil, nil, nil, pdns.New(cfg, db), nil, authMgr)

	for _, tc := range []struct {
		name       string
		remoteAddr string
		host       string
		headers    map[string]string
		want       bool
	}{
		{
			name:       "cloudflared same-origin WebSocket",
			remoteAddr: "127.0.0.1:45678",
			host:       "localhost:3200",
			headers: map[string]string{
				"Origin":         "https://panel.rtzedu.uk",
				"Sec-Fetch-Site": "same-origin",
				"Cf-Ray":         "901234567890abcd-SIN",
			},
			want: true,
		},
		{
			name:       "trusted proxy X-Forwarded-Host WebSocket",
			remoteAddr: "127.0.0.1:45678",
			host:       "127.0.0.1:3200",
			headers: map[string]string{
				"Origin":           "https://panel.rtzedu.uk",
				"X-Forwarded-Host": "panel.rtzedu.uk",
			},
			want: true,
		},
		{
			name:       "evil CSWSH WebSocket via cloudflared",
			remoteAddr: "127.0.0.1:45678",
			host:       "localhost:3200",
			headers: map[string]string{
				"Origin":         "https://evil.example.net",
				"Sec-Fetch-Site": "cross-site",
				"Cf-Ray":         "901234567890abcd-SIN",
			},
			want: false,
		},
		{
			name:       "untrusted peer spoofing proxy WebSocket headers",
			remoteAddr: "198.51.100.10:12345",
			host:       "127.0.0.1:3200",
			headers: map[string]string{
				"Origin":           "https://panel.rtzedu.uk",
				"X-Forwarded-Host": "panel.rtzedu.uk",
				"Sec-Fetch-Site":   "same-origin",
				"Cf-Ray":           "fake",
			},
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/terminal/ws", nil)
			req.RemoteAddr = tc.remoteAddr
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			if got := srv.checkWSOrigin(req); got != tc.want {
				t.Fatalf("checkWSOrigin() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSystemRestartEndpoint(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "wdev.db"))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: dir}
	authMgr := auth.New(cfg, db)
	_ = authMgr.SetPassword("StrongPass#2026")
	inst := installer.New(cfg, db)

	rebootCalls := 0
	var rebootErr error
	srv := &Server{
		cfg:       cfg,
		store:     db,
		authMgr:   authMgr,
		installer: inst,
		mux:       http.NewServeMux(),
		sudoVerifyFn: func(pass string) error {
			if pass == "correct-sudo" {
				return nil
			}
			return fmt.Errorf("autentikasi sudo gagal")
		},
		rebootFn: func(ctx context.Context) error {
			rebootCalls++
			return rebootErr
		},
	}
	srv.routes()
	handler := srv.wrapAuth(srv.wrapCSRF(srv.mux))

	// 1. Unauthenticated request must fail with 401
	reqUnauth := httptest.NewRequest(http.MethodPost, "/api/system/restart", strings.NewReader(`{}`))
	reqUnauth.Host = "127.0.0.1:3200"
	reqUnauth.Header.Set("Origin", "http://127.0.0.1:3200")
	recUnauth := httptest.NewRecorder()
	handler.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST /api/system/restart = %d, want 401", recUnauth.Code)
	}

	token, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: token}

	doAuthReq := func(method, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/system/restart", strings.NewReader(body))
		req.Host = "127.0.0.1:3200"
		req.Header.Set("Origin", "http://127.0.0.1:3200")
		req.AddCookie(sessCookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 2. Method not allowed on GET
	if recGet := doAuthReq(http.MethodGet, ""); recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/system/restart = %d, want 405", recGet.Code)
	}

	// 3. Invalid JSON returns 400
	if recBadJSON := doAuthReq(http.MethodPost, "{bad"); recBadJSON.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON POST /api/system/restart = %d, want 400", recBadJSON.Code)
	}

	// 4. Wrong sudo_pass returns 401 without calling reboot
	if recBadSudo := doAuthReq(http.MethodPost, `{"sudo_pass":"wrong"}`); recBadSudo.Code != http.StatusUnauthorized {
		t.Fatalf("wrong sudo_pass = %d, want 401 (%s)", recBadSudo.Code, recBadSudo.Body.String())
	}
	if rebootCalls != 0 {
		t.Fatalf("rebootFn must not run on invalid sudo_pass")
	}

	// 5. Non-root without sudo returns sudo_required
	if reqSudo, _ := inst.CheckSudoRequired(); reqSudo {
		recNeedSudo := doAuthReq(http.MethodPost, `{}`)
		if recNeedSudo.Code != http.StatusOK || !strings.Contains(recNeedSudo.Body.String(), `"sudo_required"`) {
			t.Fatalf("expected sudo_required when non-root, got %d (%s)", recNeedSudo.Code, recNeedSudo.Body.String())
		}
		if rebootCalls != 0 {
			t.Fatalf("rebootFn must not run when sudo is required")
		}
	}

	// 6. Authorized request with sudo_pass invokes rebootFn and returns restarting
	srv.installer = nil
	recOK := doAuthReq(http.MethodPost, `{"sudo_pass":"correct-sudo"}`)
	if recOK.Code != http.StatusOK || !strings.Contains(recOK.Body.String(), `"restarting"`) {
		t.Fatalf("authorized POST /api/system/restart = %d (%s), want 200 restarting", recOK.Code, recOK.Body.String())
	}
	if rebootCalls != 1 {
		t.Fatalf("rebootCalls = %d, want 1", rebootCalls)
	}

	// 7. Empty body is also valid when authorized
	recEmpty := doAuthReq(http.MethodPost, "")
	if recEmpty.Code != http.StatusOK || !strings.Contains(recEmpty.Body.String(), `"restarting"`) {
		t.Fatalf("empty body POST /api/system/restart = %d (%s), want 200 restarting", recEmpty.Code, recEmpty.Body.String())
	}
	if rebootCalls != 2 {
		t.Fatalf("rebootCalls = %d, want 2", rebootCalls)
	}

	// 8. Error from rebootFn surfaces as 500
	rebootErr = fmt.Errorf("mock reboot failure")
	recErr := doAuthReq(http.MethodPost, `{}`)
	if recErr.Code != http.StatusInternalServerError {
		t.Fatalf("failed rebootFn = %d, want 500", recErr.Code)
	}
}


func TestSwitchersIncludesSDKManagerAndInstallAndroidValidation(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "switchers.db"))
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer db.Close()

	cfg := &config.Config{HTTPHost: "127.0.0.1", HTTPPort: "3200", WdevEtc: dir}
	authMgr := auth.New(cfg, db)
	pdnsMgr := pdns.New(cfg, db)
	mailMgr := mail.New(cfg, db, pdnsMgr)
	inst := installer.New(cfg, db)
	srv := New(cfg, db, runner.New(db), inst, nil, nil, nil, pdnsMgr, mailMgr, authMgr)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/switchers", nil)
	srv.handleSwitchers(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/switchers = %d, want 200", rec.Code)
	}

	var switchers map[string]struct {
		Name              string   `json:"name"`
		AvailableVersions []string `json:"available_versions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &switchers); err != nil {
		t.Fatalf("decode /api/switchers: %v", err)
	}
	sdk, ok := switchers["sdkmanager"]
	if !ok {
		t.Fatalf("expected sdkmanager in /api/switchers, got keys %v", switchers)
	}
	has36 := false
	for _, v := range sdk.AvailableVersions {
		if v == "36" {
			has36 = true
			break
		}
	}
	if !has36 {
		t.Fatalf("expected version 36 in sdkmanager available_versions, got %v", sdk.AvailableVersions)
	}

	if _, ver, errMsg := validateInstallItem("android", "36"); errMsg != "" || ver != "36" {
		t.Fatalf("validateInstallItem(android, 36) = (%q, %q), want ver=36 without error", ver, errMsg)
	}
	if _, _, errMsg := validateInstallItem("android", "../bad"); errMsg == "" {
		t.Fatal("expected error for invalid android version")
	}
}
