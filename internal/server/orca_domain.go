package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"wdev/internal/cloudflare"
	"wdev/internal/i18n"
	"wdev/internal/installer"
	"wdev/internal/site"
	"wdev/internal/store"
)

const (
	settingOrcaDomain          = "orca_domain"
	settingOrcaDomainSSL       = "orca_domain_ssl"
	settingOrcaDomainSSLMode   = "orca_domain_ssl_mode"
	settingOrcaDomainCFProfile = "orca_domain_cf_profile"

	defaultOrcaPort = 6768
)

var orcaPortOverrideFn func() int

func extractPortFromEndpoint(rawEndpoint string) int {
	trimmed := strings.TrimSpace(rawEndpoint)
	if trimmed == "" {
		return 0
	}
	if u, err := url.Parse(trimmed); err == nil {
		if pStr := u.Port(); pStr != "" {
			if p, pErr := strconv.Atoi(pStr); pErr == nil && p > 0 && p <= 65535 {
				return p
			}
		}
	}
	parts := strings.Split(trimmed, ":")
	if len(parts) >= 3 {
		pStr := strings.TrimRight(parts[len(parts)-1], "/")
		if p, err := strconv.Atoi(pStr); err == nil && p > 0 && p <= 65535 {
			return p
		}
	}
	return 0
}

func (s *Server) orcaPortNumber() int {
	if orcaPortOverrideFn != nil {
		if p := orcaPortOverrideFn(); p > 0 && p <= 65535 {
			return p
		}
	}
	targetUser, userHome := installer.ResolveOrcaUser()
	if userHome != "" && isOrcaActiveForUserFn(context.Background(), targetUser, userHome) {
		rtFile := filepath.Join(userHome, ".config", "orca", "orca-runtime.json")
		if rtBytes, err := os.ReadFile(rtFile); err == nil {
			var rt struct {
				Transports []struct {
					Kind     string `json:"kind"`
					Endpoint string `json:"endpoint"`
				} `json:"transports"`
			}
			if json.Unmarshal(rtBytes, &rt) == nil {
				for _, t := range rt.Transports {
					if t.Kind == "websocket" {
						if p := extractPortFromEndpoint(t.Endpoint); p > 0 {
							return p
						}
					}
				}
			}
		}
	}
	return defaultOrcaPort
}

func (s *Server) loadOrcaDomainConfig() (domain string, sslEnabled bool, sslMode string, cfProfile string) {
	if s.store == nil {
		return "", false, "", ""
	}
	if rawDom, err := s.store.GetSetting(settingOrcaDomain); err == nil {
		domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawDom), "."))
	}
	if domain == "" {
		return "", false, "", ""
	}
	if rawSSL, err := s.store.GetSetting(settingOrcaDomainSSL); err == nil {
		v := strings.TrimSpace(strings.ToLower(rawSSL))
		sslEnabled = v == "1" || v == "true" || v == "yes"
	}
	if rawMode, err := s.store.GetSetting(settingOrcaDomainSSLMode); err == nil {
		sslMode = strings.ToLower(strings.TrimSpace(rawMode))
	}
	if rawProf, err := s.store.GetSetting(settingOrcaDomainCFProfile); err == nil {
		cfProfile = strings.ToLower(strings.TrimSpace(rawProf))
	}
	if sslMode == "" {
		if sslEnabled {
			sslMode = "external"
		} else {
			sslMode = "none"
		}
	}
	return domain, sslEnabled, sslMode, cfProfile
}

func (s *Server) saveOrcaDomainConfig(domain string, sslEnabled bool, sslMode, cfProfile string) error {
	if s.store == nil {
		return nil
	}
	cleanDom := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if cleanDom == "" {
		return s.clearOrcaDomainConfig()
	}
	sslVal := "0"
	if sslEnabled {
		sslVal = "1"
	}
	if err := s.store.SetSetting(settingOrcaDomain, cleanDom); err != nil {
		return err
	}
	if err := s.store.SetSetting(settingOrcaDomainSSL, sslVal); err != nil {
		return err
	}
	if err := s.store.SetSetting(settingOrcaDomainSSLMode, strings.ToLower(strings.TrimSpace(sslMode))); err != nil {
		return err
	}
	return s.store.SetSetting(settingOrcaDomainCFProfile, strings.ToLower(strings.TrimSpace(cfProfile)))
}

func customAddressMatchesDomain(customAddr, domain string) bool {
	cleanDom := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	cleanCustom := strings.TrimSpace(customAddr)
	if cleanDom == "" || cleanCustom == "" {
		return false
	}
	if strings.Contains(cleanCustom, "://") {
		if u, err := url.Parse(cleanCustom); err == nil {
			return strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), cleanDom)
		}
		return false
	}
	host := extractRequestHost(cleanCustom)
	return strings.EqualFold(host, cleanDom)
}

