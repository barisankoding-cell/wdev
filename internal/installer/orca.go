package installer

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	osuser "os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const defaultOrcaAppImagePath = "/usr/local/lib/orca-ide/orca.AppImage"

var (
	orcaAppImagePath       = defaultOrcaAppImagePath
	orcaGlobalBinDir       = "/usr/local/bin"
	orcaServerDir          = "/usr/local/lib/orca-server"
	orcaSystemUnitDir      = "/etc/systemd/system"
	orcaRunUserRoot        = "/run/user"
	orcaIsDebianHostFn     = isDebianHost
	orcaSystemFileExistsFn = fileExistsLocal
	orcaServerBinaryFn     = findOrcaServerBinary
	orcaRPMInstalledFn     = rpmIsInstalled
	orcaDesktopRunningFn   = isOrcaIDEProcessRunning
	forceQuitOrcaDesktopFn = forceQuitOrcaDesktopProcessesForReason
	relaunchOrcaDesktopFn  = relaunchOrcaDesktop
	resolveOrcaUserFn      = ResolveOrcaUser
	orcaUserUnitExistsFn   = orcaUserUnitExists
	orcaSysUnitExistsFn    = orcaSystemUnitExists
	userSystemdAvailableFn = ensureAndCheckUserSystemd
	ensureOrcaRuntimeDepsFn = ensureOrcaDebRuntimeDeps
	verifyOrcaServiceFn    = verifyOrcaServiceStarted
	fetchOrcaReleaseFn     = fetchGitHubLatestRelease
	downloadOrcaFileFn     = downloadFileCtx
	extractOrcaDebFn       = func(inst *Installer, ctx context.Context, cb LogCallback, debPath, destDir string) error {
		return inst.extractOrcaDeb(ctx, cb, debPath, destDir)
	}
	runOrcaRPMInstallFn = func(inst *Installer, ctx context.Context, cb LogCallback, pkgMgr, tmpRPM string) error {
		return inst.runCmd(ctx, cb, pkgMgr, "install", "-y", tmpRPM)
	}
	ensureOrcaServerWebClientFn = func(inst *Installer, ctx context.Context, cb LogCallback, serverRoot, version string, assets []ghReleaseAsset) error {
		return inst.ensureOrcaServerWebClient(ctx, cb, serverRoot, version, assets)
	}
	waitOrcaDesktopStartFn = waitForOrcaDesktopStart
	queryUserSystemdEnvFn  = queryUserSystemdEnvironment
	runOrcaSystemdRunFn    = runOrcaViaSystemdRun
	startDetachedOrcaFn    = startDetachedOrcaDesktopProcess
	selinuxEnforcingFn     = isSELinuxEnforcing
	orcaEnvBinaryFn        = findSystemEnvBinary
)

func isSELinuxEnforcing() bool {
	data, err := os.ReadFile("/sys/fs/selinux/enforce")
	return err == nil && strings.TrimSpace(string(data)) == "1"
}

func findSystemEnvBinary() string {
	for _, p := range []string{"/usr/bin/env", "/bin/env"} {
		if fileExistsLocal(p) {
			return p
		}
	}
	if p, err := exec.LookPath("env"); err == nil && fileExistsLocal(p) {
		return p
	}
	return ""
}

func isDebianHost() bool {
	_, _, isDebian := detectDistro()
	return isDebian
}

var orcaInstalledVerCache struct {
	mu      sync.Mutex
	key     string
	version string
}

// ResetOrcaVersionCache mengosongkan cache versi Orca lokal (mis. setelah uninstall).
func ResetOrcaVersionCache() {
	orcaInstalledVerCache.mu.Lock()
	orcaInstalledVerCache.key = ""
	orcaInstalledVerCache.version = ""
	orcaInstalledVerCache.mu.Unlock()
	SetOrcaVersionCache("")
}

func parseOrcaVersionString(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		candidate := strings.TrimPrefix(fields[len(fields)-1], "v")
		if isSemverLike(candidate) {
			return candidate
		}
	}
	return ""
}

