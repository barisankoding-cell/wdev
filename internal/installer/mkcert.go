package installer

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
)

const mkcertVersion = "1.4.4"

var (
	mkcertBinaryPath = "/usr/local/bin/mkcert"
	mkcertCertsDir   = "/etc/ssl/local-certs"
	mkcertCARootDir  = "/etc/ssl/local-certs/ca"
	mkcertSysNSSDir  = "/etc/pki/nssdb"
)

type desktopUser struct {
	Username string
	HomeDir  string
}

type nssDBTarget struct {
	DBDir     string
	Prefix    string // "sql:" atau "dbm:"
	NeedsInit bool
	Label     string
}

var (
	mkcertLookPathFn        = exec.LookPath
	mkcertStatFn            = os.Stat
	mkcertReadFileFn        = os.ReadFile
	mkcertGlobFn            = filepath.Glob
	mkcertReadDirFn         = os.ReadDir
	mkcertUserLookupFn      = user.Lookup
	mkcertCurrentUserFn     = user.Current
	mkcertGeteuidFn         = os.Geteuid
	mkcertDownloadFn          = downloadFile
	mkcertResolveUsersFn      = discoverDesktopUsers
	mkcertVerifySystemTrustFn = verifyCertInSystemBundle
	mkcertVerifyVersionFn     = verifyMkcertBinaryVersion
	mkcertRunQuietCmdFn       = runQuietCommand
	mkcertRunCmdFn            = defaultMkcertRunCmd
	mkcertSyncProfileFn       = func(inst *Installer, ctx context.Context, cb LogCallback) { inst.ensureWdevProfileEnv(ctx, cb) }
	mkcertRemoveDistroPkgFn   = func(inst *Installer, ctx context.Context, cb LogCallback, pkgs ...string) {
		inst.removeDistroPackagesIfInstalled(ctx, cb, pkgs...)
	}
	mkcertHasChromiumFn     = hasChromiumFamilyBrowser
	mkcertNSSRetryWait        = 500 * time.Millisecond
	mkcertDownloadRetryWait   = time.Second
)

func defaultMkcertRunCmd(inst *Installer, ctx context.Context, cb LogCallback, extraEnv [][2]string, name string, args ...string) error {
	return inst.runCmdExec(ctx, cb, "", extraEnv, name, args...)
}

func verifyMkcertBinaryVersion(ctx context.Context, binPath, expectedVer string) bool {
	out, err := exec.CommandContext(ctx, binPath, "-version").CombinedOutput()
	return err == nil && strings.Contains(string(out), expectedVer)
}

func runQuietCommand(ctx context.Context, extraEnv [][2]string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(extraEnv) > 0 {
		cmd.Env = withEnvOverrides(os.Environ(), extraEnv)
	}
	return cmd.Run()
}

// InstallMkcert memasang biner resmi mkcert, dependensi certutil/ca-certificates,
// trust store sistem, dan trust CA lokal di seluruh database NSS browser user.
func (inst *Installer) InstallMkcert(ctx context.Context, cb LogCallback) error {
	if cb == nil {
		cb = func(string) {}
	}
	cb("--- [13] Memasang Local SSL (mkcert) ---")
	inst.GuardToolchainColumns(ctx, cb, "mkcert")

	if err := inst.ensureMkcertBinary(ctx, cb); err != nil {
		return err
	}
	mkcertRemoveDistroPkgFn(inst, ctx, cb, "mkcert")

	if err := inst.EnsureMkcertTrust(ctx, cb); err != nil {
		return err
	}

	mkcertSyncProfileFn(inst, ctx, cb)
	cb("✓ mkcert berhasil dipasang dan root CA lokal diinisialisasi.")
	return nil
}

// EnsureMkcertTrust memastikan certutil + ca-certificates terpasang, root CA lokal
// aktif di system trust store, dan CA terdaftar di browser NSS (Chrome/Firefox).
func (inst *Installer) EnsureMkcertTrust(ctx context.Context, cb LogCallback) error {
	if cb == nil {
		cb = func(string) {}
	}
	if err := inst.ensureMkcertDependencies(ctx, cb); err != nil {
		return err
	}
	caCert, err := inst.ensureMkcertCAAndSystemTrust(ctx, cb)
	if err != nil {
		return err
	}
	return inst.syncMkcertBrowserNSS(ctx, cb, caCert)
}

