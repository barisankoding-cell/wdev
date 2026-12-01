package installer

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"wdev/internal/i18n"
)

// AVDSystemImage merepresentasikan system image Android SDK untuk emulator AVD.
type AVDSystemImage struct {
	Package     string `json:"package"`
	APILevel    string `json:"api_level"`
	Tag         string `json:"tag"`
	ABI         string `json:"abi"`
	Installed   bool   `json:"installed"`
	DisplayName string `json:"display_name"`
}

// AVDDeviceProfile merepresentasikan profil perangkat keras AVD.
type AVDDeviceProfile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	OEM  string `json:"oem,omitempty"`
}

// AVDInfo merepresentasikan satu Android Virtual Device (AVD) pada host.
type AVDInfo struct {
	Name      string `json:"name"`
	Device    string `json:"device"`
	Path      string `json:"path"`
	Target    string `json:"target"`
	ABI       string `json:"abi"`
	APILevel  string `json:"api_level"`
	Tag       string `json:"tag"`
	RAMMB     int    `json:"ram_mb"`
	DiskSize  string `json:"disk_size,omitempty"`
	Skin      string `json:"skin,omitempty"`
	Running   bool   `json:"running"`
	ADBSerial string `json:"adb_serial,omitempty"`
}

// AVDStatusReport merangkum kesiapan emulator, KVM, system image, dan daftar AVD.
type AVDStatusReport struct {
	SDKDir                string             `json:"sdk_dir"`
	SDKManagerInstalled   bool               `json:"sdkmanager_installed"`
	AVDManagerInstalled   bool               `json:"avdmanager_installed"`
	EmulatorInstalled     bool               `json:"emulator_installed"`
	EmulatorVersion       string             `json:"emulator_version,omitempty"`
	ADBInstalled          bool               `json:"adb_installed"`
	JavaInstalled         bool               `json:"java_installed"`
	JavaHome              string             `json:"java_home,omitempty"`
	KVMAvailable          bool               `json:"kvm_available"`
	KVMMessage            string             `json:"kvm_message"`
	TargetUser            string             `json:"target_user,omitempty"`
	AVDHome               string             `json:"avd_home"`
	SystemImages          []AVDSystemImage   `json:"system_images"`
	AvailableSystemImages []AVDSystemImage   `json:"available_system_images"`
	DeviceProfiles        []AVDDeviceProfile `json:"device_profiles"`
	AVDs                  []AVDInfo          `json:"avds"`
}

// CreateAVDRequest parameter pembuatan AVD baru.
type CreateAVDRequest struct {
	Name        string `json:"name"`
	SystemImage string `json:"system_image"`
	Device      string `json:"device"`
	RAMMB       int    `json:"ram_mb"`
	SDCard      string `json:"sdcard"`
	Force       bool   `json:"force"`
}

var (
	avdNameRe        = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	avdAPILevelRe    = regexp.MustCompile(`^[0-9]{2}(\.[0-9]+)?$`)
	avdTagRe         = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	avdDeviceIDRe    = regexp.MustCompile(`^[a-zA-Z0-9._ ()-]{1,64}$`)
	avdSDCardSizeRe  = regexp.MustCompile(`^[0-9]+[MG]$`)
	avdInstallSpecRe = regexp.MustCompile(`^[a-zA-Z0-9._;/-]{1,96}$`)
	avdSysImgPkgRe   = regexp.MustCompile(`^system-images;android-[0-9]{2}(\.[0-9]+)?;[a-zA-Z0-9_-]{1,64};[a-zA-Z0-9_-]{1,32}$`)
)

var avdCatalogCache struct {
	mu             sync.RWMutex
	images         []AVDSystemImage
	imagesChecked  time.Time
	devices        []AVDDeviceProfile
	devicesChecked time.Time
}

func hostAndroidABI() string {
	if runtime.GOARCH == "arm64" {
		return "arm64-v8a"
	}
	return "x86_64"
}

func normalizeAVDAPILevel(raw string) string {
	v := strings.TrimSpace(raw)
	v = strings.TrimPrefix(strings.ToLower(v), "android-")
	if v == "" {
		return "35"
	}
	if avdAPILevelRe.MatchString(v) {
		return v
	}
	return "35"
}

func formatAVDTagLabel(tag string) string {
	switch tag {
	case "google_apis_playstore":
		return "Google Play Store"
	case "google_apis_playstore_ps16k":
		return "Google Play Store (16KB Page)"
	case "google_apis_playstore_tablet":
		return "Google Play Tablet"
	case "google_apis":
		return "Google APIs"
	case "google_apis_ps16k":
		return "Google APIs (16KB Page)"
	case "google_apis_tablet":
		return "Google APIs Tablet"
	case "default":
		return "AOSP Default (No Google Apps)"
	case "google_atd":
		return "Google APIs ATD (Ringan)"
	case "aosp_atd":
		return "AOSP ATD (Ringan)"
	case "android-tv":
		return "Android TV"
	case "google-tv":
		return "Google TV"
	case "android-wear", "android-wear-signed":
		return "Wear OS"
	default:
		return tag
	}
}

func formatAndroidOSLabel(apiLevel string) string {
	switch {
	case strings.HasPrefix(apiLevel, "37"):
		return fmt.Sprintf("Android 17 (API %s)", apiLevel)
	case strings.HasPrefix(apiLevel, "36"):
		return fmt.Sprintf("Android 16 (API %s)", apiLevel)
	case apiLevel == "35":
		return "Android 15 (API 35)"
	case apiLevel == "34":
		return "Android 14 (API 34)"
	case apiLevel == "33":
		return "Android 13 (API 33)"
	case apiLevel == "32":
		return "Android 12L (API 32)"
	case apiLevel == "31":
		return "Android 12 (API 31)"
	case apiLevel == "30":
		return "Android 11 (API 30)"
	default:
		return "API " + apiLevel
	}
}

func formatAVDImageDisplayName(apiLevel, tag, abi string) string {
	return fmt.Sprintf("%s — %s (%s)", formatAndroidOSLabel(apiLevel), formatAVDTagLabel(tag), abi)
}