func isSemverLike(s string) bool {
	parts := strings.Split(strings.SplitN(s, "-", 2)[0], ".")
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts[:2] {
		if p == "" {
			return false
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func isWdevBinaryLink(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	base := filepath.Base(resolved)
	return base == "wdev"
}

func runOrcaVersionProbe(ctx context.Context, user, home, bin string) string {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var cmd *exec.Cmd
	if os.Geteuid() == 0 && user != "" && user != "root" {
		cmd = exec.CommandContext(probeCtx, "runuser", "-u", user, "--", bin, "--version")
	} else {
		cmd = exec.CommandContext(probeCtx, bin, "--version")
	}
	env := append(os.Environ(), "HOME="+home)
	if user != "" {
		env = append(env, "USER="+user, "LOGNAME="+user)
	}
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return parseOrcaVersionString(string(out))
}

// DetectOrcaInstalledVersion mendeteksi versi Orca ADE yang terpasang pada semua distro
// (Debian .deb ekstrak, Fedora/RHEL AppImage/RPM, maupun Headless Server tarball)
// tanpa mengeksekusi Electron AppImage sebagai root agar tidak crash.
func DetectOrcaInstalledVersion(ctx context.Context, user, home string) string {
	// 1. Paket RPM resmi bila terpasang
	if orcaRPMInstalledFn(ctx, "orca-ide") {
		if out, err := exec.CommandContext(ctx, "rpm", "-q", "--qf", "%{VERSION}", "orca-ide").Output(); err == nil {
			if ver := parseOrcaVersionString(string(out)); ver != "" {
				return ver
			}
		}
	}

	// 2. Kandidat biner / AppImage terpasang sesuai prioritas platform
	var candidates []string
	appendSystemCandidates := func() {
		preferServer := !orcaIsDebianHostFn() && home != "" && readOrcaMode(home) == "headless"
		if preferServer {
			if srvBin := orcaServerBinaryFn(); srvBin != "" {
				candidates = append(candidates, srvBin)
			}
		}
		if orcaSystemFileExistsFn(orcaAppImagePath) {
			candidates = append(candidates, orcaAppImagePath)
		}
		if !preferServer {
			if srvBin := orcaServerBinaryFn(); srvBin != "" {
				candidates = append(candidates, srvBin)
			}
		}
	}
	if !orcaIsDebianHostFn() {
		appendSystemCandidates()
	}
	if realCLI := orcaRealCLI(home); realCLI != "" {
		candidates = append(candidates, realCLI)
	}
	if orcaIsDebianHostFn() {
		appendSystemCandidates()
	}
	for _, p := range []string{
		"/opt/Orca/resources/bin/orca-ide",
		"/opt/orca-ide/resources/bin/orca-ide",
		filepath.Join(orcaGlobalBinDir, "orca"),
		filepath.Join(home, ".config", "orca", "cli", "bin", "orca"),
	} {
		if orcaSystemFileExistsFn(p) && !isWdevBinaryLink(p) {
			candidates = append(candidates, p)
		}
	}

	seen := make(map[string]bool, len(candidates))
	for _, bin := range candidates {
		if bin == "" || seen[bin] {
			continue
		}
		seen[bin] = true
		fi, err := os.Stat(bin)
		if err != nil {
			continue
		}
		cacheKey := fmt.Sprintf("%s|%d|%d", bin, fi.Size(), fi.ModTime().UnixNano())

		orcaInstalledVerCache.mu.Lock()
		if orcaInstalledVerCache.key == cacheKey && orcaInstalledVerCache.version != "" {
			cached := orcaInstalledVerCache.version
			orcaInstalledVerCache.mu.Unlock()
			return cached
		}
		orcaInstalledVerCache.mu.Unlock()

		// Cek file marker versi milik wdev bila cocok
		markerPath := filepath.Join(filepath.Dir(bin), ".wdev-version")
		if data, mErr := os.ReadFile(markerPath); mErr == nil {
			if ver := parseOrcaVersionString(string(data)); ver != "" {
				orcaInstalledVerCache.mu.Lock()
				orcaInstalledVerCache.key = cacheKey
				orcaInstalledVerCache.version = ver
				orcaInstalledVerCache.mu.Unlock()
				return ver
			}
		}

		if ver := runOrcaVersionProbe(ctx, user, home, bin); ver != "" {
			orcaInstalledVerCache.mu.Lock()
			orcaInstalledVerCache.key = cacheKey
			orcaInstalledVerCache.version = ver
			orcaInstalledVerCache.mu.Unlock()
			return ver
		}
	}
	return ""
}

func fileExistsLocal(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

func findOrcaServerBinary() string {
	return findOrcaServerBinaryIn(orcaServerDir)
}

func findOrcaServerBinaryIn(installDir string) string {
	if _, err := os.Stat(installDir); err != nil {
		return ""
	}
	var fallback string
	var preferred string
	_ = filepath.WalkDir(installDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if name != "orca-ide" && name != "orca" {
			return nil
		}
		if filepath.Base(filepath.Dir(path)) == "bin" {
			preferred = path
			return filepath.SkipAll
		}
		if fallback == "" {
			fallback = path
		}
		return nil
	})
	if preferred != "" {
		return preferred
	}
	return fallback
}

// IsOrcaInstalled memastikan biner Orca ADE benar-benar terpasang (bukan sekadar
// direktori konfigurasi ~/.config/orca atau symlink launcher wdev yang tersisa).
func IsOrcaInstalled(home string) bool {
	if home != "" {
		if orcaRealCLI(home) != "" || orcaAppBinary(home) != "" {
			return true
		}
	}
	if orcaSystemFileExistsFn(orcaAppImagePath) {
		return true
	}
	if orcaServerBinaryFn() != "" {
		return true
	}
	for _, p := range []string{
		"/opt/Orca/resources/bin/orca-ide",
		"/opt/Orca/orca-ide",
		"/opt/orca-ide/resources/bin/orca-ide",
		filepath.Join(orcaGlobalBinDir, "orca"),
		filepath.Join(orcaGlobalBinDir, "orca-ide"),
		"/usr/bin/orca-ide",
	} {
		if orcaSystemFileExistsFn(p) && !isWdevBinaryLink(p) {
			return true
		}
	}
	return false
}

const orcaGitHubRepo = "stablyai/orca"

// Orca ADE di Debian dipasang dari paket .deb resmi lalu diekstrak ke ruang user.
// Pendekatan ini tidak membutuhkan dpkg/apt dan tidak bertabrakan dengan paket
// sistem, tetapi tetap memakai arti .deb resmi yang sama dengan rilis GitHub.

func orcaInstallDir(home string) string {
	return filepath.Join(home, ".local", "lib", "orca-ide")
}

func orcaModeFile(home string) string {
	return filepath.Join(home, ".config", "orca", ".mode")
}

func readOrcaMode(home string) string {
	if data, err := os.ReadFile(orcaModeFile(home)); err == nil {
		if mode := strings.TrimSpace(string(data)); mode == "desktop" || mode == "headless" {
			return mode
		}
	}
	return "headless"
}

func writeOrcaMode(home, user, mode string) error {
	path := orcaModeFile(home)
	cfgDir := filepath.Dir(path)
	if err := ensureUserDir(user, home, cfgDir); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(mode+"\n"), 0o644); err != nil {
		return err
	}
	chownPath(user, cfgDir)
	return nil
}

func chownPath(user string, paths ...string) {
	if os.Geteuid() != 0 || user == "" || user == "root" {
		return
	}
	args := append([]string{"-R", user + ":"}, paths...)
	_ = exec.Command("chown", args...).Run()
}

// ensureUserDir membuat direktori di bawah home user target dan memastikan
// direktori baru (maupun induk di dalam home yang terlanjur milik root) menjadi milik user.
func ensureUserDir(user, home, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if os.Geteuid() != 0 || user == "" || user == "root" || home == "" {
		return nil
	}
	u, err := osuser.Lookup(user)
	if err != nil {
		return nil
	}
	uid, uErr := strconv.Atoi(u.Uid)
	gid, gErr := strconv.Atoi(u.Gid)
	if uErr != nil || gErr != nil {
		return nil
	}
	cleanHome := filepath.Clean(home)
	cur := filepath.Clean(dir)
	for cur != cleanHome && strings.HasPrefix(cur, cleanHome+string(filepath.Separator)) {
		if fi, statErr := os.Lstat(cur); statErr == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid == 0 {
				_ = os.Lchown(cur, uid, gid)
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

// ResolveOrcaUser menentukan user pemilik instalasi Orca ADE. Saat wdev
// berjalan sebagai root (systemd), SUDO_USER kosong, sehingga instalasi milik
// user desktop harus dideteksi dari home yang memiliki ~/.local/lib/orca-ide.
func ResolveOrcaUser() (string, string) {
	if sudoUser := strings.TrimSpace(os.Getenv("SUDO_USER")); sudoUser != "" && sudoUser != "root" {
		if u, err := osuser.Lookup(sudoUser); err == nil && u.HomeDir != "" {
			return u.Username, u.HomeDir
		}
	}
	if u, err := osuser.Current(); err == nil && u.Uid != "0" && u.HomeDir != "" {
		return u.Username, u.HomeDir
	}

	homes, _ := filepath.Glob("/home/*")
	bestHome := ""
	var bestTime time.Time
	for _, home := range homes {
		if fi, err := os.Stat(filepath.Join(home, ".local", "lib", "orca-ide")); err == nil && fi.IsDir() {
			if fi.ModTime().After(bestTime) {
				bestTime = fi.ModTime()
				bestHome = home
			}
		} else if fi, err := os.Stat(filepath.Join(home, ".config", "orca")); err == nil && fi.IsDir() {
			if fi.ModTime().After(bestTime) {
				bestTime = fi.ModTime()
				bestHome = home
			}
		}
	}
	if bestHome != "" {
		base := filepath.Base(bestHome)
		if u, err := osuser.Lookup(base); err == nil {
			return u.Username, u.HomeDir
		}
		return base, bestHome
	}

	// Fallback: user non-sistem pertama (uid >= 1000).
	if users, err := osuser.LookupId("1000"); err == nil && users.HomeDir != "" {
		return users.Username, users.HomeDir
	}
	return ResolveTargetUserAndHome()
}

// findOrcaBinary mencari biner utama Orca di dalam direktori aplikasi.
func findOrcaBinary(appDir string) string {
	for _, rel := range []string{
		filepath.Join("resources", "bin", "orca-ide"),
		"orca-ide",
	} {
		p := filepath.Join(appDir, rel)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	if _, err := os.Stat(appDir); err != nil {
		return ""
	}
	found := ""
	_ = filepath.WalkDir(appDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		if d.Name() == "orca-ide" {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// findExtractedOrcaDir menentukan root aplikasi hasil ekstraksi .deb.
func findExtractedOrcaDir(extractDir string) string {
	for _, rel := range []string{
		filepath.Join("opt", "Orca"),
		filepath.Join("opt", "orca-ide"),
		filepath.Join("opt", "orca"),
		filepath.Join("opt", "Orca ADE"),
	} {
		p := filepath.Join(extractDir, rel)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return p
		}
	}
	appDir := ""
	_ = filepath.WalkDir(extractDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || !d.IsDir() {
			return nil
		}
		if d.Name() == "resources" {
			appDir = filepath.Dir(path)
			return filepath.SkipAll
		}
		return nil
	})
	return appDir
}

func orcaBinaryVersion(ctx context.Context, user, home, appDir string) string {
	bin := findOrcaBinary(appDir)
	if bin == "" {
		return ""
	}
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(bin), ".wdev-version")); err == nil {
		if ver := parseOrcaVersionString(string(data)); ver != "" {
			return ver
		}
	}
	return runOrcaVersionProbe(ctx, user, home, bin)
}

func userSystemdRuntimeDir(user string) string {
	uid := ""
	if user != "" {
		if u, err := osuser.Lookup(user); err == nil && u.Uid != "" {
			uid = u.Uid
		}
	} else if uidNum := os.Getuid(); uidNum > 0 {
		uid = strconv.Itoa(uidNum)
	}
	if uid != "" {
		rt := filepath.Join(orcaRunUserRoot, uid)
		if fi, statErr := os.Stat(rt); statErr == nil && fi.IsDir() {
			return rt
		}
	}
	if os.Geteuid() != 0 {
		cur, err := osuser.Current()
		if user == "" || (err == nil && cur.Username == user) {
			if curRT := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); curRT != "" {
				if fi, statErr := os.Stat(curRT); statErr == nil && fi.IsDir() {
					return curRT
				}
			}
		}
	}
	return ""
}

func hasUserSystemdSocket(runtimeDir string) bool {
	if runtimeDir == "" {
		return false
	}
	for _, rel := range []string{
		filepath.Join("systemd", "private"),
		"bus",
	} {
		if _, err := os.Stat(filepath.Join(runtimeDir, rel)); err == nil {
			return true
		}
	}
	return false
}

func userSystemctlEnv(user, home string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") ||
			strings.HasPrefix(kv, "USER=") ||
			strings.HasPrefix(kv, "LOGNAME=") ||
			strings.HasPrefix(kv, "XDG_RUNTIME_DIR=") ||
			strings.HasPrefix(kv, "DBUS_SESSION_BUS_ADDRESS=") {
			continue
		}
		env = append(env, kv)
	}
	if home != "" {
		env = append(env, "HOME="+home)
	}
	if user != "" {
		env = append(env, "USER="+user, "LOGNAME="+user)
	}
	if runtimeDir := userSystemdRuntimeDir(user); runtimeDir != "" {
		env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
		if _, busErr := os.Stat(filepath.Join(runtimeDir, "bus")); busErr == nil {
			env = append(env, "DBUS_SESSION_BUS_ADDRESS=unix:path="+filepath.Join(runtimeDir, "bus"))
		}
	}
	return env
}

func buildRunAsUserCmd(ctx context.Context, user, home, name string, args ...string) *exec.Cmd {
	env := userSystemctlEnv(user, home)
	var cmd *exec.Cmd
	if os.Geteuid() == 0 && user != "" && user != "root" {
		// Teruskan XDG_RUNTIME_DIR/DBUS_SESSION_BUS_ADDRESS lewat `env` setelah PAM runuser
		// agar tidak terhapus oleh konfigurasi PAM distro.
		var fwdEnv []string
		for _, kv := range env {
			if strings.HasPrefix(kv, "XDG_RUNTIME_DIR=") || strings.HasPrefix(kv, "DBUS_SESSION_BUS_ADDRESS=") {
				fwdEnv = append(fwdEnv, kv)
			}
		}
		runArgs := []string{"-u", user, "--"}
		if len(fwdEnv) > 0 {
			runArgs = append(runArgs, "env")
			runArgs = append(runArgs, fwdEnv...)
		}
		runArgs = append(runArgs, name)
		runArgs = append(runArgs, args...)
		cmd = exec.CommandContext(ctx, "runuser", runArgs...)
		if home != "" {
			cmd.Dir = home
		} else {
			cmd.Dir = "/"
		}
	} else {
		cmd = exec.CommandContext(ctx, name, args...)
	}
	cmd.Env = env
	return cmd
}

// ensureUserSystemdSession mengaktifkan linger dan memastikan systemd user bus
// milik user target aktif sebelum menjalankan systemctl --user.
func ensureUserSystemdSession(ctx context.Context, cb LogCallback, user string) bool {
	if user == "root" {
		return false
	}
	if os.Geteuid() != 0 {
		return hasUserSystemdSocket(userSystemdRuntimeDir(user))
	}
	if user == "" {
		return false
	}
	u, err := osuser.Lookup(user)
	if err != nil || u.Uid == "" {
		return false
	}
	runtimeDir := filepath.Join(orcaRunUserRoot, u.Uid)
	if _, statErr := os.Stat(filepath.Join("/var/lib/systemd/linger", user)); statErr != nil {
		linger := exec.CommandContext(ctx, "loginctl", "enable-linger", user)
		if out, lErr := linger.CombinedOutput(); lErr != nil && cb != nil {
			cb(fmt.Sprintf("[WARN] loginctl enable-linger %s: %v (%s)", user, lErr, strings.TrimSpace(string(out))))
		}
	}
	if hasUserSystemdSocket(runtimeDir) {
		return true
	}
	if startErr := exec.CommandContext(ctx, "systemctl", "start", "user@"+u.Uid+".service").Run(); startErr != nil && !hasUserSystemdSocket(runtimeDir) {
		return false
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if hasUserSystemdSocket(runtimeDir) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
	return hasUserSystemdSocket(runtimeDir)
}

func isUserSystemdReachable(ctx context.Context, user, home string) bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	if !hasUserSystemdSocket(userSystemdRuntimeDir(user)) {
		return false
	}
	qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return buildRunAsUserCmd(qCtx, user, home, "systemctl", "--user", "show-environment").Run() == nil
}

func ensureAndCheckUserSystemd(ctx context.Context, cb LogCallback, user, home string) bool {
	if !ensureUserSystemdSession(ctx, cb, user) {
		return false
	}
	return isUserSystemdReachable(ctx, user, home)
}

// runAsUser menjalankan perintah sebagai user target (mis. systemctl --user).
func runAsUser(ctx context.Context, cb LogCallback, user, home, name string, args ...string) error {
	if cb != nil {
		cb(fmt.Sprintf("==> [%s] %s %s", user, name, strings.Join(args, " ")))
	}
	cmd := buildRunAsUserCmd(ctx, user, home, name, args...)
	out, err := cmd.CombinedOutput()
	outStr := strings.TrimSpace(string(out))
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line != "" && cb != nil {
			cb(line)
		}
	}
	if err != nil {
		if outStr != "" {
			return fmt.Errorf("%s %s gagal: %s", name, strings.Join(args, " "), outStr)
		}
		return err
	}
	return nil
}

func runOrcaPrivilegedCmd(ctx context.Context, cb LogCallback, extraEnv []string, name string, args ...string) ([]byte, error) {
	if cb != nil {
		prefix := ""
		if os.Geteuid() != 0 {
			prefix = "[sudo] "
		}
		cb(fmt.Sprintf("==> %s%s %s", prefix, name, strings.Join(args, " ")))
	}
	var cmd *exec.Cmd
	if os.Geteuid() == 0 {
		cmd = exec.CommandContext(ctx, name, args...)
		if len(extraEnv) > 0 {
			cmd.Env = append(os.Environ(), extraEnv...)
		}
	} else if len(extraEnv) > 0 {
		sudoArgs := append([]string{"env"}, extraEnv...)
		sudoArgs = append(sudoArgs, name)
		sudoArgs = append(sudoArgs, args...)
		cmd = exec.CommandContext(ctx, "sudo", sudoArgs...)
	} else {
		cmd = exec.CommandContext(ctx, "sudo", append([]string{name}, args...)...)
	}
	out, err := cmd.CombinedOutput()
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line != "" && cb != nil {
			cb(line)
		}
	}
	return out, err
}

var orcaSharedLibPackages = map[string][]string{
	"libglib-2.0.so.0":       {"libglib2.0-0t64", "libglib2.0-0"},
	"libgobject-2.0.so.0":    {"libglib2.0-0t64", "libglib2.0-0"},
	"libgio-2.0.so.0":        {"libglib2.0-0t64", "libglib2.0-0"},
	"libnspr4.so":            {"libnspr4"},
	"libnss3.so":             {"libnss3"},
	"libnssutil3.so":         {"libnss3"},
	"libsmime3.so":           {"libnss3"},
	"libatk-1.0.so.0":        {"libatk1.0-0t64", "libatk1.0-0"},
	"libatk-bridge-2.0.so.0": {"libatk-bridge2.0-0t64", "libatk-bridge2.0-0"},
	"libcups.so.2":           {"libcups2t64", "libcups2"},
	"libdbus-1.so.3":         {"libdbus-1-3"},
	"libcairo.so.2":          {"libcairo2"},
	"libgtk-3.so.0":          {"libgtk-3-0t64", "libgtk-3-0"},
	"libpango-1.0.so.0":      {"libpango-1.0-0"},
	"libpangocairo-1.0.so.0": {"libpangocairo-1.0-0"},
	"libX11.so.6":            {"libx11-6"},
	"libX11-xcb.so.1":        {"libx11-xcb1"},
	"libXcomposite.so.1":     {"libxcomposite1"},
	"libXdamage.so.1":        {"libxdamage1"},
	"libXext.so.6":           {"libxext6"},
	"libXfixes.so.3":         {"libxfixes3"},
	"libXrandr.so.2":         {"libxrandr2"},
	"libgbm.so.1":            {"libgbm1"},
	"libdrm.so.2":            {"libdrm2"},
	"libexpat.so.1":          {"libexpat1"},
	"libxcb.so.1":            {"libxcb1"},
	"libxkbcommon.so.0":      {"libxkbcommon0"},
	"libxshmfence.so.1":      {"libxshmfence1"},
	"libudev.so.1":           {"libudev1"},
	"libasound.so.2":         {"libasound2t64", "libasound2"},
	"libatspi.so.0":          {"libatspi2.0-0t64", "libatspi2.0-0"},
}

func parseMissingSharedLibs(lddOut string) []string {
	if strings.Contains(lddOut, "not a dynamic executable") || strings.Contains(lddOut, "statically linked") {
		return nil
	}
	var missing []string
	seen := make(map[string]bool)
	for _, line := range strings.Split(lddOut, "\n") {
		if !strings.Contains(line, "=> not found") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 && !seen[fields[0]] {
			seen[fields[0]] = true
			missing = append(missing, fields[0])
		}
	}
	return missing
}

func findMissingSharedLibs(ctx context.Context, bin string) ([]string, error) {
	lddPath, err := exec.LookPath("ldd")
	if err != nil || bin == "" {
		return nil, nil
	}
	out, _ := exec.CommandContext(ctx, lddPath, bin).CombinedOutput()
	return parseMissingSharedLibs(string(out)), nil
}

func parseAptPolicyCandidates(raw string) map[string]bool {
	available := make(map[string]bool)
	curPkg := ""
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") && strings.HasSuffix(line, ":") {
			curPkg = strings.TrimSuffix(line, ":")
			continue
		}
		trimmed := strings.TrimSpace(line)
		if curPkg != "" && strings.HasPrefix(trimmed, "Candidate:") {
			cand := strings.TrimSpace(strings.TrimPrefix(trimmed, "Candidate:"))
			if cand != "" && cand != "(none)" {
				available[curPkg] = true
			}
		}
	}
	return available
}