func (s *Server) clearOrcaDomainConfig() error {
	if s.store == nil {
		return nil
	}
	oldDomain, _, _, _ := s.loadOrcaDomainConfig()
	if err := s.store.SetSetting(settingOrcaDomain, ""); err != nil {
		return err
	}
	_ = s.store.SetSetting(settingOrcaDomainSSL, "0")
	_ = s.store.SetSetting(settingOrcaDomainSSLMode, "")
	_ = s.store.SetSetting(settingOrcaDomainCFProfile, "")

	pairMode, pairCustom := s.loadOrcaPairingPrefs()
	if pairMode == orcaPairingModeDomain || (pairMode == orcaPairingModeCustom && customAddressMatchesDomain(pairCustom, oldDomain)) {
		_ = s.store.SetSetting(settingOrcaPairingAddressMode, orcaPairingModeAuto)
	}
	return nil
}

func (s *Server) clearOrcaDomainIfMatchesHost(host string) {
	clean := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if clean == "" {
		return
	}
	curDom, _, _, _ := s.loadOrcaDomainConfig()
	if curDom != "" && strings.EqualFold(curDom, clean) {
		_ = s.clearOrcaDomainConfig()
	}
}

func (s *Server) clearOrcaDomainIfUsesCFProfile(profile string) {
	cleanProf := strings.ToLower(strings.TrimSpace(profile))
	if cleanProf == "" {
		return
	}
	curDom, _, sslMode, cfProf := s.loadOrcaDomainConfig()
	if curDom != "" && sslMode == "cloudflare" && strings.EqualFold(cfProf, cleanProf) {
		_ = s.clearOrcaDomainConfig()
	}
}

func (s *Server) detectExistingOrcaDomain() (activeDomain string, isBound bool, detectedProxyDomain string, detectedSite *store.SiteRecord) {
	boundDomain, _, _, _ := s.loadOrcaDomainConfig()
	return s.detectExistingProxyDomainForPort(boundDomain, s.orcaPortNumber())
}