// parseAVDInstallSpec mengurai input versi/spec AVD seperti "35", "35;google_apis_playstore",
// atau paket lengkap "system-images;android-35;google_apis_playstore;x86_64".
func parseAVDInstallSpec(spec string) (apiLevel, tag, abi, pkg string) {
	spec = strings.TrimSpace(spec)
	abi = hostAndroidABI()
	tag = "google_apis"

	if strings.HasPrefix(spec, "system-images;") {
		parts := strings.Split(spec, ";")
		if len(parts) == 4 &&
			strings.HasPrefix(parts[1], "android-") &&
			avdTagRe.MatchString(parts[2]) &&
			avdTagRe.MatchString(parts[3]) {
			apiLevel = normalizeAVDAPILevel(parts[1])
			tag = parts[2]
			abi = parts[3]
			pkg = fmt.Sprintf("system-images;android-%s;%s;%s", apiLevel, tag, abi)
			return apiLevel, tag, abi, pkg
		}
	}

	if strings.Contains(spec, ";") || strings.Contains(spec, "/") {
		sep := ";"
		if !strings.Contains(spec, ";") {
			sep = "/"
		}
		parts := strings.Split(spec, sep)
		apiLevel = normalizeAVDAPILevel(parts[0])
		if len(parts) >= 2 && avdTagRe.MatchString(strings.TrimSpace(parts[1])) {
			tag = strings.TrimSpace(parts[1])
		}
		if len(parts) >= 3 && avdTagRe.MatchString(strings.TrimSpace(parts[2])) {
			abi = strings.TrimSpace(parts[2])
		}
		pkg = fmt.Sprintf("system-images;android-%s;%s;%s", apiLevel, tag, abi)
		return apiLevel, tag, abi, pkg
	}

	apiLevel = normalizeAVDAPILevel(spec)
	pkg = fmt.Sprintf("system-images;android-%s;%s;%s", apiLevel, tag, abi)
	return apiLevel, tag, abi, pkg
}

// findJavaHome mencari JDK yang tersedia untuk menjalankan sdkmanager/avdmanager.
func findJavaHome() string {
	if jh := strings.TrimSpace(os.Getenv("JAVA_HOME")); jh != "" {
		if _, err := os.Stat(filepath.Join(jh, "bin", "java")); err == nil {
			return jh
		}
	}
	if javaBin := findTool("java"); javaBin != "" {
		if real, err := filepath.EvalSymlinks(javaBin); err == nil {
			javaBin = real
		}
		binDir := filepath.Dir(javaBin)
		root := filepath.Dir(binDir)
		if _, err := os.Stat(filepath.Join(root, "bin", "java")); err == nil {
			return root
		}
	}
	_, userHome, _ := resolveSDKOwner()
	var globs []string
	if userHome != "" {
		globs = append(globs, filepath.Join(userHome, "Apps", "jdk-*"))
	}
	globs = append(globs, "/usr/lib/jvm/java-*", "/usr/lib/jvm/temurin-*", "/usr/lib/jvm/default-java")
	for _, g := range globs {
		matches, _ := filepath.Glob(g)
		sort.Sort(sort.Reverse(sort.StringSlice(matches)))
		for _, m := range matches {
			if _, err := os.Stat(filepath.Join(m, "bin", "java")); err == nil {
				return m
			}
		}
	}
	return ""
}

func androidToolEnv(userHome, javaHome string) []string {
	overrides := [][2]string{
		{"ANDROID_HOME", defaultAndroidSDKDir},
		{"ANDROID_SDK_ROOT", defaultAndroidSDKDir},
	}
	if userHome != "" {
		overrides = append(overrides, [2]string{"HOME", userHome})
		overrides = append(overrides, [2]string{"ANDROID_USER_HOME", filepath.Join(userHome, ".android")})
	}
	if javaHome != "" {
		overrides = append(overrides, [2]string{"JAVA_HOME", javaHome})
	}

	basePath := os.Getenv("PATH")
	sdkPaths := []string{
		filepath.Join(defaultAndroidSDKDir, "emulator"),
		filepath.Join(defaultAndroidSDKDir, "platform-tools"),
		filepath.Join(defaultAndroidSDKDir, "cmdline-tools", "latest", "bin"),
	}
	if javaHome != "" {
		sdkPaths = append(sdkPaths, filepath.Join(javaHome, "bin"))
	}
	newPath := strings.Join(sdkPaths, ":")
	if basePath != "" {
		newPath += ":" + basePath
	}
	overrides = append(overrides, [2]string{"PATH", newPath})

	return withEnvOverrides(os.Environ(), overrides)
}

func readEmulatorVersion(sdkDir string) string {
	props := filepath.Join(sdkDir, "emulator", "source.properties")
	data, err := os.ReadFile(props)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "Pkg.Revision=") {
			return strings.TrimSpace(strings.TrimPrefix(line, "Pkg.Revision="))
		}
	}
	return ""
}

