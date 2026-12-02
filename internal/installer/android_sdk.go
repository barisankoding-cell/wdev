package installer

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const AndroidSDKActiveStatePath = "/etc/wdev/sdkmanager-active"

var androidSDKAPIVersionRe = regexp.MustCompile(`^[0-9]{2}(\.[0-9]+)?$`)

// NormalizeAndroidSDKAPIVersion membersihkan input versi Android SDK seperti "36", "android-36", atau "36.0.0".
func NormalizeAndroidSDKAPIVersion(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	lower := strings.ToLower(v)
	lower = strings.TrimPrefix(lower, "android-")
	lower = strings.TrimPrefix(lower, "api-")
	lower = strings.TrimPrefix(lower, "api ")
	lower = strings.TrimPrefix(lower, "v")
	lower = strings.TrimSpace(lower)

	// Contoh "36.0.0" -> "36"
	if strings.HasSuffix(lower, ".0.0") {
		candidate := strings.TrimSuffix(lower, ".0.0")
		if androidSDKAPIVersionRe.MatchString(candidate) {
			return candidate, nil
		}
	}
	if strings.HasSuffix(lower, ".0") {
		// Biarkan "37.0" bila memang versi minor non-standar, tetapi "34.0".."36.0" -> "34".."36"
		base := strings.TrimSuffix(lower, ".0")
		if n, err := strconv.Atoi(base); err == nil && n <= 36 {
			return base, nil
		}
	}

	if !androidSDKAPIVersionRe.MatchString(lower) {
		return "", fmt.Errorf("versi Android SDK tidak valid: %q (contoh: 34, 35, 36)", raw)
	}
	return lower, nil
}

// ScanInstalledAndroidPlatforms memindai direktori platforms/android-* pada SDK root dan mengembalikan daftar API terurut naik.
func ScanInstalledAndroidPlatforms(sdkDir string) []string {
	entries, err := os.ReadDir(filepath.Join(sdkDir, "platforms"))
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "android-") {
			continue
		}
		api := strings.TrimPrefix(e.Name(), "android-")
		if !androidSDKAPIVersionRe.MatchString(api) || seen[api] {
			continue
		}
		seen[api] = true
		out = append(out, api)
	}
	sort.Slice(out, func(i, j int) bool {
		return compareVersions(out[i], out[j]) < 0
	})
	return out
}