func (s *Server) buildOrcaDomainSummary(ctx context.Context, lang string) map[string]any {
	domain, sslEnabled, sslMode, cfProfile := s.loadOrcaDomainConfig()
	activeDomain, isBound, detectedProxyDomain, detectedSite := s.detectExistingProxyDomainForPort(domain, s.orcaPortNumber())
	if domain == "" && detectedProxyDomain != "" {
		domain = detectedProxyDomain
	}

	orcaPort := s.orcaPortNumber()
	targetUser, userHome := installer.ResolveOrcaUser()
	orcaInstalled := installer.IsOrcaInstalled(userHome)
	orcaActive := isOrcaActiveForUserFn(ctx, targetUser, userHome)
	orcaMode := "headless"
	if userHome != "" {
		if mBytes, err := os.ReadFile(filepath.Join(userHome, ".config", "orca", ".mode")); err == nil {
			if m := strings.TrimSpace(string(mBytes)); m == "desktop" || m == "headless" {
				orcaMode = m
			}
		}
	}

	pubIP := ""
	serverMode := "local"
	edgeConfigured := false
	if s.pdnsMgr != nil {
		serverMode = s.pdnsMgr.GetMode()
		edgeCfg := s.pdnsMgr.LoadConfig()
		pubIP = edgeCfg.VPSPublicIP
		edgeConfigured = edgeCfg.Configured && edgeCfg.VPSNetbirdIP != ""
	}

	cfSummary := s.detectPortCFSummary(activeDomain, detectedProxyDomain, orcaPort, "")

	var sslProvider string
	var sslExpiresAt *time.Time
	var sslDaysLeft *int
	var domainURL string
	var wsURL string

	effectiveSSL := sslEnabled
	if !isBound && detectedSite != nil {
		effectiveSSL = detectedSite.SSLEnabled || (serverMode == "edge" && detectedSite.ExposedTo != "")
	}

	if domain != "" {
		scheme := "http"
		wsScheme := "ws"
		if effectiveSSL {
			scheme = "https"
			wsScheme = "wss"
		}
		domainURL = fmt.Sprintf("%s://%s", scheme, domain)
		wsURL = fmt.Sprintf("%s://%s", wsScheme, domain)

		if s.siteMgr != nil {
			if rec, ok := s.siteMgr.GetSite(domain); ok {
				sslProvider = rec.SSLProvider
				sslExpiresAt = rec.SSLExpiresAt
				sslDaysLeft = rec.SSLDaysLeft
				if sslProvider == "" && serverMode == "edge" && rec.ExposedTo != "" && effectiveSSL {
					sslProvider = "edge"
				}
			}
		}
		if sslProvider == "" && effectiveSSL && cfSummary.Exposure != nil &&
			(strings.EqualFold(cfSummary.Exposure.PublicHost, domain) || strings.EqualFold(cfSummary.Exposure.LocalDomain, domain)) {
			sslProvider = "cloudflare"
		}
		if sslProvider == "" && sslMode != "" && sslMode != "none" {
			sslProvider = sslMode
		}
		if cfProfile == "" && cfSummary.Exposure != nil &&
			(strings.EqualFold(cfSummary.Exposure.PublicHost, domain) || strings.EqualFold(cfSummary.Exposure.LocalDomain, domain)) {
			cfProfile = cfSummary.Exposure.Profile
		}
	}

	var detectedProxyURL, detectedProxySSLProvider, detectedProxyExposedTo string
	if detectedSite != nil {
		detectedProxyExposedTo = detectedSite.ExposedTo
		detectedProxySSLProvider = detectedSite.SSLProvider
		isEdgeExposed := serverMode == "edge" && detectedSite.ExposedTo != ""
		if detectedProxySSLProvider == "" && isEdgeExposed {
			detectedProxySSLProvider = "edge"
		}
		detScheme := "http"
		if detectedSite.SSLEnabled || isEdgeExposed {
			detScheme = "https"
		}
		detectedProxyURL = fmt.Sprintf("%s://%s", detScheme, detectedSite.Domain)
	}

	domains := s.availableRootDomainsForPanel()
	if domains == nil {
		domains = []string{}
	}

	pairMode, pairCustom := s.loadOrcaPairingPrefs()
	effectiveDomainHost := domain
	if effectiveDomainHost == "" && cfSummary.Exposure != nil {
		effectiveDomainHost = strings.TrimSpace(cfSummary.Exposure.PublicHost)
	}
	webClientAvail := installer.HasOrcaWebClient(userHome)
	var pairingURL, webClientURL, endpoint, mobilePairingURL, pairingErr string
	var domainWebClientURL, domainPairingURL, domainEndpoint string
	if orcaActive {
		pairCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		pairState := s.fetchOrcaPairingWithConfig(pairCtx, userHome, pairMode, pairCustom, false, "", lang)
		cancel()
		pairingURL = pairState.PairingURL
		webClientURL = pairState.WebClientURL
		endpoint = pairState.Endpoint
		mobilePairingURL = pairState.MobilePairingURL
		pairingErr = pairState.Error
		webClientAvail = pairState.WebClientAvailable

		if pairMode == orcaPairingModeDomain {
			domainWebClientURL = pairState.WebClientURL
			domainPairingURL = pairState.PairingURL
			domainEndpoint = pairState.Endpoint
		} else if effectiveDomainHost != "" {
			domCtx, domCancel := context.WithTimeout(ctx, 4*time.Second)
			domState := s.fetchOrcaPairingWithConfig(domCtx, userHome, orcaPairingModeDomain, "", false, "", lang)
			domCancel()
			domainWebClientURL = domState.WebClientURL
			domainPairingURL = domState.PairingURL
			domainEndpoint = domState.Endpoint
			if domState.WebClientAvailable {
				webClientAvail = true
			}
		}
	}

	return map[string]any{
		"domain":                      domain,
		"bound":                       isBound,
		"domain_url":                  domainURL,
		"ws_url":                      wsURL,
		"detected_proxy_domain":       detectedProxyDomain,
		"detected_proxy_url":          detectedProxyURL,
		"detected_proxy_ssl_provider": detectedProxySSLProvider,
		"detected_proxy_exposed_to":   detectedProxyExposedTo,
		"ssl_enabled":                 effectiveSSL,
		"ssl_mode":                    sslMode,
		"ssl_provider":                sslProvider,
		"ssl_expires_at":              sslExpiresAt,
		"ssl_days_left":               sslDaysLeft,
		"cf_profile":                  cfProfile,
		"orca_installed":              orcaInstalled,
		"orca_active":                 orcaActive,
		"orca_mode":                   orcaMode,
		"orca_port":                   orcaPort,
		"pairing_address_mode":        pairMode,
		"pairing_url":                 pairingURL,
		"web_client_url":              webClientURL,
		"web_client_available":        webClientAvail,
		"domain_web_client_url":       domainWebClientURL,
		"domain_pairing_url":          domainPairingURL,
		"domain_endpoint":             domainEndpoint,
		"endpoint":                    endpoint,
		"mobile_pairing_url":          mobilePairingURL,
		"pairing_error":               pairingErr,
		"public_ip":                   pubIP,
		"server_mode":                 serverMode,
		"edge_configured":             edgeConfigured,
		"available_domains":           domains,
		"cf_installed":                cfSummary.Installed,
		"cf_active":                   cfSummary.Active,
		"cf_has_api":                  cfSummary.HasAPI,
		"cf_profiles":                 cfSummary.Profiles,
		"detected_cf_exposure":        cfSummary.Exposure,
	}
}

