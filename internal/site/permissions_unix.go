//go:build !windows

package site

import (
	"encoding/binary"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"wdev/internal/config"
	"wdev/internal/store"

	"golang.org/x/sys/unix"
)

const (
	posixACLXattrVersion = 2
	posixACLTagUserObj   = 0x0001
	posixACLTagUser      = 0x0002
	posixACLTagGroupObj  = 0x0004
	posixACLTagGroup     = 0x0008
	posixACLTagMask      = 0x0010
	posixACLTagOther     = 0x0020
	posixACLRead         = 0x0004
	posixACLWrite        = 0x0002
	posixACLExec         = 0x0001
)

func systemUserExists(name string) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	_, err := user.Lookup(name)
	return err == nil
}

func systemGroupExists(name string) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	_, err := user.LookupGroup(name)
	return err == nil
}

func lookupUserPrimaryGroup(name string) string {
	u, err := user.Lookup(name)
	if err != nil {
		return ""
	}
	g, err := user.LookupGroupId(u.Gid)
	if err != nil {
		return ""
	}
	return g.Name
}

func lookupUID(name string) (int, bool) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, false
	}
	id, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, false
	}
	return id, true
}

func lookupGID(name string) (int, bool) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, false
	}
	id, err := strconv.Atoi(g.Gid)
	if err != nil {
		return 0, false
	}
	return id, true
}

func isSELinuxEnabled() bool {
	_, err := os.Stat("/sys/fs/selinux/enforce")
	return err == nil
}

func readSELinuxType(path string) string {
	buf := make([]byte, 256)
	n, err := unix.Lgetxattr(path, "security.selinux", buf)
	if err != nil || n <= 0 {
		return ""
	}
	ctx := strings.TrimRight(string(buf[:n]), "\x00")
	parts := strings.Split(ctx, ":")
	if len(parts) >= 3 {
		return parts[2]
	}
	return ""
}

func hasPOSIXACLForUserAndGroup(path, xattrName string, uid int, gid int, requireExec bool) bool {
	buf := make([]byte, 1024)
	n, err := unix.Getxattr(path, xattrName, buf)
	if err != nil || n < 4 {
		return false
	}
	version := binary.LittleEndian.Uint32(buf[:4])
	if version != posixACLXattrVersion {
		return false
	}
	wantPerm := uint16(posixACLRead | posixACLWrite)
	if requireExec {
		wantPerm |= posixACLExec
	}

	var hasUser, hasGroup, hasMask bool
	var maskPerm uint16
	for off := 4; off+8 <= n; off += 8 {
		tag := binary.LittleEndian.Uint16(buf[off : off+2])
		perm := binary.LittleEndian.Uint16(buf[off+2 : off+4])
		id := binary.LittleEndian.Uint32(buf[off+4 : off+8])
		switch tag {
		case posixACLTagUser:
			if uid >= 0 && id == uint32(uid) && (perm&wantPerm) == wantPerm {
				hasUser = true
			}
		case posixACLTagGroup:
			if gid >= 0 && id == uint32(gid) && (perm&wantPerm) == wantPerm {
				hasGroup = true
			}
		case posixACLTagMask:
			hasMask = true
			maskPerm = perm
		}
	}
	if !hasMask || (maskPerm&wantPerm) != wantPerm {
		return false
	}
	return (uid < 0 || hasUser) && (gid < 0 || hasGroup)
}