func scanInstalledSystemImages(sdkDir string) []AVDSystemImage {
	sysImgRoot := filepath.Join(sdkDir, "system-images")
	apiDirs, err := os.ReadDir(sysImgRoot)
	if err != nil {
		return []AVDSystemImage{}
	}
	out := make([]AVDSystemImage, 0)
	for _, apiDir := range apiDirs {
		if !apiDir.IsDir() || !strings.HasPrefix(apiDir.Name(), "android-") {
			continue
		}
		apiLevel := strings.TrimPrefix(apiDir.Name(), "android-")
		tagDirs, err := os.ReadDir(filepath.Join(sysImgRoot, apiDir.Name()))
		if err != nil {
			continue
		}
		for _, tagDir := range tagDirs {
			if !tagDir.IsDir() {
				continue
			}
			tag := tagDir.Name()
			abiDirs, err := os.ReadDir(filepath.Join(sysImgRoot, apiDir.Name(), tag))
			if err != nil {
				continue
			}
			for _, abiDir := range abiDirs {
				if !abiDir.IsDir() {
					continue
				}
				abi := abiDir.Name()
				abiPath := filepath.Join(sysImgRoot, apiDir.Name(), tag, abi)
				if _, err := os.Stat(filepath.Join(abiPath, "source.properties")); err != nil {
					continue
				}
				pkg := fmt.Sprintf("system-images;%s;%s;%s", apiDir.Name(), tag, abi)
				out = append(out, AVDSystemImage{
					Package:     pkg,
					APILevel:    apiLevel,
					Tag:         tag,
					ABI:         abi,
					Installed:   true,
					DisplayName: formatAVDImageDisplayName(apiLevel, tag, abi),
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].APILevel != out[j].APILevel {
			return out[i].APILevel > out[j].APILevel
		}
		return out[i].Package < out[j].Package
	})
	return out
}

func curatedAVDSystemImageCatalog(abi string) []AVDSystemImage {
	if abi == "" {
		abi = hostAndroidABI()
	}
	apis := []string{"37.0", "36", "35", "34", "33"}
	tags := []string{
		"google_apis_playstore",
		"google_apis",
		"default",
		"google_atd",
		"google_apis_playstore_ps16k",
	}
	var catalog []AVDSystemImage
	for _, api := range apis {
		for _, tag := range tags {
			if tag == "google_apis_playstore_ps16k" && api != "37.0" && api != "36" && api != "35" {
				continue
			}
			pkg := fmt.Sprintf("system-images;android-%s;%s;%s", api, tag, abi)
			catalog = append(catalog, AVDSystemImage{
				Package:     pkg,
				APILevel:    api,
				Tag:         tag,
				ABI:         abi,
				Installed:   false,
				DisplayName: formatAVDImageDisplayName(api, tag, abi),
			})
		}
	}
	return catalog
}

func mergeAVDSystemImages(installed, catalog []AVDSystemImage) []AVDSystemImage {
	installedSet := make(map[string]bool, len(installed))
	for _, img := range installed {
		installedSet[img.Package] = true
	}
	seen := make(map[string]bool, len(installed)+len(catalog))
	merged := make([]AVDSystemImage, 0, len(installed)+len(catalog))
	for _, img := range installed {
		img.Installed = true
		seen[img.Package] = true
		merged = append(merged, img)
	}
	for _, img := range catalog {
		if seen[img.Package] {
			continue
		}
		img.Installed = installedSet[img.Package]
		seen[img.Package] = true
		merged = append(merged, img)
	}
	return merged
}

func fetchRemoteSystemImages(ctx context.Context, sdkMgr, javaHome, abi string) []AVDSystemImage {
	tCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tCtx, sdkMgr, "--sdk_root="+defaultAndroidSDKDir, "--list")
	_, userHome, _ := resolveSDKOwner()
	cmd.Env = androidToolEnv(userHome, javaHome)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}

	var list []AVDSystemImage
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "system-images;android-") {
			continue
		}
		pkg := strings.TrimSpace(strings.Split(trimmed, "|")[0])
		parts := strings.Split(pkg, ";")
		if len(parts) != 4 {
			continue
		}
		imgABI := parts[3]
		if abi != "" && imgABI != abi {
			continue
		}
		api := strings.TrimPrefix(parts[1], "android-")
		tag := parts[2]
		if seen[pkg] {
			continue
		}
		seen[pkg] = true
		list = append(list, AVDSystemImage{
			Package:     pkg,
			APILevel:    api,
			Tag:         tag,
			ABI:         imgABI,
			DisplayName: formatAVDImageDisplayName(api, tag, imgABI),
		})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].APILevel != list[j].APILevel {
			return list[i].APILevel > list[j].APILevel
		}
		return avdTagPriority(list[i].Tag) < avdTagPriority(list[j].Tag)
	})
	return list
}

func avdTagPriority(tag string) int {
	switch tag {
	case "google_apis_playstore":
		return 1
	case "google_apis":
		return 2
	case "default":
		return 3
	case "google_atd":
		return 4
	case "aosp_atd":
		return 5
	case "google_apis_playstore_ps16k":
		return 6
	default:
		return 50
	}
}

func defaultAVDDeviceProfiles() []AVDDeviceProfile {
	return []AVDDeviceProfile{
		{ID: "pixel_4", Name: "Pixel 4 (Compact, Ringan)", OEM: "Google"},
		{ID: "pixel_6a", Name: "Pixel 6a", OEM: "Google"},
		{ID: "pixel_7a", Name: "Pixel 7a", OEM: "Google"},
		{ID: "pixel_8", Name: "Pixel 8", OEM: "Google"},
		{ID: "pixel_9", Name: "Pixel 9", OEM: "Google"},
		{ID: "medium_phone", Name: "Medium Phone (Generic)", OEM: "Generic"},
		{ID: "small_phone", Name: "Small Phone (Low RAM)", OEM: "Generic"},
		{ID: "medium_tablet", Name: "Medium Tablet (Generic)", OEM: "Generic"},
		{ID: "Nexus 5X", Name: "Nexus 5X", OEM: "Google"},
	}
}

func formatDeviceProfileName(id string) string {
	switch id {
	case "pixel_4":
		return "Pixel 4 (Compact, Ringan)"
	case "small_phone":
		return "Small Phone (Low RAM)"
	case "medium_phone":
		return "Medium Phone (Generic)"
	case "medium_tablet":
		return "Medium Tablet (Generic)"
	default:
		s := strings.ReplaceAll(id, "_", " ")
		return strings.Title(s)
	}
}

func fetchAVDDeviceProfiles(ctx context.Context, avdMgr, javaHome string) []AVDDeviceProfile {
	tCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tCtx, avdMgr, "list", "device", "-c")
	_, userHome, _ := resolveSDKOwner()
	cmd.Env = androidToolEnv(userHome, javaHome)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	preferredOrder := map[string]int{
		"pixel_4":       1,
		"pixel_6a":      2,
		"pixel_7a":      3,
		"pixel_8":       4,
		"pixel_9":       5,
		"pixel_10":      6,
		"medium_phone":  7,
		"small_phone":   8,
		"medium_tablet": 9,
		"Nexus 5X":      10,
	}
	var list []AVDDeviceProfile
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(out), "\n") {
		id := strings.TrimSpace(line)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		oem := "Generic"
		if strings.HasPrefix(id, "pixel") || strings.HasPrefix(id, "Nexus") || strings.Contains(id, "Galaxy") {
			oem = "Google"
		}
		list = append(list, AVDDeviceProfile{
			ID:   id,
			Name: formatDeviceProfileName(id),
			OEM:  oem,
		})
	}
	sort.SliceStable(list, func(i, j int) bool {
		pi, oki := preferredOrder[list[i].ID]
		pj, okj := preferredOrder[list[j].ID]
		if oki && okj {
			return pi < pj
		}
		if oki != okj {
			return oki
		}
		return list[i].ID < list[j].ID
	})
	return list
}