func (s *Server) applyOrcaPairingModeOnDomainBind(useForPairing bool) {
	if !useForPairing || s.store == nil {
		return
	}
	_ = s.store.SetSetting(settingOrcaPairingAddressMode, orcaPairingModeDomain)
}

func (s *Server) handleOrcaDomain(w http.ResponseWriter, r *http.Request) {
	lang := i18n.FromRequest(r)

	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.buildOrcaDomainSummary(r.Context(), lang))

	case http.MethodPost:
		var payload struct {
			Domain        string `json:"domain"`
			SSLMode       string `json:"ssl_mode"` // cloudflare, edge, letsencrypt, local, external, none
			CFProfile     string `json:"cf_profile"`
			Email         string `json:"email"`
			SyncDNS       *bool  `json:"sync_dns"`
			UseForPairing *bool  `json:"use_for_pairing"`
			SudoPass      string `json:"sudo_pass"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			writeError(w, http.StatusBadRequest, i18n.Pick(lang, "Invalid JSON payload", "Payload JSON tidak valid"))
			return
		}

		domain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(payload.Domain), "."))
		if err := site.ValidateDomain(domain); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		sslMode := strings.ToLower(strings.TrimSpace(payload.SSLMode))
		if sslMode == "" {
			sslMode = "letsencrypt"
		}
		switch sslMode {
		case "cloudflare", "edge", "letsencrypt", "local", "external", "none":
		default:
			writeError(w, http.StatusBadRequest, i18n.Pick(lang, "Invalid ssl_mode (use: cloudflare, edge, letsencrypt, local, external, or none)", "ssl_mode tidak valid (gunakan: cloudflare, edge, letsencrypt, local, external, atau none)"))
			return
		}
		if sslMode == "letsencrypt" || sslMode == "edge" || sslMode == "cloudflare" {
			if err := site.ValidateLetsEncryptDomain(domain); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if sslMode == "edge" {
			if s.pdnsMgr == nil || s.pdnsMgr.GetMode() != "edge" {
				writeError(w, http.StatusBadRequest, i18n.Pick(lang, "Edge SSL mode is only available when Server Mode = edge.", "Mode SSL Edge hanya tersedia ketika Server Mode = edge."))
				return
			}
			edgeCfg := s.pdnsMgr.LoadConfig()
			if !edgeCfg.Configured || edgeCfg.VPSNetbirdIP == "" {
				writeError(w, http.StatusBadRequest, i18n.Pick(lang, "VPS Edge Gateway is not configured yet. Connect your Edge VPS in Server Mode first.", "VPS Edge Gateway belum dikonfigurasi. Hubungkan VPS Edge terlebih dahulu di menu Server Mode."))
				return
			}
		}

		orcaPort := s.orcaPortNumber()
		curDom, _, _, _ := s.loadOrcaDomainConfig()
		if activeDom, isBound, detectedProxy, _ := s.detectExistingProxyDomainForPort(curDom, orcaPort); isBound || detectedProxy != "" {
			writeError(w, http.StatusConflict, fmt.Sprintf(i18n.Pick(lang,
				"Orca ADE domain %q is already configured for port %d. Remove that domain and its DNS/tunnel routes before replacing it.",
				"Domain Orca ADE %q sudah terdeteksi aktif mengarah ke port %d. Hapus domain tersebut beserta seluruh DNS terkait terlebih dahulu sebelum mengganti atau mengaktifkan kembali.",
			), activeDom, orcaPort))
			return
		}

		if s.authMgr != nil {
			if panelDom := s.authMgr.GetPanelDomain(); panelDom != "" && strings.EqualFold(panelDom, domain) {
				writeError(w, http.StatusConflict, fmt.Sprintf(i18n.Pick(lang,
					"Domain %q is already used as the wdev Panel Domain. Use a dedicated subdomain such as orca.%s",
					"Domain %q sudah digunakan sebagai Domain Panel wdev. Gunakan subdomain khusus misalnya orca.%s",
				), domain, domain))
				return
			}
		}

		if sslMode != "external" && s.siteMgr != nil {
			if existing, ok := s.siteMgr.GetSite(domain); ok {
				if !(existing.Framework == "proxy" && existing.ProxyPort == orcaPort) {
					writeError(w, http.StatusConflict, fmt.Sprintf(i18n.Pick(lang,
						"Domain %q is already used by another Virtual Host. Use a dedicated subdomain such as orca.%s",
						"Domain %q sudah digunakan Virtual Host lain. Gunakan subdomain khusus misalnya orca.%s",
					), domain, domain))
					return
				}
			}
		}

		syncDNS := true
		if payload.SyncDNS != nil {
			syncDNS = *payload.SyncDNS
		}
		useForPairing := true
		if payload.UseForPairing != nil {
			useForPairing = *payload.UseForPairing
		}

		if sslMode == "cloudflare" {
			if s.cfMgr == nil {
				writeError(w, http.StatusBadRequest, i18n.Pick(lang, "Cloudflare Tunnel manager is not available.", "Manajer Cloudflare Tunnel tidak tersedia."))
				return
			}
			cfStatus := s.cfMgr.GetStatus()
			cfSummary := s.detectPortCFSummary("", "", orcaPort, "")
			matchedProf, profErr := resolveCFProfileForBind(cfStatus, payload.CFProfile)
			if profErr != nil {
				writeError(w, http.StatusBadRequest, profErr.Error())
				return
			}

			if cfSummary.Exposure != nil && !strings.EqualFold(cfSummary.Exposure.PublicHost, domain) {
				writeError(w, http.StatusConflict, fmt.Sprintf(i18n.Pick(lang,
					"Orca ADE port :%d is already exposed via Cloudflare Tunnel (%s on profile %s). Remove that route first before replacing the Orca domain.",
					"Port Orca ADE :%d sudah terekspos via Cloudflare Tunnel (%s pada profil %s). Hapus rute tersebut terlebih dahulu sebelum mengganti domain Orca.",
				), orcaPort, cfSummary.Exposure.PublicHost, cfSummary.Exposure.Profile))
				return
			}

			if matchedProf.AuthMode != "token" {
				if payload.SudoPass != "" {
					if !s.verifySudoPasswordWithRateLimit(w, r, payload.SudoPass, i18n.Pick(lang, "Invalid sudo password: ", "Password sudo tidak valid: ")) {
						return
					}
				}
				if s.installer != nil {
					if reqSudo, _ := s.installer.CheckSudoRequired(); reqSudo {
						writeJSON(w, http.StatusOK, map[string]any{
							"status":  "sudo_required",
							"message": i18n.Pick(lang, "Saving Cloudflare Tunnel configuration & restarting the tunnel service requires administrator (sudo) privileges.", "Menyimpan konfigurasi & me-restart layanan Cloudflare Tunnel memerlukan hak akses administrator (sudo)."),
						})
						return
					}
				}
			}

			allowOverwrite := false
			if chk, chkErr := s.cfMgr.CheckPublicHost(matchedProf.Name, domain, domain); chkErr == nil && !chk.Available {
				sameOrcaExp := chk.ExistingExposure != nil &&
					isLoopbackPortURL(chk.ExistingExposure.ServiceURL, orcaPort) &&
					strings.EqualFold(chk.ExistingExposure.Profile, matchedProf.Name)
				if !sameOrcaExp {
					writeError(w, http.StatusConflict, chk.Message)
					return
				}
				allowOverwrite = true
			}

			serviceURL := fmt.Sprintf("http://127.0.0.1:%d", orcaPort)
			noTLS := false
			expRes, expErr := s.cfMgr.ExposeWithOptions(cloudflare.ExposeOptions{
				LocalDomain:         domain,
				PublicHost:          domain,
				Profile:             matchedProf.Name,
				ServiceURL:          serviceURL,
				NoTLSVerify:         &noTLS,
				Overwrite:           allowOverwrite,
				DeferServiceRestart: true,
			})
			if expErr != nil {
				if errors.Is(expErr, cloudflare.ErrSudoRequired) {
					writeJSON(w, http.StatusOK, map[string]any{
						"status":  "sudo_required",
						"message": i18n.Pick(lang, "Saving Cloudflare Tunnel configuration & restarting the tunnel service requires administrator (sudo) privileges.", "Menyimpan konfigurasi & me-restart layanan Cloudflare Tunnel memerlukan hak akses administrator (sudo)."),
					})
					return
				}
				writeError(w, http.StatusBadRequest, expErr.Error())
				return
			}

			if err := s.saveOrcaDomainConfig(domain, true, "cloudflare", matchedProf.Name); err != nil {
				_, _ = s.cfMgr.UnexposeWithOptions(domain, matchedProf.Name, true)
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			s.applyOrcaPairingModeOnDomainBind(useForPairing)

			domainURL := "https://" + domain
			wsURL := "wss://" + domain
			resp := map[string]any{
				"status":       "bound",
				"domain":       domain,
				"target_url":   domainURL,
				"domain_url":   domainURL,
				"ws_url":       wsURL,
				"ssl_enabled":  true,
				"ssl_provider": "cloudflare",
				"cf_profile":   matchedProf.Name,
				"orca_port":    orcaPort,
			}
			if expRes != nil && expRes.DNSWarning != "" {
				resp["dns_warning"] = expRes.DNSWarning
			}

			targetUser, userHome := installer.ResolveOrcaUser()
			if useForPairing && isOrcaActiveForUserFn(r.Context(), targetUser, userHome) {
				pairCtx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
				pairState := s.fetchOrcaPairingWithConfig(pairCtx, userHome, orcaPairingModeDomain, "", false, "", lang)
				cancel()
				resp["pairing_url"] = pairState.PairingURL
				resp["web_client_url"] = pairState.WebClientURL
				resp["web_client_available"] = pairState.WebClientAvailable
				resp["domain_web_client_url"] = pairState.WebClientURL
				resp["endpoint"] = pairState.Endpoint
				resp["mobile_pairing_url"] = pairState.MobilePairingURL
				if pairState.Error != "" {
					resp["pairing_error"] = pairState.Error
				}
			}

			writeJSON(w, http.StatusOK, resp)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if expRes != nil {
				var pending []string
				if expRes.PendingRestartProfile != "" {
					pending = []string{expRes.PendingRestartProfile}
				}
				s.scheduleCFDeferredRestart(pending, expRes.PendingRestartLegacy)
			}
			return
		}

		if sslMode == "external" {
			effectiveMode := "external"
			cleanCFProf := strings.ToLower(strings.TrimSpace(payload.CFProfile))
			cfSummary := s.detectPortCFSummary(domain, "", orcaPort, "")
			if cfSummary.Exposure != nil && (strings.EqualFold(cfSummary.Exposure.PublicHost, domain) || strings.EqualFold(cfSummary.Exposure.LocalDomain, domain)) {
				effectiveMode = "cloudflare"
				if cleanCFProf == "" {
					cleanCFProf = strings.ToLower(strings.TrimSpace(cfSummary.Exposure.Profile))
				}
			}
			if err := s.saveOrcaDomainConfig(domain, true, effectiveMode, cleanCFProf); err != nil {
				writeError(w, http.StatusInternalServerError, err.Error())
				return
			}
			s.applyOrcaPairingModeOnDomainBind(useForPairing)

			domainURL := "https://" + domain
			wsURL := "wss://" + domain
			resp := map[string]any{
				"status":       "bound",
				"domain":       domain,
				"target_url":   domainURL,
				"domain_url":   domainURL,
				"ws_url":       wsURL,
				"ssl_enabled":  true,
				"ssl_provider": effectiveMode,
				"cf_profile":   cleanCFProf,
				"orca_port":    orcaPort,
			}
			targetUser, userHome := installer.ResolveOrcaUser()
			if useForPairing && isOrcaActiveForUserFn(r.Context(), targetUser, userHome) {
				pairCtx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
				pairState := s.fetchOrcaPairingWithConfig(pairCtx, userHome, orcaPairingModeDomain, "", false, "", lang)
				cancel()
				resp["pairing_url"] = pairState.PairingURL
				resp["web_client_url"] = pairState.WebClientURL
				resp["web_client_available"] = pairState.WebClientAvailable
				resp["domain_web_client_url"] = pairState.WebClientURL
				resp["endpoint"] = pairState.Endpoint
				resp["mobile_pairing_url"] = pairState.MobilePairingURL
				if pairState.Error != "" {
					resp["pairing_error"] = pairState.Error
				}
			}
			writeJSON(w, http.StatusOK, resp)
			return
		}

		if payload.SudoPass != "" {
			if !s.verifySudoPasswordWithRateLimit(w, r, payload.SudoPass, i18n.Pick(lang, "Invalid sudo password: ", "Password sudo tidak valid: ")) {
				return
			}
		}
		if s.installer != nil {
			if reqSudo, _ := s.installer.CheckSudoRequired(); reqSudo {
				writeJSON(w, http.StatusOK, map[string]any{
					"status":  "sudo_required",
					"message": i18n.Pick(lang, "Configuring Nginx proxy & SSL for Orca ADE domain requires administrator (sudo) privileges.", "Mengonfigurasi proxy Nginx & SSL domain Orca ADE memerlukan hak akses administrator (sudo)."),
				})
				return
			}
		}

		taskName := fmt.Sprintf("Bind Domain Orca ADE (%s)", domain)
		taskID, err := s.runner.StartNativeTask(taskName, func(ctx context.Context, cb func(string)) error {
			return s.executeBindOrcaDomain(ctx, cb, domain, sslMode, payload.Email, syncDNS, useForPairing)
		})
		if err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}

		scheme := "http"
		wsScheme := "ws"
		if sslMode != "none" {
			scheme = "https"
			wsScheme = "wss"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "started",
			"task_id":    taskID,
			"domain":     domain,
			"target_url": fmt.Sprintf("%s://%s", scheme, domain),
			"ws_url":     fmt.Sprintf("%s://%s", wsScheme, domain),
			"orca_port":  orcaPort,
		})

	case http.MethodDelete:
		removeVHost := true
		sudoPass := ""
		if r.Body != nil {
			var payload struct {
				RemoveVHost *bool  `json:"remove_vhost"`
				SudoPass    string `json:"sudo_pass"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
				if payload.RemoveVHost != nil {
					removeVHost = *payload.RemoveVHost
				}
				sudoPass = payload.SudoPass
			}
		}
		if sudoPass != "" {
			if !s.verifySudoPasswordWithRateLimit(w, r, sudoPass, i18n.Pick(lang, "Invalid sudo password: ", "Password sudo tidak valid: ")) {
				return
			}
		}

		boundDomain, _, _, _ := s.loadOrcaDomainConfig()
		orcaPort := s.orcaPortNumber()
		_, _, detectedProxyDomain, _ := s.detectExistingProxyDomainForPort(boundDomain, orcaPort)
		cfSummary := s.detectPortCFSummary(boundDomain, detectedProxyDomain, orcaPort, "")

		targets := make([]string, 0, 4)
		seenTarget := make(map[string]bool)
		addTarget := func(dom string) {
			dom = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(dom), "."))
			if dom == "" || seenTarget[dom] {
				return
			}
			seenTarget[dom] = true
			targets = append(targets, dom)
		}
		if removeVHost {
			addTarget(boundDomain)
			addTarget(detectedProxyDomain)
			if cfSummary.Exposure != nil {
				addTarget(cfSummary.Exposure.LocalDomain)
				addTarget(cfSummary.Exposure.PublicHost)
			}
		} else if boundDomain == "" && detectedProxyDomain != "" {
			addTarget(detectedProxyDomain)
		}

		// Cek apakah pembersihan membutuhkan hak akses sudo (vhost Nginx atau tunnel mode cert)
		if s.needsSudoForDomainCleanup(targets) && s.installer != nil {
			if reqSudo, _ := s.installer.CheckSudoRequired(); reqSudo {
				writeJSON(w, http.StatusOK, map[string]any{
					"status":  "sudo_required",
					"message": i18n.Pick(lang, "Removing Orca ADE domain proxy or tunnel configuration requires administrator (sudo) privileges.", "Menghapus konfigurasi proxy atau tunnel domain Orca ADE memerlukan hak akses administrator (sudo)."),
				})
				return
			}
		}

		deletedDNS := 0
		var pendingCFProfiles []string
		pendingCFLegacy := false
		for _, target := range targets {
			cnt, profs, leg, cleanErr := s.cleanupDomainResources(target, true, true)
			if cleanErr != nil && errors.Is(cleanErr, cloudflare.ErrSudoRequired) {
				writeJSON(w, http.StatusOK, map[string]any{
					"status":  "sudo_required",
					"message": i18n.Pick(lang, "Removing Orca ADE domain proxy or tunnel configuration requires administrator (sudo) privileges.", "Menghapus konfigurasi proxy atau tunnel domain Orca ADE memerlukan hak akses administrator (sudo)."),
				})
				return
			}
			deletedDNS += cnt
			pendingCFProfiles = append(pendingCFProfiles, profs...)
			if leg {
				pendingCFLegacy = true
			}
		}

		if err := s.clearOrcaDomainConfig(); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}

		deletedDom := boundDomain
		if deletedDom == "" {
			deletedDom = detectedProxyDomain
		}
		if deletedDom == "" && cfSummary.Exposure != nil {
			deletedDom = cfSummary.Exposure.PublicHost
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"status":              "unbound",
			"deleted_domain":      deletedDom,
			"dns_records_deleted": deletedDNS,
			"message": i18n.Pick(lang,
				"Orca ADE domain, proxy/tunnel routes, and related DNS records removed.",
				"Domain Orca ADE beserta konfigurasi proxy/tunnel dan record DNS terkait berhasil dihapus.",
			),
		})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		s.scheduleCFDeferredRestart(pendingCFProfiles, pendingCFLegacy)

	default:
		writeMethodNotAllowed(w, r)
	}
}