func resolveProjectOwner(projectRoot, publicRoot string) (uid int, gid int, username string) {
	uid = -1
	gid = -1

	checkPath := func(p string) bool {
		if p == "" {
			return false
		}
		if owner := config.DetectDirOwnerUser(p); owner != "" {
			if u, err := user.Lookup(owner); err == nil {
				uNum, errU := strconv.Atoi(u.Uid)
				gNum, errG := strconv.Atoi(u.Gid)
				if errU == nil && errG == nil {
					uid = uNum
					gid = gNum
					username = owner
					return true
				}
			}
		}
		return false
	}

	if checkPath(projectRoot) || checkPath(publicRoot) {
		return uid, gid, username
	}

	// Jika folder baru dibuat sebagai root di bawah /home/<user>/..., warisi pemilik ancestor non-root.
	cur := filepath.Clean(projectRoot)
	for cur != "" && cur != "/" && cur != "." {
		if checkPath(cur) {
			return uid, gid, username
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	clean := filepath.Clean(projectRoot)
	if strings.HasPrefix(clean, "/home/") {
		rest := strings.TrimPrefix(clean, "/home/")
		if homeUser, _, _ := strings.Cut(rest, "/"); homeUser != "" {
			if u, err := user.Lookup(homeUser); err == nil {
				uNum, errU := strconv.Atoi(u.Uid)
				gNum, errG := strconv.Atoi(u.Gid)
				if errU == nil && errG == nil && uNum >= 1000 && uNum <= 60000 {
					return uNum, gNum, homeUser
				}
			}
		}
	}
	return -1, -1, ""
}

func (m *Manager) ensureCreatedDirOwner(dir, framework string) {
	if m.skipNginxExec || os.Geteuid() != 0 {
		return
	}
	projectRoot, _ := ResolvePHPProjectAndPublicRoot(dir, framework)
	ownerUID, ownerGID, _ := resolveProjectOwner(projectRoot, dir)
	if ownerUID <= 0 {
		return
	}
	for _, target := range []string{projectRoot, dir} {
		if target == "" {
			continue
		}
		if fi, err := os.Lstat(target); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid == 0 {
				_ = os.Lchown(target, ownerUID, ownerGID)
			}
		}
	}
}

func (m *Manager) ensureCreatedFileOwner(filePath string) {
	if m.skipNginxExec || os.Geteuid() != 0 {
		return
	}
	parentInfo, err := os.Stat(filepath.Dir(filePath))
	if err != nil {
		return
	}
	if st, ok := parentInfo.Sys().(*syscall.Stat_t); ok && st.Uid >= 1000 && st.Uid <= 60000 {
		if fi, fErr := os.Lstat(filePath); fErr == nil {
			if fst, okF := fi.Sys().(*syscall.Stat_t); okF && fst.Uid == 0 {
				_ = os.Lchown(filePath, int(st.Uid), int(st.Gid))
			}
		}
	}
}

// EnsurePHPSitePermissions menyelaraskan kepemilikan grup, izin tulis (2775/g+rw),
// POSIX default ACL, serta konteks SELinux pada direktori situs PHP.
func (m *Manager) EnsurePHPSitePermissions(rootPath, framework, phpVersion string) (PHPPermissionReport, error) {
	if !IsPHPFramework(framework) || strings.TrimSpace(rootPath) == "" {
		return PHPPermissionReport{}, nil
	}
	if m.skipNginxExec {
		return PHPPermissionReport{}, nil
	}
	return m.applyPHPSitePermissions(rootPath, framework, phpVersion, m.serverMode())
}

// FixSitePermissions memperbaiki izin folder situs PHP untuk satu domain (atau semua situs PHP bila domain kosong).
func (m *Manager) FixSitePermissions(domain string) ([]PHPPermissionReport, error) {
	cleanDom := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if cleanDom != "" {
		rec, ok := m.GetSite(cleanDom)
		if !ok {
			return nil, fmt.Errorf("virtual host %s tidak ditemukan", cleanDom)
		}
		if !IsPHPFramework(rec.Framework) {
			return nil, fmt.Errorf("virtual host %s (%s) bukan situs PHP", cleanDom, rec.Framework)
		}
		rep, err := m.applyPHPSitePermissions(rec.RootPath, rec.Framework, rec.PHPVersion, m.serverMode())
		rep.Domain = rec.Domain
		return []PHPPermissionReport{rep}, err
	}
	return m.EnsureAllPHPSitePermissions()
}

// EnsureAllPHPSitePermissions menyelaraskan izin seluruh situs PHP yang terdaftar secara idempoten.
func (m *Manager) EnsureAllPHPSitePermissions() ([]PHPPermissionReport, error) {
	sites, err := m.ListSites()
	if err != nil {
		return nil, err
	}
	var reports []PHPPermissionReport
	var firstErr error
	for _, s := range sites {
		if !IsPHPFramework(s.Framework) || strings.TrimSpace(s.RootPath) == "" {
			continue
		}
		if _, statErr := os.Stat(s.RootPath); statErr != nil {
			continue
		}
		rep, pErr := m.applyPHPSitePermissions(s.RootPath, s.Framework, s.PHPVersion, m.serverMode())
		rep.Domain = s.Domain
		reports = append(reports, rep)
		if pErr != nil && firstErr == nil {
			firstErr = pErr
		}
	}
	return reports, firstErr
}

func (m *Manager) applyPHPSitePermissions(rootPath, framework, phpVersion, serverMode string) (PHPPermissionReport, error) {
	projectRoot, publicRoot := ResolvePHPProjectAndPublicRoot(rootPath, framework)
	id := DetectPHPRuntimeIdentity(phpVersion)
	ownerUID, _, ownerUser := resolveProjectOwner(projectRoot, publicRoot)

	report := PHPPermissionReport{
		ProjectRoot: projectRoot,
		PublicRoot:  publicRoot,
		FPMUser:     id.User,
		FPMGroup:    id.Group,
		OwnerUser:   ownerUser,
	}

	if projectRoot == "" {
		return report, nil
	}
	if _, err := os.Stat(projectRoot); err != nil {
		return report, nil
	}

	fpmUID, hasFPMUID := lookupUID(id.User)
	fpmGID, hasFPMGID := lookupGID(id.Group)
	if !hasFPMGID && hasFPMUID {
		if u, err := user.Lookup(id.User); err == nil {
			if g, gErr := strconv.Atoi(u.Gid); gErr == nil {
				fpmGID = g
				hasFPMGID = true
			}
		}
	}

	setfaclBin, _ := exec.LookPath("setfacl")
	chconBin, _ := exec.LookPath("chcon")
	selinuxActive := isSELinuxEnabled() && chconBin != ""

	// 1. Pastikan direktori induk (mis. /home/<user>) dapat dilalui worker Nginx & PHP-FPM tanpa membuka read/list.
	if setfaclBin != "" {
		m.ensureAncestorTraverse(projectRoot, id, setfaclBin)
	}

	// 2. Pastikan root proyek & document root dapat dibaca oleh SELinux httpd_t (tanpa menimpa httpd_sys_rw_content_t).
	if selinuxActive {
		if seType := readSELinuxType(projectRoot); seType != "httpd_sys_content_t" && seType != "httpd_sys_rw_content_t" {
			if err := m.runChcon(chconBin, true, "httpd_sys_content_t", projectRoot); err != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("%s: chcon read context gagal (%v)", projectRoot, err))
			}
		} else if publicRoot != "" && publicRoot != projectRoot && isRealDir(publicRoot) {
			if pubType := readSELinuxType(publicRoot); pubType != "httpd_sys_content_t" && pubType != "httpd_sys_rw_content_t" {
				if err := m.runChcon(chconBin, true, "httpd_sys_content_t", publicRoot); err != nil {
					report.Warnings = append(report.Warnings, fmt.Sprintf("%s: chcon read context gagal (%v)", publicRoot, err))
				}
			}
		}
	}

	dirOnlyTargets, recursiveTargets := DiscoverPHPWritableTargets(projectRoot, publicRoot, framework, serverMode)

	// 3. Terapkan pada direktori induk tulis-baca (inode direktori saja, mis. public/ di mode lokal).
	for _, dir := range dirOnlyTargets {
		changed, err := m.ensureTargetWritable(dir, false, ownerUID, ownerUser, id.User, id.Group, fpmUID, fpmGID, hasFPMUID, hasFPMGID, setfaclBin, chconBin, selinuxActive)
		if err != nil {
			return report, err
		}
		if changed {
			report.UpdatedPaths = append(report.UpdatedPaths, dir)
		}
	}

	// 4. Terapkan secara rekursif pada direktori writable proyek (storage, bootstrap/cache, public/temp, dll.).
	for _, dir := range recursiveTargets {
		changed, err := m.ensureTargetWritable(dir, true, ownerUID, ownerUser, id.User, id.Group, fpmUID, fpmGID, hasFPMUID, hasFPMGID, setfaclBin, chconBin, selinuxActive)
		if err != nil {
			return report, err
		}
		if changed {
			report.UpdatedPaths = append(report.UpdatedPaths, dir)
		}
	}

	return report, nil
}