func checkKVMSupport(ctx context.Context, emulatorBin string) (bool, string) {
	if _, err := os.Stat("/dev/kvm"); err != nil {
		return false, "/dev/kvm tidak ditemukan (pastikan virtualisasi CPU Intel VT-x / AMD-V aktif di BIOS)"
	}
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return false, fmt.Sprintf("/dev/kvm ada tetapi tidak dapat diakses (%v); tambahkan user ke grup kvm", err)
	}
	_ = f.Close()

	if emulatorBin != "" {
		tCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(tCtx, emulatorBin, "-accel-check").CombinedOutput()
		text := strings.TrimSpace(string(out))
		if err == nil && strings.Contains(strings.ToLower(text), "kvm") {
			for _, line := range strings.Split(text, "\n") {
				if strings.Contains(strings.ToLower(line), "kvm") {
					return true, strings.TrimSpace(line)
				}
			}
		}
	}
	return true, "KVM (/dev/kvm) aktif dan siap digunakan"
}

func listRunningEmulators(ctx context.Context, adbBin string) map[string]string {
	running := make(map[string]string) // avdName -> serial
	if adbBin == "" {
		return running
	}
	tCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tCtx, adbBin, "devices").Output()
	if err != nil {
		return running
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.HasPrefix(fields[0], "emulator-") && fields[1] == "device" {
			serial := fields[0]
			nCtx, nCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			nameOut, nErr := exec.CommandContext(nCtx, adbBin, "-s", serial, "emu", "avd", "name").Output()
			nCancel()
			if nErr == nil {
				firstLine := strings.TrimSpace(strings.Split(string(nameOut), "\n")[0])
				if firstLine != "" && firstLine != "OK" {
					running[firstLine] = serial
				}
			}
		}
	}
	return running
}

func parseINIFile(path string) map[string]string {
	res := make(map[string]string)
	f, err := os.Open(path)
	if err != nil {
		return res
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			res[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return res
}

func scanAVDs(avdHome string, runningMap map[string]string) []AVDInfo {
	entries, err := os.ReadDir(avdHome)
	if err != nil {
		return []AVDInfo{}
	}
	avds := make([]AVDInfo, 0)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".ini") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".ini")
		iniMap := parseINIFile(filepath.Join(avdHome, entry.Name()))
		avdDir := iniMap["path"]
		if avdDir == "" && iniMap["path.rel"] != "" {
			avdDir = filepath.Join(filepath.Dir(avdHome), iniMap["path.rel"])
		}
		if avdDir == "" {
			avdDir = filepath.Join(avdHome, name+".avd")
		}
		cfgMap := parseINIFile(filepath.Join(avdDir, "config.ini"))

		ramMB := 0
		if rStr := cfgMap["hw.ramSize"]; rStr != "" {
			if n, err := strconv.Atoi(rStr); err == nil {
				ramMB = n
			}
		}
		apiLevel := strings.TrimPrefix(iniMap["target"], "android-")
		if apiLevel == "" {
			apiLevel = strings.TrimPrefix(cfgMap["target"], "android-")
		}
		if apiLevel == "" && cfgMap["image.sysdir.1"] != "" {
			parts := strings.Split(strings.Trim(cfgMap["image.sysdir.1"], "/"), "/")
			if len(parts) >= 2 && strings.HasPrefix(parts[1], "android-") {
				apiLevel = strings.TrimPrefix(parts[1], "android-")
			}
		}

		device := cfgMap["hw.device.name"]
		if cfgMap["hw.device.manufacturer"] != "" && device != "" {
			device = device + " (" + cfgMap["hw.device.manufacturer"] + ")"
		}
		abi := cfgMap["abi.type"]
		if abi == "" {
			abi = cfgMap["hw.cpu.arch"]
		}
		tag := cfgMap["tag.display"]
		if tag == "" {
			tag = cfgMap["tag.id"]
		}

		serial, isRunning := runningMap[name]
		avds = append(avds, AVDInfo{
			Name:      name,
			Device:    device,
			Path:      avdDir,
			Target:    iniMap["target"],
			ABI:       abi,
			APILevel:  apiLevel,
			Tag:       tag,
			RAMMB:     ramMB,
			DiskSize:  cfgMap["disk.dataPartition.size"],
			Skin:      cfgMap["skin.name"],
			Running:   isRunning,
			ADBSerial: serial,
		})
	}
	sort.Slice(avds, func(i, j int) bool {
		return avds[i].Name < avds[j].Name
	})
	return avds
}

// GetAVDStatus mengumpulkan status lengkap AVD Manager menggunakan cache katalog.
func (inst *Installer) GetAVDStatus(ctx context.Context) AVDStatusReport {
	return inst.GetAVDStatusWithCatalog(ctx, false)
}