func (inst *Installer) ensureMkcertBinary(ctx context.Context, cb LogCallback) error {
	dst := mkcertBinaryPath
	if mkcertVerifyVersionFn(ctx, dst, mkcertVersion) {
		cb(fmt.Sprintf("mkcert v%s sudah terpasang di %s, melewati unduhan.", mkcertVersion, dst))
		return nil
	}

	arch := runtime.GOARCH
	url := fmt.Sprintf("https://github.com/FiloSottile/mkcert/releases/download/v%s/mkcert-v%s-linux-%s", mkcertVersion, mkcertVersion, arch)
	tmpDir, err := os.MkdirTemp("", "wdev-mkcert-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	tmpFile := filepath.Join(tmpDir, "mkcert.tmp")

	cb(fmt.Sprintf("Mengunduh mkcert v%s (%s)...", mkcertVersion, arch))
	if err := mkcertDownloadFn(url, tmpFile); err != nil {
		cb(fmt.Sprintf("[WARN] Unduhan mkcert gagal (%v), mencoba ulang...", err))
		time.Sleep(mkcertDownloadRetryWait)
		if retryErr := mkcertDownloadFn(url, tmpFile); retryErr != nil {
			return fmt.Errorf("gagal mengunduh mkcert v%s: %w", mkcertVersion, retryErr)
		}
	}

	fi, err := os.Stat(tmpFile)
	if err != nil || fi.Size() == 0 {
		return fmt.Errorf("berkas unduhan mkcert kosong atau tidak valid")
	}

	if err := mkcertRunCmdFn(inst, ctx, cb, nil, "rm", "-f", dst); err != nil {
		return fmt.Errorf("gagal membersihkan biner mkcert lama di %s: %w", dst, err)
	}
	if err := mkcertRunCmdFn(inst, ctx, cb, nil, "cp", tmpFile, dst); err != nil {
		return fmt.Errorf("gagal menyalin biner mkcert ke %s: %w", dst, err)
	}
	if err := mkcertRunCmdFn(inst, ctx, cb, nil, "chmod", "+x", dst); err != nil {
		return fmt.Errorf("gagal memberi izin eksekusi pada %s: %w", dst, err)
	}

	if !mkcertVerifyVersionFn(ctx, dst, mkcertVersion) {
		return fmt.Errorf("verifikasi %s -version gagal setelah instalasi", dst)
	}
	return nil
}

func findMkcertSystemBin(names ...string) string {
	extraDirs := []string{"/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	for _, name := range names {
		if p, err := mkcertLookPathFn(name); err == nil && p != "" {
			return p
		}
		for _, dir := range extraDirs {
			cand := filepath.Join(dir, name)
			if fi, err := mkcertStatFn(cand); err == nil && !fi.IsDir() {
				return cand
			}
		}
	}
	return ""
}

func (inst *Installer) hasSystemCATrustTool() bool {
	switch {
	case inst.isDebian, inst.pkgMgr == "zypper":
		return findMkcertSystemBin("update-ca-certificates") != ""
	case inst.pkgMgr == "dnf", inst.pkgMgr == "yum":
		return findMkcertSystemBin("update-ca-trust") != ""
	case inst.pkgMgr == "pacman":
		return findMkcertSystemBin("trust", "update-ca-trust") != ""
	default:
		return findMkcertSystemBin("update-ca-certificates", "update-ca-trust", "trust") != ""
	}
}

func (inst *Installer) mkcertRequiredDistroPackages(missingCertutil, missingCATool bool) []string {
	var pkgs []string
	switch {
	case inst.isDebian:
		if missingCATool {
			pkgs = append(pkgs, "ca-certificates")
		}
		if missingCertutil {
			pkgs = append(pkgs, "libnss3-tools")
		}
	case inst.pkgMgr == "dnf", inst.pkgMgr == "yum":
		if missingCATool {
			pkgs = append(pkgs, "ca-certificates")
		}
		if missingCertutil {
			pkgs = append(pkgs, "nss-tools")
		}
	case inst.pkgMgr == "pacman":
		if missingCATool {
			pkgs = append(pkgs, "ca-certificates")
		}
		if missingCertutil {
			pkgs = append(pkgs, "nss")
		}
	case inst.pkgMgr == "zypper":
		if missingCATool {
			pkgs = append(pkgs, "ca-certificates")
		}
		if missingCertutil {
			pkgs = append(pkgs, "mozilla-nss-tools")
		}
	}
	return pkgs
}

func (inst *Installer) ensureMkcertDependencies(ctx context.Context, cb LogCallback) error {
	missingCertutil := findMkcertSystemBin("certutil") == ""
	missingCATool := !inst.hasSystemCATrustTool()
	if !missingCertutil && !missingCATool {
		return nil
	}

	pkgs := inst.mkcertRequiredDistroPackages(missingCertutil, missingCATool)
	if len(pkgs) == 0 {
		return fmt.Errorf("dependensi certutil/ca-certificates belum terpasang dan package manager '%s' belum didukung otomatis", inst.pkgMgr)
	}

	cb(fmt.Sprintf("Memasang dependensi kepercayaan SSL & browser (%s)...", strings.Join(pkgs, ", ")))
	if err := inst.installDistroPkgsWithRepair(ctx, cb, pkgs...); err != nil {
		return fmt.Errorf("gagal memasang dependensi mkcert (%s): %w", strings.Join(pkgs, ", "), err)
	}

	if findMkcertSystemBin("certutil") == "" {
		return fmt.Errorf("certutil masih tidak ditemukan setelah memasang %s", strings.Join(pkgs, ", "))
	}
	if !inst.hasSystemCATrustTool() {
		return fmt.Errorf("utilitas system CA trust masih belum tersedia setelah memasang %s", strings.Join(pkgs, ", "))
	}
	cb("✓ certutil & utilitas CA trust sistem siap.")
	return nil
}

func (inst *Installer) installDistroPkgsWithRepair(ctx context.Context, cb LogCallback, pkgs ...string) error {
	switch {
	case inst.isDebian:
		args := append([]string{"install", "-y", "--no-install-recommends"}, pkgs...)
		if err := mkcertRunCmdFn(inst, ctx, cb, nil, "apt-get", args...); err == nil {
			return nil
		}
		cb("[WARN] Instalasi apt gagal, mencoba pemulihan otomatis (dpkg/apt update)...")
		_ = mkcertRunCmdFn(inst, ctx, cb, nil, "dpkg", "--configure", "-a")
		_ = mkcertRunCmdFn(inst, ctx, cb, nil, "apt-get", "install", "-f", "-y")
		if err := mkcertRunCmdFn(inst, ctx, cb, nil, "apt-get", "update", "-y"); err != nil {
			return err
		}
		return mkcertRunCmdFn(inst, ctx, cb, nil, "apt-get", args...)

	case inst.pkgMgr == "dnf", inst.pkgMgr == "yum":
		args := append([]string{"install", "-y"}, pkgs...)
		if err := mkcertRunCmdFn(inst, ctx, cb, nil, inst.pkgMgr, args...); err == nil {
			return nil
		}
		cb(fmt.Sprintf("[WARN] Instalasi %s gagal, menyegarkan cache repositori lalu mencoba ulang...", inst.pkgMgr))
		_ = mkcertRunCmdFn(inst, ctx, cb, nil, inst.pkgMgr, "makecache")
		return mkcertRunCmdFn(inst, ctx, cb, nil, inst.pkgMgr, args...)

	case inst.pkgMgr == "pacman":
		args := append([]string{"-S", "--noconfirm", "--needed"}, pkgs...)
		if err := mkcertRunCmdFn(inst, ctx, cb, nil, "pacman", args...); err == nil {
			return nil
		}
		cb("[WARN] Instalasi pacman gagal, menyinkronkan database paket lalu mencoba ulang...")
		syncArgs := append([]string{"-Sy", "--noconfirm", "--needed"}, pkgs...)
		return mkcertRunCmdFn(inst, ctx, cb, nil, "pacman", syncArgs...)

	case inst.pkgMgr == "zypper":
		args := append([]string{"install", "-y"}, pkgs...)
		if err := mkcertRunCmdFn(inst, ctx, cb, nil, "zypper", args...); err == nil {
			return nil
		}
		cb("[WARN] Instalasi zypper gagal, menyegarkan repositori lalu mencoba ulang...")
		_ = mkcertRunCmdFn(inst, ctx, cb, nil, "zypper", "--gpg-auto-import-keys", "refresh")
		return mkcertRunCmdFn(inst, ctx, cb, nil, "zypper", args...)

	default:
		return fmt.Errorf("package manager '%s' belum didukung", inst.pkgMgr)
	}
}

func parseRootCACertFile(certPath string) (*x509.Certificate, error) {
	data, err := mkcertReadFileFn(certPath)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("berkas %s bukan sertifikat PEM yang valid", certPath)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	return cert, nil
}

func isValidCAPrivateKeyFile(keyPath string) bool {
	data, err := mkcertReadFileFn(keyPath)
	if err != nil {
		// Ketika audit/installer berjalan sebagai non-root, rootCA-key.pem (0400 root:root)
		// tidak bisa dibaca langsung; pastikan berkas tetap ada dan tidak kosong.
		if os.IsPermission(err) {
			if fi, statErr := mkcertStatFn(keyPath); statErr == nil {
				return !fi.IsDir() && fi.Size() > 0
			}
		}
		return false
	}
	block, _ := pem.Decode(data)
	return block != nil && strings.Contains(block.Type, "PRIVATE KEY") && len(block.Bytes) > 0
}

func mkcertCAPairValid(certPath, keyPath string) (*x509.Certificate, bool) {
	_, certErr := mkcertStatFn(certPath)
	_, keyErr := mkcertStatFn(keyPath)
	if certErr != nil || keyErr != nil {
		return nil, false
	}
	cert, err := parseRootCACertFile(certPath)
	if err != nil {
		return nil, false
	}
	if !isValidCAPrivateKeyFile(keyPath) {
		return nil, false
	}
	return cert, true
}

func mkcertCAUniqueName(cert *x509.Certificate) string {
	if cert == nil || cert.SerialNumber == nil {
		return "mkcert development CA"
	}
	return "mkcert development CA " + cert.SerialNumber.String()
}

var linuxSystemCertBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ca-certificates/extracted/tls-ca-bundle.pem",
	"/etc/ssl/ca-bundle.pem",
	"/etc/ssl/cert.pem",
}

