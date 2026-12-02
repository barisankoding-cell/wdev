package installer

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	osuser "os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func withIsolatedOrcaHost(t *testing.T) {
	t.Helper()
	origAppImg := orcaAppImagePath
	origGlobalBin := orcaGlobalBinDir
	origServerDir := orcaServerDir
	origSysUnitDir := orcaSystemUnitDir
	origRunUserRoot := orcaRunUserRoot
	origIsDeb := orcaIsDebianHostFn
	origSysExists := orcaSystemFileExistsFn
	origSrvBin := orcaServerBinaryFn
	origRPM := orcaRPMInstalledFn
	origDesktopRun := orcaDesktopRunningFn
	origForceQuit := forceQuitOrcaDesktopFn
	origRelaunch := relaunchOrcaDesktopFn
	origResolveUser := resolveOrcaUserFn
	origUserUnit := orcaUserUnitExistsFn
	origSysUnit := orcaSysUnitExistsFn
	origUserSysd := userSystemdAvailableFn
	origRuntimeDeps := ensureOrcaRuntimeDepsFn
	origVerifySvc := verifyOrcaServiceFn
	origFetch := fetchOrcaReleaseFn
	origDownload := downloadOrcaFileFn
	origExtract := extractOrcaDebFn
	origRPMInstall := runOrcaRPMInstallFn
	origWebClient := ensureOrcaServerWebClientFn
	origWaitStart := waitOrcaDesktopStartFn
	origQuerySysd := queryUserSystemdEnvFn
	origRunSysd := runOrcaSystemdRunFn
	origDetached := startDetachedOrcaFn
	origSELinux := selinuxEnforcingFn
	origEnvBin := orcaEnvBinaryFn

	t.Cleanup(func() {
		orcaAppImagePath = origAppImg
		orcaGlobalBinDir = origGlobalBin
		orcaServerDir = origServerDir
		orcaSystemUnitDir = origSysUnitDir
		orcaRunUserRoot = origRunUserRoot
		orcaIsDebianHostFn = origIsDeb
		orcaSystemFileExistsFn = origSysExists
		orcaServerBinaryFn = origSrvBin
		orcaRPMInstalledFn = origRPM
		orcaDesktopRunningFn = origDesktopRun
		forceQuitOrcaDesktopFn = origForceQuit
		relaunchOrcaDesktopFn = origRelaunch
		resolveOrcaUserFn = origResolveUser
		orcaUserUnitExistsFn = origUserUnit
		orcaSysUnitExistsFn = origSysUnit
		userSystemdAvailableFn = origUserSysd
		ensureOrcaRuntimeDepsFn = origRuntimeDeps
		verifyOrcaServiceFn = origVerifySvc
		fetchOrcaReleaseFn = origFetch
		downloadOrcaFileFn = origDownload
		extractOrcaDebFn = origExtract
		runOrcaRPMInstallFn = origRPMInstall
		ensureOrcaServerWebClientFn = origWebClient
		waitOrcaDesktopStartFn = origWaitStart
		queryUserSystemdEnvFn = origQuerySysd
		runOrcaSystemdRunFn = origRunSysd
		startDetachedOrcaFn = origDetached
		selinuxEnforcingFn = origSELinux
		orcaEnvBinaryFn = origEnvBin
		ResetOrcaVersionCache()
	})

	ResetOrcaVersionCache()
	tmpSys := t.TempDir()
	orcaAppImagePath = filepath.Join(tmpSys, "lib", "orca-ide", "orca.AppImage")
	orcaGlobalBinDir = filepath.Join(tmpSys, "bin")
	orcaServerDir = filepath.Join(tmpSys, "lib", "orca-server")
	orcaSystemUnitDir = filepath.Join(tmpSys, "etc", "systemd", "system")
	orcaRunUserRoot = filepath.Join(tmpSys, "run", "user")
	_ = os.MkdirAll(orcaGlobalBinDir, 0o755)
	_ = os.MkdirAll(orcaSystemUnitDir, 0o755)
	orcaIsDebianHostFn = func() bool { return true }
	orcaSystemFileExistsFn = func(p string) bool {
		if p == orcaAppImagePath || strings.HasPrefix(p, tmpSys) {
			return fileExistsLocal(p)
		}
		return false
	}
	orcaServerBinaryFn = func() string { return "" }
	orcaRPMInstalledFn = func(context.Context, string) bool { return false }
	orcaDesktopRunningFn = func(context.Context, string) bool { return false }
	orcaUserUnitExistsFn = func(string) bool { return false }
	orcaSysUnitExistsFn = func() bool { return false }
	userSystemdAvailableFn = ensureAndCheckUserSystemd
	ensureOrcaRuntimeDepsFn = func(context.Context, LogCallback, string) error { return nil }
	verifyOrcaServiceFn = func(context.Context, string, string, bool) error { return nil }
	waitOrcaDesktopStartFn = func(context.Context, string, time.Duration) bool { return true }
	queryUserSystemdEnvFn = func(context.Context, string, string) map[string]string { return nil }
	selinuxEnforcingFn = func() bool { return false }
	orcaEnvBinaryFn = findSystemEnvBinary
}

func TestFindExtractedOrcaDir(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "opt", "Orca")
	if err := os.MkdirAll(filepath.Join(app, "resources", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "resources", "bin", "orca-ide"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := findExtractedOrcaDir(root)
	if got != app {
		t.Fatalf("findExtractedOrcaDir = %q, want %q", got, app)
	}
	if bin := findOrcaBinary(got); bin != filepath.Join(app, "resources", "bin", "orca-ide") {
		t.Fatalf("findOrcaBinary = %q", bin)
	}
}

func TestWriteAndReadOrcaMode(t *testing.T) {
	home := t.TempDir()
	if got := readOrcaMode(home); got != "headless" {
		t.Fatalf("default mode = %q, want headless", got)
	}
	if err := writeOrcaMode(home, "", "desktop"); err != nil {
		t.Fatal(err)
	}
	if got := readOrcaMode(home); got != "desktop" {
		t.Fatalf("mode = %q, want desktop", got)
	}
}

func TestParseOrcaVersionString(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"1.4.264\n", "1.4.264"},
		{"v1.4.266", "1.4.266"},
		{"orca-ide 1.4.264", "1.4.264"},
		{"Warning: something\n1.4.264\n", "1.4.264"},
		{"error: failed", ""},
	}
	for _, tc := range cases {
		if got := parseOrcaVersionString(tc.in); got != tc.want {
			t.Fatalf("parseOrcaVersionString(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if !HasNewerVersion("1.4.264", "1.4.266") {
		t.Fatal("expected 1.4.266 > 1.4.264")
	}
	if HasNewerVersion("1.4.266", "1.4.266") {
		t.Fatal("expected equal versions not to report update")
	}
}

func TestIsOrcaInstalledIgnoresConfigDirOnly(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	// Hanya direktori konfigurasi ~/.config/orca (sisa setelah uninstall) tidak boleh dianggap terpasang.
	cfgDir := filepath.Join(home, ".config", "orca")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, ".mode"), []byte("headless\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if IsOrcaInstalled(home) {
		t.Fatalf("IsOrcaInstalled(%q) = true saat hanya .config/orca ada; seharusnya false", home)
	}

	// Setelah biner asli ~/.local/lib/orca-ide/resources/bin/orca-ide ada, baru terdeteksi terpasang.
	cliDir := filepath.Join(home, ".local", "lib", "orca-ide", "resources", "bin")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cliDir, "orca-ide"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !IsOrcaInstalled(home) {
		t.Fatalf("IsOrcaInstalled(%q) = false padahal biner CLI resmi ada", home)
	}
}