func (m *Manager) ensureAncestorTraverse(projectRoot string, id PHPRuntimeIdentity, setfaclBin string) {
	var aclUsers []string
	if id.User != "" && systemUserExists(id.User) {
		aclUsers = append(aclUsers, "u:"+id.User+":x")
	}
	if id.NginxUser != "" && id.NginxUser != id.User && systemUserExists(id.NginxUser) {
		aclUsers = append(aclUsers, "u:"+id.NginxUser+":x")
	}
	if len(aclUsers) == 0 {
		return
	}
	aclSpec := strings.Join(aclUsers, ",")

	cur := filepath.Dir(filepath.Clean(projectRoot))
	for cur != "" && cur != "/" && cur != "." {
		if cur == "/home" || cur == "/var" || cur == "/srv" || cur == "/opt" || cur == "/mnt" || cur == "/media" {
			break
		}
		fi, err := os.Stat(cur)
		if err == nil && fi.IsDir() && fi.Mode().Perm()&0o001 == 0 {
			_, _ = m.runPermCmd(setfaclBin, "-m", aclSpec, cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
}

func (m *Manager) ensureTargetWritable(
	target string,
	recursive bool,
	ownerUID int,
	ownerUser string,
	fpmUser string,
	fpmGroup string,
	fpmUID int,
	fpmGID int,
	hasFPMUID bool,
	hasFPMGID bool,
	setfaclBin string,
	chconBin string,
	selinuxActive bool,
) (bool, error) {
	var needOwnershipPaths []string
	var needDirModePaths []string
	var needFileModePaths []string
	needACL := false
	needSELinux := false

	checkEntry := func(p string, isDir bool, info fs.FileInfo) {
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			if hasFPMGID && int(st.Gid) != fpmGID {
				needOwnershipPaths = append(needOwnershipPaths, p)
			} else if st.Uid == 0 && ownerUID > 0 {
				needOwnershipPaths = append(needOwnershipPaths, p)
			}
		}

		mode := info.Mode()
		if isDir {
			if mode&os.ModeSetgid == 0 || mode.Perm()&0o775 != 0o775 {
				needDirModePaths = append(needDirModePaths, p)
			}
		} else {
			if mode.Perm()&0o060 != 0o060 {
				needFileModePaths = append(needFileModePaths, p)
			}
		}

		if setfaclBin != "" && hasFPMUID && !needACL {
			checkGroupGID := -1
			if hasFPMGID {
				checkGroupGID = fpmGID
			}
			if !hasPOSIXACLForUserAndGroup(p, "system.posix_acl_access", fpmUID, checkGroupGID, isDir) {
				needACL = true
			}
			if isDir && !needACL {
				if !hasPOSIXACLForUserAndGroup(p, "system.posix_acl_default", fpmUID, checkGroupGID, true) {
					needACL = true
				} else if ownerUID > 0 && !hasPOSIXACLForUserAndGroup(p, "system.posix_acl_default", ownerUID, -1, true) {
					needACL = true
				}
			}
		}

		if selinuxActive && !needSELinux {
			if readSELinuxType(p) != "httpd_sys_rw_content_t" {
				needSELinux = true
			}
		}
	}

	if recursive {
		err := filepath.WalkDir(target, func(sub string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			checkEntry(sub, d.IsDir(), info)
			return nil
		})
		if err != nil {
			return false, err
		}
	} else {
		info, err := os.Lstat(target)
		if err != nil {
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false, nil
		}
		checkEntry(target, true, info)
	}

	changed := false

	// 1. Kepemilikan grup (dan owner non-root bila saat ini dimiliki root).
	if len(needOwnershipPaths) > 0 && (hasFPMGID || ownerUID > 0) {
		changed = true
		if os.Geteuid() == 0 {
			for _, p := range needOwnershipPaths {
				info, err := os.Lstat(p)
				if err != nil {
					continue
				}
				st, ok := info.Sys().(*syscall.Stat_t)
				if !ok {
					continue
				}
				nextUID := int(st.Uid)
				if st.Uid == 0 && ownerUID > 0 {
					nextUID = ownerUID
				}
				nextGID := int(st.Gid)
				if hasFPMGID {
					nextGID = fpmGID
				}
				if err := os.Lchown(p, nextUID, nextGID); err != nil {
					return changed, fmt.Errorf("gagal mengubah kepemilikan %s: %w", p, err)
				}
			}
		} else {
			if recursive {
				ownerSpec := ":" + fpmGroup
				if ownerUser != "" {
					// Pertahankan pemilik proyek bila folder saat ini dimiliki root.
					if info, err := os.Lstat(target); err == nil {
						if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid == 0 {
							ownerSpec = ownerUser + ":" + fpmGroup
						}
					}
				}
				if out, err := m.runPrivileged("chown", "-R", "-h", ownerSpec, target); err != nil {
					return changed, fmt.Errorf("gagal mengatur grup %s pada %s: %w (%s)", ownerSpec, target, err, out)
				}
			} else {
				if out, err := m.runPrivileged("chgrp", fpmGroup, target); err != nil {
					return changed, fmt.Errorf("gagal mengatur grup %s pada %s: %w (%s)", fpmGroup, target, err, out)
				}
			}
		}
	}

	// 2. Permission bit: 2775 pada direktori, g+rw (tanpa memaksa +x) pada berkas reguler.
	// Wajib diterapkan SEBELUM setfacl agar mask ACL tidak memblokir write bit.
	if len(needDirModePaths) > 0 {
		changed = true
		for _, p := range needDirModePaths {
			info, err := os.Lstat(p)
			if err != nil {
				continue
			}
			nextMode := os.ModeSetgid | (info.Mode().Perm() | 0o775)
			if err := os.Chmod(p, nextMode); err != nil {
				if os.Geteuid() != 0 {
					if out, pErr := m.runPrivileged("chmod", fmt.Sprintf("%04o", 0o2775|(info.Mode().Perm()&0o777)), p); pErr != nil {
						return changed, fmt.Errorf("gagal mengatur izin direktori %s: %w (%s)", p, pErr, out)
					}
				} else {
					return changed, fmt.Errorf("gagal mengatur izin direktori %s: %w", p, err)
				}
			}
		}
	}
	if len(needFileModePaths) > 0 {
		changed = true
		for _, p := range needFileModePaths {
			info, err := os.Lstat(p)
			if err != nil {
				continue
			}
			nextPerm := info.Mode().Perm() | 0o060
			if err := os.Chmod(p, nextPerm); err != nil {
				if os.Geteuid() != 0 {
					if out, pErr := m.runPrivileged("chmod", fmt.Sprintf("%04o", nextPerm), p); pErr != nil {
						return changed, fmt.Errorf("gagal mengatur izin berkas %s: %w (%s)", p, pErr, out)
					}
				} else {
					return changed, fmt.Errorf("gagal mengatur izin berkas %s: %w", p, err)
				}
			}
		}
	}

	// 3. POSIX ACL + Default ACL agar folder/file baru dari PHP-FPM atau developer otomatis saling kompatibel.
	if needACL && setfaclBin != "" && hasFPMUID {
		changed = true
		aclEntries := []string{fmt.Sprintf("u:%s:rwX", fpmUser)}
		if fpmGroup != "" && hasFPMGID {
			aclEntries = append(aclEntries, fmt.Sprintf("g:%s:rwX", fpmGroup))
		}
		if ownerUser != "" {
			aclEntries = append(aclEntries, fmt.Sprintf("u:%s:rwX", ownerUser))
		}
		aclEntries = append(aclEntries, fmt.Sprintf("d:u:%s:rwX", fpmUser))
		if fpmGroup != "" && hasFPMGID {
			aclEntries = append(aclEntries, fmt.Sprintf("d:g:%s:rwX", fpmGroup))
		}
		if ownerUser != "" {
			aclEntries = append(aclEntries, fmt.Sprintf("d:u:%s:rwX", ownerUser))
		}
		spec := strings.Join(aclEntries, ",")
		args := []string{"-m", spec, target}
		if recursive {
			args = []string{"-R", "-m", spec, target}
		}
		if out, err := m.runPermCmd(setfaclBin, args...); err != nil {
			low := strings.ToLower(out + " " + err.Error())
			if !strings.Contains(low, "operation not supported") && !strings.Contains(low, "not supported") {
				return changed, fmt.Errorf("gagal menerapkan ACL pada %s: %w (%s)", target, err, out)
			}
		}
	}

	// 4. Konteks SELinux httpd_sys_rw_content_t agar proses httpd_t (PHP-FPM) diizinkan menulis.
	if needSELinux && selinuxActive {
		changed = true
		if err := m.runChcon(chconBin, recursive, "httpd_sys_rw_content_t", target); err != nil {
			low := strings.ToLower(err.Error())
			if !strings.Contains(low, "operation not supported") && !strings.Contains(low, "not supported") {
				return changed, fmt.Errorf("gagal menerapkan konteks SELinux pada %s: %w", target, err)
			}
		}
	}

	return changed, nil
}

func (m *Manager) runPermCmd(bin string, args ...string) (string, error) {
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	if os.Geteuid() == 0 {
		return strings.TrimSpace(string(out)), err
	}
	return m.runPrivileged(bin, args...)
}

func (m *Manager) runChcon(chconBin string, recursive bool, seType, target string) error {
	args := []string{"-h", "-t", seType, target}
	if recursive {
		args = []string{"-R", "-h", "-t", seType, target}
	}
	out, err := m.runPermCmd(chconBin, args...)
	if err != nil {
		return fmt.Errorf("%w (%s)", err, out)
	}
	return nil
}

// ApplyWebWritableChmod menerapkan mode permission eksplisit (ditambah setgid 2xxx pada direktori
// bila bit tulis grup aktif), mempertahankan owner non-root sambil menyetel grup PHP-FPM/web
// (apache / www-data / nginx), serta menyelaraskan POSIX ACL dan konteks SELinux httpd_sys_rw_content_t.
func ApplyWebWritableChmod(target string, targetMode os.FileMode, recursive bool) error {
	id := DetectPHPRuntimeIdentity("")
	fpmUID, hasFPMUID := lookupUID(id.User)
	fpmGID, hasFPMGID := lookupGID(id.Group)
	if !hasFPMGID && hasFPMUID {
		if u, err := user.Lookup(id.User); err == nil {
			if g, gErr := strconv.Atoi(u.Gid); gErr == nil {
				fpmGID = g
				hasFPMGID = true
			}
		}
	}

	grantGroupWrite := targetMode&0o020 != 0
	var ownerNames = map[string]bool{}

	applyOne := func(p string, isDir bool) error {
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		applyMode := targetMode
		if isDir && grantGroupWrite {
			applyMode |= os.ModeSetgid
		}
		if err := os.Chmod(p, applyMode); err != nil {
			return err
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			if st.Uid >= 1000 && st.Uid <= 60000 {
				if u, uErr := user.LookupId(strconv.FormatUint(uint64(st.Uid), 10)); uErr == nil && u.Username != "" {
					ownerNames[u.Username] = true
				}
			}
			if os.Geteuid() == 0 && hasFPMGID {
				nextUID := int(st.Uid)
				if st.Uid == 0 && hasFPMUID {
					nextUID = fpmUID
				}
				_ = os.Lchown(p, nextUID, fpmGID)
			}
		}
		return nil
	}

	if recursive {
		if err := filepath.WalkDir(target, func(sub string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			return applyOne(sub, d.IsDir())
		}); err != nil {
			return err
		}
	} else {
		info, err := os.Lstat(target)
		if err != nil {
			return err
		}
		if err := applyOne(target, info.IsDir()); err != nil {
			return err
		}
	}

	if grantGroupWrite {
		if setfaclBin, err := exec.LookPath("setfacl"); err == nil && hasFPMUID {
			aclEntries := []string{fmt.Sprintf("u:%s:rwX", id.User)}
			if id.Group != "" && hasFPMGID {
				aclEntries = append(aclEntries, fmt.Sprintf("g:%s:rwX", id.Group))
			}
			for owner := range ownerNames {
				if owner != id.User {
					aclEntries = append(aclEntries, fmt.Sprintf("u:%s:rwX", owner))
				}
			}
			aclEntries = append(aclEntries, fmt.Sprintf("d:u:%s:rwX", id.User))
			if id.Group != "" && hasFPMGID {
				aclEntries = append(aclEntries, fmt.Sprintf("d:g:%s:rwX", id.Group))
			}
			for owner := range ownerNames {
				if owner != id.User {
					aclEntries = append(aclEntries, fmt.Sprintf("d:u:%s:rwX", owner))
				}
			}
			spec := strings.Join(aclEntries, ",")
			args := []string{"-m", spec, target}
			if recursive {
				args = []string{"-R", "-m", spec, target}
			}
			_ = exec.Command(setfaclBin, args...).Run()
		}
		if chconBin, err := exec.LookPath("chcon"); err == nil && isSELinuxEnabled() {
			args := []string{"-h", "-t", "httpd_sys_rw_content_t", target}
			if recursive {
				args = []string{"-R", "-h", "-t", "httpd_sys_rw_content_t", target}
			}
			_ = exec.Command(chconBin, args...).Run()
		}
	}

	return nil
}

// AuditPHPSitePermissions memeriksa daftar situs PHP tanpa mengubah disk untuk mendeteksi
// masalah izin grup, bit tulis/setgid, ACL, atau konteks SELinux pada direktori tulis.
func AuditPHPSitePermissions(sites []store.SiteRecord, serverMode string) []PHPPermissionIssue {
	var issues []PHPPermissionIssue
	setfaclBin, _ := exec.LookPath("setfacl")
	chconBin, _ := exec.LookPath("chcon")
	selinuxActive := isSELinuxEnabled() && chconBin != ""

	for _, s := range sites {
		if !IsPHPFramework(s.Framework) || strings.TrimSpace(s.RootPath) == "" {
			continue
		}
		if _, err := os.Stat(s.RootPath); err != nil {
			continue
		}
		projectRoot, publicRoot := ResolvePHPProjectAndPublicRoot(s.RootPath, s.Framework)
		id := DetectPHPRuntimeIdentity(s.PHPVersion)
		fpmUID, hasFPMUID := lookupUID(id.User)
		fpmGID, hasFPMGID := lookupGID(id.Group)

		dirOnly, recDirs := DiscoverPHPWritableTargets(projectRoot, publicRoot, s.Framework, serverMode)
		checkPath := func(p string, recursive bool) {
			inspectOne := func(entryPath string, isDir bool, info fs.FileInfo) []string {
				var reasons []string
				if st, ok := info.Sys().(*syscall.Stat_t); ok && hasFPMGID && int(st.Gid) != fpmGID {
					reasons = append(reasons, fmt.Sprintf("grup bukan %s", id.Group))
				}
				if isDir {
					if info.Mode()&os.ModeSetgid == 0 || info.Mode().Perm()&0o775 != 0o775 {
						reasons = append(reasons, "mode direktori belum 2775")
					}
				} else if info.Mode().Perm()&0o060 != 0o060 {
					reasons = append(reasons, "berkas belum g+rw")
				}
				if setfaclBin != "" && hasFPMUID && isDir {
					checkGID := -1
					if hasFPMGID {
						checkGID = fpmGID
					}
					if !hasPOSIXACLForUserAndGroup(entryPath, "system.posix_acl_default", fpmUID, checkGID, true) {
						reasons = append(reasons, fmt.Sprintf("default ACL %s belum terpasang", id.User))
					}
				}
				if selinuxActive && readSELinuxType(entryPath) != "httpd_sys_rw_content_t" {
					reasons = append(reasons, "SELinux belum httpd_sys_rw_content_t")
				}
				return reasons
			}

			if !recursive {
				info, err := os.Lstat(p)
				if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
					return
				}
				if reasons := inspectOne(p, true, info); len(reasons) > 0 {
					issues = append(issues, PHPPermissionIssue{
						Domain: s.Domain,
						Path:   p,
						Reason: strings.Join(reasons, ", "),
					})
				}
				return
			}

			found := false
			_ = filepath.WalkDir(p, func(sub string, d fs.DirEntry, wErr error) error {
				if wErr != nil || found || d.Type()&os.ModeSymlink != 0 {
					return nil
				}
				info, err := d.Info()
				if err != nil {
					return nil
				}
				if reasons := inspectOne(sub, d.IsDir(), info); len(reasons) > 0 {
					issues = append(issues, PHPPermissionIssue{
						Domain: s.Domain,
						Path:   sub,
						Reason: strings.Join(reasons, ", "),
					})
					found = true
				}
				return nil
			})
		}

		for _, d := range dirOnly {
			checkPath(d, false)
		}
		for _, d := range recDirs {
			checkPath(d, true)
		}
	}

	return issues
}