func loadFreshSystemCertPool() *x509.CertPool {
	pool := x509.NewCertPool()
	loaded := false
	for _, bundlePath := range linuxSystemCertBundles {
		data, err := mkcertReadFileFn(bundlePath)
		if err != nil || len(data) == 0 {
			continue
		}
		if pool.AppendCertsFromPEM(data) {
			loaded = true
		}
	}
	if loaded {
		return pool
	}
	if sysPool, err := x509.SystemCertPool(); err == nil && sysPool != nil {
		return sysPool
	}
	return nil
}

func verifyCertInSystemBundle(cert *x509.Certificate) bool {
	if cert == nil {
		return false
	}
	pool := loadFreshSystemCertPool()
	if pool == nil {
		return false
	}
	_, err := cert.Verify(x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	return err == nil
}

func (inst *Installer) refreshSystemCATrust(ctx context.Context, cb LogCallback) error {
	switch {
	case inst.isDebian:
		return mkcertRunCmdFn(inst, ctx, cb, nil, "update-ca-certificates", "--fresh")
	case inst.pkgMgr == "zypper":
		return mkcertRunCmdFn(inst, ctx, cb, nil, "update-ca-certificates")
	case inst.pkgMgr == "dnf", inst.pkgMgr == "yum":
		return mkcertRunCmdFn(inst, ctx, cb, nil, "update-ca-trust", "extract")
	case inst.pkgMgr == "pacman":
		if findMkcertSystemBin("trust") != "" {
			return mkcertRunCmdFn(inst, ctx, cb, nil, "trust", "extract-compat")
		}
		if findMkcertSystemBin("update-ca-trust") != "" {
			return mkcertRunCmdFn(inst, ctx, cb, nil, "update-ca-trust", "extract")
		}
	}
	return nil
}

func (inst *Installer) runMkcertSystemInstall(ctx context.Context, cb LogCallback) ([]string, error) {
	var lines []string
	collect := func(line string) {
		lines = append(lines, line)
		if cb != nil {
			cb(line)
		}
	}
	err := mkcertRunCmdFn(inst, ctx, collect, [][2]string{{"TRUST_STORES", "system,java"}}, mkcertBinaryPath, "-install")
	return lines, err
}

func linesHaveMkcertError(lines []string) bool {
	for _, l := range lines {
		lower := strings.ToLower(strings.TrimSpace(l))
		if strings.HasPrefix(lower, "error:") || strings.Contains(lower, "failed to ") {
			return true
		}
	}
	return false
}

func (inst *Installer) ensureMkcertCAAndSystemTrust(ctx context.Context, cb LogCallback) (*x509.Certificate, error) {
	if err := mkcertRunCmdFn(inst, ctx, cb, nil, "mkdir", "-p", mkcertCARootDir); err != nil {
		return nil, fmt.Errorf("gagal membuat direktori CA %s: %w", mkcertCARootDir, err)
	}
	if err := mkcertRunCmdFn(inst, ctx, cb, nil, "chmod", "755", mkcertCertsDir, mkcertCARootDir); err != nil {
		return nil, fmt.Errorf("gagal mengatur izin direktori CA %s: %w", mkcertCARootDir, err)
	}

	certPath := filepath.Join(mkcertCARootDir, "rootCA.pem")
	keyPath := filepath.Join(mkcertCARootDir, "rootCA-key.pem")
	_, hasCert := mkcertStatFn(certPath)
	_, hasKey := mkcertStatFn(keyPath)
	if (hasCert == nil || hasKey == nil) && func() bool { _, ok := mkcertCAPairValid(certPath, keyPath); return !ok }() {
		cb("[WARN] Berkas Root CA lokal tidak lengkap/rusak, membersihkan agar dibuat ulang otomatis...")
		if err := mkcertRunCmdFn(inst, ctx, cb, nil, "rm", "-f", certPath, keyPath); err != nil {
			return nil, fmt.Errorf("gagal membersihkan CA rusak: %w", err)
		}
	}

	lines, installErr := inst.runMkcertSystemInstall(ctx, cb)
	caCert, validCA := mkcertCAPairValid(certPath, keyPath)
	if installErr != nil || linesHaveMkcertError(lines) || !validCA {
		cb("[WARN] Pemasangan Root CA sistem belum sempurna, mencoba pemulihan otomatis...")
		if !validCA {
			_ = mkcertRunCmdFn(inst, ctx, cb, nil, "rm", "-f", certPath, keyPath)
		}
		_ = inst.refreshSystemCATrust(ctx, cb)
		lines, installErr = inst.runMkcertSystemInstall(ctx, cb)
		caCert, validCA = mkcertCAPairValid(certPath, keyPath)
		if installErr != nil || linesHaveMkcertError(lines) || !validCA {
			if installErr != nil {
				return nil, fmt.Errorf("mkcert -install gagal setelah pemulihan: %w", installErr)
			}
			return nil, fmt.Errorf("Root CA lokal di %s tetap tidak valid setelah pemulihan", mkcertCARootDir)
		}
	}

	if fi, err := mkcertStatFn(certPath); err == nil && (fi.Mode().Perm()&0o004) == 0 {
		if err := mkcertRunCmdFn(inst, ctx, cb, nil, "chmod", "644", certPath); err != nil {
			return nil, fmt.Errorf("gagal mengatur izin baca %s: %w", certPath, err)
		}
	}

	if !mkcertVerifySystemTrustFn(caCert) {
		cb("[WARN] Root CA belum terbaca di system trust pool, menyegarkan sertifikat sistem...")
		_ = inst.refreshSystemCATrust(ctx, cb)
		_, _ = inst.runMkcertSystemInstall(ctx, cb)
		if !mkcertVerifySystemTrustFn(caCert) {
			return nil, fmt.Errorf("Root CA %s belum dipercaya oleh system trust store setelah penyegaran", certPath)
		}
	}

	cb("✓ System trust store memercayai Root CA lokal mkcert.")
	return caCert, nil
}

func discoverDesktopUsers() []desktopUser {
	var users []desktopUser
	seen := map[string]bool{}
	add := func(username, home string) {
		username = strings.TrimSpace(username)
		home = filepath.Clean(strings.TrimSpace(home))
		if username == "" || username == "root" || home == "" || home == "/" {
			return
		}
		key := username + "|" + home
		if seen[key] {
			return
		}
		if fi, err := mkcertStatFn(home); err != nil || !fi.IsDir() {
			return
		}
		seen[key] = true
		users = append(users, desktopUser{Username: username, HomeDir: home})
	}

	primaryUser, primaryHome := ResolveOrcaUser()
	add(primaryUser, primaryHome)

	if entries, err := mkcertReadDirFn("/home"); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			u, err := mkcertUserLookupFn(entry.Name())
			if err != nil || u.Uid == "0" || u.HomeDir == "" {
				continue
			}
			add(u.Username, u.HomeDir)
		}
	}

	sort.SliceStable(users, func(i, j int) bool {
		if users[i].Username == primaryUser {
			return true
		}
		if users[j].Username == primaryUser {
			return false
		}
		return users[i].Username < users[j].Username
	})
	return users
}