func resolveOrcaSharedLibPackages(missingLibs []string, available map[string]bool) []string {
	var pkgs []string
	seenGroup := make(map[string]bool)
	seenPkg := make(map[string]bool)
	for _, lib := range missingLibs {
		group := orcaSharedLibPackages[lib]
		if len(group) == 0 {
			continue
		}
		key := strings.Join(group, "|")
		if seenGroup[key] {
			continue
		}
		seenGroup[key] = true
		for _, cand := range group {
			if available[cand] {
				if !seenPkg[cand] {
					seenPkg[cand] = true
					pkgs = append(pkgs, cand)
				}
				break
			}
		}
	}
	return pkgs
}

func queryAptAvailablePackages(ctx context.Context, candidates []string) map[string]bool {
	if len(candidates) == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, "apt-cache", append([]string{"policy"}, candidates...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseAptPolicyCandidates(string(out))
}

// ensureOrcaDebRuntimeDeps memasang shared library runtime Electron yang dibutuhkan
// oleh biner Orca hasil ekstraksi .deb pada Debian/Ubuntu minimal.
func ensureOrcaDebRuntimeDeps(ctx context.Context, cb LogCallback, home string) error {
	if !orcaIsDebianHostFn() || home == "" {
		return nil
	}
	if _, err := exec.LookPath("apt-get"); err != nil {
		return nil
	}
	bin := orcaAppBinary(home)
	if bin == "" {
		return nil
	}
	missing, err := findMissingSharedLibs(ctx, bin)
	if err != nil || len(missing) == 0 {
		return err
	}

	var allCandidates []string
	seenCand := make(map[string]bool)
	for _, lib := range missing {
		for _, cand := range orcaSharedLibPackages[lib] {
			if !seenCand[cand] {
				seenCand[cand] = true
				allCandidates = append(allCandidates, cand)
			}
		}
	}
	if len(allCandidates) == 0 {
		return fmt.Errorf("shared library Orca tidak ditemukan (%s)", strings.Join(missing, ", "))
	}

	if cb != nil {
		cb(fmt.Sprintf("==> Memasang %d dependensi runtime shared library untuk Orca ADE...", len(missing)))
	}
	available := queryAptAvailablePackages(ctx, allCandidates)
	pkgs := resolveOrcaSharedLibPackages(missing, available)
	if len(pkgs) == 0 {
		_, _ = runOrcaPrivilegedCmd(ctx, cb, []string{"DEBIAN_FRONTEND=noninteractive"}, "apt-get", "update", "-qq")
		available = queryAptAvailablePackages(ctx, allCandidates)
		pkgs = resolveOrcaSharedLibPackages(missing, available)
	}
	if len(pkgs) == 0 {
		return fmt.Errorf("paket dependensi Orca tidak ditemukan di repositori apt (%s)", strings.Join(missing, ", "))
	}

	installArgs := append([]string{"install", "-y", "--no-install-recommends"}, pkgs...)
	if out, instErr := runOrcaPrivilegedCmd(ctx, cb, []string{"DEBIAN_FRONTEND=noninteractive"}, "apt-get", installArgs...); instErr != nil {
		_, _ = runOrcaPrivilegedCmd(ctx, cb, []string{"DEBIAN_FRONTEND=noninteractive"}, "apt-get", "update", "-qq")
		if out2, retryErr := runOrcaPrivilegedCmd(ctx, cb, []string{"DEBIAN_FRONTEND=noninteractive"}, "apt-get", installArgs...); retryErr != nil {
			errMsg := strings.TrimSpace(string(out2))
			if errMsg == "" {
				errMsg = strings.TrimSpace(string(out))
			}
			return fmt.Errorf("gagal memasang dependensi runtime Orca (%s): %s", strings.Join(pkgs, " "), errMsg)
		}
	}

	stillMissing, _ := findMissingSharedLibs(ctx, bin)
	if len(stillMissing) > 0 {
		return fmt.Errorf("shared library Orca masih belum lengkap setelah instalasi: %s", strings.Join(stillMissing, ", "))
	}
	return nil
}

func inspectOrcaSystemdProps(ctx context.Context, user, home string, isSystemUnit bool) (activeState, subState, execStatus string, err error) {
	args := []string{"show", "orca.service", "--property=ActiveState,SubState,ExecMainStatus"}
	var out []byte
	if isSystemUnit {
		out, err = exec.CommandContext(ctx, "systemctl", args...).Output()
		if err != nil && os.Geteuid() != 0 {
			out, err = exec.CommandContext(ctx, "sudo", append([]string{"-n", "systemctl"}, args...)...).Output()
		}
	} else {
		out, err = buildRunAsUserCmd(ctx, user, home, "systemctl", append([]string{"--user"}, args...)...).Output()
	}
	if err != nil {
		return "", "", "", err
	}
	props := parseSystemctlEnvOutput(string(out))
	return strings.TrimSpace(props["ActiveState"]), strings.TrimSpace(props["SubState"]), strings.TrimSpace(props["ExecMainStatus"]), nil
}

func readOrcaFailureLog(ctx context.Context, user, home string, isSystemUnit bool) string {
	jCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	args := []string{"-u", "orca.service", "-n", "6", "--no-pager", "-o", "cat"}
	var out []byte
	var err error
	if isSystemUnit {
		if os.Geteuid() == 0 {
			out, err = exec.CommandContext(jCtx, "journalctl", args...).Output()
		} else {
			out, err = exec.CommandContext(jCtx, "sudo", append([]string{"-n", "journalctl"}, args...)...).Output()
		}
	} else {
		out, err = buildRunAsUserCmd(jCtx, user, home, "journalctl", append([]string{"--user"}, args...)...).Output()
	}
	if err != nil {
		return ""
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, " | ")
}

func verifyOrcaServiceStarted(ctx context.Context, user, home string, isSystemUnit bool) error {
	const totalChecks = 4
	const stepWait = 300 * time.Millisecond
	for i := 0; i < totalChecks; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(stepWait):
		}

		activeState, subState, execStatus, err := inspectOrcaSystemdProps(ctx, user, home, isSystemUnit)
		if err != nil {
			active := false
			if isSystemUnit {
				active = isSystemOrcaServiceActive(ctx)
			} else {
				active = orcaServiceActive(ctx, user, home)
			}
			if !active && i == totalChecks-1 {
				return fmt.Errorf("orca.service gagal tetap aktif setelah dijalankan")
			}
			if active && i == totalChecks-1 {
				return nil
			}
			continue
		}

		if activeState == "failed" || activeState == "inactive" || subState == "auto-restart" {
			detail := readOrcaFailureLog(ctx, user, home, isSystemUnit)
			msg := fmt.Sprintf("orca.service gagal tetap berjalan (state=%s/%s", activeState, subState)
			if execStatus != "" && execStatus != "0" {
				msg += ", exit=" + execStatus
			}
			msg += ")"
			if detail != "" {
				msg += ": " + detail
			}
			return fmt.Errorf("%s", msg)
		}
		if activeState == "active" && subState == "running" && i == totalChecks-1 {
			return nil
		}
	}

	activeState, subState, execStatus, err := inspectOrcaSystemdProps(ctx, user, home, isSystemUnit)
	if err == nil && (activeState != "active" || subState == "auto-restart") {
		detail := readOrcaFailureLog(ctx, user, home, isSystemUnit)
		msg := fmt.Sprintf("orca.service tidak aktif (state=%s/%s", activeState, subState)
		if execStatus != "" && execStatus != "0" {
			msg += ", exit=" + execStatus
		}
		msg += ")"
		if detail != "" {
			msg += ": " + detail
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func runOrcaSystemctl(ctx context.Context, cb LogCallback, args ...string) error {
	if cb != nil {
		cb("==> systemctl " + strings.Join(args, " "))
	}
	var cmd *exec.Cmd
	if os.Geteuid() == 0 {
		cmd = exec.CommandContext(ctx, "systemctl", args...)
	} else {
		cmd = exec.CommandContext(ctx, "sudo", append([]string{"systemctl"}, args...)...)
	}
	out, err := cmd.CombinedOutput()
	outStr := strings.TrimSpace(string(out))
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line != "" && cb != nil {
			cb(line)
		}
	}
	if err != nil {
		if outStr != "" {
			return fmt.Errorf("systemctl %s gagal: %s", strings.Join(args, " "), outStr)
		}
		return err
	}
	return nil
}

func writeOrcaSystemUnitFile(ctx context.Context, cb LogCallback, dstPath string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err == nil {
		if err := os.WriteFile(dstPath, content, 0o644); err == nil {
			return nil
		}
	} else if os.Geteuid() == 0 {
		return err
	}
	tmpFile, err := os.CreateTemp("", "wdev-orca-unit-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)
	if _, err := tmpFile.Write(content); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if cb != nil {
		cb("==> [sudo] install -D -m 0644 " + dstPath)
	}
	out, err := exec.CommandContext(ctx, "sudo", "install", "-D", "-m", "0644", tmpPath, dstPath).CombinedOutput()
	if err != nil {
		if outStr := strings.TrimSpace(string(out)); outStr != "" {
			return fmt.Errorf("gagal menulis %s: %s", dstPath, outStr)
		}
		return err
	}
	return nil
}

func orcaUserUnitExists(home string) bool {
	_, err := os.Stat(filepath.Join(home, ".config", "systemd", "user", "orca.service"))
	return err == nil
}

func orcaSystemUnitExists() bool {
	for _, p := range []string{
		filepath.Join(orcaSystemUnitDir, "orca.service"),
		"/usr/lib/systemd/system/orca.service",
		"/lib/systemd/system/orca.service",
	} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func isSystemOrcaServiceActive(ctx context.Context) bool {
	return exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", "orca.service").Run() == nil
}

func stopOrcaService(ctx context.Context, cb LogCallback, user, home string) {
	if home != "" && orcaUserUnitExistsFn(home) && isUserSystemdReachable(ctx, user, home) {
		_ = runAsUser(ctx, cb, user, home, "systemctl", "--user", "stop", "orca.service")
	}
	if orcaSysUnitExistsFn() {
		_ = runOrcaSystemctl(ctx, cb, "stop", "orca.service")
	}
}

func startOrcaService(ctx context.Context, cb LogCallback, user, home string, useUserUnit bool) error {
	if home != "" && IsOrcaInstalled(home) {
		if err := ensureOrcaRuntimeDepsFn(ctx, cb, home); err != nil {
			return err
		}
	}
	if useUserUnit && !orcaSysUnitExistsFn() {
		if userSystemdAvailableFn(ctx, cb, user, home) {
			if err := orcaUserSystemctl(ctx, cb, user, home, "start", "orca.service"); err != nil {
				return err
			}
			return verifyOrcaServiceFn(ctx, user, home, false)
		}
		if home != "" && IsOrcaInstalled(home) {
			return startOrcaViaSystemUnitFallback(ctx, cb, user, home, "start")
		}
		if err := orcaUserSystemctl(ctx, cb, user, home, "start", "orca.service"); err != nil {
			return err
		}
		return verifyOrcaServiceFn(ctx, user, home, false)
	}
	if err := runOrcaSystemctl(ctx, cb, "start", "orca.service"); err != nil {
		return err
	}
	return verifyOrcaServiceFn(ctx, user, home, true)
}

// wdevExecutable menentukan biner wdev yang dipakai untuk symlink helper Orca.
func wdevExecutable() string {
	if _, err := os.Stat("/usr/local/bin/wdev"); err == nil {
		return "/usr/local/bin/wdev"
	}
	exe, err := os.Executable()
	if err != nil {
		return "wdev"
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe
}

var (
	orcaRPMAppPaths = []string{
		"/opt/Orca/orca-ide",
		"/opt/orca-ide/orca-ide",
		"/usr/bin/orca-ide",
	}
	orcaRPMCLIPaths = []string{
		"/opt/Orca/resources/bin/orca-ide",
		"/opt/orca-ide/resources/bin/orca-ide",
		"/usr/bin/orca-ide",
	}
	orcaFallbackAppPaths = []string{
		"/opt/Orca/orca-ide",
		"/opt/orca-ide/orca-ide",
		"/usr/bin/orca-ide",
	}
	orcaFallbackCLIPaths = []string{
		"/opt/Orca/resources/bin/orca-ide",
		"/opt/orca-ide/resources/bin/orca-ide",
	}
)

func firstNonWdevSystemFile(paths []string) string {
	for _, p := range paths {
		if orcaSystemFileExistsFn(p) && !isWdevBinaryLink(p) {
			return p
		}
	}
	return ""
}

func resolveOrcaBinary(home, localRel string, includeServer bool, rpmPaths, fallbackPaths []string) string {
	localBin := ""
	if home != "" {
		p := filepath.Join(orcaInstallDir(home), localRel)
		if fileExistsLocal(p) {
			localBin = p
		}
	}
	if orcaIsDebianHostFn() && localBin != "" {
		return localBin
	}
	if includeServer && !orcaIsDebianHostFn() && home != "" && readOrcaMode(home) == "headless" {
		if srvBin := orcaServerBinaryFn(); srvBin != "" {
			return srvBin
		}
	}
	if !orcaIsDebianHostFn() && orcaRPMInstalledFn(context.Background(), "orca-ide") {
		if p := firstNonWdevSystemFile(rpmPaths); p != "" {
			return p
		}
	}
	if orcaSystemFileExistsFn(orcaAppImagePath) {
		return orcaAppImagePath
	}
	if includeServer {
		if srvBin := orcaServerBinaryFn(); srvBin != "" {
			return srvBin
		}
	}
	if localBin != "" {
		return localBin
	}
	return firstNonWdevSystemFile(fallbackPaths)
}

// orcaRealCLI mengembalikan CLI resmi Orca sesuai instalasi aktif (.deb, AppImage, RPM, atau server tarball).
func orcaRealCLI(home string) string {
	return resolveOrcaBinary(home, filepath.Join("resources", "bin", "orca-ide"), true, orcaRPMCLIPaths, orcaFallbackCLIPaths)
}

// orcaAppBinary mengembalikan biner Electron/AppImage untuk menjalankan Orca Desktop GUI.
func orcaAppBinary(home string) string {
	return resolveOrcaBinary(home, "orca-ide", false, orcaRPMAppPaths, orcaFallbackAppPaths)
}

func orcaDesktopSandboxArgs(bin string) []string {
	if bin == "" || strings.HasSuffix(bin, ".AppImage") {
		return nil
	}
	sandbox := filepath.Join(filepath.Dir(bin), "chrome-sandbox")
	needSandbox := false
	if fi, err := os.Stat(sandbox); err == nil {
		perm := fi.Mode().Perm()
		st, ok := fi.Sys().(*syscall.Stat_t)
		uid := uint32(0)
		if ok {
			uid = st.Uid
		}
		if (perm != 0o755 && fi.Mode()&os.ModeSetuid == 0) || uid != 0 {
			needSandbox = true
		}
	}
	if needSandbox {
		if data, err := os.ReadFile("/proc/sys/kernel/unprivileged_userns_clone"); err == nil && strings.TrimSpace(string(data)) == "0" {
			return []string{"--no-sandbox"}
		}
	}
	return nil
}

func replaceSymlink(link, target string) error {
	if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if dest, err := os.Readlink(link); err == nil && dest == target {
			return nil
		}
	}
	_ = os.RemoveAll(link)
	return os.Symlink(target, link)
}

// legacyOrcaHelpers adalah helper Bash lama yang kini digantikan perintah Go.
var legacyOrcaHelpers = []string{
	"orca", "orca-desktop", "orca-pair", "orca-switch", "orca-update", "orca-ide",
}

// ensureOrcaLauncher memasang launcher Orca tanpa skrip shell:
// - orca/orca-desktop/orca-pair/orca-switch/orca-update -> symlink ke biner wdev
// - orca-ide -> symlink ke CLI resmi Orca dari paket .deb
func ensureOrcaLauncher(user, home string) error {
	binDir := filepath.Join(home, ".local", "bin")
	if err := ensureUserDir(user, home, binDir); err != nil {
		return err
	}
	wdev := wdevExecutable()

	for _, name := range []string{"orca", "orca-desktop", "orca-pair", "orca-switch", "orca-update"} {
		if err := replaceSymlink(filepath.Join(binDir, name), wdev); err != nil {
			return err
		}
	}
	if cli := orcaRealCLI(home); cli != "" {
		if err := replaceSymlink(filepath.Join(binDir, "orca-ide"), cli); err != nil {
			return err
		}
	} else if err := replaceSymlink(filepath.Join(binDir, "orca-ide"), wdev); err != nil {
		return err
	}
	// Launcher global (root) juga diarahkan ke biner Go, bukan skrip Bash.
	if os.Geteuid() == 0 {
		for _, name := range []string{"orca", "orca-desktop", "orca-pair", "orca-switch", "orca-update"} {
			_ = replaceSymlink(filepath.Join(orcaGlobalBinDir, name), wdev)
		}
		if cli := orcaRealCLI(home); cli != "" {
			_ = replaceSymlink(filepath.Join(orcaGlobalBinDir, "orca-ide"), cli)
		}
	}

	chownPath(user, binDir)
	return nil
}

// removeLegacyOrcaShellHelpers menghapus helper Bash lama (termasuk unit timer)
// agar tidak ada lagi ketergantungan ke skrip shell.
func removeLegacyOrcaShellHelpers(home, user string) {
	binDir := filepath.Join(home, ".local", "bin")
	for _, name := range legacyOrcaHelpers {
		p := filepath.Join(binDir, name)
		if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		_ = os.Remove(p)
	}
	// Helper lama juga pernah dipasang di /usr/local/bin (root).
	for _, name := range legacyOrcaHelpers {
		p := filepath.Join(orcaGlobalBinDir, name)
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink == 0 {
			_ = os.Remove(p)
		}
	}
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	for _, name := range []string{"orca-update.service", "orca-update.timer"} {
		_ = os.Remove(filepath.Join(unitDir, name))
	}
	_ = os.Remove(filepath.Join(home, ".config", "autostart", "orca-ide.desktop"))
	if err := ensureOrcaLauncher(user, home); err != nil && user != "" {
		_ = err
	}
}

// detectOrcaBrowser mendeteksi Chromium/Chrome untuk browser automation Orca.
func detectOrcaBrowser() string {
	for _, p := range []string{
		"/usr/bin/google-chrome", "/usr/bin/google-chrome-stable",
		"/usr/bin/chromium", "/usr/bin/chromium-browser",
		"/usr/bin/brave-browser", "/usr/bin/microsoft-edge-stable",
		"/usr/bin/microsoft-edge", "/snap/bin/chromium",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func orcaUserSystemctl(ctx context.Context, cb LogCallback, user, home string, args ...string) error {
	return runAsUser(ctx, cb, user, home, "systemctl", append([]string{"--user"}, args...)...)
}

func prepareOrcaServiceExecAndEnv(user, home string) (execBin, binDir, envLine string, err error) {
	if home != "" {
		if err := ensureUserDir(user, home, filepath.Join(home, ".config", "orca")); err != nil {
			return "", "", "", err
		}
		chownPath(user, filepath.Join(home, ".config", "orca"))

		if orcaRealCLI(home) != "" {
			if err := ensureOrcaLauncher(user, home); err != nil {
				return "", "", "", err
			}
		}

		binDir = filepath.Join(home, ".local", "bin")
		execBin = filepath.Join(binDir, "orca-ide")
		if !fileExistsLocal(execBin) || isWdevBinaryLink(execBin) {
			if cli := orcaRealCLI(home); cli != "" {
				execBin = cli
			}
		}
	} else {
		binDir = orcaGlobalBinDir
		if cli := orcaRealCLI(""); cli != "" {
			execBin = cli
		}
	}
	if !fileExistsLocal(execBin) {
		if srv := orcaServerBinaryFn(); srv != "" {
			execBin = srv
		}
	}

	if browser := detectOrcaBrowser(); browser != "" {
		envLine = fmt.Sprintf("Environment=\"ORCA_BROWSER_EXECUTABLE=%s\"\n", browser)
	}
	return execBin, binDir, envLine, nil
}

func orcaServicePathEnv(binDir string) string {
	var parts []string
	if strings.TrimSpace(binDir) != "" {
		parts = append(parts, strings.TrimSpace(binDir))
	}
	parts = append(parts,
		"/usr/local/go/bin",
		"/usr/local/cargo/bin",
		"/usr/local/flutter/bin",
		"/usr/local/lib/nodejs/current/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
	)
	return strings.Join(parts, ":")
}

func orcaSystemExecStart(execBin string) string {
	cmd := fmt.Sprintf("%s serve --supervise --force", execBin)
	if selinuxEnforcingFn() {
		if envBin := orcaEnvBinaryFn(); envBin != "" {
			// Jalankan lewat biner bin_t (/usr/bin/env) agar systemd (init_t)
			// bertransisi ke unconfined_service_t saat SELinux Enforcing aktif.
			return envBin + " " + cmd
		}
	}
	return cmd
}

func buildOrcaUpdateUnits() (updateUnit, updateTimer string) {
	updateUnit = fmt.Sprintf(`[Unit]
Description=Periksa & terapkan pembaruan Orca ADE (wdev)
After=network.target

[Service]
Type=oneshot
ExecStart=%s install orca-update
`, wdevExecutable())
	updateTimer = `[Unit]
Description=Pemeriksaan pembaruan Orca ADE harian (wdev)

[Timer]
OnCalendar=daily
Persistent=true
RandomizedDelaySec=1h

[Install]
WantedBy=timers.target
`
	return updateUnit, updateTimer
}

func removeOrcaUserServiceUnits(home string) {
	if home == "" {
		return
	}
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	for _, name := range []string{"orca.service", "orca-update.service", "orca-update.timer"} {
		_ = os.Remove(filepath.Join(unitDir, name))
	}
}

func removeOrcaSystemServiceUnits(ctx context.Context, cb LogCallback) {
	paths := []string{
		filepath.Join(orcaSystemUnitDir, "orca.service"),
		filepath.Join(orcaSystemUnitDir, "orca-update.service"),
		filepath.Join(orcaSystemUnitDir, "orca-update.timer"),
	}
	removed := false
	for _, p := range paths {
		if err := os.Remove(p); err == nil {
			removed = true
		} else if !os.IsNotExist(err) && os.Geteuid() != 0 {
			if exec.CommandContext(ctx, "sudo", "rm", "-f", p).Run() == nil {
				removed = true
			}
		}
	}
	if removed && cb != nil {
		cb("==> Membersihkan unit systemd sistem Orca lama...")
	}
}

func ensureOrcaUserServiceUnit(user, home string) error {
	execBin, binDir, envLine, err := prepareOrcaServiceExecAndEnv(user, home)
	if err != nil {
		return err
	}

	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := ensureUserDir(user, home, unitDir); err != nil {
		return err
	}

	unit := fmt.Sprintf(`[Unit]
Description=Orca ADE Headless Server
After=network.target

[Service]
Type=simple
ExecStart=%s serve --supervise --force
Restart=always
RestartSec=5
Environment="PATH=%s"
Environment="ORCA_ALLOW_INSECURE_WEB_PAIRING=1"
%s
[Install]
WantedBy=default.target
`, execBin, orcaServicePathEnv(binDir), envLine)

	updateUnit, updateTimer := buildOrcaUpdateUnits()
	if err := os.WriteFile(filepath.Join(unitDir, "orca.service"), []byte(unit), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(unitDir, "orca-update.service"), []byte(updateUnit), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(unitDir, "orca-update.timer"), []byte(updateTimer), 0o644); err != nil {
		return err
	}
	chownPath(user, unitDir)
	return nil
}

func ensureOrcaSystemServiceUnit(ctx context.Context, cb LogCallback, user, home string) error {
	execBin, binDir, envLine, err := prepareOrcaServiceExecAndEnv(user, home)
	if err != nil {
		return err
	}

	svcUser := strings.TrimSpace(user)
	if svcUser == "" {
		if cur, cErr := osuser.Current(); cErr == nil && cur.Username != "" {
			svcUser = cur.Username
		} else {
			svcUser = "root"
		}
	}
	workDir := home
	if workDir == "" {
		workDir = "/"
	}
	userEnv := ""
	if home != "" {
		userEnv += fmt.Sprintf("Environment=\"HOME=%s\"\n", home)
	}
	userEnv += fmt.Sprintf("Environment=\"USER=%s\"\nEnvironment=\"LOGNAME=%s\"\n", svcUser, svcUser)

	unit := fmt.Sprintf(`[Unit]
Description=Orca ADE Headless Server
After=network.target

[Service]
Type=simple
User=%s
WorkingDirectory=%s
ExecStart=%s
Restart=always
RestartSec=5
%sEnvironment="PATH=%s"
Environment="ORCA_ALLOW_INSECURE_WEB_PAIRING=1"
%s
[Install]
WantedBy=multi-user.target
`, svcUser, workDir, orcaSystemExecStart(execBin), userEnv, orcaServicePathEnv(binDir), envLine)

	updateUnit, updateTimer := buildOrcaUpdateUnits()
	if err := writeOrcaSystemUnitFile(ctx, cb, filepath.Join(orcaSystemUnitDir, "orca.service"), []byte(unit)); err != nil {
		return err
	}
	if err := writeOrcaSystemUnitFile(ctx, cb, filepath.Join(orcaSystemUnitDir, "orca-update.service"), []byte(updateUnit)); err != nil {
		return err
	}
	return writeOrcaSystemUnitFile(ctx, cb, filepath.Join(orcaSystemUnitDir, "orca-update.timer"), []byte(updateTimer))
}

func startOrcaViaSystemUnitFallback(ctx context.Context, cb LogCallback, user, home, action string) error {
	if err := ensureOrcaSystemServiceUnit(ctx, cb, user, home); err != nil {
		return fmt.Errorf("gagal menyiapkan unit systemd sistem orca.service: %w", err)
	}
	removeOrcaUserServiceUnits(home)
	if err := runOrcaSystemctl(ctx, cb, "daemon-reload"); err != nil {
		return err
	}
	_ = runOrcaSystemctl(ctx, cb, "reset-failed", "orca.service")
	if err := runOrcaSystemctl(ctx, cb, "enable", "orca.service"); err != nil {
		return err
	}
	if err := runOrcaSystemctl(ctx, cb, action, "orca.service"); err != nil {
		return err
	}
	if action == "start" || action == "restart" {
		return verifyOrcaServiceFn(ctx, user, home, true)
	}
	return nil
}

func migrateOrcaSystemUnitToUser(ctx context.Context, cb LogCallback) {
	if !orcaSysUnitExistsFn() {
		return
	}
	_ = runOrcaSystemctl(ctx, cb, "disable", "--now", "orca.service")
	_ = runOrcaSystemctl(ctx, nil, "disable", "--now", "orca-update.timer")
	removeOrcaSystemServiceUnits(ctx, cb)
	_ = runOrcaSystemctl(ctx, nil, "daemon-reload")
	_ = runOrcaSystemctl(ctx, nil, "reset-failed", "orca.service")
}

func startOrcaUserService(ctx context.Context, cb LogCallback, user, home, action string, enableUpdateTimer bool) error {
	migrateOrcaSystemUnitToUser(ctx, cb)
	if err := ensureOrcaUserServiceUnit(user, home); err != nil {
		return fmt.Errorf("gagal menyiapkan unit systemd user orca.service: %w", err)
	}
	_ = orcaUserSystemctl(ctx, cb, user, home, "daemon-reload")
	_ = orcaUserSystemctl(ctx, cb, user, home, "reset-failed", "orca.service")
	if err := orcaUserSystemctl(ctx, cb, user, home, "enable", "orca.service"); err != nil {
		return err
	}
	if err := orcaUserSystemctl(ctx, cb, user, home, action, "orca.service"); err != nil {
		return err
	}
	if err := verifyOrcaServiceFn(ctx, user, home, false); err != nil {
		return err
	}
	if enableUpdateTimer {
		_ = orcaUserSystemctl(ctx, cb, user, home, "enable", "--now", "orca-update.timer")
	}
	return nil
}

// applyOrcaMode mengaktifkan mode desktop/headless sepenuhnya dari Go.
func applyOrcaMode(ctx context.Context, cb LogCallback, user, home, mode string) error {
	logf := func(msg string) {
		if cb != nil {
			cb(msg)
		}
	}
	if !IsOrcaInstalled(home) {
		return fmt.Errorf("Orca ADE belum terpasang; pasang terlebih dahulu melalui Setup Headless atau Setup Desktop")
	}
	if err := writeOrcaMode(home, user, mode); err != nil {
		return err
	}
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := ensureUserDir(user, home, unitDir); err != nil {
		return err
	}

	switch mode {
	case "desktop":
		logf("==> Menghentikan layanan Orca Headless...")
		if orcaUserUnitExistsFn(home) && isUserSystemdReachable(ctx, user, home) {
			_ = orcaUserSystemctl(ctx, cb, user, home, "disable", "--now", "orca.service")
			_ = orcaUserSystemctl(ctx, cb, user, home, "disable", "--now", "orca-update.timer")
		}
		if orcaSysUnitExistsFn() {
			_ = runOrcaSystemctl(ctx, cb, "disable", "--now", "orca.service")
			_ = runOrcaSystemctl(ctx, nil, "disable", "--now", "orca-update.timer")
		}
		if err := ensureOrcaRuntimeDepsFn(ctx, cb, home); err != nil {
			return err
		}
		_ = os.Remove(filepath.Join(home, ".config", "autostart", "orca-ide.desktop"))
		ensureOrcaDesktopEntry(user, home, "")
		logf("✓ Orca ADE diatur ke mode Desktop GUI.")
		return nil

	case "headless":
		if err := ensureOrcaRuntimeDepsFn(ctx, cb, home); err != nil {
			return err
		}

		if userSystemdAvailableFn(ctx, cb, user, home) {
			if err := startOrcaUserService(ctx, cb, user, home, "restart", true); err != nil {
				return err
			}
			logf("✓ Orca ADE diatur ke mode Headless Server (systemd user, auto-start saat boot).")
			return nil
		}

		logf("[INFO] systemd user bus tidak tersedia; menggunakan unit systemd sistem (/etc/systemd/system/orca.service).")
		if err := startOrcaViaSystemUnitFallback(ctx, cb, user, home, "restart"); err != nil {
			return err
		}
		_ = runOrcaSystemctl(ctx, cb, "enable", "--now", "orca-update.timer")
		logf("✓ Orca ADE diatur ke mode Headless Server (systemd system orca.service, auto-start saat boot).")
		return nil
	}
	return fmt.Errorf("mode Orca tidak valid: %s", mode)
}

// extractOrcaDeb mengekstrak paket .deb memakai dpkg-deb, dengan fallback ar+tar.
func (inst *Installer) extractOrcaDeb(ctx context.Context, cb LogCallback, debPath, destDir string) error {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	if _, err := exec.LookPath("dpkg-deb"); err == nil {
		return inst.runCmd(ctx, cb, "dpkg-deb", "-x", debPath, destDir)
	}
	tmpDir, err := os.MkdirTemp("", "orca-deb-ar-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	cmd := exec.CommandContext(ctx, "ar", "-x", debPath)
	cmd.Dir = tmpDir
	out, err := cmd.CombinedOutput()
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line != "" && cb != nil {
			cb(line)
		}
	}
	if err != nil {
		return fmt.Errorf("gagal mengekstrak arsip .deb: %w", err)
	}
	dataArchives, _ := filepath.Glob(filepath.Join(tmpDir, "data.tar.*"))
	if len(dataArchives) == 0 {
		return fmt.Errorf("data.tar.* tidak ditemukan di dalam %s", debPath)
	}
	return inst.runCmd(ctx, cb, "tar", "-xf", dataArchives[0], "-C", destDir)
}

// installOrcaDeb memasang atau memperbarui Orca ADE dari paket .deb resmi.
// Dipakai untuk seluruh distro Debian/Ubuntu (fokus utama wdev).
func (inst *Installer) installOrcaDeb(ctx context.Context, cb LogCallback, mode string) error {
	user, home := resolveOrcaUserFn()
	if home == "" {
		return fmt.Errorf("tidak dapat menentukan home direktori user target")
	}
	if mode != "desktop" && mode != "headless" {
		mode = readOrcaMode(home)
	}

	cb("==> Memeriksa dan memperbarui Orca ADE (rilis resmi GitHub stablyai/orca)...")
	tag, assets, err := fetchOrcaReleaseFn(ctx, orcaGitHubRepo)
	if err != nil {
		return fmt.Errorf("gagal mengambil rilis Orca terbaru dari GitHub: %w", err)
	}
	latest := strings.TrimPrefix(strings.TrimSpace(tag), "v")
	if latest == "" {
		return fmt.Errorf("tag rilis Orca tidak ditemukan")
	}

	installDir := orcaInstallDir(home)
	current := orcaBinaryVersion(ctx, user, home, installDir)
	cb(fmt.Sprintf("Versi terpasang : %s", orcaVersionOrUnknown(current)))
	cb(fmt.Sprintf("Versi terbaru   : %s", latest))

	if current == latest {
		cb("✓ Orca ADE sudah berada di versi paling mutakhir.")
		_ = ensureUserDir(user, home, filepath.Join(home, ".config", "orca"))
		chownPath(user, filepath.Join(home, ".config", "orca"))
		removeLegacyOrcaShellHelpers(home, user)
		return applyOrcaMode(ctx, cb, user, home, mode)
	}

	arch := "amd64"
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	assetName := fmt.Sprintf("orca-ide_%s_%s.deb", latest, arch)
	downloadURL := ""
	for _, a := range assets {
		if a.Name == assetName {
			downloadURL = a.URL
			break
		}
	}
	if downloadURL == "" {
		downloadURL = fmt.Sprintf("https://github.com/stablyai/orca/releases/download/v%s/%s", latest, assetName)
	}

	if err := ensureUserDir(user, home, filepath.Dir(installDir)); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(filepath.Dir(installDir), ".orca-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)

	debPath := filepath.Join(staging, assetName)
	cb(fmt.Sprintf("Mengunduh pembaruan dari: %s", downloadURL))
	if err := downloadOrcaFileFn(ctx, downloadURL, debPath); err != nil {
		return fmt.Errorf("gagal mengunduh paket Orca: %w", err)
	}

	extractDir := filepath.Join(staging, "extracted")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		return err
	}
	cb("Mengekstrak paket...")
	if err := extractOrcaDebFn(inst, ctx, cb, debPath, extractDir); err != nil {
		return fmt.Errorf("gagal mengekstrak paket Orca: %w", err)
	}
	_ = os.Remove(debPath)
	appDir := findExtractedOrcaDir(extractDir)
	if appDir == "" || findOrcaBinary(appDir) == "" {
		return fmt.Errorf("biner orca-ide tidak ditemukan di dalam paket %s", assetName)
	}
	chownPath(user, staging)

	wasDesktopRunning := mode == "desktop" && orcaDesktopRunningFn(ctx, user)
	stopOrcaService(ctx, cb, user, home)

	backup := installDir + ".old"
	_ = os.RemoveAll(backup)
	if _, err := os.Stat(installDir); err == nil {
		if err := os.Rename(installDir, backup); err != nil {
			return fmt.Errorf("gagal menyiapkan penggantian instalasi lama: %w", err)
		}
	}
	if err := os.Rename(appDir, installDir); err != nil {
		_ = os.RemoveAll(installDir)
		_ = os.Rename(backup, installDir)
		return fmt.Errorf("gagal menerapkan pembaruan Orca: %w", err)
	}
	_ = os.RemoveAll(backup)
	if bin := findOrcaBinary(installDir); bin != "" {
		_ = os.Chmod(bin, 0o755)
		_ = os.WriteFile(filepath.Join(filepath.Dir(bin), ".wdev-version"), []byte(latest+"\n"), 0o644)
	}
	if appBin := filepath.Join(installDir, "orca-ide"); fileExistsLocal(appBin) {
		_ = os.Chmod(appBin, 0o755)
	}
	chownPath(user, installDir)

	removeLegacyOrcaShellHelpers(home, user)
	if mode == "desktop" {
		ensureOrcaDesktopEntry(user, home, extractDir)
	}

	applied := orcaBinaryVersion(ctx, user, home, installDir)
	if applied == "" {
		applied = latest
	}
	cb(fmt.Sprintf("✓ Pembaruan Orca ADE berhasil diterapkan: v%s", applied))
	SetOrcaVersionCache(applied)

	if err := applyOrcaMode(ctx, cb, user, home, mode); err != nil {
		cb(fmt.Sprintf("[WARN] Pembaruan terpasang, tetapi layanan gagal diaktifkan ulang: %v", err))
		cb("       Jalankan manual: orca switch " + mode)
	}
	if mode == "desktop" {
		finishOrcaDesktopUpdate(ctx, cb, user, home, wasDesktopRunning, false)
	}
	return nil
}

// UpdateOrca memperbarui Orca ADE yang sudah terpasang (mendukung Debian .deb
// maupun Fedora/RHEL/Arch via RPM, AppImage, atau Headless Server tarball).
func (inst *Installer) UpdateOrca(ctx context.Context, cb LogCallback) error {
	if inst.isDebian {
		_, home := resolveOrcaUserFn()
		if home == "" {
			return fmt.Errorf("tidak dapat menentukan home direktori user target")
		}
		if _, err := os.Stat(orcaInstallDir(home)); err != nil {
			cb("[INFO] Instalasi Orca ADE belum ada, menjalankan pemasangan baru...")
			return inst.installOrcaDeb(ctx, cb, "")
		}
		return inst.installOrcaDeb(ctx, cb, "")
	}

	return inst.updateOrcaNonDebian(ctx, cb)
}

func (inst *Installer) updateOrcaNonDebian(ctx context.Context, cb LogCallback) error {
	user, home := resolveOrcaUserFn()
	mode := readOrcaMode(home)
	if !orcaSystemFileExistsFn(orcaAppImagePath) && orcaServerBinaryFn() != "" {
		mode = "headless"
	}

	cb("==> Memeriksa pembaruan Orca ADE (rilis resmi GitHub stablyai/orca)...")
	tag, assets, err := fetchOrcaReleaseFn(ctx, orcaGitHubRepo)
	if err != nil {
		return fmt.Errorf("gagal mengambil rilis Orca terbaru dari GitHub: %w", err)
	}
	latest := strings.TrimPrefix(strings.TrimSpace(tag), "v")
	if latest == "" {
		return fmt.Errorf("tag rilis Orca tidak ditemukan")
	}

	current := DetectOrcaInstalledVersion(ctx, user, home)
	cb(fmt.Sprintf("Versi terpasang : %s", orcaVersionOrUnknown(current)))
	cb(fmt.Sprintf("Versi terbaru   : %s", latest))

	if current != "" && !hasNewerVersion(current, latest) {
		if mode == "headless" && !HasOrcaWebClient(home) {
			if srvBin := orcaServerBinaryFn(); srvBin != "" {
				cb("==> Melengkapi aset Browser Web Client (out/web) pada instalasi Orca Headless...")
				serverRoot := filepath.Dir(filepath.Dir(srvBin))
				if err := ensureOrcaServerWebClientFn(inst, ctx, cb, serverRoot, latest, assets); err != nil {
					cb(fmt.Sprintf("[WARN] Browser Web Client (out/web) belum terpasang (%v)", err))
				} else {
					cb("✓ Browser Web Client (out/web) berhasil dipasang; me-restart layanan Orca Headless...")
					if user != "" || home != "" {
						_ = applyOrcaMode(ctx, cb, user, home, "headless")
					}
				}
			}
		}
		cb("✓ Orca ADE sudah berada di versi paling mutakhir.")
		SetOrcaVersionCache(current)
		return nil
	}

	// 1. Jika terpasang sebagai paket RPM resmi
	if (inst.pkgMgr == "dnf" || inst.pkgMgr == "yum") && orcaRPMInstalledFn(ctx, "orca-ide") {
		return inst.installOrcaRPM(ctx, cb, latest, assets)
	}

	// 2. Mode Headless Server tarball
	if mode == "headless" {
		return inst.installOrcaServerTarball(ctx, cb, latest, assets)
	}

	// 3. Mode Desktop AppImage (standar non-Debian wdev)
	return inst.installOrcaAppImage(ctx, cb, latest, assets)
}

func (inst *Installer) installOrcaRPM(ctx context.Context, cb LogCallback, latest string, assets []ghReleaseAsset) error {
	arch := "x86_64"
	if runtime.GOARCH == "arm64" {
		arch = "aarch64"
	}
	assetName := fmt.Sprintf("orca-ide-%s.%s.rpm", latest, arch)
	downloadURL := ""
	for _, a := range assets {
		if a.Name == assetName {
			downloadURL = a.URL
			break
		}
	}
	if downloadURL == "" && latest != "" {
		downloadURL = fmt.Sprintf("https://github.com/stablyai/orca/releases/download/v%s/%s", latest, assetName)
	}
	if downloadURL == "" {
		return fmt.Errorf("URL paket RPM Orca %s tidak ditemukan", assetName)
	}

	tmpRPM := filepath.Join(os.TempDir(), assetName)
	cb(fmt.Sprintf("==> Mengunduh paket RPM Orca: %s", downloadURL))
	if err := downloadOrcaFileFn(ctx, downloadURL, tmpRPM); err != nil {
		return fmt.Errorf("gagal mengunduh paket RPM Orca: %w", err)
	}
	defer os.Remove(tmpRPM)

	svcUser, userHome := resolveOrcaUserFn()
	wasDesktopRunning := orcaDesktopRunningFn(ctx, svcUser)
	mode := "desktop"
	if userHome != "" {
		mode = readOrcaMode(userHome)
	}

	if err := runOrcaRPMInstallFn(inst, ctx, cb, inst.pkgMgr, tmpRPM); err != nil {
		return fmt.Errorf("gagal memasang/memperbarui paket RPM Orca: %w", err)
	}
	if latest != "" {
		SetOrcaVersionCache(latest)
	}
	cb("✓ Pembaruan Orca ADE (RPM) berhasil diterapkan!")

	if userHome != "" && mode == "desktop" {
		_ = ensureOrcaLauncher(svcUser, userHome)
		_ = applyOrcaMode(ctx, cb, svcUser, userHome, "desktop")
	}
	if mode == "desktop" || wasDesktopRunning {
		finishOrcaDesktopUpdate(ctx, cb, svcUser, userHome, wasDesktopRunning, false)
	}
	return nil
}

func findExtractedRendererDir(extractDir string) string {
	found := ""
	_ = filepath.WalkDir(extractDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || !d.IsDir() {
			return nil
		}
		if (d.Name() == "renderer" || d.Name() == "web") && fileExistsLocal(filepath.Join(path, "web-index.html")) {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

func copyDirRecursive(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(linkTarget, target)
		}
		srcFile, err := os.Open(path)
		if err != nil {
			return err
		}
		defer srcFile.Close()
		info, err := d.Info()
		mode := os.FileMode(0o644)
		if err == nil && info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		dstFile, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(dstFile, srcFile); err != nil {
			_ = dstFile.Close()
			return err
		}
		return dstFile.Close()
	})
}

func (inst *Installer) installRendererDirToWeb(ctx context.Context, cb LogCallback, rendererDir, dstWeb, version string) error {
	if !fileExistsLocal(filepath.Join(rendererDir, "web-index.html")) {
		return fmt.Errorf("web-index.html tidak ditemukan di %s", rendererDir)
	}
	stageRoot, err := os.MkdirTemp("", "orca-webstage-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageRoot)

	stageWeb := filepath.Join(stageRoot, "web")
	if err := copyDirRecursive(rendererDir, stageWeb); err != nil {
		return err
	}
	if version != "" {
		if err := os.WriteFile(filepath.Join(stageWeb, ".wdev-web-version"), []byte(version+"\n"), 0o644); err != nil {
			return err
		}
	}

	if err := inst.runCmd(ctx, cb, "mkdir", "-p", filepath.Dir(dstWeb)); err != nil {
		return err
	}
	_ = inst.runCmd(ctx, cb, "rm", "-rf", dstWeb)
	if err := inst.runCmd(ctx, cb, "cp", "-a", stageWeb, dstWeb); err != nil {
		return err
	}
	_ = inst.runCmd(ctx, cb, "chmod", "-R", "a+rX", dstWeb)
	return nil
}

func findLocalOrcaRendererDir(version string) string {
	_, home := resolveOrcaUserFn()
	roots := []string{"/opt/Orca", "/opt/orca-ide", "/usr/lib/orca-ide"}
	if home != "" {
		roots = append(roots, orcaInstallDir(home))
	}
	for _, root := range roots {
		renDir := filepath.Join(root, "resources", "app.asar.unpacked", "out", "renderer")
		if !fileExistsLocal(filepath.Join(renDir, "web-index.html")) {
			continue
		}
		if version == "" {
			return renDir
		}
		for _, vf := range []string{
			filepath.Join(root, "resources", "bin", ".wdev-version"),
			filepath.Join(root, ".wdev-version"),
		} {
			if b, err := os.ReadFile(vf); err == nil && parseOrcaVersionString(string(b)) == version {
				return renDir
			}
		}
	}
	return ""
}

func extractOrcaRPMWebClient(ctx context.Context, rpmPath, destDir string) error {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	rpmCmd := exec.CommandContext(ctx, "rpm2cpio", rpmPath)
	pipeReader, pipeWriter := io.Pipe()
	rpmCmd.Stdout = pipeWriter
	var rpmErr strings.Builder
	rpmCmd.Stderr = &rpmErr

	cpioCmd := exec.CommandContext(ctx, "cpio", "-idmu", "--no-absolute-filenames", "*/out/renderer/*")
	cpioCmd.Dir = destDir
	cpioCmd.Stdin = pipeReader
	var cpioOut strings.Builder
	cpioCmd.Stdout = &cpioOut
	cpioCmd.Stderr = &cpioOut

	if err := cpioCmd.Start(); err != nil {
		_ = pipeWriter.Close()
		_ = pipeReader.Close()
		return err
	}
	if err := rpmCmd.Start(); err != nil {
		_ = pipeWriter.Close()
		_ = pipeReader.Close()
		_ = cpioCmd.Wait()
		return err
	}
	rpmWaitErr := rpmCmd.Wait()
	_ = pipeWriter.Close()
	cpioWaitErr := cpioCmd.Wait()
	_ = pipeReader.Close()
	if rpmWaitErr != nil {
		return fmt.Errorf("rpm2cpio gagal: %w (%s)", rpmWaitErr, strings.TrimSpace(rpmErr.String()))
	}
	if cpioWaitErr != nil {
		return fmt.Errorf("cpio gagal: %w (%s)", cpioWaitErr, strings.TrimSpace(cpioOut.String()))
	}
	return nil
}

func (inst *Installer) ensureOrcaServerWebClient(ctx context.Context, cb LogCallback, serverRoot, version string, assets []ghReleaseAsset) error {
	logf := func(msg string) {
		if cb != nil {
			cb(msg)
		}
	}
	if strings.TrimSpace(serverRoot) == "" {
		return fmt.Errorf("server root Orca tidak valid")
	}
	dstWeb := filepath.Join(serverRoot, "out", "web")
	if fileExistsLocal(filepath.Join(dstWeb, "web-index.html")) {
		if version == "" {
			return nil
		}
		if b, err := os.ReadFile(filepath.Join(dstWeb, ".wdev-web-version")); err == nil && parseOrcaVersionString(string(b)) == version {
			return nil
		}
	}

	if localRen := findLocalOrcaRendererDir(version); localRen != "" {
		logf("==> Menyalin aset Browser Web Client dari instalasi Orca lokal...")
		return inst.installRendererDirToWeb(ctx, cb, localRen, dstWeb, version)
	}

	rpmArch := "x86_64"
	debArch := "amd64"
	if runtime.GOARCH == "arm64" {
		rpmArch = "aarch64"
		debArch = "arm64"
	}
	rpmName := fmt.Sprintf("orca-ide-%s.%s.rpm", version, rpmArch)
	debName := fmt.Sprintf("orca-ide_%s_%s.deb", version, debArch)

	findAsset := func(name string) string {
		if version == "" {
			return ""
		}
		for _, a := range assets {
			if a.Name == name {
				return a.URL
			}
		}
		return ""
	}
	hasCmd := func(name string) bool {
		_, err := exec.LookPath(name)
		return err == nil
	}

	type pkgCandidate struct {
		kind string
		name string
		url  string
	}
	var candidates []pkgCandidate
	rpmURL := findAsset(rpmName)
	debURL := findAsset(debName)
	if len(assets) == 0 && version != "" {
		if hasCmd("rpm2cpio") && hasCmd("cpio") {
			rpmURL = fmt.Sprintf("https://github.com/stablyai/orca/releases/download/v%s/%s", version, rpmName)
		}
		debURL = fmt.Sprintf("https://github.com/stablyai/orca/releases/download/v%s/%s", version, debName)
	}
	if rpmURL != "" && hasCmd("rpm2cpio") && hasCmd("cpio") {
		candidates = append(candidates, pkgCandidate{kind: "rpm", name: rpmName, url: rpmURL})
	}
	if debURL != "" {
		candidates = append(candidates, pkgCandidate{kind: "deb", name: debName, url: debURL})
	}
	if len(candidates) == 0 {
		return fmt.Errorf("paket desktop Orca (%s / %s) tidak ditemukan untuk mengambil Browser Web Client", rpmName, debName)
	}

	var lastErr error
	for _, cand := range candidates {
		tmpWork, err := os.MkdirTemp("", "orca-webclient-*")
		if err != nil {
			return err
		}
		pkgPath := filepath.Join(tmpWork, cand.name)
		extDir := filepath.Join(tmpWork, "extracted")
		logf(fmt.Sprintf("==> Mengambil aset Browser Web Client (%s): %s", cand.kind, cand.url))
		if err := downloadOrcaFileFn(ctx, cand.url, pkgPath); err != nil {
			_ = os.RemoveAll(tmpWork)
			lastErr = err
			continue
		}
		var extErr error
		if cand.kind == "rpm" {
			extErr = extractOrcaRPMWebClient(ctx, pkgPath, extDir)
		} else {
			extErr = extractOrcaDebFn(inst, ctx, cb, pkgPath, extDir)
		}
		if extErr != nil {
			_ = os.RemoveAll(tmpWork)
			lastErr = extErr
			continue
		}
		renDir := findExtractedRendererDir(extDir)
		if renDir == "" {
			_ = os.RemoveAll(tmpWork)
			lastErr = fmt.Errorf("direktori out/renderer tidak ditemukan di dalam %s", cand.name)
			continue
		}
		err = inst.installRendererDirToWeb(ctx, cb, renDir, dstWeb, version)
		_ = os.RemoveAll(tmpWork)
		if err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

func (inst *Installer) installOrcaServerTarball(ctx context.Context, cb LogCallback, latest string, assets []ghReleaseAsset) error {
	archName := "x64"
	if runtime.GOARCH == "arm64" {
		archName = "arm64"
	}
	assetName := fmt.Sprintf("orca-server-linux-%s.tar.gz", archName)
	downloadURL := ""
	for _, a := range assets {
		if a.Name == assetName {
			downloadURL = a.URL
			break
		}
	}
	if downloadURL == "" {
		downloadURL = fmt.Sprintf("https://github.com/stablyai/orca/releases/latest/download/%s", assetName)
	}

	tarPath := filepath.Join(os.TempDir(), assetName)
	cb(fmt.Sprintf("==> Mengunduh Orca Server: %s", downloadURL))
	if err := downloadOrcaFileFn(ctx, downloadURL, tarPath); err != nil {
		return fmt.Errorf("gagal mengunduh Orca Server: %w", err)
	}
	defer os.Remove(tarPath)

	svcUser, userHome := resolveOrcaUserFn()
	if userHome != "" {
		stopOrcaService(ctx, cb, svcUser, userHome)
	} else if orcaSysUnitExistsFn() {
		_ = inst.runCmd(ctx, cb, "systemctl", "stop", "orca.service")
	}

	installDir := orcaServerDir
	_ = inst.runCmd(ctx, cb, "rm", "-rf", installDir)
	_ = inst.runCmd(ctx, cb, "mkdir", "-p", installDir)
	if err := inst.runCmd(ctx, cb, "tar", "-xzf", tarPath, "-C", installDir); err != nil {
		return fmt.Errorf("gagal mengekstrak Orca Server: %w", err)
	}

	orcaBin := orcaServerBinaryFn()
	if orcaBin == "" {
		return fmt.Errorf("biner 'orca-ide' atau 'orca' tidak ditemukan di dalam %s", installDir)
	}

	_ = inst.runCmd(ctx, cb, "chmod", "+x", orcaBin)
	serverRoot := filepath.Dir(filepath.Dir(orcaBin))
	if runtimeBins, _ := filepath.Glob(filepath.Join(serverRoot, "runtimes", "*", "bin", "*")); len(runtimeBins) > 0 {
		for _, rb := range runtimeBins {
			_ = inst.runCmd(ctx, cb, "chmod", "+x", rb)
		}
	}

	wdev := wdevExecutable()
	globalOrcaIDE := filepath.Join(orcaGlobalBinDir, "orca-ide")
	_ = inst.runCmd(ctx, cb, "rm", "-f", globalOrcaIDE)
	_ = inst.runCmd(ctx, cb, "ln", "-sfn", orcaBin, globalOrcaIDE)
	for _, name := range []string{"orca", "orca-desktop", "orca-pair", "orca-switch", "orca-update"} {
		p := filepath.Join(orcaGlobalBinDir, name)
		_ = inst.runCmd(ctx, cb, "rm", "-f", p)
		_ = inst.runCmd(ctx, cb, "ln", "-sfn", wdev, p)
	}

	ver := strings.TrimSpace(latest)
	if ver == "" {
		ver = runOrcaVersionProbe(ctx, svcUser, userHome, orcaBin)
	}
	if ver != "" {
		_ = inst.writeSystemFile(ctx, cb, filepath.Join(filepath.Dir(orcaBin), ".wdev-version"), []byte(ver+"\n"), "644")
		_ = inst.writeSystemFile(ctx, cb, filepath.Join(installDir, ".wdev-version"), []byte(ver+"\n"), "644")
		SetOrcaVersionCache(ver)
	}

	webVer := ver
	if webVer == "" {
		webVer = strings.TrimSpace(latest)
	}
	if err := ensureOrcaServerWebClientFn(inst, ctx, cb, serverRoot, webVer, assets); err != nil {
		cb(fmt.Sprintf("[WARN] Browser Web Client (out/web) belum terpasang (%v); Open Web Client mungkin tidak tersedia sampai diperbaiki.", err))
	} else {
		cb("✓ Browser Web Client (out/web) siap untuk akses Web Client & Cloudflare Domain.")
	}

	cb("==> Mengonfigurasi mode Headless Server (orca.service)...")
	if userHome != "" {
		_ = ensureUserDir(svcUser, userHome, filepath.Join(userHome, ".config", "orca"))
		chownPath(svcUser, filepath.Join(userHome, ".config", "orca"))
		if err := writeOrcaMode(userHome, svcUser, "headless"); err != nil {
			return err
		}
		removeLegacyOrcaShellHelpers(userHome, svcUser)
		if err := applyOrcaMode(ctx, cb, svcUser, userHome, "headless"); err != nil {
			return err
		}
	} else {
		if err := startOrcaViaSystemUnitFallback(ctx, cb, svcUser, userHome, "restart"); err != nil {
			return err
		}
		_ = runOrcaSystemctl(ctx, cb, "enable", "--now", "orca-update.timer")
	}

	cb("✓ Orca ADE Headless Server berhasil dipasang/diperbarui!")
	return nil
}

func (inst *Installer) installOrcaAppImage(ctx context.Context, cb LogCallback, latest string, assets []ghReleaseAsset) error {
	assetName := "orca-linux.AppImage"
	if runtime.GOARCH == "arm64" {
		assetName = "orca-linux-arm64.AppImage"
	}
	downloadURL := ""
	for _, a := range assets {
		if a.Name == assetName {
			downloadURL = a.URL
			break
		}
	}
	if downloadURL == "" {
		downloadURL = fmt.Sprintf("https://github.com/stablyai/orca/releases/latest/download/%s", assetName)
	}

	tmpApp := filepath.Join(os.TempDir(), assetName)
	cb(fmt.Sprintf("==> Mengunduh Orca Desktop AppImage: %s", downloadURL))
	if err := downloadOrcaFileFn(ctx, downloadURL, tmpApp); err != nil {
		return fmt.Errorf("gagal mengunduh Orca AppImage: %w", err)
	}
	defer os.Remove(tmpApp)

	svcUser, userHome := resolveOrcaUserFn()
	wasDesktopRunning := orcaDesktopRunningFn(ctx, svcUser)
	if userHome != "" {
		stopOrcaService(ctx, cb, svcUser, userHome)
	}

	dstApp := orcaAppImagePath
	orcaDir := filepath.Dir(dstApp)
	_ = inst.runCmd(ctx, cb, "mkdir", "-p", orcaDir)
	if err := inst.runCmd(ctx, cb, "install", "-m", "0755", tmpApp, dstApp); err != nil {
		return err
	}
	_ = inst.runCmd(ctx, cb, "ln", "-sfn", dstApp, filepath.Join(orcaGlobalBinDir, "orca-ide"))
	_ = inst.runCmd(ctx, cb, "ln", "-sfn", dstApp, filepath.Join(orcaGlobalBinDir, "orca"))

	ver := latest
	if ver == "" {
		ver = runOrcaVersionProbe(ctx, svcUser, userHome, dstApp)
	}
	if ver != "" {
		_ = inst.writeSystemFile(ctx, cb, filepath.Join(orcaDir, ".wdev-version"), []byte(ver+"\n"), "644")
		SetOrcaVersionCache(ver)
	}

	if userHome != "" {
		removeLegacyOrcaShellHelpers(userHome, svcUser)
		if err := applyOrcaMode(ctx, cb, svcUser, userHome, "desktop"); err != nil {
			cb(fmt.Sprintf("[WARN] Pembaruan terpasang, tetapi pengaturan mode Desktop gagal: %v", err))
		}
	}

	cb("✓ Orca ADE Desktop (AppImage) berhasil dipasang/diperbarui di " + dstApp)
	finishOrcaDesktopUpdate(ctx, cb, svcUser, userHome, wasDesktopRunning, true)
	return nil
}

// SetOrcaMode mengalihkan mode operasi Orca ADE (desktop/headless) untuk user target.
func (inst *Installer) SetOrcaMode(ctx context.Context, cb LogCallback, mode string) error {
	if mode != "desktop" && mode != "headless" {
		return fmt.Errorf("mode Orca tidak valid: %s", mode)
	}
	user, home := resolveOrcaUserFn()
	if home == "" {
		return fmt.Errorf("tidak dapat menentukan home direktori user target")
	}
	if !IsOrcaInstalled(home) {
		return fmt.Errorf("Orca ADE belum terpasang; pasang terlebih dahulu melalui Setup Headless atau Setup Desktop")
	}
	return applyOrcaMode(ctx, cb, user, home, mode)
}

// ControlOrcaService mengontrol layanan Orca ADE (start/stop/restart/reload)
// baik yang berjalan sebagai systemd user service maupun systemd system service
// (/etc/systemd/system/orca.service).
func ControlOrcaService(ctx context.Context, action string) error {
	switch action {
	case "start", "stop", "restart", "reload":
	default:
		return fmt.Errorf("aksi tidak valid: %s", action)
	}
	effectiveAction := action
	if effectiveAction == "reload" {
		effectiveAction = "restart"
	}

	user, home := resolveOrcaUserFn()

	if effectiveAction == "stop" {
		stopped := false
		if orcaSysUnitExistsFn() {
			if err := runOrcaSystemctl(ctx, nil, "stop", "orca.service"); err != nil {
				return err
			}
			stopped = true
		}
		if home != "" && orcaUserUnitExistsFn(home) && isUserSystemdReachable(ctx, user, home) {
			if err := orcaUserSystemctl(ctx, nil, user, home, "stop", "orca.service"); err != nil && !stopped {
				return err
			}
		}
		return nil
	}

	if home == "" || !IsOrcaInstalled(home) {
		if orcaSysUnitExistsFn() {
			_ = runOrcaSystemctl(ctx, nil, "reset-failed", "orca.service")
			_ = runOrcaSystemctl(ctx, nil, "enable", "orca.service")
			if err := runOrcaSystemctl(ctx, nil, effectiveAction, "orca.service"); err != nil {
				return err
			}
			return verifyOrcaServiceFn(ctx, user, home, true)
		}
		if !IsOrcaInstalled(home) {
			return fmt.Errorf("Orca ADE belum terpasang; pasang terlebih dahulu melalui Setup Headless atau Setup Desktop")
		}
		return fmt.Errorf("tidak dapat menentukan direktori home user target Orca")
	}

	if err := ensureOrcaRuntimeDepsFn(ctx, nil, home); err != nil {
		return err
	}

	if userSystemdAvailableFn(ctx, nil, user, home) {
		return startOrcaUserService(ctx, nil, user, home, effectiveAction, false)
	}

	// Fallback bila user systemd / D-Bus user bus tidak tersedia (mis. server minimal/DietPi)
	return startOrcaViaSystemUnitFallback(ctx, nil, user, home, effectiveAction)
}

// downloadFileCtx mengunduh berkas dengan dukungan pembatalan konteks.
func downloadFileCtx(ctx context.Context, url, dstPath string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 15 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status HTTP tidak sukses: %d", resp.StatusCode)
	}
	out, err := os.Create(dstPath)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, resp.Body)
	return err
}

// ensureOrcaDesktopEntry memasang menu launcher & ikon untuk mode Desktop GUI.
func ensureOrcaDesktopEntry(user, home, extractDir string) {
	appsDir := filepath.Join(home, ".local", "share", "applications")
	iconsDir := filepath.Join(home, ".local", "share", "icons", "hicolor", "256x256", "apps")
	_ = ensureUserDir(user, home, appsDir)
	_ = ensureUserDir(user, home, iconsDir)

	binPath := orcaAppBinary(home)
	if binPath == "" {
		binPath = filepath.Join(home, ".local", "lib", "orca-ide", "orca-ide")
	}
	launcher := filepath.Join(home, ".local", "bin", "orca-desktop")
	if fi, err := os.Stat(launcher); err != nil || fi.Mode()&0o111 == 0 {
		launcher = binPath
	}
	entry := fmt.Sprintf(`[Desktop Entry]
Name=Orca
Exec=%s %%U
Terminal=false
Type=Application
Icon=orca-ide
StartupWMClass=orca
Comment=Next-gen IDE for parallel agentic development
MimeType=text/markdown;text/csv;text/tab-separated-values;x-scheme-handler/orca;
Categories=Development;
`, launcher)
	_ = os.WriteFile(filepath.Join(appsDir, "orca-ide.desktop"), []byte(entry), 0o644)

	if extractDir != "" {
		src := filepath.Join(extractDir, "usr", "share", "icons", "hicolor", "256x256", "apps", "orca-ide.png")
		if data, err := os.ReadFile(src); err == nil {
			_ = os.WriteFile(filepath.Join(iconsDir, "orca-ide.png"), data, 0o644)
		}
	}
	chownPath(user, filepath.Join(home, ".local", "share"))
}

// finishOrcaDesktopUpdate menutup paksa proses Orca Desktop GUI yang sedang berjalan
// setelah pembaruan selesai, membersihkan lock/instalasi usang, lalu membukanya kembali.
func finishOrcaDesktopUpdate(ctx context.Context, cb LogCallback, user, home string, wasDesktopRunning, cleanStaleUserDir bool) {
	isRunning := orcaDesktopRunningFn(ctx, user)
	if !wasDesktopRunning && !isRunning {
		if cleanStaleUserDir && home != "" {
			cleanStaleOrcaUserInstallDir(user, home)
		}
		return
	}

	if isRunning {
		forceQuitOrcaDesktopFn(ctx, cb, user, "==> Menutup paksa Orca ADE Desktop GUI yang sedang berjalan untuk menerapkan pembaruan...")
		if orcaDesktopRunningFn(ctx, user) {
			if cb != nil {
				cb("[WARN] Orca ADE Desktop masih berjalan setelah upaya penghentian paksa; lewati pembukaan ulang otomatis.")
			}
			return
		}
	}

	if cleanStaleUserDir && home != "" {
		cleanStaleOrcaUserInstallDir(user, home)
	}
	cleanupStaleOrcaSingletonLocks(home)

	if cb != nil {
		cb("==> Membuka kembali Orca ADE Desktop GUI...")
	}
	if err := relaunchOrcaDesktopFn(ctx, cb, user, home); err != nil {
		if cb != nil {
			cb(fmt.Sprintf("[WARN] Pembaruan selesai, tetapi gagal membuka kembali Orca ADE Desktop: %v", err))
		}
		return
	}
	if cb != nil {
		cb("✓ Orca ADE Desktop GUI berhasil dibuka kembali.")
	}
}

func cleanStaleOrcaUserInstallDir(user, home string) {
	dir := orcaInstallDir(home)
	removed := false
	if _, err := os.Stat(dir); err == nil {
		if os.RemoveAll(dir) == nil {
			removed = true
		}
	}
	_ = os.RemoveAll(dir + ".old")
	if removed {
		_ = ensureOrcaLauncher(user, home)
	}
}

func cleanupStaleOrcaSingletonLocks(home string) {
	if strings.TrimSpace(home) == "" {
		return
	}
	cfgDir := filepath.Join(home, ".config", "orca")
	lockPath := filepath.Join(cfgDir, "SingletonLock")
	target, err := os.Readlink(lockPath)
	if err != nil {
		return
	}
	if idx := strings.LastIndex(target, "-"); idx >= 0 {
		if pid, pErr := strconv.Atoi(strings.TrimSpace(target[idx+1:])); pErr == nil && pid > 1 {
			if _, statErr := os.Stat(fmt.Sprintf("/proc/%d", pid)); statErr == nil {
				return
			}
		}
	}
	for _, name := range []string{"SingletonLock", "SingletonSocket", "SingletonCookie"} {
		_ = os.Remove(filepath.Join(cfgDir, name))
	}
}

func parseSystemctlEnvOutput(raw string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

func queryUserSystemdEnvironment(ctx context.Context, user, home string) map[string]string {
	qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	cmd := buildRunAsUserCmd(qCtx, user, home, "systemctl", "--user", "show-environment")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseSystemctlEnvOutput(string(out))
}

func resolveOrcaUserRuntimeDir(user string, envMap map[string]string) string {
	if v := strings.TrimSpace(envMap["XDG_RUNTIME_DIR"]); v != "" {
		return v
	}
	return userSystemdRuntimeDir(user)
}

func resolveOrcaDesktopGUIEnv(ctx context.Context, user, home string) (map[string]string, []string) {
	envMap := make(map[string]string)
	for _, kv := range userSystemctlEnv(user, home) {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			envMap[k] = v
		}
	}
	for k, v := range queryUserSystemdEnvFn(ctx, user, home) {
		if v == "" {
			continue
		}
		if (k == "HOME" || k == "USER" || k == "LOGNAME") && envMap[k] != "" {
			continue
		}
		envMap[k] = v
	}

	runtimeDir := resolveOrcaUserRuntimeDir(user, envMap)
	if runtimeDir != "" && envMap["XDG_RUNTIME_DIR"] == "" {
		envMap["XDG_RUNTIME_DIR"] = runtimeDir
	}
	if runtimeDir != "" && envMap["DBUS_SESSION_BUS_ADDRESS"] == "" {
		busPath := filepath.Join(runtimeDir, "bus")
		if _, err := os.Stat(busPath); err == nil {
			envMap["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=" + busPath
		}
	}

	if envMap["WAYLAND_DISPLAY"] == "" && runtimeDir != "" {
		if matches, _ := filepath.Glob(filepath.Join(runtimeDir, "wayland-*")); len(matches) > 0 {
			sort.Strings(matches)
			for _, m := range matches {
				if strings.HasSuffix(m, ".lock") {
					continue
				}
				if fi, err := os.Stat(m); err == nil && fi.Mode()&os.ModeSocket != 0 {
					envMap["WAYLAND_DISPLAY"] = filepath.Base(m)
					break
				}
			}
		}
	}
	if envMap["DISPLAY"] == "" {
		if matches, _ := filepath.Glob("/tmp/.X11-unix/X*"); len(matches) > 0 {
			sort.Strings(matches)
			for _, m := range matches {
				if fi, err := os.Stat(m); err == nil && fi.Mode()&os.ModeSocket != 0 {
					num := strings.TrimPrefix(filepath.Base(m), "X")
					if num != "" {
						envMap["DISPLAY"] = ":" + num
						break
					}
				}
			}
		}
	}
	if envMap["DISPLAY"] != "" && envMap["XAUTHORITY"] == "" {
		var xauthCandidates []string
		if home != "" {
			xauthCandidates = append(xauthCandidates, filepath.Join(home, ".Xauthority"))
		}
		if runtimeDir != "" {
			if m1, _ := filepath.Glob(filepath.Join(runtimeDir, "xauth_*")); len(m1) > 0 {
				sort.Strings(m1)
				xauthCandidates = append(xauthCandidates, m1...)
			}
			if m2, _ := filepath.Glob(filepath.Join(runtimeDir, ".mutter-Xwaylandauth.*")); len(m2) > 0 {
				sort.Strings(m2)
				xauthCandidates = append(xauthCandidates, m2...)
			}
		}
		for _, cand := range xauthCandidates {
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				envMap["XAUTHORITY"] = cand
				break
			}
		}
	}
	if envMap["ORCA_BROWSER_EXECUTABLE"] == "" {
		if browser := detectOrcaBrowser(); browser != "" {
			envMap["ORCA_BROWSER_EXECUTABLE"] = browser
		}
	}

	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	envList := make([]string, 0, len(keys))
	for _, k := range keys {
		envList = append(envList, k+"="+envMap[k])
	}
	return envMap, envList
}

func hasUserSystemdBus(user string, envMap map[string]string) bool {
	if addr := envMap["DBUS_SESSION_BUS_ADDRESS"]; strings.HasPrefix(addr, "unix:path=") {
		p := strings.TrimPrefix(addr, "unix:path=")
		if idx := strings.Index(p, ","); idx >= 0 {
			p = p[:idx]
		}
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	if rt := resolveOrcaUserRuntimeDir(user, envMap); rt != "" {
		if _, err := os.Stat(filepath.Join(rt, "bus")); err == nil {
			return true
		}
	}
	return false
}

func buildSystemdRunDesktopArgs(unitName, home, bin string, appArgs []string, envMap map[string]string) []string {
	sdArgs := []string{
		"--user",
		"--collect",
		"--unit=" + unitName,
		"--description=Orca ADE Desktop GUI",
	}
	if home != "" {
		sdArgs = append(sdArgs, "--working-directory="+home)
	}
	for _, key := range []string{
		"HOME", "USER", "LOGNAME",
		"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
		"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY",
		"XDG_SESSION_TYPE", "XDG_CURRENT_DESKTOP", "XDG_SESSION_DESKTOP", "DESKTOP_SESSION",
		"QT_QPA_PLATFORM", "QT_WAYLAND_RECONNECT", "GDK_BACKEND", "GDK_CORE_DEVICE_EVENTS",
		"ELECTRON_OZONE_PLATFORM_HINT", "ORCA_BROWSER_EXECUTABLE", "PATH", "LANG",
	} {
		if val := envMap[key]; val != "" {
			sdArgs = append(sdArgs, "--setenv="+key+"="+val)
		}
	}
	sdArgs = append(sdArgs, "--", bin)
	sdArgs = append(sdArgs, appArgs...)
	return sdArgs
}

func runOrcaViaSystemdRun(ctx context.Context, user, home, bin string, appArgs []string, envMap map[string]string) error {
	sdBin, err := exec.LookPath("systemd-run")
	if err != nil {
		return err
	}
	unitName := fmt.Sprintf("orca-desktop-%d", time.Now().UnixNano())
	sdArgs := buildSystemdRunDesktopArgs(unitName, home, bin, appArgs, envMap)
	launchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return runAsUser(launchCtx, nil, user, home, sdBin, sdArgs...)
}

func startDetachedOrcaDesktopProcess(user, home, bin string, appArgs, envList []string) error {
	cmd := exec.Command(bin, appArgs...)
	if home != "" {
		cmd.Dir = home
	}
	cmd.Env = envList
	if devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0); err == nil {
		cmd.Stdin = devNull
		cmd.Stdout = devNull
		cmd.Stderr = devNull
		defer devNull.Close()
	}
	sysAttr := &syscall.SysProcAttr{Setsid: true}
	if os.Geteuid() == 0 && user != "" && user != "root" {
		u, err := osuser.Lookup(user)
		if err != nil {
			return fmt.Errorf("gagal lookup user %s: %w", user, err)
		}
		uid, uErr := strconv.Atoi(u.Uid)
		gid, gErr := strconv.Atoi(u.Gid)
		if uErr != nil || gErr != nil {
			return fmt.Errorf("uid/gid user %s tidak valid", user)
		}
		cred := &syscall.Credential{
			Uid: uint32(uid),
			Gid: uint32(gid),
		}
		if gids, gErr := u.GroupIds(); gErr == nil {
			for _, gs := range gids {
				if gv, pErr := strconv.Atoi(gs); pErr == nil {
					cred.Groups = append(cred.Groups, uint32(gv))
				}
			}
		}
		sysAttr.Credential = cred
	}
	cmd.SysProcAttr = sysAttr
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}

func waitForOrcaDesktopStart(ctx context.Context, user string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if orcaDesktopRunningFn(ctx, user) {
			return true
		}
		select {
		case <-ctx.Done():
			return orcaDesktopRunningFn(ctx, user)
		case <-time.After(200 * time.Millisecond):
		}
	}
	return orcaDesktopRunningFn(ctx, user)
}

func relaunchOrcaDesktop(ctx context.Context, cb LogCallback, user, home string) error {
	bin := orcaAppBinary(home)
	if bin == "" {
		return fmt.Errorf("biner Orca Desktop tidak ditemukan")
	}
	args := orcaDesktopSandboxArgs(bin)
	envMap, envList := resolveOrcaDesktopGUIEnv(ctx, user, home)
	if envMap["WAYLAND_DISPLAY"] == "" && envMap["DISPLAY"] == "" {
		return fmt.Errorf("sesi grafis (DISPLAY/WAYLAND_DISPLAY) tidak aktif")
	}

	if hasUserSystemdBus(user, envMap) {
		if err := runOrcaSystemdRunFn(ctx, user, home, bin, args, envMap); err == nil {
			_ = waitOrcaDesktopStartFn(ctx, user, 4*time.Second)
			return nil
		}
	}

	if err := startDetachedOrcaFn(user, home, bin, args, envList); err != nil {
		return err
	}
	_ = waitOrcaDesktopStartFn(ctx, user, 4*time.Second)
	return nil
}

func orcaVersionOrUnknown(v string) string {
	if v == "" {
		return "tidak diketahui"
	}
	return v
}