// GetAVDStatusWithCatalog mengumpulkan status AVD Manager serta katalog system image & profil perangkat.
func (inst *Installer) GetAVDStatusWithCatalog(ctx context.Context, refreshCatalog bool) AVDStatusReport {
	sdkDir := defaultAndroidSDKDir
	sdkMgr := filepath.Join(sdkDir, "cmdline-tools", "latest", "bin", "sdkmanager")
	avdMgr := filepath.Join(sdkDir, "cmdline-tools", "latest", "bin", "avdmanager")
	emulatorBin := filepath.Join(sdkDir, "emulator", "emulator")
	adbBin := filepath.Join(sdkDir, "platform-tools", "adb")

	_, sdkMgrErr := os.Stat(sdkMgr)
	_, avdMgrErr := os.Stat(avdMgr)
	_, emuErr := os.Stat(emulatorBin)
	_, adbErr := os.Stat(adbBin)

	if adbErr != nil {
		if found := findTool("adb"); found != "" {
			adbBin = found
			adbErr = nil
		}
	}

	targetUser, userHome, _ := resolveSDKOwner()
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	avdHome := filepath.Join(userHome, ".android", "avd")
	javaHome := findJavaHome()

	emuBinForKVM := ""
	if emuErr == nil {
		emuBinForKVM = emulatorBin
	}
	kvmOK, kvmMsg := checkKVMSupport(ctx, emuBinForKVM)

	adbForList := ""
	if adbErr == nil {
		adbForList = adbBin
	}
	runningMap := listRunningEmulators(ctx, adbForList)
	installedImages := scanInstalledSystemImages(sdkDir)
	if installedImages == nil {
		installedImages = []AVDSystemImage{}
	}

	abi := hostAndroidABI()
	var remoteCatalog []AVDSystemImage
	var deviceProfiles []AVDDeviceProfile

	avdCatalogCache.mu.RLock()
	if !refreshCatalog && len(avdCatalogCache.images) > 0 && time.Since(avdCatalogCache.imagesChecked) < 15*time.Minute {
		remoteCatalog = avdCatalogCache.images
	}
	if !refreshCatalog && len(avdCatalogCache.devices) > 0 && time.Since(avdCatalogCache.devicesChecked) < 15*time.Minute {
		deviceProfiles = avdCatalogCache.devices
	}
	avdCatalogCache.mu.RUnlock()

	if refreshCatalog && sdkMgrErr == nil && javaHome != "" {
		if fetched := fetchRemoteSystemImages(ctx, sdkMgr, javaHome, abi); len(fetched) > 0 {
			remoteCatalog = fetched
			avdCatalogCache.mu.Lock()
			avdCatalogCache.images = fetched
			avdCatalogCache.imagesChecked = time.Now()
			avdCatalogCache.mu.Unlock()
		}
	}
	if len(deviceProfiles) == 0 && avdMgrErr == nil && javaHome != "" {
		if fetchedDev := fetchAVDDeviceProfiles(ctx, avdMgr, javaHome); len(fetchedDev) > 0 {
			deviceProfiles = fetchedDev
			avdCatalogCache.mu.Lock()
			avdCatalogCache.devices = fetchedDev
			avdCatalogCache.devicesChecked = time.Now()
			avdCatalogCache.mu.Unlock()
		}
	}
	if len(remoteCatalog) == 0 {
		remoteCatalog = curatedAVDSystemImageCatalog(abi)
	}
	if len(deviceProfiles) == 0 {
		deviceProfiles = defaultAVDDeviceProfiles()
	}

	availableImages := mergeAVDSystemImages(installedImages, remoteCatalog)

	return AVDStatusReport{
		SDKDir:                sdkDir,
		SDKManagerInstalled:   sdkMgrErr == nil,
		AVDManagerInstalled:   avdMgrErr == nil,
		EmulatorInstalled:     emuErr == nil,
		EmulatorVersion:       readEmulatorVersion(sdkDir),
		ADBInstalled:          adbErr == nil,
		JavaInstalled:         javaHome != "",
		JavaHome:              javaHome,
		KVMAvailable:          kvmOK,
		KVMMessage:            kvmMsg,
		TargetUser:            targetUser,
		AVDHome:               avdHome,
		SystemImages:          installedImages,
		AvailableSystemImages: availableImages,
		DeviceProfiles:        deviceProfiles,
		AVDs:                  scanAVDs(avdHome, runningMap),
	}
}

// InstallAndroidAVD memasang Android Emulator dan System Image di /usr/local/android-sdk.
// Parameter spec mendukung API level ("35"), API+tag ("35;google_apis_playstore"),
// atau nama paket penuh ("system-images;android-35;google_apis_playstore;x86_64").
func (inst *Installer) InstallAndroidAVD(ctx context.Context, cb LogCallback, spec string) error {
	api, tag, abi, sysImgPkg := parseAVDInstallSpec(spec)
	sdkDir := defaultAndroidSDKDir

	cb(fmt.Sprintf("--- [AVD] Memasang Android Emulator & System Image (%s) ---", sysImgPkg))

	if findJavaHome() == "" {
		cb("Java JDK belum terdeteksi, memasang OpenJDK 21 terlebih dahulu...")
		if err := inst.InstallJava(ctx, cb, "21"); err != nil {
			return fmt.Errorf("gagal memasang Java JDK untuk Android SDK: %w", err)
		}
	}

	sdkManager := filepath.Join(sdkDir, "cmdline-tools", "latest", "bin", "sdkmanager")
	if _, err := os.Stat(sdkManager); os.IsNotExist(err) {
		cb("Android Command Line Tools belum terpasang, memasang Android SDK dasar terlebih dahulu...")
		if err := inst.InstallAndroidSDK(ctx, cb); err != nil {
			return err
		}
	}

	cb("Menerima lisensi Android SDK & Emulator...")
	_ = inst.runCmdStdin(ctx, cb, strings.Repeat("y\n", 50), sdkManager, "--sdk_root="+sdkDir, "--licenses")

	cb(fmt.Sprintf("Mengunduh & memasang paket: emulator, platforms;android-%s, %s...", api, sysImgPkg))
	if err := inst.runCmdStdin(
		ctx,
		cb,
		strings.Repeat("y\n", 20),
		sdkManager,
		"--sdk_root="+sdkDir,
		"emulator",
		"platform-tools",
		"platforms;android-"+api,
		sysImgPkg,
	); err != nil {
		return fmt.Errorf("gagal memasang paket AVD/Emulator (%s / %s) via sdkmanager: %w", tag, abi, err)
	}

	// Pastikan user target berada di grup kvm bila /dev/kvm tersedia.
	if _, err := os.Stat("/dev/kvm"); err == nil {
		if targetUser, _, uid := resolveSDKOwner(); targetUser != "" && uid != 0 {
			if out, err := exec.CommandContext(ctx, "id", "-nG", targetUser).Output(); err == nil {
				groups := strings.Fields(string(out))
				hasKVM := false
				for _, g := range groups {
					if g == "kvm" {
						hasKVM = true
						break
					}
				}
				if !hasKVM {
					cb(fmt.Sprintf("Menambahkan user %s ke grup kvm untuk akselerasi emulator...", targetUser))
					_ = inst.runCmd(ctx, cb, "usermod", "-aG", "kvm", targetUser)
				}
			}
		}
	}

	inst.finalizeSDKDirOwnership(ctx, cb, sdkDir)
	inst.ensureWdevProfileEnv(ctx, cb)
	cb(fmt.Sprintf("✓ Android Emulator & System Image (%s) siap digunakan di %s", sysImgPkg, sdkDir))
	return nil
}