func hasChromiumFamilyBrowser() bool {
	bins := []string{
		"google-chrome", "google-chrome-stable",
		"chromium", "chromium-browser",
		"brave-browser", "microsoft-edge", "microsoft-edge-stable",
	}
	if findMkcertSystemBin(bins...) != "" {
		return true
	}
	paths := []string{
		"/snap/bin/chromium",
		"/snap/bin/brave",
		"/var/lib/flatpak/app/com.google.Chrome",
		"/var/lib/flatpak/app/org.chromium.Chromium",
		"/var/lib/flatpak/app/com.brave.Browser",
		"/var/lib/flatpak/app/com.microsoft.Edge",
	}
	for _, p := range paths {
		if _, err := mkcertStatFn(p); err == nil {
			return true
		}
	}
	return false
}

func detectNSSDBPrefix(dbDir string) string {
	if _, err := mkcertStatFn(filepath.Join(dbDir, "cert9.db")); err == nil {
		return "sql:"
	}
	if _, err := mkcertStatFn(filepath.Join(dbDir, "cert8.db")); err == nil {
		return "dbm:"
	}
	return ""
}

func discoverUserNSSProfiles(homeDir string, chromiumInstalled bool) []nssDBTarget {
	if homeDir == "" {
		return nil
	}
	var targets []nssDBTarget
	seen := map[string]bool{}
	add := func(dbDir, prefix, label string, needsInit bool) {
		clean := filepath.Clean(dbDir)
		if seen[clean] {
			return
		}
		seen[clean] = true
		targets = append(targets, nssDBTarget{
			DBDir:     clean,
			Prefix:    prefix,
			NeedsInit: needsInit,
			Label:     label,
		})
	}

	userPKINSS := filepath.Join(homeDir, ".pki", "nssdb")
	if prefix := detectNSSDBPrefix(userPKINSS); prefix != "" {
		add(userPKINSS, prefix, "Chrome/Chromium", false)
	} else {
		_, pkiDirErr := mkcertStatFn(filepath.Join(homeDir, ".pki"))
		if chromiumInstalled || pkiDirErr == nil {
			add(userPKINSS, "sql:", "Chrome/Chromium", true)
		}
	}

	staticChromiumPaths := []struct {
		rel   string
		label string
	}{
		{filepath.Join("snap", "chromium", "current", ".pki", "nssdb"), "Chromium Snap"},
		{filepath.Join("snap", "brave", "current", ".pki", "nssdb"), "Brave Snap"},
		{filepath.Join(".var", "app", "com.google.Chrome", "config", "pki", "nssdb"), "Chrome Flatpak"},
		{filepath.Join(".var", "app", "org.chromium.Chromium", "config", "pki", "nssdb"), "Chromium Flatpak"},
		{filepath.Join(".var", "app", "com.brave.Browser", "config", "pki", "nssdb"), "Brave Flatpak"},
		{filepath.Join(".var", "app", "com.microsoft.Edge", "config", "pki", "nssdb"), "Edge Flatpak"},
	}
	for _, item := range staticChromiumPaths {
		dir := filepath.Join(homeDir, item.rel)
		if prefix := detectNSSDBPrefix(dir); prefix != "" {
			add(dir, prefix, item.label, false)
		}
	}

	firefoxGlobs := []struct {
		pattern string
		label   string
	}{
		{filepath.Join(homeDir, ".mozilla", "firefox", "*"), "Firefox"},
		{filepath.Join(homeDir, ".config", "mozilla", "firefox", "*"), "Firefox (XDG)"},
		{filepath.Join(homeDir, "snap", "firefox", "common", ".mozilla", "firefox", "*"), "Firefox Snap"},
		{filepath.Join(homeDir, "snap", "firefox", "common", ".config", "mozilla", "firefox", "*"), "Firefox Snap (XDG)"},
		{filepath.Join(homeDir, ".var", "app", "org.mozilla.firefox", ".mozilla", "firefox", "*"), "Firefox Flatpak"},
		{filepath.Join(homeDir, ".var", "app", "org.mozilla.firefox", "config", "mozilla", "firefox", "*"), "Firefox Flatpak (XDG)"},
		{filepath.Join(homeDir, ".var", "app", "org.mozilla.firefox", ".config", "mozilla", "firefox", "*"), "Firefox Flatpak (.config)"},
	}
	for _, g := range firefoxGlobs {
		matches, err := mkcertGlobFn(g.pattern)
		if err != nil {
			continue
		}
		sort.Strings(matches)
		for _, m := range matches {
			fi, err := mkcertStatFn(m)
			if err != nil || !fi.IsDir() {
				continue
			}
			if prefix := detectNSSDBPrefix(m); prefix != "" {
				add(m, prefix, g.label, false)
			}
		}
	}

	return targets
}