func TestFindOrcaServerBinaryInSupportsOrcaIDEAndOrca(t *testing.T) {
	dir1 := t.TempDir()
	bin1 := filepath.Join(dir1, "orca-server-1.4.272-linux-x64", "bin", "orca-ide")
	if err := os.MkdirAll(filepath.Dir(bin1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin1, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := findOrcaServerBinaryIn(dir1); got != bin1 {
		t.Fatalf("findOrcaServerBinaryIn = %q, want %q", got, bin1)
	}

	dir2 := t.TempDir()
	bin2 := filepath.Join(dir2, "bin", "orca")
	if err := os.MkdirAll(filepath.Dir(bin2), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin2, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := findOrcaServerBinaryIn(dir2); got != bin2 {
		t.Fatalf("findOrcaServerBinaryIn = %q, want %q", got, bin2)
	}
}

func TestApplyOrcaModeRejectsUninstalledOrca(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	err := applyOrcaMode(context.Background(), nil, "", home, "headless")
	if err == nil {
		t.Fatal("applyOrcaMode seharusnya gagal bila biner Orca belum terpasang")
	}
	if _, statErr := os.Stat(filepath.Join(home, ".config", "systemd", "user", "orca.service")); statErr == nil {
		t.Fatal("orca.service tidak boleh dibuat bila biner Orca belum terpasang")
	}
}

func TestEnsureOrcaUserServiceUnitWritesValidUnit(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	cliDir := filepath.Join(home, ".local", "lib", "orca-ide", "resources", "bin")
	if err := os.MkdirAll(cliDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cliDir, "orca-ide"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensureOrcaUserServiceUnit("", home); err != nil {
		t.Fatalf("ensureOrcaUserServiceUnit error: %v", err)
	}
	unitBytes, err := os.ReadFile(filepath.Join(home, ".config", "systemd", "user", "orca.service"))
	if err != nil {
		t.Fatalf("gagal membaca unit orca.service: %v", err)
	}
	wantExec := "ExecStart=" + filepath.Join(home, ".local", "bin", "orca-ide") + " serve --supervise --force"
	if !strings.Contains(string(unitBytes), wantExec) {
		t.Fatalf("isi orca.service tidak memuat %q:\n%s", wantExec, string(unitBytes))
	}
}

func TestUserSystemctlEnvDeduplicatesHomeAndUser(t *testing.T) {
	t.Setenv("HOME", "/root")
	t.Setenv("USER", "root")
	env := userSystemctlEnv("tester", "/home/tester")
	homeCount := 0
	userCount := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "HOME=") {
			homeCount++
			if kv != "HOME=/home/tester" {
				t.Fatalf("unexpected HOME entry: %s", kv)
			}
		}
		if strings.HasPrefix(kv, "USER=") {
			userCount++
			if kv != "USER=tester" {
				t.Fatalf("unexpected USER entry: %s", kv)
			}
		}
	}
	if homeCount != 1 || userCount != 1 {
		t.Fatalf("expected single HOME and USER entries, got home=%d user=%d", homeCount, userCount)
	}
}

func writeFakeOrcaUserInstall(t *testing.T, home, version string) {
	t.Helper()
	appDir := orcaInstallDir(home)
	binDir := filepath.Join(appDir, "resources", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "orca-ide"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "orca-ide"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if version != "" {
		if err := os.WriteFile(filepath.Join(binDir, ".wdev-version"), []byte(version+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOrcaBinaryResolutionDebianVsNonDebian(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	writeFakeOrcaUserInstall(t, home, "1.4.261")

	if err := os.MkdirAll(filepath.Dir(orcaAppImagePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orcaAppImagePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(orcaAppImagePath), ".wdev-version"), []byte("1.4.274\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Debian prefers ~/.local/lib/orca-ide
	orcaIsDebianHostFn = func() bool { return true }
	if got := orcaAppBinary(home); got != filepath.Join(orcaInstallDir(home), "orca-ide") {
		t.Fatalf("debian orcaAppBinary = %q", got)
	}
	if got := orcaRealCLI(home); got != filepath.Join(orcaInstallDir(home), "resources", "bin", "orca-ide") {
		t.Fatalf("debian orcaRealCLI = %q", got)
	}
	if ver := DetectOrcaInstalledVersion(context.Background(), "", home); ver != "1.4.261" {
		t.Fatalf("debian DetectOrcaInstalledVersion = %q, want 1.4.261", ver)
	}

	// Non-Debian prefers AppImage over stale ~/.local/lib/orca-ide
	orcaIsDebianHostFn = func() bool { return false }
	if got := orcaAppBinary(home); got != orcaAppImagePath {
		t.Fatalf("non-debian orcaAppBinary = %q, want %q", got, orcaAppImagePath)
	}
	if got := orcaRealCLI(home); got != orcaAppImagePath {
		t.Fatalf("non-debian orcaRealCLI = %q, want %q", got, orcaAppImagePath)
	}
	if ver := DetectOrcaInstalledVersion(context.Background(), "", home); ver != "1.4.274" {
		t.Fatalf("non-debian DetectOrcaInstalledVersion = %q, want 1.4.274", ver)
	}
}

func setupFakeDebUpdateHooks(t *testing.T, home, currentVer, latestVer string) {
	t.Helper()
	if currentVer != "" {
		writeFakeOrcaUserInstall(t, home, currentVer)
	}
	resolveOrcaUserFn = func() (string, string) { return "", home }
	fetchOrcaReleaseFn = func(context.Context, string) (string, []ghReleaseAsset, error) {
		return "v" + latestVer, nil, nil
	}
	downloadOrcaFileFn = func(_ context.Context, _ string, dstPath string) error {
		return os.WriteFile(dstPath, []byte("fake-deb"), 0o644)
	}
	extractOrcaDebFn = func(_ *Installer, _ context.Context, _ LogCallback, _ string, destDir string) error {
		appDir := filepath.Join(destDir, "opt", "Orca")
		binDir := filepath.Join(appDir, "resources", "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(appDir, "orca-ide"), []byte("#!/bin/sh\necho "+latestVer+"\n"), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(binDir, "orca-ide"), []byte("#!/bin/sh\necho "+latestVer+"\n"), 0o755)
	}
}

func TestInstallOrcaDebDesktopForceClosesAndReopensWhenRunning(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	if err := writeOrcaMode(home, "", "desktop"); err != nil {
		t.Fatal(err)
	}
	setupFakeDebUpdateHooks(t, home, "1.4.261", "1.4.274")

	running := true
	var events []string
	orcaDesktopRunningFn = func(context.Context, string) bool { return running }
	forceQuitOrcaDesktopFn = func(_ context.Context, _ LogCallback, _ string, _ string) {
		events = append(events, "force-quit")
		running = false
	}
	relaunchOrcaDesktopFn = func(_ context.Context, _ LogCallback, _ string, gotHome string) error {
		if running {
			t.Fatalf("relaunch called while desktop still running")
		}
		if gotHome != home {
			t.Fatalf("relaunch home = %q, want %q", gotHome, home)
		}
		events = append(events, "relaunch")
		running = true
		return nil
	}

	inst := &Installer{isDebian: true, pkgMgr: "apt-get"}
	if err := inst.UpdateOrca(context.Background(), func(string) {}); err != nil {
		t.Fatalf("UpdateOrca error: %v", err)
	}
	if !slices.Equal(events, []string{"force-quit", "relaunch"}) {
		t.Fatalf("events = %v, want [force-quit relaunch]", events)
	}
	if got := orcaBinaryVersion(context.Background(), "", home, orcaInstallDir(home)); got != "1.4.274" {
		t.Fatalf("installed version = %q, want 1.4.274", got)
	}
}

func TestInstallOrcaDebDesktopSkipsForceCloseAndReopenWhenNotRunning(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	if err := writeOrcaMode(home, "", "desktop"); err != nil {
		t.Fatal(err)
	}
	setupFakeDebUpdateHooks(t, home, "1.4.261", "1.4.274")

	forceQuitCalls := 0
	relaunchCalls := 0
	orcaDesktopRunningFn = func(context.Context, string) bool { return false }
	forceQuitOrcaDesktopFn = func(context.Context, LogCallback, string, string) { forceQuitCalls++ }
	relaunchOrcaDesktopFn = func(context.Context, LogCallback, string, string) error {
		relaunchCalls++
		return nil
	}

	inst := &Installer{isDebian: true, pkgMgr: "apt-get"}
	if err := inst.UpdateOrca(context.Background(), func(string) {}); err != nil {
		t.Fatalf("UpdateOrca error: %v", err)
	}
	if forceQuitCalls != 0 || relaunchCalls != 0 {
		t.Fatalf("expected no force-quit/relaunch when not running, got quit=%d relaunch=%d", forceQuitCalls, relaunchCalls)
	}
}

func TestInstallOrcaDebSkipsForceCloseWhenAlreadyLatest(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	if err := writeOrcaMode(home, "", "desktop"); err != nil {
		t.Fatal(err)
	}
	setupFakeDebUpdateHooks(t, home, "1.4.274", "1.4.274")

	forceQuitCalls := 0
	relaunchCalls := 0
	orcaDesktopRunningFn = func(context.Context, string) bool { return true }
	forceQuitOrcaDesktopFn = func(context.Context, LogCallback, string, string) { forceQuitCalls++ }
	relaunchOrcaDesktopFn = func(context.Context, LogCallback, string, string) error {
		relaunchCalls++
		return nil
	}

	inst := &Installer{isDebian: true, pkgMgr: "apt-get"}
	if err := inst.UpdateOrca(context.Background(), func(string) {}); err != nil {
		t.Fatalf("UpdateOrca error: %v", err)
	}
	if forceQuitCalls != 0 || relaunchCalls != 0 {
		t.Fatalf("expected no force-quit/relaunch when already up to date, got quit=%d relaunch=%d", forceQuitCalls, relaunchCalls)
	}
}

func TestInstallOrcaDebHeadlessDoesNotRelaunchDesktop(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	if err := writeOrcaMode(home, "", "headless"); err != nil {
		t.Fatal(err)
	}
	setupFakeDebUpdateHooks(t, home, "1.4.261", "1.4.274")

	// Suppress systemctl calls in headless applyOrcaMode by overriding PATH to empty
	t.Setenv("PATH", t.TempDir())

	forceQuitCalls := 0
	relaunchCalls := 0
	orcaDesktopRunningFn = func(context.Context, string) bool { return false }
	forceQuitOrcaDesktopFn = func(context.Context, LogCallback, string, string) { forceQuitCalls++ }
	relaunchOrcaDesktopFn = func(context.Context, LogCallback, string, string) error {
		relaunchCalls++
		return nil
	}

	inst := &Installer{isDebian: true, pkgMgr: "apt-get"}
	if err := inst.UpdateOrca(context.Background(), func(string) {}); err != nil {
		t.Fatalf("UpdateOrca error: %v", err)
	}
	if forceQuitCalls != 0 || relaunchCalls != 0 {
		t.Fatalf("headless update should not force-quit or relaunch desktop, got quit=%d relaunch=%d", forceQuitCalls, relaunchCalls)
	}
}

func TestInstallOrcaAppImageForceClosesCleansStaleUserDirAndReopens(t *testing.T) {
	withIsolatedOrcaHost(t)
	orcaIsDebianHostFn = func() bool { return false }
	home := t.TempDir()
	if err := writeOrcaMode(home, "", "desktop"); err != nil {
		t.Fatal(err)
	}
	// Simulasikan instalasi ~/.local/lib/orca-ide lama beserta AppImage lama
	writeFakeOrcaUserInstall(t, home, "1.4.261")
	if err := os.MkdirAll(filepath.Dir(orcaAppImagePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orcaAppImagePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(orcaAppImagePath), ".wdev-version"), []byte("1.4.270\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	resolveOrcaUserFn = func() (string, string) { return "", home }
	fetchOrcaReleaseFn = func(context.Context, string) (string, []ghReleaseAsset, error) {
		return "v1.4.274", nil, nil
	}
	downloadOrcaFileFn = func(_ context.Context, _ string, dstPath string) error {
		return os.WriteFile(dstPath, []byte("#!/bin/sh\necho 1.4.274\n"), 0o755)
	}

	running := true
	var events []string
	orcaDesktopRunningFn = func(context.Context, string) bool { return running }
	forceQuitOrcaDesktopFn = func(context.Context, LogCallback, string, string) {
		events = append(events, "force-quit")
		running = false
	}
	relaunchOrcaDesktopFn = func(_ context.Context, _ LogCallback, _ string, gotHome string) error {
		if _, err := os.Stat(orcaInstallDir(gotHome)); !os.IsNotExist(err) {
			t.Fatalf("stale user install dir should be removed before relaunch")
		}
		if got := orcaAppBinary(gotHome); got != orcaAppImagePath {
			t.Fatalf("orcaAppBinary = %q, want %q", got, orcaAppImagePath)
		}
		events = append(events, "relaunch")
		return nil
	}

	inst := &Installer{isDebian: false, pkgMgr: "dnf"}
	if err := inst.UpdateOrca(context.Background(), func(string) {}); err != nil {
		t.Fatalf("UpdateOrca error: %v", err)
	}
	if !slices.Equal(events, []string{"force-quit", "relaunch"}) {
		t.Fatalf("events = %v, want [force-quit relaunch]", events)
	}
	linkTarget, err := os.Readlink(filepath.Join(home, ".local", "bin", "orca-ide"))
	if err != nil || linkTarget != orcaAppImagePath {
		t.Fatalf("~/.local/bin/orca-ide = %q (err=%v), want %q", linkTarget, err, orcaAppImagePath)
	}
}

func TestInstallOrcaRPMDesktopForceClosesAndReopensWhenRunning(t *testing.T) {
	withIsolatedOrcaHost(t)
	orcaIsDebianHostFn = func() bool { return false }
	orcaRPMInstalledFn = func(context.Context, string) bool { return true }
	home := t.TempDir()
	if err := writeOrcaMode(home, "", "desktop"); err != nil {
		t.Fatal(err)
	}

	resolveOrcaUserFn = func() (string, string) { return "", home }
	downloadOrcaFileFn = func(_ context.Context, _ string, dstPath string) error {
		return os.WriteFile(dstPath, []byte("fake-rpm"), 0o644)
	}
	runOrcaRPMInstallFn = func(_ *Installer, _ context.Context, _ LogCallback, _ string, _ string) error {
		return nil
	}

	running := true
	var events []string
	orcaDesktopRunningFn = func(context.Context, string) bool { return running }
	forceQuitOrcaDesktopFn = func(context.Context, LogCallback, string, string) {
		events = append(events, "force-quit")
		running = false
	}
	relaunchOrcaDesktopFn = func(context.Context, LogCallback, string, string) error {
		events = append(events, "relaunch")
		return nil
	}

	inst := &Installer{isDebian: false, pkgMgr: "dnf"}
	if err := inst.installOrcaRPM(context.Background(), func(string) {}, "1.4.274", nil); err != nil {
		t.Fatalf("installOrcaRPM error: %v", err)
	}
	if !slices.Equal(events, []string{"force-quit", "relaunch"}) {
		t.Fatalf("events = %v, want [force-quit relaunch]", events)
	}
}

func TestCleanupStaleOrcaSingletonLocks(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "orca")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Lock milik PID yang masih hidup (diri sendiri) tidak boleh dihapus
	liveLock := filepath.Join(cfgDir, "SingletonLock")
	if err := os.Symlink(fmt.Sprintf("host-%d", os.Getpid()), liveLock); err != nil {
		t.Fatal(err)
	}
	cleanupStaleOrcaSingletonLocks(home)
	if _, err := os.Lstat(liveLock); err != nil {
		t.Fatalf("live SingletonLock should not be removed: %v", err)
	}

	// Lock milik PID mati harus dibersihkan beserta socket & cookie
	_ = os.Remove(liveLock)
	if err := os.Symlink("host-99999999", liveLock); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(cfgDir, "SingletonSocket")
	cookie := filepath.Join(cfgDir, "SingletonCookie")
	_ = os.WriteFile(sock, nil, 0o644)
	_ = os.WriteFile(cookie, nil, 0o644)

	cleanupStaleOrcaSingletonLocks(home)
	for _, p := range []string{liveLock, sock, cookie} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("expected stale %s removed, err=%v", p, err)
		}
	}
}

func TestResolveOrcaDesktopGUIEnvAndSystemdRunArgs(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	queryUserSystemdEnvFn = func(context.Context, string, string) map[string]string {
		return parseSystemctlEnvOutput("DISPLAY=:1\nWAYLAND_DISPLAY=wayland-2\nXDG_CURRENT_DESKTOP=KDE\n")
	}

	envMap, _ := resolveOrcaDesktopGUIEnv(context.Background(), "", home)
	if envMap["DISPLAY"] != ":1" || envMap["WAYLAND_DISPLAY"] != "wayland-2" || envMap["XDG_CURRENT_DESKTOP"] != "KDE" {
		t.Fatalf("unexpected GUI env resolved: %v", envMap)
	}

	sdArgs := buildSystemdRunDesktopArgs("orca-desktop-1", home, "/usr/local/lib/orca-ide/orca.AppImage", []string{"--no-sandbox"}, envMap)
	joined := strings.Join(sdArgs, " ")
	for _, want := range []string{
		"--user", "--collect", "--unit=orca-desktop-1",
		"--working-directory=" + home,
		"--setenv=DISPLAY=:1",
		"--setenv=WAYLAND_DISPLAY=wayland-2",
		"-- /usr/local/lib/orca-ide/orca.AppImage --no-sandbox",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("systemd-run args missing %q: %s", want, joined)
		}
	}
}

func TestRelaunchOrcaDesktopPrefersSystemdRunAndFallsBack(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	writeFakeOrcaUserInstall(t, home, "1.4.274")

	// Buat fake dbus bus socket di XDG_RUNTIME_DIR
	rtDir := t.TempDir()
	busPath := filepath.Join(rtDir, "bus")
	if err := os.WriteFile(busPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	queryUserSystemdEnvFn = func(context.Context, string, string) map[string]string {
		return map[string]string{
			"XDG_RUNTIME_DIR":          rtDir,
			"DBUS_SESSION_BUS_ADDRESS": "unix:path=" + busPath,
			"WAYLAND_DISPLAY":          "wayland-1",
		}
	}

	sdCalled := false
	detachedCalled := false
	runOrcaSystemdRunFn = func(context.Context, string, string, string, []string, map[string]string) error {
		sdCalled = true
		return nil
	}
	startDetachedOrcaFn = func(string, string, string, []string, []string) error {
		detachedCalled = true
		return nil
	}

	if err := relaunchOrcaDesktop(context.Background(), nil, "", home); err != nil {
		t.Fatalf("relaunchOrcaDesktop error: %v", err)
	}
	if !sdCalled || detachedCalled {
		t.Fatalf("expected systemd-run preferred, got sd=%v detached=%v", sdCalled, detachedCalled)
	}

	// Bila systemd-run gagal, harus fallback ke detached spawn
	sdCalled = false
	runOrcaSystemdRunFn = func(context.Context, string, string, string, []string, map[string]string) error {
		sdCalled = true
		return fmt.Errorf("systemd-run unavailable")
	}
	if err := relaunchOrcaDesktop(context.Background(), nil, "", home); err != nil {
		t.Fatalf("relaunchOrcaDesktop fallback error: %v", err)
	}
	if !sdCalled || !detachedCalled {
		t.Fatalf("expected fallback to detached spawn, got sd=%v detached=%v", sdCalled, detachedCalled)
	}
}

func TestUserSystemctlEnvUsesRuntimeDirAndSystemdPrivateSocket(t *testing.T) {
	withIsolatedOrcaHost(t)
	cur, err := osuser.Current()
	if err != nil {
		t.Skipf("os/user.Current unavailable: %v", err)
	}
	rtDir := filepath.Join(orcaRunUserRoot, cur.Uid)
	if err := os.MkdirAll(filepath.Join(rtDir, "systemd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rtDir, "systemd", "private"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")

	if !hasUserSystemdSocket(userSystemdRuntimeDir(cur.Username)) {
		t.Fatal("expected hasUserSystemdSocket=true when systemd/private exists without dbus bus")
	}

	env := userSystemctlEnv(cur.Username, cur.HomeDir)
	if !slices.Contains(env, "XDG_RUNTIME_DIR="+rtDir) {
		t.Fatalf("expected XDG_RUNTIME_DIR=%s in env: %v", rtDir, env)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "DBUS_SESSION_BUS_ADDRESS=") {
			t.Fatalf("did not expect DBUS_SESSION_BUS_ADDRESS without bus socket, got %s", kv)
		}
	}

	// Tambahkan socket bus D-Bus dan pastikan DBUS_SESSION_BUS_ADDRESS ikut disetel
	busPath := filepath.Join(rtDir, "bus")
	if err := os.WriteFile(busPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	envWithBus := userSystemctlEnv("", cur.HomeDir)
	if uidNum, convErr := strconv.Atoi(cur.Uid); convErr == nil && uidNum > 0 {
		if !slices.Contains(envWithBus, "DBUS_SESSION_BUS_ADDRESS=unix:path="+busPath) {
			t.Fatalf("expected DBUS_SESSION_BUS_ADDRESS=unix:path=%s in env: %v", busPath, envWithBus)
		}
	}
}

func TestControlOrcaServiceFallsBackToSystemUnitWhenUserSystemdUnavailable(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	writeFakeOrcaUserInstall(t, home, "1.4.274")

	// Simulasikan unit user lama yang tertinggal dari kegagalan sebelumnya
	staleUserUnit := filepath.Join(home, ".config", "systemd", "user", "orca.service")
	if err := os.MkdirAll(filepath.Dir(staleUserUnit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleUserUnit, []byte("[Unit]\nDescription=stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeBin := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "systemctl.log")
	systemctlScript := "#!/bin/sh\necho \"$*\" >> " + strconv.Quote(logPath) + "\nexit 0\n"
	sudoScript := "#!/bin/sh\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(systemctlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "sudo"), []byte(sudoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	resolveOrcaUserFn = func() (string, string) { return "tester", home }
	userSystemdAvailableFn = func(context.Context, LogCallback, string, string) bool { return false }

	if err := ControlOrcaService(context.Background(), "start"); err != nil {
		t.Fatalf("ControlOrcaService fallback error: %v", err)
	}

	sysUnitPath := filepath.Join(orcaSystemUnitDir, "orca.service")
	unitBytes, err := os.ReadFile(sysUnitPath)
	if err != nil {
		t.Fatalf("expected fallback system unit at %s: %v", sysUnitPath, err)
	}
	unitStr := string(unitBytes)
	for _, want := range []string{
		"User=tester",
		"WorkingDirectory=" + home,
		`Environment="HOME=` + home + `"`,
		"ExecStart=" + filepath.Join(home, ".local", "bin", "orca-ide") + " serve --supervise --force",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unitStr, want) {
			t.Fatalf("system unit missing %q:\n%s", want, unitStr)
		}
	}
	if _, statErr := os.Stat(staleUserUnit); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale user unit %s removed on fallback, err=%v", staleUserUnit, statErr)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("failed reading systemctl log: %v", err)
	}
	logLines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	wantCalls := []string{
		"daemon-reload",
		"reset-failed orca.service",
		"enable orca.service",
		"start orca.service",
	}
	if !slices.Equal(logLines, wantCalls) {
		t.Fatalf("systemctl calls = %v, want %v", logLines, wantCalls)
	}
}

func TestApplyOrcaModeHeadlessPrefersUserUnitWhenUserSystemdAvailable(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	writeFakeOrcaUserInstall(t, home, "1.4.274")

	fakeBin := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "systemctl.log")
	systemctlScript := "#!/bin/sh\necho \"$*\" >> " + strconv.Quote(logPath) + "\nexit 0\n"
	runuserScript := "#!/bin/sh\nwhile [ \"$#\" -gt 0 ]; do\n  if [ \"$1\" = \"--\" ]; then shift; break; fi\n  shift\ndone\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(systemctlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "runuser"), []byte(runuserScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	userSystemdAvailableFn = func(context.Context, LogCallback, string, string) bool { return true }

	if err := applyOrcaMode(context.Background(), nil, "", home, "headless"); err != nil {
		t.Fatalf("applyOrcaMode error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "systemd", "user", "orca.service")); err != nil {
		t.Fatalf("expected user orca.service created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(orcaSystemUnitDir, "orca.service")); !os.IsNotExist(err) {
		t.Fatalf("did not expect system unit created when user systemd is available, err=%v", err)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("failed reading systemctl log: %v", err)
	}
	logStr := string(logBytes)
	for _, want := range []string{
		"--user daemon-reload",
		"--user enable orca.service",
		"--user restart orca.service",
		"--user enable --now orca-update.timer",
	} {
		if !strings.Contains(logStr, want) {
			t.Fatalf("expected %q in systemctl log:\n%s", want, logStr)
		}
	}
}

func TestParseMissingSharedLibsAndResolvePackages(t *testing.T) {
	if got := parseMissingSharedLibs("not a dynamic executable\n"); len(got) != 0 {
		t.Fatalf("expected empty for non-dynamic executable, got %v", got)
	}

	lddSample := `	linux-vdso.so.1 (0x00007f)
	libglib-2.0.so.0 => not found
	libgobject-2.0.so.0 => not found
	libgtk-3.so.0 => not found
	libdbus-1.so.3 => /lib/x86_64-linux-gnu/libdbus-1.so.3 (0x00007f)
	libasound.so.2 => not found
	libatspi.so.0 => not found
`
	missing := parseMissingSharedLibs(lddSample)
	wantLibs := []string{"libglib-2.0.so.0", "libgobject-2.0.so.0", "libgtk-3.so.0", "libasound.so.2", "libatspi.so.0"}
	if !slices.Equal(missing, wantLibs) {
		t.Fatalf("missing = %v, want %v", missing, wantLibs)
	}

	aptOut := `libglib2.0-0:
  Installed: (none)
  Candidate: (none)
libglib2.0-0t64:
  Installed: (none)
  Candidate: 2.84.4-3~deb13u5
libgtk-3-0:
  Installed: (none)
  Candidate: (none)
libgtk-3-0t64:
  Installed: (none)
  Candidate: 3.24.49-3
libasound2:
  Installed: (none)
  Candidate: 1.2.8-1
libatspi2.0-0t64:
  Installed: (none)
  Candidate: 2.56.2-1
`
	avail := parseAptPolicyCandidates(aptOut)
	pkgs := resolveOrcaSharedLibPackages(missing, avail)
	wantPkgs := []string{"libglib2.0-0t64", "libgtk-3-0t64", "libasound2", "libatspi2.0-0t64"}
	if !slices.Equal(pkgs, wantPkgs) {
		t.Fatalf("resolved pkgs = %v, want %v", pkgs, wantPkgs)
	}
}

func TestVerifyOrcaServiceStartedDetectsImmediateCrash(t *testing.T) {
	withIsolatedOrcaHost(t)
	fakeBin := t.TempDir()
	systemctlScript := `#!/bin/sh
if [ "$1" = "show" ] || [ "$1" = "-n" ]; then
  echo "ActiveState=activating"
  echo "SubState=auto-restart"
  echo "ExecMainStatus=127"
  exit 0
fi
exit 0
`
	journalScript := `#!/bin/sh
echo "orca-ide: error while loading shared libraries: libglib-2.0.so.0: cannot open shared object file"
`
	sudoScript := "#!/bin/sh\nif [ \"$1\" = \"-n\" ]; then shift; fi\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(systemctlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "journalctl"), []byte(journalScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "sudo"), []byte(sudoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	err := verifyOrcaServiceStarted(context.Background(), "", "", true)
	if err == nil {
		t.Fatal("expected error when orca.service enters auto-restart with exit 127")
	}
	for _, want := range []string{"auto-restart", "exit=127", "libglib-2.0.so.0"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q missing %q", err.Error(), want)
		}
	}
}

func TestVerifyOrcaServiceStartedSucceedsWhenRunning(t *testing.T) {
	withIsolatedOrcaHost(t)
	fakeBin := t.TempDir()
	systemctlScript := `#!/bin/sh
echo "ActiveState=active"
echo "SubState=running"
echo "ExecMainStatus=0"
`
	sudoScript := "#!/bin/sh\nif [ \"$1\" = \"-n\" ]; then shift; fi\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(systemctlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "sudo"), []byte(sudoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if err := verifyOrcaServiceStarted(context.Background(), "", "", true); err != nil {
		t.Fatalf("expected nil when orca.service stays active/running, got: %v", err)
	}
}

func TestControlOrcaServiceSystemUnitRunsRuntimeDepsAndVerifies(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	writeFakeOrcaUserInstall(t, home, "1.4.274")

	fakeBin := t.TempDir()
	systemctlScript := "#!/bin/sh\nexit 0\n"
	sudoScript := "#!/bin/sh\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(systemctlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "sudo"), []byte(sudoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	resolveOrcaUserFn = func() (string, string) { return "tester", home }
	orcaSysUnitExistsFn = func() bool { return true }

	depsCalled := false
	verifyCalled := false
	ensureOrcaRuntimeDepsFn = func(_ context.Context, _ LogCallback, gotHome string) error {
		if gotHome != home {
			t.Fatalf("runtime deps home = %q, want %q", gotHome, home)
		}
		depsCalled = true
		return nil
	}
	verifyOrcaServiceFn = func(_ context.Context, _ string, _ string, isSys bool) error {
		if !isSys {
			t.Fatal("expected isSystemUnit=true")
		}
		verifyCalled = true
		return nil
	}

	if err := ControlOrcaService(context.Background(), "start"); err != nil {
		t.Fatalf("ControlOrcaService error: %v", err)
	}
	if !depsCalled || !verifyCalled {
		t.Fatalf("expected depsCalled && verifyCalled, got deps=%v verify=%v", depsCalled, verifyCalled)
	}
}

func writeFakeOrcaServerTarball(t *testing.T, tarPath, version string) {
	t.Helper()
	f, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()

	root := fmt.Sprintf("orca-server-%s-linux-x64", version)
	files := map[string]struct {
		body string
		mode int64
	}{
		root + "/bin/orca-ide":          {body: "#!/bin/sh\necho " + version + "\n", mode: 0o755},
		root + "/runtimes/node-x/bin/node": {body: "#!/bin/sh\nexit 0\n", mode: 0o755},
		root + "/orcad/out/cli/index.js":   {body: "// cli\n", mode: 0o644},
	}
	for name, spec := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: spec.mode,
			Size: int64(len(spec.body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(spec.body)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInstallOrcaServerTarballAfterUninstallPrefersUserUnitAndRestoresLaunchers(t *testing.T) {
	withIsolatedOrcaHost(t)
	orcaIsDebianHostFn = func() bool { return false }
	orcaServerBinaryFn = findOrcaServerBinary
	orcaSysUnitExistsFn = func() bool {
		_, err := os.Stat(filepath.Join(orcaSystemUnitDir, "orca.service"))
		return err == nil
	}

	home := t.TempDir()
	// Simulasikan kondisi setelah uninstall: unit user tidak ada, tetapi mungkin pernah ada system unit usang
	staleSysUnit := filepath.Join(orcaSystemUnitDir, "orca.service")
	if err := os.WriteFile(staleSysUnit, []byte("[Unit]\nDescription=stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeBin := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "systemctl.log")
	systemctlScript := "#!/bin/sh\necho \"$*\" >> " + strconv.Quote(logPath) + "\nexit 0\n"
	sudoScript := "#!/bin/sh\nif [ \"$1\" = \"-n\" ]; then shift; fi\nexec \"$@\"\n"
	runuserScript := "#!/bin/sh\nwhile [ \"$#\" -gt 0 ]; do\n  if [ \"$1\" = \"--\" ]; then shift; break; fi\n  shift\ndone\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(systemctlScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "sudo"), []byte(sudoScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "runuser"), []byte(runuserScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	resolveOrcaUserFn = func() (string, string) { return "", home }
	userSystemdAvailableFn = func(context.Context, LogCallback, string, string) bool { return true }
	downloadOrcaFileFn = func(_ context.Context, _ string, dstPath string) error {
		writeFakeOrcaServerTarball(t, dstPath, "1.4.286")
		return nil
	}
	verifyCalls := 0
	verifyIsSys := true
	verifyOrcaServiceFn = func(_ context.Context, _ string, _ string, isSys bool) error {
		verifyCalls++
		verifyIsSys = isSys
		return nil
	}

	inst := &Installer{isDebian: false, pkgMgr: "dnf"}
	if err := inst.installOrcaServerTarball(context.Background(), func(string) {}, "1.4.286", nil); err != nil {
		t.Fatalf("installOrcaServerTarball error: %v", err)
	}

	// Harus memakai systemd user unit ketika user systemd tersedia, dan membersihkan system unit
	userUnitPath := filepath.Join(home, ".config", "systemd", "user", "orca.service")
	unitBytes, err := os.ReadFile(userUnitPath)
	if err != nil {
		t.Fatalf("expected user orca.service at %s: %v", userUnitPath, err)
	}
	if !strings.Contains(string(unitBytes), "serve --supervise --force") {
		t.Fatalf("expected --supervise --force in user unit:\n%s", string(unitBytes))
	}
	if _, statErr := os.Stat(staleSysUnit); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale system unit %s removed when user systemd available, err=%v", staleSysUnit, statErr)
	}
	if verifyCalls != 1 || verifyIsSys {
		t.Fatalf("expected verifyOrcaServiceFn called once with isSystemUnit=false, got calls=%d isSys=%v", verifyCalls, verifyIsSys)
	}

	// Symlink /usr/local/bin/orca harus kembali menunjuk wdev, dan ~/.local/bin/orca-ide menunjuk server CLI
	globalOrcaTarget, err := os.Readlink(filepath.Join(orcaGlobalBinDir, "orca"))
	if err != nil || globalOrcaTarget != wdevExecutable() {
		t.Fatalf("/usr/local/bin/orca -> %q (err=%v), want %q", globalOrcaTarget, err, wdevExecutable())
	}
	localOrcaIDETarget, err := os.Readlink(filepath.Join(home, ".local", "bin", "orca-ide"))
	if err != nil || !strings.Contains(localOrcaIDETarget, "orca-server-1.4.286-linux-x64") {
		t.Fatalf("~/.local/bin/orca-ide -> %q (err=%v), want server binary", localOrcaIDETarget, err)
	}
}

func TestControlOrcaServiceMigratesBrokenSystemUnitToUserUnitWhenAvailable(t *testing.T) {
	withIsolatedOrcaHost(t)
	orcaIsDebianHostFn = func() bool { return false }
	orcaServerBinaryFn = findOrcaServerBinary
	orcaSysUnitExistsFn = func() bool {
		_, err := os.Stat(filepath.Join(orcaSystemUnitDir, "orca.service"))
		return err == nil
	}

	home := t.TempDir()
	srvBin := filepath.Join(orcaServerDir, "orca-server-1.4.286-linux-x64", "bin", "orca-ide")
	if err := os.MkdirAll(filepath.Dir(srvBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srvBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sysUnit := filepath.Join(orcaSystemUnitDir, "orca.service")
	if err := os.WriteFile(sysUnit, []byte("[Unit]\nDescription=old\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "sudo"), []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "runuser"), []byte("#!/bin/sh\nwhile [ \"$#\" -gt 0 ]; do if [ \"$1\" = \"--\" ]; then shift; break; fi; shift; done; exec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	resolveOrcaUserFn = func() (string, string) { return "", home }
	userSystemdAvailableFn = func(context.Context, LogCallback, string, string) bool { return true }
	verifyIsSys := true
	verifyOrcaServiceFn = func(_ context.Context, _ string, _ string, isSys bool) error {
		verifyIsSys = isSys
		return nil
	}

	if err := ControlOrcaService(context.Background(), "start"); err != nil {
		t.Fatalf("ControlOrcaService error: %v", err)
	}
	if verifyIsSys {
		t.Fatal("expected migration to user unit (isSystemUnit=false)")
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "systemd", "user", "orca.service")); err != nil {
		t.Fatalf("expected user orca.service created: %v", err)
	}
	if _, err := os.Stat(sysUnit); !os.IsNotExist(err) {
		t.Fatalf("expected stale system unit removed, err=%v", err)
	}
}

func TestOrcaServiceActiveIgnoresSystemScreenReaderUnitWhenUserUnitAbsent(t *testing.T) {
	withIsolatedOrcaHost(t)
	cur, err := osuser.Current()
	if err != nil {
		t.Skipf("os/user.Current unavailable: %v", err)
	}
	home := t.TempDir()
	rtDir := filepath.Join(orcaRunUserRoot, cur.Uid)
	if err := os.MkdirAll(filepath.Join(rtDir, "systemd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rtDir, "systemd", "private"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fakeBin := t.TempDir()
	// Simulasikan /usr/lib/systemd/user/orca.service (GNOME screen reader) aktif walau unit user Orca ADE tidak ada
	if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if orcaServiceActive(context.Background(), cur.Username, home) {
		t.Fatal("orcaServiceActive should be false when ~/.config/systemd/user/orca.service does not exist")
	}
}

func TestEnsureOrcaSystemServiceUnitWrapsWithEnvWhenSELinuxEnforcing(t *testing.T) {
	withIsolatedOrcaHost(t)
	home := t.TempDir()
	srvBin := filepath.Join(orcaServerDir, "orca-server-1.4.286-linux-x64", "bin", "orca-ide")
	if err := os.MkdirAll(filepath.Dir(srvBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srvBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	orcaServerBinaryFn = findOrcaServerBinary
	selinuxEnforcingFn = func() bool { return true }
	orcaEnvBinaryFn = func() string { return "/usr/bin/env" }

	if err := ensureOrcaSystemServiceUnit(context.Background(), nil, "rhee", home); err != nil {
		t.Fatalf("ensureOrcaSystemServiceUnit error: %v", err)
	}

	unitBytes, err := os.ReadFile(filepath.Join(orcaSystemUnitDir, "orca.service"))
	if err != nil {
		t.Fatalf("read system unit error: %v", err)
	}
	wantExec := "ExecStart=/usr/bin/env " + filepath.Join(home, ".local", "bin", "orca-ide") + " serve --supervise --force"
	if !strings.Contains(string(unitBytes), wantExec) {
		t.Fatalf("expected SELinux bin_t env wrapper %q in unit:\n%s", wantExec, string(unitBytes))
	}
}

func TestUninstallThenReinstallOrcaHeadlessNonDebian(t *testing.T) {
	withIsolatedOrcaHost(t)
	orcaIsDebianHostFn = func() bool { return false }
	orcaServerBinaryFn = findOrcaServerBinary
	orcaUserUnitExistsFn = orcaUserUnitExists
	orcaSysUnitExistsFn = func() bool {
		_, err := os.Stat(filepath.Join(orcaSystemUnitDir, "orca.service"))
		return err == nil
	}

	home := t.TempDir()
	// Instalasi awal AppImage + unit user lama sebelum uninstall
	if err := os.MkdirAll(filepath.Dir(orcaAppImagePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orcaAppImagePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeOrcaMode(home, "", "headless"); err != nil {
		t.Fatal(err)
	}
	if err := ensureOrcaUserServiceUnit("", home); err != nil {
		t.Fatal(err)
	}

	fakeBin := t.TempDir()
	systemctlScript := "#!/bin/sh\nexit 0\n"
	sudoScript := "#!/bin/sh\nif [ \"$1\" = \"-n\" ]; then shift; fi\nexec \"$@\"\n"
	runuserScript := "#!/bin/sh\nwhile [ \"$#\" -gt 0 ]; do if [ \"$1\" = \"--\" ]; then shift; break; fi; shift; done; exec \"$@\"\n"
	for name, body := range map[string]string{
		"systemctl": systemctlScript,
		"sudo":      sudoScript,
		"runuser":   runuserScript,
	} {
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	resolveOrcaUserFn = func() (string, string) { return "", home }
	userSystemdAvailableFn = func(context.Context, LogCallback, string, string) bool { return true }
	fetchOrcaReleaseFn = func(context.Context, string) (string, []ghReleaseAsset, error) {
		return "v1.4.286", nil, nil
	}
	downloadOrcaFileFn = func(_ context.Context, _ string, dstPath string) error {
		writeFakeOrcaServerTarball(t, dstPath, "1.4.286")
		return nil
	}

	inst := &Installer{isDebian: false, pkgMgr: "other"}
	if err := inst.UninstallOrca(context.Background(), func(string) {}, false); err != nil {
		t.Fatalf("UninstallOrca error: %v", err)
	}
	if IsOrcaInstalled(home) {
		t.Fatal("expected IsOrcaInstalled=false after UninstallOrca")
	}

	if err := inst.InstallOrca(context.Background(), func(string) {}, "headless"); err != nil {
		t.Fatalf("InstallOrca headless after uninstall error: %v", err)
	}
	if !IsOrcaInstalled(home) {
		t.Fatal("expected IsOrcaInstalled=true after reinstall headless")
	}
	if got := DetectOrcaInstalledVersion(context.Background(), "", home); got != "1.4.286" {
		t.Fatalf("DetectOrcaInstalledVersion = %q, want 1.4.286", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "systemd", "user", "orca.service")); err != nil {
		t.Fatalf("expected user orca.service recreated after reinstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(orcaSystemUnitDir, "orca.service")); !os.IsNotExist(err) {
		t.Fatalf("did not expect system orca.service when user systemd available, err=%v", err)
	}
}

func TestHasOrcaWebClientAndHeadlessProvisioning(t *testing.T) {
	withIsolatedOrcaHost(t)
	orcaIsDebianHostFn = func() bool { return false }
	orcaServerBinaryFn = findOrcaServerBinary
	orcaUserUnitExistsFn = orcaUserUnitExists
	orcaSysUnitExistsFn = func() bool {
		_, err := os.Stat(filepath.Join(orcaSystemUnitDir, "orca.service"))
		return err == nil
	}

	home := t.TempDir()
	fakeBin := t.TempDir()
	systemctlScript := "#!/bin/sh\nexit 0\n"
	sudoScript := "#!/bin/sh\nif [ \"$1\" = \"-n\" ]; then shift; fi\nexec \"$@\"\n"
	runuserScript := "#!/bin/sh\nwhile [ \"$#\" -gt 0 ]; do if [ \"$1\" = \"--\" ]; then shift; break; fi; shift; done; exec \"$@\"\n"
	for name, body := range map[string]string{
		"systemctl": systemctlScript,
		"sudo":      sudoScript,
		"runuser":   runuserScript,
	} {
		if err := os.WriteFile(filepath.Join(fakeBin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	resolveOrcaUserFn = func() (string, string) { return "", home }
	userSystemdAvailableFn = func(context.Context, LogCallback, string, string) bool { return true }
	verifyOrcaServiceFn = func(context.Context, string, string, bool) error { return nil }
	ensureOrcaRuntimeDepsFn = func(context.Context, LogCallback, string) error { return nil }

	fetchOrcaReleaseFn = func(context.Context, string) (string, []ghReleaseAsset, error) {
		return "v1.4.286", []ghReleaseAsset{
			{Name: "orca-server-linux-x64.tar.gz", URL: "https://example.invalid/orca-server-linux-x64.tar.gz"},
			{Name: "orca-ide_1.4.286_amd64.deb", URL: "https://example.invalid/orca-ide_1.4.286_amd64.deb"},
		}, nil
	}
	downloadOrcaFileFn = func(_ context.Context, srcURL, dstPath string) error {
		if strings.HasSuffix(srcURL, ".tar.gz") {
			writeFakeOrcaServerTarball(t, dstPath, "1.4.286")
			return nil
		}
		return os.WriteFile(dstPath, []byte("fake-deb"), 0o644)
	}
	extractOrcaDebFn = func(_ *Installer, _ context.Context, _ LogCallback, _, destDir string) error {
		renDir := filepath.Join(destDir, "opt", "Orca", "resources", "app.asar.unpacked", "out", "renderer")
		if err := os.MkdirAll(filepath.Join(renDir, "assets"), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(renDir, "web-index.html"), []byte("<html><body>Orca Web</body></html>"), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(renDir, ".orca-web-client-files.json"), []byte(`["web-index.html","assets/app.js"]`), 0o644); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(renDir, "assets", "app.js"), []byte("console.log('ok')"), 0o644)
	}

	inst := &Installer{isDebian: false, pkgMgr: "dnf"}
	if HasOrcaWebClient(home) {
		t.Fatal("expected HasOrcaWebClient=false before install")
	}
	if err := inst.InstallOrca(context.Background(), func(string) {}, "headless"); err != nil {
		t.Fatalf("InstallOrca(headless) error: %v", err)
	}
	if !HasOrcaWebClient(home) {
		t.Fatal("expected HasOrcaWebClient=true after headless install with web client provisioning")
	}
	srvRoot := filepath.Join(orcaServerDir, "orca-server-1.4.286-linux-x64")
	if _, err := os.Stat(filepath.Join(srvRoot, "out", "web", "web-index.html")); err != nil {
		t.Fatalf("expected out/web/web-index.html in %s: %v", srvRoot, err)
	}
	if _, err := os.Stat(filepath.Join(srvRoot, "out", "web", "assets", "app.js")); err != nil {
		t.Fatalf("expected out/web/assets/app.js in %s: %v", srvRoot, err)
	}

	// Jika out/web terhapus pada instalasi headless versi yang sudah mutakhir, UpdateOrca harus memperbaikinya.
	if err := os.RemoveAll(filepath.Join(srvRoot, "out", "web")); err != nil {
		t.Fatal(err)
	}
	if HasOrcaWebClient(home) {
		t.Fatal("expected HasOrcaWebClient=false after removing out/web")
	}
	if err := inst.UpdateOrca(context.Background(), func(string) {}); err != nil {
		t.Fatalf("UpdateOrca repair out/web error: %v", err)
	}
	if !HasOrcaWebClient(home) {
		t.Fatal("expected HasOrcaWebClient=true after UpdateOrca repaired missing out/web")
	}
}