// ScanInstalledAndroidBuildTools memindai direktori build-tools pada SDK root.
func ScanInstalledAndroidBuildTools(sdkDir string) []string {
	entries, err := os.ReadDir(filepath.Join(sdkDir, "build-tools"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Slice(out, func(i, j int) bool {
		return compareVersions(out[i], out[j]) < 0
	})
	return out
}

// MatchingBuildToolsVersion mencari versi build-tools terpasang yang cocok dengan API level tertentu.
func MatchingBuildToolsVersion(sdkDir, api string) string {
	major := strings.Split(strings.TrimSpace(api), ".")[0]
	if major == "" {
		return ""
	}
	versions := ScanInstalledAndroidBuildTools(sdkDir)
	var matched string
	for _, v := range versions {
		if v == api || v == major || strings.HasPrefix(v, major+".") {
			matched = v
		}
	}
	return matched
}

// ReadAndroidSDKActiveState membaca API level Android SDK aktif yang tersimpan di state file wdev.
func ReadAndroidSDKActiveState() string {
	return readAndroidSDKActiveStateFromPath(AndroidSDKActiveStatePath)
}

func readAndroidSDKActiveStateFromPath(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	norm, err := NormalizeAndroidSDKAPIVersion(string(data))
	if err != nil {
		return ""
	}
	return norm
}

func (inst *Installer) writeAndroidSDKActiveState(ctx context.Context, cb LogCallback, api string) {
	if api == "" {
		return
	}
	_ = inst.writeSystemFile(ctx, cb, AndroidSDKActiveStatePath, []byte(api+"\n"), "644")
}

func parseSDKManagerPackagesFromList(output, api string) (platformPkg, buildToolsPkg string) {
	major := strings.Split(strings.TrimSpace(api), ".")[0]
	wantPlatform := "platforms;android-" + api
	btPrefix := "build-tools;" + major + "."

	var bestStableBT string
	var bestAnyBT string

	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		pkg := strings.TrimSpace(strings.Split(trimmed, "|")[0])
		if pkg == wantPlatform {
			platformPkg = pkg
			continue
		}
		if strings.HasPrefix(pkg, btPrefix) {
			ver := strings.TrimPrefix(pkg, "build-tools;")
			isPreview := strings.Contains(ver, "-")
			if bestAnyBT == "" || compareVersions(ver, strings.TrimPrefix(bestAnyBT, "build-tools;")) > 0 {
				bestAnyBT = pkg
			}
			if !isPreview {
				if bestStableBT == "" || compareVersions(ver, strings.TrimPrefix(bestStableBT, "build-tools;")) > 0 {
					bestStableBT = pkg
				}
			}
		}
	}

	if bestStableBT != "" {
		buildToolsPkg = bestStableBT
	} else {
		buildToolsPkg = bestAnyBT
	}
	return platformPkg, buildToolsPkg
}

func (inst *Installer) ensureAndroidCmdlineTools(ctx context.Context, cb LogCallback, sdkDir string) error {
	_ = inst.runCmd(ctx, cb, "mkdir", "-p", sdkDir)

	cmdlineDir := filepath.Join(sdkDir, "cmdline-tools")
	latestDir := filepath.Join(cmdlineDir, "latest")
	sdkManager := filepath.Join(latestDir, "bin", "sdkmanager")
	if _, err := os.Stat(sdkManager); err == nil {
		return nil
	}

	zipName := "commandlinetools-linux-11076708_latest.zip"
	url := "https://dl.google.com/android/repository/" + zipName
	tmpDir, err := os.MkdirTemp("", "wdev-android-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	tmpZip := filepath.Join(tmpDir, zipName)

	cb("Mengunduh Android Command Line Tools...")
	if err := downloadFile(url, tmpZip); err != nil {
		return err
	}

	_ = inst.runCmd(ctx, cb, "mkdir", "-p", cmdlineDir)
	if err := inst.runCmd(ctx, cb, "unzip", "-qo", tmpZip, "-d", cmdlineDir); err != nil {
		return err
	}

	// Google requires cmdline-tools/latest structure
	extractedDir := filepath.Join(cmdlineDir, "cmdline-tools")
	if _, err := os.Stat(extractedDir); err == nil {
		_ = inst.runCmd(ctx, cb, "rm", "-rf", latestDir)
		_ = inst.runCmd(ctx, cb, "mv", extractedDir, latestDir)
	}
	return nil
}

// SwitchAndroidSDKVersion memasang (bila belum ada) dan mengaktifkan target API Android SDK via sdkmanager.
func (inst *Installer) SwitchAndroidSDKVersion(ctx context.Context, cb LogCallback, ver string) error {
	if cb == nil {
		cb = func(string) {}
	}
	api, err := NormalizeAndroidSDKAPIVersion(ver)
	if err != nil {
		return err
	}

	sdkDir := defaultAndroidSDKDir
	cb(fmt.Sprintf("=== PENGALIHAN ANDROID SDK (sdkmanager) KE API %s ===", api))

	if findJavaHome() == "" {
		cb("Java JDK belum terdeteksi, memasang OpenJDK 21 terlebih dahulu...")
		if err := inst.InstallJava(ctx, cb, "21"); err != nil {
			return fmt.Errorf("gagal memasang Java JDK untuk sdkmanager: %w", err)
		}
	}

	if err := inst.ensureAndroidCmdlineTools(ctx, cb, sdkDir); err != nil {
		return err
	}

	sdkManager := filepath.Join(sdkDir, "cmdline-tools", "latest", "bin", "sdkmanager")
	if _, err := os.Stat(sdkManager); err != nil {
		return fmt.Errorf("sdkmanager tidak ditemukan di %s", sdkManager)
	}

	platformDir := filepath.Join(sdkDir, "platforms", "android-"+api)
	hasPlatform := dirExists(platformDir)
	btVer := MatchingBuildToolsVersion(sdkDir, api)
	hasBuildTools := btVer != ""

	if !hasPlatform || !hasBuildTools {
		cb(fmt.Sprintf("[1/3] Menyiapkan paket SDK API %s via sdkmanager...", api))
		_ = inst.runCmdStdin(ctx, cb, strings.Repeat("y\n", 50), sdkManager, "--sdk_root="+sdkDir, "--licenses")

		platformPkg := "platforms;android-" + api
		major := strings.Split(api, ".")[0]
		buildToolsPkg := "build-tools;" + major + ".0.0"

		tCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		listCmd := exec.CommandContext(tCtx, sdkManager, "--sdk_root="+sdkDir, "--list")
		_, userHome, _ := resolveSDKOwner()
		listCmd.Env = androidToolEnv(userHome, findJavaHome())
		out, listErr := listCmd.Output()
		cancel()
		if listErr == nil {
			listedPlat, listedBT := parseSDKManagerPackagesFromList(string(out), api)
			if listedPlat != "" {
				platformPkg = listedPlat
			}
			buildToolsPkg = listedBT
		}

		pkgs := []string{"--sdk_root=" + sdkDir, "platform-tools"}
		if !hasPlatform {
			pkgs = append(pkgs, platformPkg)
		}
		if !hasBuildTools && buildToolsPkg != "" {
			pkgs = append(pkgs, buildToolsPkg)
		}

		cb(fmt.Sprintf("Mengunduh & memasang: %s...", strings.Join(pkgs[1:], ", ")))
		if err := inst.runCmdStdin(ctx, cb, strings.Repeat("y\n", 20), sdkManager, pkgs...); err != nil {
			return fmt.Errorf("gagal memasang Android SDK API %s via sdkmanager: %w", api, err)
		}

		if !dirExists(platformDir) {
			return fmt.Errorf("direktori %s tidak ditemukan setelah instalasi sdkmanager", platformDir)
		}
		btVer = MatchingBuildToolsVersion(sdkDir, api)
	} else {
		cb(fmt.Sprintf("[1/3] Android SDK API %s sudah terpasang lokal (Build-Tools %s).", api, btVer))
	}

	cb(fmt.Sprintf("[2/3] Menyimpan target Android SDK aktif ke API %s...", api))
	inst.writeAndroidSDKActiveState(ctx, cb, api)

	cb("[3/3] Menyelaraskan kepemilikan SDK & environment...")
	inst.finalizeSDKDirOwnership(ctx, cb, sdkDir)
	inst.ensureWdevProfileEnv(ctx, cb)

	if btVer != "" {
		cb(fmt.Sprintf("✓ [SELESAI] Android SDK (sdkmanager) aktif pada API %s (Build-Tools %s).", api, btVer))
	} else {
		cb(fmt.Sprintf("✓ [SELESAI] Android SDK (sdkmanager) aktif pada API %s.", api))
	}
	return nil
}