func isRunningAsTargetUser(targetUser string) bool {
	if mkcertGeteuidFn() == 0 {
		return targetUser == "" || targetUser == "root"
	}
	cur, err := mkcertCurrentUserFn()
	return err == nil && cur.Username == targetUser
}

func (inst *Installer) runCertutilProbe(ctx context.Context, targetUser, userHome, certutilBin string, args ...string) error {
	var extraEnv [][2]string
	if userHome != "" {
		extraEnv = append(extraEnv, [2]string{"HOME", userHome})
	}
	if isRunningAsTargetUser(targetUser) {
		return mkcertRunQuietCmdFn(ctx, extraEnv, certutilBin, args...)
	}
	if mkcertGeteuidFn() != 0 {
		return fmt.Errorf("tidak dapat memeriksa database NSS milik %s tanpa hak root", targetUser)
	}
	runArgs := []string{"-u", targetUser, "--"}
	if userHome != "" {
		runArgs = append(runArgs, "env", "HOME="+userHome)
	}
	runArgs = append(runArgs, certutilBin)
	runArgs = append(runArgs, args...)
	return mkcertRunQuietCmdFn(ctx, nil, "runuser", runArgs...)
}

func (inst *Installer) runAsNSSUser(ctx context.Context, cb LogCallback, targetUser, userHome, bin string, args ...string) error {
	if targetUser == "" || targetUser == "root" || isRunningAsTargetUser(targetUser) {
		if targetUser != "" && targetUser != "root" && mkcertGeteuidFn() != 0 {
			var extraEnv [][2]string
			if userHome != "" {
				extraEnv = append(extraEnv, [2]string{"HOME", userHome})
			}
			return mkcertRunCmdFn(inst, ctx, cb, extraEnv, bin, args...)
		}
		return mkcertRunCmdFn(inst, ctx, cb, nil, bin, args...)
	}

	runArgs := []string{"-u", targetUser, "--"}
	if userHome != "" {
		runArgs = append(runArgs, "env", "HOME="+userHome)
	}
	runArgs = append(runArgs, bin)
	runArgs = append(runArgs, args...)
	return mkcertRunCmdFn(inst, ctx, cb, nil, "runuser", runArgs...)
}