func (inst *Installer) runAsTargetUserCommand(ctx context.Context, targetUser, userHome, javaHome, stdinData, bin string, args ...string) ([]byte, error) {
	envSlice := androidToolEnv(userHome, javaHome)
	var cmd *exec.Cmd
	if os.Geteuid() == 0 && targetUser != "" {
		envArgs := []string{
			"HOME=" + userHome,
			"ANDROID_HOME=" + defaultAndroidSDKDir,
			"ANDROID_SDK_ROOT=" + defaultAndroidSDKDir,
			"ANDROID_USER_HOME=" + filepath.Join(userHome, ".android"),
		}
		if javaHome != "" {
			envArgs = append(envArgs, "JAVA_HOME="+javaHome)
		}
		runArgs := append([]string{"-u", targetUser, "--", "env"}, envArgs...)
		runArgs = append(runArgs, bin)
		runArgs = append(runArgs, args...)
		cmd = exec.CommandContext(ctx, "runuser", runArgs...)
	} else {
		cmd = exec.CommandContext(ctx, bin, args...)
		cmd.Env = envSlice
	}
	if stdinData != "" {
		cmd.Stdin = strings.NewReader(stdinData)
	}
	return cmd.CombinedOutput()
}

// CreateAVD membuat Android Virtual Device baru menggunakan avdmanager.
func (inst *Installer) CreateAVD(ctx context.Context, req CreateAVDRequest) (AVDInfo, error) {
	name := strings.TrimSpace(req.Name)
	if !avdNameRe.MatchString(name) {
		return AVDInfo{}, fmt.Errorf("nama AVD tidak valid (gunakan huruf, angka, titik, garis bawah, atau tanda hubung; maks 64 karakter)")
	}
	sysImg := strings.TrimSpace(req.SystemImage)
	if !avdSysImgPkgRe.MatchString(sysImg) {
		return AVDInfo{}, fmt.Errorf("paket system image tidak valid")
	}
	parts := strings.Split(sysImg, ";")
	imgDir := filepath.Join(defaultAndroidSDKDir, "system-images", parts[1], parts[2], parts[3])
	if _, err := os.Stat(filepath.Join(imgDir, "source.properties")); err != nil {
		return AVDInfo{}, fmt.Errorf("system image %s belum terpasang lengkap di %s", sysImg, defaultAndroidSDKDir)
	}

	avdMgr := filepath.Join(defaultAndroidSDKDir, "cmdline-tools", "latest", "bin", "avdmanager")
	if _, err := os.Stat(avdMgr); err != nil {
		return AVDInfo{}, fmt.Errorf("avdmanager tidak ditemukan di %s; pasang Android SDK terlebih dahulu", avdMgr)
	}
	javaHome := findJavaHome()
	if javaHome == "" {
		return AVDInfo{}, fmt.Errorf("Java JDK tidak ditemukan; pasang OpenJDK Java terlebih dahulu")
	}

	device := strings.TrimSpace(req.Device)
	if device != "" && !avdDeviceIDRe.MatchString(device) {
		return AVDInfo{}, fmt.Errorf("profil perangkat AVD tidak valid")
	}
	sdcard := strings.TrimSpace(req.SDCard)
	if sdcard == "" {
		sdcard = "512M"
	}
	if !avdSDCardSizeRe.MatchString(sdcard) {
		return AVDInfo{}, fmt.Errorf("ukuran SD card tidak valid (contoh: 512M atau 2G)")
	}

	targetUser, userHome, uid := resolveSDKOwner()
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}
	_ = os.MkdirAll(filepath.Join(userHome, ".android", "avd"), 0o755)
	ensureAVDUserDirOwned(userHome, targetUser, uid)

	args := []string{"create", "avd", "-n", name, "-k", sysImg, "-c", sdcard}
	if device != "" {
		args = append(args, "-d", device)
	}
	if req.Force {
		args = append(args, "--force")
	}

	out, err := inst.runAsTargetUserCommand(ctx, targetUser, userHome, javaHome, "no\n", avdMgr, args...)
	if err != nil {
		return AVDInfo{}, fmt.Errorf("gagal membuat AVD %s: %v (%s)", name, err, strings.TrimSpace(string(out)))
	}

	// Sesuaikan RAM, Play Store, dan akselerasi GPU di config.ini bila diminta.
	isPlayStore := strings.Contains(parts[2], "playstore")
	avdCfgPath := filepath.Join(userHome, ".android", "avd", name+".avd", "config.ini")
	if rawCfg, err := os.ReadFile(avdCfgPath); err == nil {
		lines := strings.Split(string(rawCfg), "\n")
		ramVal := req.RAMMB
		if ramVal > 0 {
			if ramVal < 512 {
				ramVal = 512
			}
			if ramVal > 8192 {
				ramVal = 8192
			}
		}
		updated := make([]string, 0, len(lines)+4)
		seenRAM := false
		seenGPU := false
		seenGPUMode := false
		seenPlayStore := false
		for _, line := range lines {
			switch {
			case ramVal > 0 && strings.HasPrefix(line, "hw.ramSize="):
				updated = append(updated, fmt.Sprintf("hw.ramSize=%d", ramVal))
				seenRAM = true
			case strings.HasPrefix(line, "hw.gpu.enabled="):
				updated = append(updated, "hw.gpu.enabled=yes")
				seenGPU = true
			case strings.HasPrefix(line, "hw.gpu.mode="):
				updated = append(updated, "hw.gpu.mode=auto")
				seenGPUMode = true
			case isPlayStore && strings.HasPrefix(line, "PlayStore.enabled="):
				updated = append(updated, "PlayStore.enabled=true")
				seenPlayStore = true
			default:
				updated = append(updated, line)
			}
		}
		if ramVal > 0 && !seenRAM {
			updated = append(updated, fmt.Sprintf("hw.ramSize=%d", ramVal))
		}
		if !seenGPU {
			updated = append(updated, "hw.gpu.enabled=yes")
		}
		if !seenGPUMode {
			updated = append(updated, "hw.gpu.mode=auto")
		}
		if isPlayStore && !seenPlayStore {
			updated = append(updated, "PlayStore.enabled=true")
		}
		_ = os.WriteFile(avdCfgPath, []byte(strings.Join(updated, "\n")), 0o644)
		ensureAVDUserDirOwned(userHome, targetUser, uid)
	}

	report := inst.GetAVDStatus(ctx)
	for _, avd := range report.AVDs {
		if avd.Name == name {
			return avd, nil
		}
	}
	return AVDInfo{Name: name}, nil
}

