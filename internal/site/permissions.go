package site

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"wdev/internal/store"
)

// PHPRuntimeIdentity merepresentasikan akun sistem tempat PHP-FPM dan Nginx berjalan.
type PHPRuntimeIdentity struct {
	User      string `json:"user"`
	Group     string `json:"group"`
	NginxUser string `json:"nginx_user,omitempty"`
}

// PHPPermissionReport merangkum hasil pemeriksaan atau penyesuaian izin folder situs PHP.
type PHPPermissionReport struct {
	Domain       string   `json:"domain,omitempty"`
	ProjectRoot  string   `json:"project_root"`
	PublicRoot   string   `json:"public_root,omitempty"`
	FPMUser      string   `json:"fpm_user"`
	FPMGroup     string   `json:"fpm_group"`
	OwnerUser    string   `json:"owner_user,omitempty"`
	UpdatedPaths []string `json:"updated_paths,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

// PHPPermissionIssue menjelaskan ketidaksesuaian izin folder tulis pada situs PHP.
type PHPPermissionIssue struct {
	Domain string
	Path   string
	Reason string
}

// IsPHPFramework melaporkan apakah framework situs memakai runtime PHP-FPM.
func IsPHPFramework(framework string) bool {
	fw := strings.ToLower(strings.TrimSpace(framework))
	if fw == "static" || fw == "proxy" || store.IsManagedAppFramework(fw) {
		return false
	}
	return true
}

type identityProbe struct {
	statFn        func(string) (os.FileInfo, error)
	globFn        func(string) ([]string, error)
	readFn        func(string) ([]byte, error)
	userExistsFn  func(string) bool
	groupExistsFn func(string) bool
	userPrimaryFn func(string) string
}

func defaultIdentityProbe() identityProbe {
	return identityProbe{
		statFn:        os.Stat,
		globFn:        filepath.Glob,
		readFn:        os.ReadFile,
		userExistsFn:  systemUserExists,
		groupExistsFn: systemGroupExists,
		userPrimaryFn: lookupUserPrimaryGroup,
	}
}

// DetectPHPRuntimeIdentity mendeteksi user & group pool PHP-FPM aktif serta worker Nginx.
func DetectPHPRuntimeIdentity(phpVersion string) PHPRuntimeIdentity {
	return detectPHPRuntimeIdentityWithProbe(phpVersion, defaultIdentityProbe())
}

func detectPHPRuntimeIdentityWithProbe(phpVersion string, probe identityProbe) PHPRuntimeIdentity {
	ver := strings.TrimSpace(phpVersion)
	verNoDot := strings.ReplaceAll(ver, ".", "")
	_, debErr := probe.statFn("/etc/php")
	hasDebianLayout := debErr == nil

	var poolCandidates []string
	if ver != "" {
		if hasDebianLayout {
			poolCandidates = append(poolCandidates, fmt.Sprintf("/etc/php/%s/fpm/pool.d/www.conf", ver))
		}
		poolCandidates = append(poolCandidates,
			fmt.Sprintf("/var/opt/remi/php%s/php-fpm.d/www.conf", verNoDot),
			fmt.Sprintf("/etc/opt/remi/php%s/php-fpm.d/www.conf", verNoDot),
		)
		if !hasDebianLayout {
			poolCandidates = append(poolCandidates, fmt.Sprintf("/etc/php/%s/fpm/pool.d/www.conf", ver))
		}
	}
	if !hasDebianLayout {
		poolCandidates = append(poolCandidates, "/etc/php-fpm.d/www.conf")
	}
	if matches, err := probe.globFn("/etc/php/*/fpm/pool.d/www.conf"); err == nil && len(matches) > 0 {
		poolCandidates = append(poolCandidates, matches...)
	}
	if hasDebianLayout {
		poolCandidates = append(poolCandidates, "/etc/php-fpm.d/www.conf")
	}

	var fpmUser, fpmGroup string
	for _, confPath := range poolCandidates {
		u, g := parsePHPPoolIdentityFile(confPath, probe.readFn)
		if u != "" && probe.userExistsFn(u) {
			fpmUser = u
			if g != "" && probe.groupExistsFn(g) {
				fpmGroup = g
			} else if probe.groupExistsFn(u) {
				fpmGroup = u
			} else if pg := probe.userPrimaryFn(u); pg != "" {
				fpmGroup = pg
			} else {
				fpmGroup = u
			}
			break
		}
	}

	if fpmUser == "" {
		fallbackOrder := []string{"apache", "www-data", "nginx"}
		if hasDebianLayout {
			fallbackOrder = []string{"www-data", "apache", "nginx"}
		}
		for _, cand := range fallbackOrder {
			if probe.userExistsFn(cand) {
				fpmUser = cand
				if probe.groupExistsFn(cand) {
					fpmGroup = cand
				} else if pg := probe.userPrimaryFn(cand); pg != "" {
					fpmGroup = pg
				} else {
					fpmGroup = cand
				}
				break
			}
		}
	}

	nginxUser := parseNginxUserDirective("/etc/nginx/nginx.conf", probe.readFn)
	if nginxUser != "" && !probe.userExistsFn(nginxUser) {
		nginxUser = ""
	}
	if nginxUser == "" {
		nginxOrder := []string{"nginx", "www-data", "apache"}
		if hasDebianLayout {
			nginxOrder = []string{"www-data", "nginx", "apache"}
		}
		for _, cand := range nginxOrder {
			if probe.userExistsFn(cand) {
				nginxUser = cand
				break
			}
		}
	}

	return PHPRuntimeIdentity{
		User:      fpmUser,
		Group:     fpmGroup,
		NginxUser: nginxUser,
	}
}

func parsePHPPoolIdentityFile(confPath string, readFn func(string) ([]byte, error)) (string, string) {
	if readFn == nil {
		return "", ""
	}
	data, err := readFn(confPath)
	if err != nil {
		return "", ""
	}
	var userVal, groupVal string
	inTargetPool := true
	poolName := "www"
	for _, rawLine := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, ";") || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			inTargetPool = strings.EqualFold(section, "www") || strings.EqualFold(section, "global")
			if inTargetPool && section != "" && !strings.EqualFold(section, "global") {
				poolName = section
			}
			continue
		}
		if !inTargetPool {
			continue
		}
		key, val, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		if idx := strings.IndexAny(val, ";#"); idx >= 0 {
			val = val[:idx]
		}
		cleanVal := strings.TrimSpace(strings.ReplaceAll(val, "$pool", poolName))
		if cleanVal == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "user":
			userVal = cleanVal
		case "group":
			groupVal = cleanVal
		}
	}
	return userVal, groupVal
}

func parseNginxUserDirective(confPath string, readFn func(string) ([]byte, error)) string {
	if readFn == nil {
		return ""
	}
	data, err := readFn(confPath)
	if err != nil {
		return ""
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "user ") || strings.HasPrefix(trimmed, "user\t") {
			line := strings.TrimSuffix(strings.Split(trimmed, ";")[0], ";")
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				return strings.TrimSpace(fields[1])
			}
		}
	}
	return ""
}

// ResolvePHPProjectAndPublicRoot memisahkan root proyek dan document root publik
// (termasuk saat RootPath di database terlanjur menunjuk ke subfolder /public dari SyncFromDisk).
func ResolvePHPProjectAndPublicRoot(rootPath, framework string) (string, string) {
	clean := strings.TrimSpace(rootPath)
	if clean == "" {
		return "", ""
	}
	clean = filepath.Clean(clean)
	fw := strings.ToLower(strings.TrimSpace(framework))
	switch fw {
	case "laravel", "ci4", "symfony":
		if filepath.Base(clean) == "public" {
			parent := filepath.Dir(clean)
			if parent != "" && parent != clean && looksLikeProjectRoot(parent, fw) {
				return parent, clean
			}
			// Bila vhost menunjuk langsung ke /public dan belum ada subfolder public/public, tetap pertahankan.
			if _, err := os.Stat(filepath.Join(clean, "public")); err != nil && fileExistsRegular(filepath.Join(clean, "index.php")) {
				return parent, clean
			}
		}
		return clean, filepath.Join(clean, "public")
	default:
		return clean, clean
	}
}

func looksLikeProjectRoot(dir, fw string) bool {
	markers := []string{"composer.json", ".env", "storage", "vendor", "app"}
	switch fw {
	case "laravel":
		markers = append(markers, "artisan", "bootstrap")
	case "ci4":
		markers = append(markers, "spark", "writable")
	case "symfony":
		markers = append(markers, "bin/console", "var")
	}
	for _, m := range markers {
		if _, err := os.Stat(filepath.Join(dir, m)); err == nil {
			return true
		}
	}
	return false
}

func fileExistsRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

var commonPublicWritableSubdirs = []string{
	"temp",
	"tmp",
	"uploads",
	"upload",
	"files",
	"images",
	"media",
	"cache",
	"exports",
	"documents",
	"attachments",
	"avatars",
	"backups",
	"logs",
	"data",
}

var commonAssetNestedWritableSubdirs = []string{
	"uploads",
	"upload",
	"temp",
	"tmp",
	"files",
	"images",
	"cache",
}

// DiscoverPHPWritableTargets menentukan direktori mana saja yang perlu diberi izin tulis PHP-FPM.
// dirOnly berisi direktori induk (seperti public/ pada mode lokal) yang diset hanya pada inode direktori itu
// agar PHP dapat membuat subfolder baru (mkdir) tanpa mengubah izin file statis/kode di dalamnya.
// recursive berisi subdirektori data/cache/upload/temp yang diterapkan secara rekursif.
func DiscoverPHPWritableTargets(projectRoot, publicRoot, framework, serverMode string) (dirOnly []string, recursive []string) {
	fw := strings.ToLower(strings.TrimSpace(framework))
	mode := strings.ToLower(strings.TrimSpace(serverMode))
	if mode == "" {
		mode = "local"
	}

	seenRec := make(map[string]bool)
	addRecursive := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if seenRec[clean] {
			return
		}
		fi, err := os.Lstat(clean)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return
		}
		seenRec[clean] = true
		recursive = append(recursive, clean)
	}

	switch fw {
	case "laravel":
		addRecursive(filepath.Join(projectRoot, "storage"))
		addRecursive(filepath.Join(projectRoot, "bootstrap", "cache"))
		if publicRoot != "" && publicRoot != projectRoot {
			addRecursive(filepath.Join(publicRoot, "storage"))
		}
	case "wordpress":
		addRecursive(filepath.Join(projectRoot, "wp-content"))
	case "ci4":
		addRecursive(filepath.Join(projectRoot, "writable"))
	case "ci3":
		addRecursive(filepath.Join(projectRoot, "application", "cache"))
		addRecursive(filepath.Join(projectRoot, "application", "logs"))
	case "symfony":
		addRecursive(filepath.Join(projectRoot, "var"))
	}

	// Subfolder tulis-baca umum pada document root publik (mis. public/temp, public/images, public/files, public/uploads).
	searchRoots := make([]string, 0, 2)
	if publicRoot != "" {
		searchRoots = append(searchRoots, publicRoot)
	}
	if projectRoot != "" && projectRoot != publicRoot && (fw == "generic" || fw == "ci3" || fw == "wordpress") {
		searchRoots = append(searchRoots, projectRoot)
	}
	if fw == "generic" && projectRoot != "" {
		addRecursive(filepath.Join(projectRoot, "storage"))
		addRecursive(filepath.Join(projectRoot, "bootstrap", "cache"))
		if nestedPub := filepath.Join(projectRoot, "public"); isRealDir(nestedPub) {
			searchRoots = append(searchRoots, nestedPub)
		}
	}

	for _, base := range searchRoots {
		for _, sub := range commonPublicWritableSubdirs {
			addRecursive(filepath.Join(base, sub))
		}
		assetsDir := filepath.Join(base, "assets")
		if isRealDir(assetsDir) {
			for _, sub := range commonAssetNestedWritableSubdirs {
				addRecursive(filepath.Join(assetsDir, sub))
			}
		}
	}

	// Di mode lokal, direktori public/ (hanya direktori induknya, bukan rekursif) dibuat group-writable
	// beserta default ACL + SELinux rw agar mkdir(public_path('temp')) atau subfolder git pull baru otomatis writable.
	if mode == "local" && publicRoot != "" && publicRoot != projectRoot && isRealDir(publicRoot) && !seenRec[filepath.Clean(publicRoot)] {
		dirOnly = append(dirOnly, filepath.Clean(publicRoot))
	}

	return dirOnly, recursive
}

func isRealDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir()
}
