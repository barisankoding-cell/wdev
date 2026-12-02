package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"wdev/internal/auth"
	"wdev/internal/cloudflare"
	"wdev/internal/config"
	"wdev/internal/installer"
	"wdev/internal/runner"
	"wdev/internal/site"
	"wdev/internal/store"
)

func TestOrcaDomainCloudflareDetectionBindAndPairing(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "cf-orca.db"))
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer db.Close()

	origPortFn := orcaPortOverrideFn
	origActiveFn := isOrcaActiveForUserFn
	origLAN := detectOrcaLANIPFn
	origVPN := detectOrcaVPNIPFn
	defer func() {
		orcaPortOverrideFn = origPortFn
		isOrcaActiveForUserFn = origActiveFn
		detectOrcaLANIPFn = origLAN
		detectOrcaVPNIPFn = origVPN
	}()

	orcaPortOverrideFn = func() int { return 6768 }
	isOrcaActiveForUserFn = func(context.Context, string, string) bool { return true }
	detectOrcaLANIPFn = func() string { return "192.168.10.20" }
	detectOrcaVPNIPFn = func() string { return "" }

	restorePair := installer.SetOrcaPairExecFn(func(_ context.Context, _ string, args []string) ([]byte, error) {
		addr := ""
		isMobile := slices.Contains(args, "--mobile")
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--address" {
				addr = args[i+1]
			}
		}
		endpoint := "ws://192.168.10.20:6768"
		webBase := "http://192.168.10.20:6768"
		switch {
		case addr == "":
		case strings.HasPrefix(addr, "wss://"):
			endpoint = addr
			webBase = "https://" + strings.TrimPrefix(addr, "wss://")
		case strings.HasPrefix(addr, "ws://"):
			endpoint = addr
			webBase = "http://" + strings.TrimPrefix(addr, "ws://")
		default:
			endpoint = "ws://" + addr + ":6768"
			webBase = "http://" + addr + ":6768"
		}
		scope := "runtime"
		webURL := webBase + "/web-index.html#pairing=test"
		connMode := ""
		if isMobile {
			scope = "mobile"
			webURL = ""
			connMode = "local-only"
		}
		return json.Marshal(map[string]any{
			"ok": true,
			"result": map[string]any{
				"available":      true,
				"scope":          scope,
				"pairingUrl":     "orca://pair?code=" + scope + "-" + endpoint,
				"endpoint":       endpoint,
				"webClientUrl":   webURL,
				"connectionMode": connMode,
			},
		})
	})
	defer restorePair()

	hostsFile := filepath.Join(dir, "hosts")
	_ = os.WriteFile(hostsFile, []byte("127.0.0.1 localhost\n"), 0644)

	cfg := &config.Config{
		HTTPHost:         "127.0.0.1",
		HTTPPort:         "3200",
		WdevEtc:          filepath.Join(dir, "etc"),
		NginxSitesAvail:  filepath.Join(dir, "sites-available"),
		NginxSitesEnable: filepath.Join(dir, "sites-enabled"),
		WebRootBase:      filepath.Join(dir, "www"),
		HostsFile:        hostsFile,
	}
	cfMgr := cloudflare.New(cfg, db)
	run := runner.New(db)
	inst := installer.New(cfg, db)
	siteMgr := site.New(cfg, db)
	siteMgr.SetSkipNginxExec(true)
	siteMgr.SetCertbotExecFn(func(context.Context, func(string), string, []string) error { return nil })
	authMgr := auth.New(cfg, db)

	srv := New(cfg, db, run, inst, siteMgr, nil, cfMgr, nil, nil, authMgr)
	srv.installer = nil
	handler := srv.wrapSecurityHeaders(srv.wrapPanelDomain(srv.wrapSecurityEntrance(srv.wrapAuth(srv.wrapCSRF(srv.mux)))))

	sessTok, err := authMgr.CreateSession("admin")
	if err != nil {
		t.Fatal(err)
	}
	sessCookie := &http.Cookie{Name: auth.CookieSessionName, Value: sessTok}

	var ingressRules []map[string]any
	var dnsCreated bool
	var dnsDeleted bool

	cfAPISrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones":
			_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"z1","name":"example.com","status":"active","account":{"id":"acct-123","name":"Kantor"}}],"result_info":{"page":1,"per_page":50,"total_pages":1,"count":1,"total_count":1}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct-123/cfd_tunnel/11111111-1111-1111-1111-111111111111/configurations":
			if len(ingressRules) == 0 {
				ingressRules = []map[string]any{{"service": "http_status:404"}}
			}
			b, _ := json.Marshal(map[string]any{"success": true, "result": map[string]any{"config": map[string]any{"ingress": ingressRules}}})
			_, _ = w.Write(b)
		case r.Method == http.MethodPut && r.URL.Path == "/accounts/acct-123/cfd_tunnel/11111111-1111-1111-1111-111111111111/configurations":
			var body struct {
				Config struct {
					Ingress []map[string]any `json:"ingress"`
				} `json:"config"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			ingressRules = body.Config.Ingress
			b, _ := json.Marshal(map[string]any{"success": true, "result": map[string]any{"config": body.Config}})
			_, _ = w.Write(b)
		case r.Method == http.MethodGet && r.URL.Path == "/zones/z1/dns_records":
			if dnsCreated && !dnsDeleted {
				_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"rec-orca","type":"CNAME","name":"orca.example.com","content":"11111111-1111-1111-1111-111111111111.cfargotunnel.com","proxied":true}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"result":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/zones/z1/dns_records":
			dnsCreated = true
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"rec-orca"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/zones/z1/dns_records/rec-orca":
			dnsDeleted = true
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"rec-orca"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer cfAPISrv.Close()
	cfMgr.SetAPIBaseURL(cfAPISrv.URL)

	// 1. Initial GET /api/workspace/orca-domain reports cf_has_api=false & orca_port=6768
	reqInit := httptest.NewRequest(http.MethodGet, "/api/workspace/orca-domain", nil)
	reqInit.Host = "127.0.0.1:3200"
	reqInit.AddCookie(sessCookie)
	recInit := httptest.NewRecorder()
	handler.ServeHTTP(recInit, reqInit)
	if recInit.Code != http.StatusOK || !strings.Contains(recInit.Body.String(), `"cf_has_api":false`) || !strings.Contains(recInit.Body.String(), `"orca_port":6768`) {
		t.Fatalf("GET initial = %d: %s", recInit.Code, recInit.Body.String())
	}

	// 2. Register Cloudflare Token + API Token profile
	tokenRaw := base64.StdEncoding.EncodeToString([]byte(`{"a":"acct-123","t":"11111111-1111-1111-1111-111111111111","s":"secret"}`))
	autoStart := false
	if _, err := cfMgr.RegisterTokenProfile(cloudflare.TokenProfileOptions{
		Name:      "kantor",
		Token:     tokenRaw,
		APIToken:  "api-tok-orca",
		AutoStart: &autoStart,
	}); err != nil {
		t.Fatalf("RegisterTokenProfile: %v", err)
	}

	reqDetect := httptest.NewRequest(http.MethodGet, "/api/workspace/orca-domain", nil)
	reqDetect.Host = "127.0.0.1:3200"
	reqDetect.AddCookie(sessCookie)
	recDetect := httptest.NewRecorder()
	handler.ServeHTTP(recDetect, reqDetect)
	if recDetect.Code != http.StatusOK || !strings.Contains(recDetect.Body.String(), `"cf_has_api":true`) || !strings.Contains(recDetect.Body.String(), `"kantor"`) {
		t.Fatalf("GET with CF+API = %d: %s", recDetect.Code, recDetect.Body.String())
	}

	// 3. Bind Orca ADE domain via Cloudflare Tunnel
	reqBind := httptest.NewRequest(http.MethodPost, "/api/workspace/orca-domain", strings.NewReader(`{"domain":"orca.example.com","ssl_mode":"cloudflare","cf_profile":"kantor"}`))
	reqBind.Host = "127.0.0.1:3200"
	reqBind.Header.Set("Origin", "http://127.0.0.1:3200")
	reqBind.AddCookie(sessCookie)
	recBind := httptest.NewRecorder()
	handler.ServeHTTP(recBind, reqBind)
	if recBind.Code != http.StatusOK {
		t.Fatalf("POST bind cloudflare = %d: %s", recBind.Code, recBind.Body.String())
	}
	var bindResp map[string]any
	if err := json.Unmarshal(recBind.Body.Bytes(), &bindResp); err != nil {
		t.Fatalf("unmarshal bindResp: %v", err)
	}
	if bindResp["status"] != "bound" || bindResp["ssl_provider"] != "cloudflare" || bindResp["ws_url"] != "wss://orca.example.com" || bindResp["web_client_url"] != "https://orca.example.com/web-index.html#pairing=test" {
		t.Fatalf("unexpected bind response: %#v", bindResp)
	}
	if !dnsCreated {
		t.Fatalf("expected Cloudflare DNS CNAME to be created")
	}

	// Verify ingress rule routes directly to http://127.0.0.1:6768
	foundOrcaRule := false
	for _, rule := range ingressRules {
		if h, _ := rule["hostname"].(string); h == "orca.example.com" {
			if svc, _ := rule["service"].(string); svc == "http://127.0.0.1:6768" {
				foundOrcaRule = true
			}
		}
	}
	if !foundOrcaRule {
		t.Fatalf("expected ingress rule orca.example.com -> http://127.0.0.1:6768, got: %#v", ingressRules)
	}

	// Verify pairing mode automatically switched to domain & workspace status reports it
	pairMode, _ := srv.loadOrcaPairingPrefs()
	if pairMode != orcaPairingModeDomain {
		t.Fatalf("expected pairing mode 'domain', got %q", pairMode)
	}

	reqWS := httptest.NewRequest(http.MethodGet, "/api/workspace/status", nil)
	reqWS.Host = "127.0.0.1:3200"
	reqWS.AddCookie(sessCookie)
	recWS := httptest.NewRecorder()
	handler.ServeHTTP(recWS, reqWS)
	if recWS.Code != http.StatusOK {
		t.Fatalf("GET /api/workspace/status = %d: %s", recWS.Code, recWS.Body.String())
	}
	var wsOut struct {
		Orca struct {
			Domain             string `json:"domain"`
			DomainURL          string `json:"domain_url"`
			DomainWSURL        string `json:"domain_ws_url"`
			DomainSSLProvider  string `json:"domain_ssl_provider"`
			PairingAddressMode string `json:"pairing_address_mode"`
			WebClientURL       string `json:"web_client_url"`
			Endpoint           string `json:"endpoint"`
			MobileEndpoint     string `json:"mobile_endpoint"`
		} `json:"orca"`
	}
	if err := json.Unmarshal(recWS.Body.Bytes(), &wsOut); err != nil {
		t.Fatalf("unmarshal workspace status: %v", err)
	}
	if wsOut.Orca.Domain != "orca.example.com" ||
		wsOut.Orca.DomainURL != "https://orca.example.com" ||
		wsOut.Orca.DomainWSURL != "wss://orca.example.com" ||
		wsOut.Orca.DomainSSLProvider != "cloudflare" ||
		wsOut.Orca.PairingAddressMode != "domain" ||
		wsOut.Orca.Endpoint != "wss://orca.example.com" ||
		wsOut.Orca.MobileEndpoint != "wss://orca.example.com" ||
		wsOut.Orca.WebClientURL != "https://orca.example.com/web-index.html#pairing=test" {
		t.Fatalf("unexpected workspace status orca payload: %+v", wsOut.Orca)
	}

	// 4. Conflict checks:
	// 4a. Cannot bind another Orca domain while one is active
	reqDup := httptest.NewRequest(http.MethodPost, "/api/workspace/orca-domain", strings.NewReader(`{"domain":"orca2.example.com","ssl_mode":"cloudflare","cf_profile":"kantor"}`))
	reqDup.Host = "127.0.0.1:3200"
	reqDup.Header.Set("Origin", "http://127.0.0.1:3200")
	reqDup.AddCookie(sessCookie)
	recDup := httptest.NewRecorder()
	handler.ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict replacing active Orca domain, got %d: %s", recDup.Code, recDup.Body.String())
	}

	// 4b. Panel domain cannot bind to the same domain already bound to Orca
	reqPanelSame := httptest.NewRequest(http.MethodPost, "/api/panel/domain", strings.NewReader(`{"domain":"orca.example.com","ssl_mode":"external"}`))
	reqPanelSame.Host = "127.0.0.1:3200"
	reqPanelSame.Header.Set("Origin", "http://127.0.0.1:3200")
	reqPanelSame.AddCookie(sessCookie)
	recPanelSame := httptest.NewRecorder()
	handler.ServeHTTP(recPanelSame, reqPanelSame)
	if recPanelSame.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict binding panel to active Orca domain, got %d: %s", recPanelSame.Code, recPanelSame.Body.String())
	}

	// 5. Delete / unbind Orca domain removes CF route, deletes DNS CNAME, and reverts pairing mode to auto
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/workspace/orca-domain", strings.NewReader(`{"remove_vhost":true}`))
	reqDel.Host = "127.0.0.1:3200"
	reqDel.Header.Set("Origin", "http://127.0.0.1:3200")
	reqDel.AddCookie(sessCookie)
	recDel := httptest.NewRecorder()
	handler.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK || !dnsDeleted || !strings.Contains(recDel.Body.String(), `"dns_records_deleted":1`) {
		t.Fatalf("DELETE /api/workspace/orca-domain = %d (dnsDeleted=%v): %s", recDel.Code, dnsDeleted, recDel.Body.String())
	}
	if dom, _, _, _ := srv.loadOrcaDomainConfig(); dom != "" {
		t.Fatalf("expected cleared Orca domain after DELETE, got %q", dom)
	}
	if modeAfter, _ := srv.loadOrcaPairingPrefs(); modeAfter != orcaPairingModeAuto {
		t.Fatalf("expected pairing mode reverted to 'auto' after DELETE, got %q", modeAfter)
	}

	// 6. Manual Cloudflare exposure on port 6768 is detected and can be bound via external mode,
	//    and unexposing via /api/cloudflare/unexpose clears the Orca domain binding cleanly.
	dnsDeleted = false
	if _, err := cfMgr.ExposeWithOptions(cloudflare.ExposeOptions{
		LocalDomain: "orca.example.com",
		PublicHost:  "orca.example.com",
		Profile:     "kantor",
		ServiceURL:  "http://127.0.0.1:6768",
	}); err != nil {
		t.Fatalf("ExposeWithOptions manual orca route: %v", err)
	}

	reqDetManual := httptest.NewRequest(http.MethodGet, "/api/workspace/orca-domain", nil)
	reqDetManual.Host = "127.0.0.1:3200"
	reqDetManual.AddCookie(sessCookie)
	recDetManual := httptest.NewRecorder()
	handler.ServeHTTP(recDetManual, reqDetManual)
	if recDetManual.Code != http.StatusOK || !strings.Contains(recDetManual.Body.String(), `"public_host":"orca.example.com"`) {
		t.Fatalf("expected detected_cf_exposure for port 6768 route, got %d: %s", recDetManual.Code, recDetManual.Body.String())
	}
	var detManualMap map[string]any
	if err := json.Unmarshal(recDetManual.Body.Bytes(), &detManualMap); err != nil {
		t.Fatalf("unmarshal detManualMap: %v", err)
	}
	if detManualMap["domain_web_client_url"] != "https://orca.example.com/web-index.html#pairing=test" || detManualMap["web_client_available"] != true {
		t.Fatalf("expected domain_web_client_url and web_client_available=true on detected CF route, got: %#v", detManualMap)
	}

	reqBindExt := httptest.NewRequest(http.MethodPost, "/api/workspace/orca-domain", strings.NewReader(`{"domain":"orca.example.com","ssl_mode":"external","cf_profile":"kantor","use_for_pairing":false}`))
	reqBindExt.Host = "127.0.0.1:3200"
	reqBindExt.Header.Set("Origin", "http://127.0.0.1:3200")
	reqBindExt.AddCookie(sessCookie)
	recBindExt := httptest.NewRecorder()
	handler.ServeHTTP(recBindExt, reqBindExt)
	if recBindExt.Code != http.StatusOK || !strings.Contains(recBindExt.Body.String(), `"ssl_provider":"cloudflare"`) {
		t.Fatalf("POST bind detected external = %d: %s", recBindExt.Code, recBindExt.Body.String())
	}

	reqGetAfterNoPair := httptest.NewRequest(http.MethodGet, "/api/workspace/orca-domain", nil)
	reqGetAfterNoPair.Host = "127.0.0.1:3200"
	reqGetAfterNoPair.AddCookie(sessCookie)
	recGetAfterNoPair := httptest.NewRecorder()
	handler.ServeHTTP(recGetAfterNoPair, reqGetAfterNoPair)
	var afterNoPair map[string]any
	if err := json.Unmarshal(recGetAfterNoPair.Body.Bytes(), &afterNoPair); err != nil {
		t.Fatalf("unmarshal afterNoPair: %v", err)
	}
	if afterNoPair["pairing_address_mode"] != "auto" || afterNoPair["domain_web_client_url"] != "https://orca.example.com/web-index.html#pairing=test" {
		t.Fatalf("expected pairing_address_mode=auto with domain_web_client_url still resolved for CF domain, got: %#v", afterNoPair)
	}

	reqUnexposeCF := httptest.NewRequest(http.MethodPost, "/api/cloudflare/unexpose", strings.NewReader(`{"local_domain":"orca.example.com","profile":"kantor"}`))
	reqUnexposeCF.Host = "127.0.0.1:3200"
	reqUnexposeCF.Header.Set("Origin", "http://127.0.0.1:3200")
	reqUnexposeCF.AddCookie(sessCookie)
	recUnexposeCF := httptest.NewRecorder()
	handler.ServeHTTP(recUnexposeCF, reqUnexposeCF)
	if recUnexposeCF.Code != http.StatusOK {
		t.Fatalf("POST /api/cloudflare/unexpose = %d: %s", recUnexposeCF.Code, recUnexposeCF.Body.String())
	}
	if dom, _, _, _ := srv.loadOrcaDomainConfig(); dom != "" {
		t.Fatalf("expected Orca domain cleared when CF exposure deleted, got %q", dom)
	}
	if modeAfterCF, _ := srv.loadOrcaPairingPrefs(); modeAfterCF != orcaPairingModeAuto {
		t.Fatalf("expected pairing mode reverted to 'auto' when CF exposure deleted, got %q", modeAfterCF)
	}

	// 7. Reverse proxy via executeBindOrcaDomain (letsencrypt) & conflict with panel_domain
	if err := authMgr.BindPanelDomain("panel.example.com", true, false); err != nil {
		t.Fatalf("BindPanelDomain: %v", err)
	}
	reqConflictPanel := httptest.NewRequest(http.MethodPost, "/api/workspace/orca-domain", strings.NewReader(`{"domain":"panel.example.com","ssl_mode":"letsencrypt"}`))
	reqConflictPanel.Host = "127.0.0.1:3200"
	reqConflictPanel.Header.Set("Origin", "http://127.0.0.1:3200")
	reqConflictPanel.AddCookie(sessCookie)
	recConflictPanel := httptest.NewRecorder()
	handler.ServeHTTP(recConflictPanel, reqConflictPanel)
	if recConflictPanel.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict with panel domain, got %d: %s", recConflictPanel.Code, recConflictPanel.Body.String())
	}

	if err := srv.executeBindOrcaDomain(context.Background(), func(string) {}, "orca-proxy.example.com", "letsencrypt", "", false, true); err != nil {
		t.Fatalf("executeBindOrcaDomain(letsencrypt): %v", err)
	}
	siteRec, ok := siteMgr.GetSite("orca-proxy.example.com")
	if !ok || siteRec.Framework != "proxy" || siteRec.ProxyPort != 6768 {
		t.Fatalf("unexpected Orca proxy site record: ok=%v rec=%+v", ok, siteRec)
	}
	if dom, sslOn, sslMode, _ := srv.loadOrcaDomainConfig(); dom != "orca-proxy.example.com" || !sslOn || sslMode != "letsencrypt" {
		t.Fatalf("unexpected saved proxy Orca domain config: dom=%q ssl=%v mode=%q", dom, sslOn, sslMode)
	}

	// Deleting Orca domain removes the Nginx proxy site as well
	reqDelProxy := httptest.NewRequest(http.MethodDelete, "/api/workspace/orca-domain", strings.NewReader(`{"remove_vhost":true}`))
	reqDelProxy.Host = "127.0.0.1:3200"
	reqDelProxy.Header.Set("Origin", "http://127.0.0.1:3200")
	reqDelProxy.AddCookie(sessCookie)
	recDelProxy := httptest.NewRecorder()
	handler.ServeHTTP(recDelProxy, reqDelProxy)
	if recDelProxy.Code != http.StatusOK {
		t.Fatalf("DELETE proxy orca-domain = %d: %s", recDelProxy.Code, recDelProxy.Body.String())
	}
	if _, stillExists := siteMgr.GetSite("orca-proxy.example.com"); stillExists {
		t.Fatalf("expected Nginx proxy site to be deleted when Orca domain removed")
	}
}
