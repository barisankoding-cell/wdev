package installer

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func generateTestRootCAFiles(t *testing.T, certPath, keyPath string) *x509.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{Organization: []string{"mkcert development CA"}, CommonName: "mkcert test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}

	if err := os.MkdirAll(filepath.Dir(certPath), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		t.Fatalf("WriteFile cert: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("WriteFile key: %v", err)
	}
	return cert
}

func saveAndRestoreMkcertHooks(t *testing.T) {
	t.Helper()
	origBin := mkcertBinaryPath
	origCerts := mkcertCertsDir
	origCARoot := mkcertCARootDir
	origSysNSS := mkcertSysNSSDir
	origLookPath := mkcertLookPathFn
	origStat := mkcertStatFn
	origReadFile := mkcertReadFileFn
	origGlob := mkcertGlobFn
	origReadDir := mkcertReadDirFn
	origLookup := mkcertUserLookupFn
	origCurUser := mkcertCurrentUserFn
	origEuid := mkcertGeteuidFn
	origDownload := mkcertDownloadFn
	origResolveUsers := mkcertResolveUsersFn
	origVerifyTrust := mkcertVerifySystemTrustFn
	origVerifyVer := mkcertVerifyVersionFn
	origRunQuiet := mkcertRunQuietCmdFn
	origRunCmd := mkcertRunCmdFn
	origSyncProfile := mkcertSyncProfileFn
	origRemovePkg := mkcertRemoveDistroPkgFn
	origHasChromium := mkcertHasChromiumFn
	origNSSWait := mkcertNSSRetryWait
	origDlWait := mkcertDownloadRetryWait

	mkcertNSSRetryWait = time.Millisecond
	mkcertDownloadRetryWait = time.Millisecond

	t.Cleanup(func() {
		mkcertBinaryPath = origBin
		mkcertCertsDir = origCerts
		mkcertCARootDir = origCARoot
		mkcertSysNSSDir = origSysNSS
		mkcertLookPathFn = origLookPath
		mkcertStatFn = origStat
		mkcertReadFileFn = origReadFile
		mkcertGlobFn = origGlob
		mkcertReadDirFn = origReadDir
		mkcertUserLookupFn = origLookup
		mkcertCurrentUserFn = origCurUser
		mkcertGeteuidFn = origEuid
		mkcertDownloadFn = origDownload
		mkcertResolveUsersFn = origResolveUsers
		mkcertVerifySystemTrustFn = origVerifyTrust
		mkcertVerifyVersionFn = origVerifyVer
		mkcertRunQuietCmdFn = origRunQuiet
		mkcertRunCmdFn = origRunCmd
		mkcertSyncProfileFn = origSyncProfile
		mkcertRemoveDistroPkgFn = origRemovePkg
		mkcertHasChromiumFn = origHasChromium
		mkcertNSSRetryWait = origNSSWait
		mkcertDownloadRetryWait = origDlWait
	})
}

func TestMkcertNeedsSudoAndCommandSpecWithEnv(t *testing.T) {
	if os.Geteuid() != 0 {
		for _, tc := range []struct {
			name string
			args []string
			want bool
		}{
			{"update-ca-certificates", []string{"--fresh"}, true},
			{"update-ca-trust", []string{"extract"}, true},
			{"trust", []string{"extract-compat"}, true},
			{"trust", []string{"list"}, false},
			{"certutil", []string{"-A", "-d", "sql:/etc/pki/nssdb", "-t", "C,,"}, true},
			{"certutil", []string{"-A", "-d", "sql:/home/user/.pki/nssdb", "-t", "C,,"}, false},
		} {
			if got := needsSudo(tc.name, tc.args...); got != tc.want {
				t.Fatalf("needsSudo(%q, %v) = %v, want %v", tc.name, tc.args, got, tc.want)
			}
		}
	}

	effName, effArgs := sudoCommandSpecWithEnv("/usr/local/bin/mkcert", []string{"-install"}, [][2]string{{"TRUST_STORES", "system,java"}})
	want := []string{"TRUST_STORES=system,java", "CAROOT=/etc/ssl/local-certs/ca", "/usr/local/bin/mkcert", "-install"}
	if effName != "env" || !reflect.DeepEqual(effArgs, want) {
		t.Fatalf("sudoCommandSpecWithEnv = (%q, %v), want (\"env\", %v)", effName, effArgs, want)
	}
}

func TestDiscoverUserNSSProfilesIncludesPopOSXDGAndChromeInit(t *testing.T) {
	saveAndRestoreMkcertHooks(t)
	home := t.TempDir()

	// Pop!_OS 26.04 XDG Firefox profile + classic Firefox + non-DB folder
	xdgProfile := filepath.Join(home, ".config", "mozilla", "firefox", "abc.default-release")
	classicProfile := filepath.Join(home, ".mozilla", "firefox", "legacy.default")
	nonProfile := filepath.Join(home, ".config", "mozilla", "firefox", "Crash Reports")
	snapProfile := filepath.Join(home, "snap", "firefox", "common", ".mozilla", "firefox", "snap.default")
	for _, d := range []string{xdgProfile, classicProfile, nonProfile, snapProfile} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dbFile := range []string{
		filepath.Join(xdgProfile, "cert9.db"),
		filepath.Join(classicProfile, "cert8.db"),
		filepath.Join(snapProfile, "cert9.db"),
	} {
		if err := os.WriteFile(dbFile, []byte("db"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	targets := discoverUserNSSProfiles(home, true)
	byDir := map[string]nssDBTarget{}
	for _, tgt := range targets {
		byDir[tgt.DBDir] = tgt
	}

	chromeDir := filepath.Join(home, ".pki", "nssdb")
	if tgt, ok := byDir[chromeDir]; !ok || !tgt.NeedsInit || tgt.Prefix != "sql:" {
		t.Fatalf("expected Chrome nssdb needing init, got %+v (all=%+v)", tgt, targets)
	}
	if tgt, ok := byDir[xdgProfile]; !ok || tgt.NeedsInit || tgt.Prefix != "sql:" {
		t.Fatalf("expected Pop!_OS XDG Firefox profile with sql:, got %+v", tgt)
	}
	if tgt, ok := byDir[classicProfile]; !ok || tgt.Prefix != "dbm:" {
		t.Fatalf("expected classic Firefox profile with dbm:, got %+v", tgt)
	}
	if tgt, ok := byDir[snapProfile]; !ok || tgt.Prefix != "sql:" {
		t.Fatalf("expected Snap Firefox profile with sql:, got %+v", tgt)
	}
	if _, exists := byDir[nonProfile]; exists {
		t.Fatalf("non-DB dir %s must not be included", nonProfile)
	}
}

func TestEnsureMkcertDependenciesAutoInstallsAndRepairsApt(t *testing.T) {
	saveAndRestoreMkcertHooks(t)

	certutilInstalled := false
	caToolInstalled := false
	mkcertStatFn = func(name string) (os.FileInfo, error) {
		return nil, os.ErrNotExist
	}
	mkcertLookPathFn = func(file string) (string, error) {
		switch file {
		case "certutil":
			if certutilInstalled {
				return "/usr/bin/certutil", nil
			}
		case "update-ca-certificates":
			if caToolInstalled {
				return "/usr/sbin/update-ca-certificates", nil
			}
		}
		return "", errors.New("not found")
	}

	var calls []string
	aptInstallAttempts := 0
	mkcertRunCmdFn = func(inst *Installer, ctx context.Context, cb LogCallback, extraEnv [][2]string, name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if name == "apt-get" && len(args) > 0 && args[0] == "install" && args[1] == "-y" && args[2] == "--no-install-recommends" {
			aptInstallAttempts++
			if aptInstallAttempts == 1 {
				return errors.New("dpkg interrupted")
			}
			certutilInstalled = true
			caToolInstalled = true
			return nil
		}
		return nil
	}

	inst := &Installer{isDebian: true, pkgMgr: "apt-get"}
	if err := inst.ensureMkcertDependencies(context.Background(), func(string) {}); err != nil {
		t.Fatalf("ensureMkcertDependencies error: %v", err)
	}

	wantCalls := []string{
		"apt-get install -y --no-install-recommends ca-certificates libnss3-tools",
		"dpkg --configure -a",
		"apt-get install -f -y",
		"apt-get update -y",
		"apt-get install -y --no-install-recommends ca-certificates libnss3-tools",
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", calls, wantCalls)
	}
}

func TestEnsureMkcertDependenciesMultiDistroPackages(t *testing.T) {
	cases := []struct {
		name     string
		inst     *Installer
		wantPkg  string
		wantMgr  string
		caTool   string
	}{
		{"rhel", &Installer{isDebian: false, pkgMgr: "dnf"}, "nss-tools", "dnf", "update-ca-trust"},
		{"arch", &Installer{isDebian: false, pkgMgr: "pacman"}, "nss", "pacman", "trust"},
		{"suse", &Installer{isDebian: false, pkgMgr: "zypper"}, "mozilla-nss-tools", "zypper", "update-ca-certificates"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			saveAndRestoreMkcertHooks(t)
			installed := false
			mkcertStatFn = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
			mkcertLookPathFn = func(file string) (string, error) {
				if installed && (file == "certutil" || file == tc.caTool) {
					return "/usr/bin/" + file, nil
				}
				return "", errors.New("not found")
			}
			var ran string
			mkcertRunCmdFn = func(inst *Installer, ctx context.Context, cb LogCallback, extraEnv [][2]string, name string, args ...string) error {
				ran = name + " " + strings.Join(args, " ")
				installed = true
				return nil
			}
			if err := tc.inst.ensureMkcertDependencies(context.Background(), func(string) {}); err != nil {
				t.Fatalf("ensureMkcertDependencies(%s) error: %v", tc.name, err)
			}
			if !strings.HasPrefix(ran, tc.wantMgr+" ") || !strings.Contains(ran, tc.wantPkg) {
				t.Fatalf("command = %q, want %s installing %s", ran, tc.wantMgr, tc.wantPkg)
			}
		})
	}
}

func TestEnsureMkcertCAAndSystemTrustAutoHealsBrokenCAAndTrustPool(t *testing.T) {
	saveAndRestoreMkcertHooks(t)
	tmpRoot := t.TempDir()
	mkcertCertsDir = filepath.Join(tmpRoot, "local-certs")
	mkcertCARootDir = filepath.Join(mkcertCertsDir, "ca")
	mkcertBinaryPath = filepath.Join(tmpRoot, "mkcert")
	if err := os.MkdirAll(mkcertCARootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Broken half-pair: rootCA.pem exists without rootCA-key.pem
	certPath := filepath.Join(mkcertCARootDir, "rootCA.pem")
	keyPath := filepath.Join(mkcertCARootDir, "rootCA-key.pem")
	if err := os.WriteFile(certPath, []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}

	trusted := false
	verifyCalls := 0
	mkcertVerifySystemTrustFn = func(cert *x509.Certificate) bool {
		verifyCalls++
		return trusted
	}

	var calls []string
	mkcertRunCmdFn = func(inst *Installer, ctx context.Context, cb LogCallback, extraEnv [][2]string, name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch name {
		case "rm":
			for _, a := range args {
				if a != "-f" {
					_ = os.Remove(a)
				}
			}
		case mkcertBinaryPath:
			if len(extraEnv) == 0 || extraEnv[0] != [2]string{"TRUST_STORES", "system,java"} {
				t.Fatalf("expected TRUST_STORES=system,java, got %v", extraEnv)
			}
			if _, err := os.Stat(certPath); err != nil {
				generateTestRootCAFiles(t, certPath, keyPath)
			}
		case "update-ca-certificates":
			trusted = true
		}
		return nil
	}

	inst := &Installer{isDebian: true, pkgMgr: "apt-get"}
	cert, err := inst.ensureMkcertCAAndSystemTrust(context.Background(), func(string) {})
	if err != nil {
		t.Fatalf("ensureMkcertCAAndSystemTrust error: %v", err)
	}
	if cert == nil {
		t.Fatal("expected parsed CA cert")
	}
	if verifyCalls < 2 {
		t.Fatalf("expected system trust check + retry verification, got %d calls", verifyCalls)
	}
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "rm -f "+certPath+" "+keyPath) {
		t.Fatalf("expected broken CA cleanup, calls:\n%s", joined)
	}
	if !strings.Contains(joined, "update-ca-certificates --fresh") {
		t.Fatalf("expected system CA refresh, calls:\n%s", joined)
	}
}

func TestSyncMkcertBrowserNSSRunsAsTargetUserAndRetries(t *testing.T) {
	saveAndRestoreMkcertHooks(t)
	tmpRoot := t.TempDir()
	mkcertCARootDir = filepath.Join(tmpRoot, "ca")
	mkcertSysNSSDir = filepath.Join(tmpRoot, "etc-pki-nssdb")
	certPath := filepath.Join(mkcertCARootDir, "rootCA.pem")
	keyPath := filepath.Join(mkcertCARootDir, "rootCA-key.pem")
	caCert := generateTestRootCAFiles(t, certPath, keyPath)

	home := filepath.Join(tmpRoot, "home", "rhee")
	ffProfile := filepath.Join(home, ".config", "mozilla", "firefox", "profile.default")
	if err := os.MkdirAll(ffProfile, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ffProfile, "cert9.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	mkcertGeteuidFn = func() int { return 0 }
	mkcertHasChromiumFn = func() bool { return true }
	mkcertResolveUsersFn = func() []desktopUser { return []desktopUser{{Username: "rhee", HomeDir: home}} }
	mkcertLookPathFn = func(file string) (string, error) {
		if file == "certutil" {
			return "/usr/bin/certutil", nil
		}
		return "", errors.New("not found")
	}

	installedDBs := map[string]bool{}
	ffAddAttempts := 0
	var runCmdCalls []string

	mkcertRunQuietCmdFn = func(ctx context.Context, extraEnv [][2]string, name string, args ...string) error {
		// Expected form: runuser -u rhee -- env HOME=<home> /usr/bin/certutil -L -d sql:<dir> -n <name>
		if name != "runuser" || len(args) < 7 || args[1] != "rhee" {
			t.Fatalf("expected runuser for rhee probe, got %s %v", name, args)
		}
		for i, a := range args {
			if a == "-d" && i+1 < len(args) {
				if installedDBs[args[i+1]] {
					return nil
				}
			}
		}
		return errors.New("SEC_ERROR_BAD_DATABASE or not found")
	}

	mkcertRunCmdFn = func(inst *Installer, ctx context.Context, cb LogCallback, extraEnv [][2]string, name string, args ...string) error {
		runCmdCalls = append(runCmdCalls, name+" "+strings.Join(args, " "))
		if name != "runuser" || len(args) < 5 || args[1] != "rhee" {
			t.Fatalf("expected runuser -u rhee, got %s %v", name, args)
		}
		// Find -d arg if certutil -A
		for i, a := range args {
			if a == "-A" {
				for j := i; j < len(args); j++ {
					if args[j] == "-d" && j+1 < len(args) {
						dbArg := args[j+1]
						if strings.Contains(dbArg, ffProfile) {
							ffAddAttempts++
							if ffAddAttempts == 1 {
								return errors.New("database temporarily locked")
							}
						}
						installedDBs[dbArg] = true
					}
				}
			}
		}
		return nil
	}

	inst := &Installer{isDebian: true, pkgMgr: "apt-get"}
	if err := inst.syncMkcertBrowserNSS(context.Background(), func(string) {}, caCert); err != nil {
		t.Fatalf("syncMkcertBrowserNSS error: %v", err)
	}

	chromeDBArg := "sql:" + filepath.Join(home, ".pki", "nssdb")
	ffDBArg := "sql:" + ffProfile
	if !installedDBs[chromeDBArg] || !installedDBs[ffDBArg] {
		t.Fatalf("expected both Chrome and Firefox NSS DBs synced, got %+v", installedDBs)
	}
	if ffAddAttempts != 2 {
		t.Fatalf("expected 1 retry for locked Firefox DB (total 2 attempts), got %d", ffAddAttempts)
	}
	joined := strings.Join(runCmdCalls, "\n")
	if !strings.Contains(joined, "runuser -u rhee -- env HOME="+home+" /usr/bin/certutil -N --empty-password -d "+chromeDBArg) {
		t.Fatalf("expected Chrome NSS DB init as rhee, got:\n%s", joined)
	}
}

func TestAuditMkcertSetupDetectsMissingCertutilAndNSSTrust(t *testing.T) {
	saveAndRestoreMkcertHooks(t)
	tmpRoot := t.TempDir()
	mkcertBinaryPath = filepath.Join(tmpRoot, "mkcert")
	mkcertCARootDir = filepath.Join(tmpRoot, "ca")
	mkcertSysNSSDir = filepath.Join(tmpRoot, "etc-pki-nssdb")
	if err := os.WriteFile(mkcertBinaryPath, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	certPath := filepath.Join(mkcertCARootDir, "rootCA.pem")
	keyPath := filepath.Join(mkcertCARootDir, "rootCA-key.pem")
	generateTestRootCAFiles(t, certPath, keyPath)

	home := filepath.Join(tmpRoot, "home", "rhee")
	ffProfile := filepath.Join(home, ".config", "mozilla", "firefox", "p1.default")
	if err := os.MkdirAll(ffProfile, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ffProfile, "cert9.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	mkcertGeteuidFn = func() int { return 0 }
	mkcertHasChromiumFn = func() bool { return false }
	mkcertResolveUsersFn = func() []desktopUser { return []desktopUser{{Username: "rhee", HomeDir: home}} }
	mkcertVerifySystemTrustFn = func(*x509.Certificate) bool { return true }

	// 1. Missing certutil -> reports mkcert-certutil
	mkcertStatFn = func(name string) (os.FileInfo, error) {
		if strings.HasPrefix(name, "/usr") || strings.HasPrefix(name, "/bin") || strings.HasPrefix(name, "/sbin") {
			return nil, os.ErrNotExist
		}
		return os.Stat(name)
	}
	mkcertLookPathFn = func(string) (string, error) { return "", errors.New("not found") }

	inst := &Installer{isDebian: true, pkgMgr: "apt-get"}
	findings := inst.auditMkcertSetup(context.Background())
	if len(findings) != 1 || findings[0].Kind != "mkcert-certutil" || !findings[0].Fixable {
		t.Fatalf("expected mkcert-certutil finding, got %+v", findings)
	}

	// 2. certutil present, Firefox NSS DB missing CA -> reports mkcert-trust
	mkcertLookPathFn = func(file string) (string, error) {
		if file == "certutil" {
			return "/usr/bin/certutil", nil
		}
		return "", errors.New("not found")
	}
	probeOK := false
	mkcertRunQuietCmdFn = func(ctx context.Context, extraEnv [][2]string, name string, args ...string) error {
		if probeOK {
			return nil
		}
		return errors.New("not trusted")
	}
	findings = inst.auditMkcertSetup(context.Background())
	if len(findings) != 1 || findings[0].Kind != "mkcert-trust" || !findings[0].Fixable {
		t.Fatalf("expected mkcert-trust finding, got %+v", findings)
	}

	// 3. Everything complete -> 0 findings
	probeOK = true
	if got := inst.auditMkcertSetup(context.Background()); len(got) != 0 {
		t.Fatalf("expected 0 findings when healthy, got %+v", got)
	}

	// 4. Non-root reading root-owned 0400 key permission denied must still count as valid key when non-empty
	mkcertReadFileFn = func(name string) ([]byte, error) {
		if name == keyPath {
			return nil, os.ErrPermission
		}
		return os.ReadFile(name)
	}
	if !isValidCAPrivateKeyFile(keyPath) {
		t.Fatal("expected permission-denied non-empty rootCA-key.pem to be treated as present")
	}
}

func TestInstallMkcertEndToEndWithDownloadRetry(t *testing.T) {
	saveAndRestoreMkcertHooks(t)
	tmpRoot := t.TempDir()
	mkcertBinaryPath = filepath.Join(tmpRoot, "usr-local-bin", "mkcert")
	mkcertCertsDir = filepath.Join(tmpRoot, "local-certs")
	mkcertCARootDir = filepath.Join(mkcertCertsDir, "ca")
	mkcertSysNSSDir = filepath.Join(tmpRoot, "etc-pki-nssdb")
	if err := os.MkdirAll(filepath.Dir(mkcertBinaryPath), 0o755); err != nil {
		t.Fatal(err)
	}

	home := filepath.Join(tmpRoot, "home", "rhee")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	dlAttempts := 0
	binInstalled := false
	mkcertDownloadFn = func(url, dstPath string) error {
		dlAttempts++
		if dlAttempts == 1 {
			return errors.New("temporary TLS error")
		}
		return os.WriteFile(dstPath, []byte("fake-mkcert"), 0o755)
	}
	mkcertVerifyVersionFn = func(ctx context.Context, binPath, expectedVer string) bool {
		return binInstalled && binPath == mkcertBinaryPath
	}

	certutilInstalled := false
	caToolInstalled := false
	mkcertStatFn = func(name string) (os.FileInfo, error) {
		if strings.HasPrefix(name, "/usr") || strings.HasPrefix(name, "/bin") || strings.HasPrefix(name, "/sbin") {
			return nil, os.ErrNotExist
		}
		return os.Stat(name)
	}
	mkcertLookPathFn = func(file string) (string, error) {
		switch file {
		case "certutil":
			if certutilInstalled {
				return "/usr/bin/certutil", nil
			}
		case "update-ca-certificates":
			if caToolInstalled {
				return "/usr/sbin/update-ca-certificates", nil
			}
		}
		return "", errors.New("not found")
	}

	mkcertGeteuidFn = func() int { return 0 }
	mkcertHasChromiumFn = func() bool { return false }
	mkcertResolveUsersFn = func() []desktopUser { return []desktopUser{{Username: "rhee", HomeDir: home}} }
	mkcertVerifySystemTrustFn = func(*x509.Certificate) bool { return true }
	mkcertRemoveDistroPkgFn = func(*Installer, context.Context, LogCallback, ...string) {}
	mkcertSyncProfileFn = func(*Installer, context.Context, LogCallback) {}

	mkcertRunCmdFn = func(inst *Installer, ctx context.Context, cb LogCallback, extraEnv [][2]string, name string, args ...string) error {
		switch name {
		case "cp":
			data, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			if err := os.WriteFile(args[1], data, 0o755); err != nil {
				return err
			}
			binInstalled = true
		case "apt-get":
			certutilInstalled = true
			caToolInstalled = true
		case mkcertBinaryPath:
			generateTestRootCAFiles(t, filepath.Join(mkcertCARootDir, "rootCA.pem"), filepath.Join(mkcertCARootDir, "rootCA-key.pem"))
		}
		return nil
	}

	inst := &Installer{isDebian: true, pkgMgr: "apt-get"}
	if err := inst.InstallMkcert(context.Background(), func(string) {}); err != nil {
		t.Fatalf("InstallMkcert error: %v", err)
	}
	if dlAttempts != 2 {
		t.Fatalf("expected download retry (2 attempts), got %d", dlAttempts)
	}
	if !binInstalled {
		t.Fatal("expected mkcert binary installed")
	}
}