func (s *Server) needsSudoForDomainCleanup(targets []string) bool {
	if len(targets) == 0 {
		return false
	}
	if s.siteMgr != nil {
		for _, target := range targets {
			if _, ok := s.siteMgr.GetSite(target); ok {
				return true
			}
		}
	}
	if s.cfMgr != nil {
		st := s.cfMgr.GetStatus()
		authByProfile := make(map[string]string, len(st.ProfileDetails))
		for _, p := range st.ProfileDetails {
			authByProfile[strings.ToLower(p.Name)] = p.AuthMode
		}
		for _, exp := range st.Exposures {
			for _, target := range targets {
				if strings.EqualFold(exp.LocalDomain, target) || strings.EqualFold(exp.PublicHost, target) {
					if authByProfile[strings.ToLower(exp.Profile)] != "token" {
						return true
					}
				}
			}
		}
	}
	return false
}

func (s *Server) executeBindOrcaDomain(ctx context.Context, cb func(string), domain, sslMode, email string, syncDNS, useForPairing bool) error {
	orcaPort := s.orcaPortNumber()
	cb(fmt.Sprintf("=== KONFIGURASI DOMAIN ORCA ADE (%s -> 127.0.0.1:%d) ===", domain, orcaPort))

	mode := "local"
	if s.pdnsMgr != nil {
		mode = s.pdnsMgr.GetMode()
	}
	useEdgeGateway := mode == "edge" && (sslMode == "edge" || sslMode == "letsencrypt")
	if useEdgeGateway {
		conf := s.pdnsMgr.LoadConfig()
		if !conf.Configured || conf.VPSNetbirdIP == "" {
			return fmt.Errorf("VPS Edge Gateway belum dikonfigurasi; tidak dapat menerbitkan SSL Edge untuk %s", domain)
		}
	}

	if syncDNS && !useEdgeGateway && s.pdnsMgr != nil && mode == "vps" {
		conf := s.pdnsMgr.LoadConfig()
		if conf.VPSPublicIP != "" && (conf.Configured || conf.HasLocalPDNS) {
			if zone, zErr := s.pdnsMgr.FindMatchingZone(domain); zErr == nil && zone != "" {
				cb(fmt.Sprintf("[1/4] Menyelaraskan DNS A Record %s -> %s (zona %s)...", domain, conf.VPSPublicIP, strings.TrimSuffix(zone, ".")))
				if addErr := s.pdnsMgr.AddRecord(zone, domain, "A", conf.VPSPublicIP, 300); addErr != nil {
					cb(fmt.Sprintf("[WARN] Sinkronisasi PowerDNS gagal (%v); pastikan DNS domain sudah mengarah ke IP VPS.", addErr))
				} else {
					cb("✓ Record DNS A tersimpan di PowerDNS.")
				}
			}
		}
	}

	if s.siteMgr == nil {
		return fmt.Errorf("manajer situs/Nginx tidak tersedia")
	}

	isPublic := site.ValidateLetsEncryptDomain(domain) == nil
	skipHosts := useEdgeGateway || (mode == "vps" && isPublic)
	_, existedBefore := s.siteMgr.GetSite(domain)

	cb(fmt.Sprintf("[2/4] Membuat konfigurasi Nginx reverse proxy %s -> http://127.0.0.1:%d...", domain, orcaPort))
	if err := s.siteMgr.CreateSite(site.CreateOptions{
		Domain:     domain,
		Framework:  "proxy",
		ProxyPort:  orcaPort,
		SSLEnabled: sslMode == "local",
		SkipHosts:  skipHosts,
	}); err != nil {
		return fmt.Errorf("gagal menyiapkan proxy Nginx Orca ADE: %w", err)
	}
	cb("✓ Virtual Host proxy Nginx aktif.")

	sslEnabled := false
	switch {
	case useEdgeGateway:
		cb(fmt.Sprintf("[3/4] Mengekspos %s lewat VPS Edge Gateway & menerbitkan SSL Let's Encrypt...", domain))
		if err := s.pdnsMgr.ExposeSite(domain, domain, true); err != nil {
			if !existedBefore {
				_, _, _, _ = s.cleanupDomainResources(domain, true, false)
			}
			return fmt.Errorf("expose & SSL Edge Gateway gagal: %w", err)
		}
		sslEnabled = true
		cb("✓ Tunnel VPS Edge & sertifikat HTTPS Let's Encrypt aktif.")
	case sslMode == "letsencrypt":
		cb(fmt.Sprintf("[3/4] Menerbitkan sertifikat SSL Let's Encrypt untuk %s...", domain))
		if err := s.siteMgr.EnableLetsEncrypt(ctx, cb, domain, email); err != nil {
			if !existedBefore {
				_, _, _, _ = s.cleanupDomainResources(domain, true, false)
			}
			return fmt.Errorf("penerbitan SSL Let's Encrypt gagal: %w", err)
		}
		sslEnabled = true
	case sslMode == "local":
		sslEnabled = true
		cb("[3/4] Sertifikat SSL lokal diterapkan pada proxy Nginx.")
	default:
		cb("[3/4] Mode tanpa SSL dipilih.")
	}

	cb("[4/4] Menyimpan domain Orca ADE & pengaturan pairing...")
	if err := s.saveOrcaDomainConfig(domain, sslEnabled, sslMode, ""); err != nil {
		return fmt.Errorf("gagal menyimpan domain Orca ADE: %w", err)
	}
	s.applyOrcaPairingModeOnDomainBind(useForPairing)

	scheme := "http"
	wsScheme := "ws"
	if sslEnabled {
		scheme = "https"
		wsScheme = "wss"
	}
	cb(fmt.Sprintf("✓ Domain Orca ADE aktif: %s://%s (WebSocket: %s://%s)", scheme, domain, wsScheme, domain))
	return nil
}