func nssDirHasRootOwnership(dir string) bool {
	candidates := []string{
		dir,
		filepath.Join(dir, "cert9.db"),
		filepath.Join(dir, "key4.db"),
		filepath.Join(dir, "cert8.db"),
		filepath.Join(dir, "key3.db"),
		filepath.Join(dir, "pkcs11.txt"),
	}
	for _, p := range candidates {
		fi, err := mkcertStatFn(p)
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid == 0 {
			return true
		}
	}
	return false
}

func (inst *Installer) ensureNSSDirOwnedByUser(ctx context.Context, cb LogCallback, targetUser, dbDir string) {
	if targetUser == "" || targetUser == "root" || mkcertGeteuidFn() != 0 {
		return
	}
	if !nssDirHasRootOwnership(dbDir) {
		return
	}
	cb(fmt.Sprintf("[WARN] Menormalkan kepemilikan %s ke user %s...", dbDir, targetUser))
	_ = mkcertRunCmdFn(inst, ctx, cb, nil, "chown", "-R", targetUser+":", dbDir)
}

func (inst *Installer) syncSingleNSSDB(ctx context.Context, cb LogCallback, certutilBin, targetUser, userHome, caName, certPath string, target nssDBTarget) error {
	if target.NeedsInit {
		cb(fmt.Sprintf("Menyiapkan database NSS %s untuk user %s (%s)...", target.Label, targetUser, target.DBDir))
		if err := inst.runAsNSSUser(ctx, cb, targetUser, userHome, "mkdir", "-p", target.DBDir); err != nil {
			return fmt.Errorf("gagal membuat direktori NSS %s: %w", target.DBDir, err)
		}
		if err := inst.runAsNSSUser(ctx, cb, targetUser, userHome, certutilBin, "-N", "--empty-password", "-d", target.Prefix+target.DBDir); err != nil {
			return fmt.Errorf("gagal menginisialisasi database NSS %s: %w", target.DBDir, err)
		}
	} else {
		inst.ensureNSSDirOwnedByUser(ctx, cb, targetUser, target.DBDir)
	}

	dbArg := target.Prefix + target.DBDir
	if err := inst.runCertutilProbe(ctx, targetUser, userHome, certutilBin, "-L", "-d", dbArg, "-n", caName); err == nil {
		cb(fmt.Sprintf("✓ Trust CA sudah terdaftar di %s (%s)", target.Label, target.DBDir))
		return nil
	}

	addArgs := []string{"-A", "-d", dbArg, "-t", "C,,", "-n", caName, "-i", certPath}
	if err := inst.runAsNSSUser(ctx, cb, targetUser, userHome, certutilBin, addArgs...); err != nil {
		cb(fmt.Sprintf("[WARN] Pemasangan CA ke %s (%s) gagal (%v), mencoba ulang...", target.Label, target.DBDir, err))
		inst.ensureNSSDirOwnedByUser(ctx, cb, targetUser, target.DBDir)
		time.Sleep(mkcertNSSRetryWait)
		if retryErr := inst.runAsNSSUser(ctx, cb, targetUser, userHome, certutilBin, addArgs...); retryErr != nil {
			return retryErr
		}
	}

	if err := inst.runCertutilProbe(ctx, targetUser, userHome, certutilBin, "-L", "-d", dbArg, "-n", caName); err != nil {
		return fmt.Errorf("verifikasi certutil -L gagal setelah pemasangan: %w", err)
	}
	cb(fmt.Sprintf("✓ CA lokal berhasil dipasang ke %s (%s)", target.Label, target.DBDir))
	return nil
}