// DeleteAVD menghentikan emulator (jika berjalan) dan menghapus AVD.
func (inst *Installer) DeleteAVD(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if !avdNameRe.MatchString(name) {
		return fmt.Errorf("nama AVD tidak valid")
	}

	_ = inst.StopAVD(ctx, name)

	targetUser, userHome, _ := resolveSDKOwner()
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}

	avdMgr := filepath.Join(defaultAndroidSDKDir, "cmdline-tools", "latest", "bin", "avdmanager")
	javaHome := findJavaHome()
	if _, err := os.Stat(avdMgr); err == nil && javaHome != "" {
		_, _ = inst.runAsTargetUserCommand(ctx, targetUser, userHome, javaHome, "", avdMgr, "delete", "avd", "-n", name)
	}

	avdHome := filepath.Join(userHome, ".android", "avd")
	iniPath := filepath.Join(avdHome, name+".ini")
	dirPath := filepath.Join(avdHome, name+".avd")
	_ = os.Remove(iniPath)
	_ = os.RemoveAll(dirPath)
	return nil
}

func ensureAVDUserDirOwned(userHome, targetUser string, uid int) {
	if os.Geteuid() != 0 || targetUser == "" || uid <= 0 || userHome == "" {
		return
	}
	androidDir := filepath.Join(userHome, ".android")
	if _, err := os.Stat(androidDir); err == nil {
		_ = exec.Command("chown", "-R", targetUser+":", androidDir).Run()
	}
}
func buildAVDSystemdRunArgs(unitName, userHome, avdName, logPath, emuBin string, emuArgs []string, envMap map[string]string) []string {
	sdArgs := []string{
		"--user",
		"--collect",
		"--unit=" + unitName,
		"--description=wdev Android Emulator (" + avdName + ")",
	}
	if userHome != "" {
		sdArgs = append(sdArgs, "--working-directory="+userHome)
	}
	if logPath != "" {
		sdArgs = append(sdArgs,
			"--property=StandardOutput=file:"+logPath,
			"--property=StandardError=file:"+logPath,
		)
	}
	sdkEnv := map[string]string{
		"HOME":              userHome,
		"ANDROID_HOME":      defaultAndroidSDKDir,
		"ANDROID_SDK_ROOT":  defaultAndroidSDKDir,
		"ANDROID_USER_HOME": filepath.Join(userHome, ".android"),
		"QT_QPA_PLATFORM":   "xcb",
	}
	for k, v := range sdkEnv {
		if v != "" {
			sdArgs = append(sdArgs, "--setenv="+k+"="+v)
		}
	}
	for _, key := range []string{
		"USER", "LOGNAME",
		"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
		"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY",
		"XDG_SESSION_TYPE", "XDG_CURRENT_DESKTOP", "XDG_SESSION_DESKTOP", "DESKTOP_SESSION",
		"LANG",
	} {
		if val := strings.TrimSpace(envMap[key]); val != "" {
			sdArgs = append(sdArgs, "--setenv="+key+"="+val)
		}
	}
	sdArgs = append(sdArgs, "--", emuBin)
	sdArgs = append(sdArgs, emuArgs...)
	return sdArgs
}

func detectUserDesktopEnv(uid int, userHome string) [][2]string {
	var extra [][2]string
	if d := os.Getenv("DISPLAY"); d != "" {
		extra = append(extra, [2]string{"DISPLAY", d})
	} else if _, err := os.Stat("/tmp/.X11-unix/X0"); err == nil {
		extra = append(extra, [2]string{"DISPLAY", ":0"})
	}
	if wd := os.Getenv("WAYLAND_DISPLAY"); wd != "" {
		extra = append(extra, [2]string{"WAYLAND_DISPLAY", wd})
	} else if uid > 0 {
		runtimeDir := fmt.Sprintf("/run/user/%d", uid)
		if _, err := os.Stat(filepath.Join(runtimeDir, "wayland-0")); err == nil {
			extra = append(extra, [2]string{"XDG_RUNTIME_DIR", runtimeDir}, [2]string{"WAYLAND_DISPLAY", "wayland-0"})
		}
		if _, err := os.Stat(filepath.Join(runtimeDir, "bus")); err == nil {
			extra = append(extra, [2]string{"DBUS_SESSION_BUS_ADDRESS", "unix:path=" + filepath.Join(runtimeDir, "bus")})
		}
		if matches, _ := filepath.Glob(filepath.Join(runtimeDir, ".mutter-Xwaylandauth.*")); len(matches) > 0 {
			extra = append(extra, [2]string{"XAUTHORITY", matches[0]})
		}
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		extra = append(extra, [2]string{"XDG_RUNTIME_DIR", xdg})
	}
	if xa := os.Getenv("XAUTHORITY"); xa != "" {
		extra = append(extra, [2]string{"XAUTHORITY", xa})
	} else if userHome != "" {
		if _, err := os.Stat(filepath.Join(userHome, ".Xauthority")); err == nil {
			extra = append(extra, [2]string{"XAUTHORITY", filepath.Join(userHome, ".Xauthority")})
		}
	}
	extra = append(extra, [2]string{"QT_QPA_PLATFORM", "xcb"})
	return extra
}