func (inst *Installer) syncMkcertBrowserNSS(ctx context.Context, cb LogCallback, caCert *x509.Certificate) error {
	certutilBin := findMkcertSystemBin("certutil")
	if certutilBin == "" {
		return fmt.Errorf("certutil tidak ditemukan di sistem")
	}

	certPath := filepath.Join(mkcertCARootDir, "rootCA.pem")
	caName := mkcertCAUniqueName(caCert)
	chromiumInstalled := mkcertHasChromiumFn()

	users := mkcertResolveUsersFn()
	syncedTargets := 0
	var errs []string

	for _, u := range users {
		targets := discoverUserNSSProfiles(u.HomeDir, chromiumInstalled)
		for _, target := range targets {
			syncedTargets++
			if err := inst.syncSingleNSSDB(ctx, cb, certutilBin, u.Username, u.HomeDir, caName, certPath, target); err != nil {
				errs = append(errs, fmt.Sprintf("%s [%s @ %s]: %v", target.Label, u.Username, target.DBDir, err))
			}
		}
	}

	if prefix := detectNSSDBPrefix(mkcertSysNSSDir); prefix != "" {
		syncedTargets++
		sysTarget := nssDBTarget{DBDir: mkcertSysNSSDir, Prefix: prefix, Label: "System NSS"}
		if err := inst.syncSingleNSSDB(ctx, cb, certutilBin, "root", "", caName, certPath, sysTarget); err != nil {
			errs = append(errs, fmt.Sprintf("%s [%s]: %v", sysTarget.Label, sysTarget.DBDir, err))
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("gagal memasang CA lokal ke sebagian database NSS browser (bila browser sedang terbuka, tutup sementara lalu jalankan ulang): %s", strings.Join(errs, "; "))
	}
	if syncedTargets == 0 {
		cb(" [i] Tidak ada profil database NSS browser yang ditemukan saat ini (system trust store sudah aktif).")
	}
	return nil
}

// auditMkcertSetup memeriksa kelengkapan certutil, Root CA, system trust store,
// dan trust browser NSS saat /usr/local/bin/mkcert sudah terpasang.
func (inst *Installer) auditMkcertSetup(ctx context.Context) []Finding {
	if _, err := mkcertStatFn(mkcertBinaryPath); err != nil {
		return nil
	}

	var findings []Finding
	certutilBin := findMkcertSystemBin("certutil")
	if certutilBin == "" {
		findings = append(findings, Finding{
			Severity: SeverityWarning,
			Kind:     "mkcert-certutil",
			Tool:     "mkcert",
			Detail:   "certutil belum terpasang (butuh libnss3-tools/nss-tools/nss) sehingga CA lokal tidak bisa dipasang otomatis ke Firefox/Chrome",
			Fixable:  true,
		})
	}

	certPath := filepath.Join(mkcertCARootDir, "rootCA.pem")
	keyPath := filepath.Join(mkcertCARootDir, "rootCA-key.pem")
	caCert, validCA := mkcertCAPairValid(certPath, keyPath)
	if !validCA {
		findings = append(findings, Finding{
			Severity: SeverityWarning,
			Kind:     "mkcert-trust",
			Tool:     "mkcert",
			Detail:   fmt.Sprintf("Root CA lokal di %s belum diinisialisasi atau tidak valid", mkcertCARootDir),
			Fixable:  true,
		})
		return findings
	}

	if !mkcertVerifySystemTrustFn(caCert) {
		findings = append(findings, Finding{
			Severity: SeverityWarning,
			Kind:     "mkcert-trust",
			Tool:     "mkcert",
			Detail:   "Root CA lokal mkcert belum terdaftar di system trust store",
			Fixable:  true,
		})
	}

	if certutilBin == "" {
		return findings
	}

	caName := mkcertCAUniqueName(caCert)
	chromiumInstalled := mkcertHasChromiumFn()
	var missingNSS []string
	for _, u := range mkcertResolveUsersFn() {
		canProbe := mkcertGeteuidFn() == 0 || isRunningAsTargetUser(u.Username)
		if !canProbe {
			continue
		}
		for _, target := range discoverUserNSSProfiles(u.HomeDir, chromiumInstalled) {
			if target.NeedsInit {
				missingNSS = append(missingNSS, fmt.Sprintf("%s (%s belum diinisialisasi)", target.Label, target.DBDir))
				continue
			}
			if err := inst.runCertutilProbe(ctx, u.Username, u.HomeDir, certutilBin, "-L", "-d", target.Prefix+target.DBDir, "-n", caName); err != nil {
				missingNSS = append(missingNSS, fmt.Sprintf("%s (%s)", target.Label, target.DBDir))
			}
		}
	}
	if prefix := detectNSSDBPrefix(mkcertSysNSSDir); prefix != "" && mkcertGeteuidFn() == 0 {
		if err := inst.runCertutilProbe(ctx, "root", "", certutilBin, "-L", "-d", prefix+mkcertSysNSSDir, "-n", caName); err != nil {
			missingNSS = append(missingNSS, fmt.Sprintf("System NSS (%s)", mkcertSysNSSDir))
		}
	}

	if len(missingNSS) > 0 {
		findings = append(findings, Finding{
			Severity: SeverityWarning,
			Kind:     "mkcert-trust",
			Tool:     "mkcert",
			Detail:   "CA lokal mkcert belum terdaftar di NSS browser: " + strings.Join(missingNSS, ", "),
			Fixable:  true,
		})
	}
	return findings
}

func (inst *Installer) selfCheckMkcert(ctx context.Context, cb LogCallback) {
	if _, err := mkcertStatFn(mkcertBinaryPath); err != nil {
		return
	}
	cb("\nKepercayaan SSL Lokal (mkcert):")
	if bin := findMkcertSystemBin("certutil"); bin != "" {
		cb("  [OK] certutil       : " + bin)
	} else {
		cb("  [!]  certutil       : Belum terpasang (browser Firefox/Chrome tidak otomatis percaya CA lokal)")
	}
	findings := inst.auditMkcertSetup(ctx)
	if len(findings) == 0 {
		cb("  [OK] CA & Browser   : Root CA lokal aktif di system trust store dan profil NSS browser.")
		return
	}
	for _, f := range findings {
		if f.Kind == "mkcert-trust" {
			cb("  [!]  " + f.Detail)
		}
	}
	cb("  💡 Jalankan: wdev install mkcert (atau wdev install audit-fix)")
}