// StartAVD menjalankan Android Emulator untuk AVD tertentu di background.
func (inst *Installer) StartAVD(ctx context.Context, name string, headless bool) error {
	name = strings.TrimSpace(name)
	if !avdNameRe.MatchString(name) {
		return fmt.Errorf("nama AVD tidak valid")
	}

	emuBin := filepath.Join(defaultAndroidSDKDir, "emulator", "emulator")
	if _, err := os.Stat(emuBin); err != nil {
		return fmt.Errorf("Android Emulator belum terpasang di %s", emuBin)
	}

	report := inst.GetAVDStatus(ctx)
	found := false
	for _, avd := range report.AVDs {
		if avd.Name == name {
			if avd.Running {
				return fmt.Errorf("AVD %s sudah berjalan (%s)", name, avd.ADBSerial)
			}
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("AVD %s tidak ditemukan", name)
	}

	targetUser, userHome, uid := resolveSDKOwner()
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}

	guiEnvMap, _ := resolveOrcaDesktopGUIEnv(ctx, targetUser, userHome)
	desktopEnv := detectUserDesktopEnv(uid, userHome)
	for _, kv := range desktopEnv {
		if guiEnvMap[kv[0]] == "" && kv[1] != "" {
			guiEnvMap[kv[0]] = kv[1]
		}
	}

	hasDisplay := guiEnvMap["DISPLAY"] != "" || guiEnvMap["WAYLAND_DISPLAY"] != ""
	if !hasDisplay {
		headless = true
	}

	args := []string{"-avd", name}
	if headless {
		args = append(args, "-no-window", "-no-audio", "-gpu", "swiftshader_indirect")
	}

	logPath := filepath.Join(userHome, ".android", "avd", name+".avd", "emulator.log")
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	_ = os.WriteFile(logPath, nil, 0o644)
	ensureAVDUserDirOwned(userHome, targetUser, uid)

	// Ketika wdev.service berjalan sebagai root (dengan PrivateTmp=true), luncurkan emulator
	// ke sesi systemd --user milik pengguna agar berada di mount namespace host dan dapat
	// mengakses soket X11/Wayland & XAUTHORITY yang sebenarnya.
	if !headless && targetUser != "" && hasUserSystemdBus(targetUser, guiEnvMap) {
		if sdBin, err := exec.LookPath("systemd-run"); err == nil {
			unitName := fmt.Sprintf("wdev-avd-%d", time.Now().UnixNano())
			sdArgs := buildAVDSystemdRunArgs(unitName, userHome, name, logPath, emuBin, args, guiEnvMap)
			launchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			sdCmd := buildRunAsUserCmd(launchCtx, targetUser, userHome, sdBin, sdArgs...)
			out, runErr := sdCmd.CombinedOutput()
			cancel()
			if runErr == nil {
				time.Sleep(1500 * time.Millisecond)
				chkCtx, chkCancel := context.WithTimeout(context.Background(), 3*time.Second)
				chkCmd := buildRunAsUserCmd(chkCtx, targetUser, userHome, "systemctl", "--user", "is-active", unitName)
				stateOut, stateErr := chkCmd.Output()
				chkCancel()
				state := strings.TrimSpace(string(stateOut))
				if stateErr == nil && (state == "active" || state == "activating") {
					return nil
				}
				rawLog, _ := os.ReadFile(logPath)
				msg := strings.TrimSpace(string(rawLog))
				if len(msg) > 400 {
					msg = msg[len(msg)-400:]
				}
				if msg == "" {
					msg = strings.TrimSpace(string(out))
				}
				return fmt.Errorf("emulator %s berhenti seketika: %s", name, msg)
			}
		}
	}

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("gagal membuka log emulator: %w", err)
	}
	ensureAVDUserDirOwned(userHome, targetUser, uid)
	var cmd *exec.Cmd
	if os.Geteuid() == 0 && targetUser != "" {
		envArgs := []string{
			"HOME=" + userHome,
			"ANDROID_HOME=" + defaultAndroidSDKDir,
			"ANDROID_SDK_ROOT=" + defaultAndroidSDKDir,
			"ANDROID_USER_HOME=" + filepath.Join(userHome, ".android"),
		}
		for _, kv := range desktopEnv {
			envArgs = append(envArgs, kv[0]+"="+kv[1])
		}
		runArgs := append([]string{"-u", targetUser, "--", "env"}, envArgs...)
		runArgs = append(runArgs, emuBin)
		runArgs = append(runArgs, args...)
		cmd = exec.Command("runuser", runArgs...)
	} else {
		cmd = exec.Command(emuBin, args...)
		env := androidToolEnv(userHome, findJavaHome())
		env = withEnvOverrides(env, desktopEnv)
		cmd.Env = env
	}

	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return fmt.Errorf("gagal menjalankan emulator %s: %w", name, err)
	}

	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = logFile.Close()
		done <- err
	}()

	select {
	case waitErr := <-done:
		rawLog, _ := os.ReadFile(logPath)
		msg := strings.TrimSpace(string(rawLog))
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		if waitErr != nil {
			return fmt.Errorf("emulator %s berhenti seketika (%v): %s", name, waitErr, msg)
		}
		return fmt.Errorf("emulator %s berhenti sebelum siap: %s", name, msg)
	case <-time.After(1200 * time.Millisecond):
		return nil
	}
}

// StopAVD menghentikan emulator yang sedang berjalan untuk AVD tertentu melalui adb.
func (inst *Installer) StopAVD(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if !avdNameRe.MatchString(name) {
		return fmt.Errorf("nama AVD tidak valid")
	}
	adbBin := filepath.Join(defaultAndroidSDKDir, "platform-tools", "adb")
	if _, err := os.Stat(adbBin); err != nil {
		if found := findTool("adb"); found != "" {
			adbBin = found
		} else {
			return nil
		}
	}

	running := listRunningEmulators(ctx, adbBin)
	serial, ok := running[name]
	if !ok {
		return nil
	}

	tCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tCtx, adbBin, "-s", serial, "emu", "kill").CombinedOutput()
	if err != nil {
		return fmt.Errorf("gagal menghentikan emulator %s (%s): %v (%s)", name, serial, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func formatAVDSummaryForToolchain(loc string) string {
	sdkDir := defaultAndroidSDKDir
	emuVer := readEmulatorVersion(sdkDir)
	images := scanInstalledSystemImages(sdkDir)
	if emuVer == "" && len(images) == 0 {
		return ""
	}
	var parts []string
	if emuVer != "" {
		parts = append(parts, "Emulator v"+emuVer)
	}
	if len(images) > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", len(images), i18n.Pick(loc, "image(s)", "image")))
	}
	return strings.Join(parts, " • ")
}
