package site

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestDetectPHPRuntimeIdentityCrossDistro(t *testing.T) {
	noStat := func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	noGlob := func(string) ([]string, error) { return nil, nil }

	statSet := func(paths ...string) func(string) (os.FileInfo, error) {
		m := make(map[string]bool, len(paths))
		for _, p := range paths {
			m[p] = true
		}
		return func(p string) (os.FileInfo, error) {
			if m[p] {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}
	}
	userSet := func(names ...string) func(string) bool {
		return func(n string) bool { return slices.Contains(names, n) }
	}

	// 1. Fedora/RHEL: PHP-FPM runs as apache, Nginx runs as nginx
	id := detectPHPRuntimeIdentityWithProbe("8.4", identityProbe{
		statFn:        statSet("/etc/php-fpm.d/www.conf"),
		globFn:        noGlob,
		userExistsFn:  userSet("apache", "nginx"),
		groupExistsFn: userSet("apache", "nginx"),
		userPrimaryFn: func(u string) string { return u },
		readFn: func(p string) ([]byte, error) {
			switch p {
			case "/etc/php-fpm.d/www.conf":
				return []byte("[www]\n;user = nobody\nuser = apache\ngroup = apache\n"), nil
			case "/etc/nginx/nginx.conf":
				return []byte("user nginx;\nworker_processes auto;\n"), nil
			default:
				return nil, os.ErrNotExist
			}
		},
	})
	if id.User != "apache" || id.Group != "apache" || id.NginxUser != "nginx" {
		t.Fatalf("fedora identity mismatch: got %+v", id)
	}

	// 2. Debian/Ubuntu: both PHP-FPM and Nginx run as www-data
	idDeb := detectPHPRuntimeIdentityWithProbe("8.3", identityProbe{
		statFn:        statSet("/etc/php", "/etc/php/8.3/fpm/pool.d/www.conf"),
		globFn:        noGlob,
		userExistsFn:  userSet("www-data"),
		groupExistsFn: userSet("www-data"),
		userPrimaryFn: func(u string) string { return u },
		readFn: func(p string) ([]byte, error) {
			switch p {
			case "/etc/php/8.3/fpm/pool.d/www.conf":
				return []byte("[www]\nuser = www-data\ngroup = www-data\n"), nil
			case "/etc/nginx/nginx.conf":
				return []byte("user www-data;\n"), nil
			default:
				return nil, os.ErrNotExist
			}
		},
	})
	if idDeb.User != "www-data" || idDeb.Group != "www-data" || idDeb.NginxUser != "www-data" {
		t.Fatalf("debian identity mismatch: got %+v", idDeb)
	}

	// 3. Fallback when pool conf is missing
	idFallback := detectPHPRuntimeIdentityWithProbe("8.4", identityProbe{
		statFn:        noStat,
		globFn:        noGlob,
		userExistsFn:  userSet("apache", "nginx"),
		groupExistsFn: userSet("apache", "nginx"),
		userPrimaryFn: func(u string) string { return u },
		readFn:        func(string) ([]byte, error) { return nil, os.ErrNotExist },
	})
	if idFallback.User != "apache" || idFallback.Group != "apache" {
		t.Fatalf("fallback identity mismatch: got %+v", idFallback)
	}
}

func TestResolvePHPProjectAndPublicRoot(t *testing.T) {
	mgr, cfg, _ := newTestSiteManager(t)
	laravelProj := filepath.Join(cfg.WebRootBase, "appsone")
	laravelPub := filepath.Join(laravelProj, "public")
	if err := os.MkdirAll(laravelPub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laravelProj, "artisan"), []byte("#!/usr/bin/env php\n"), 0644); err != nil {
		t.Fatal(err)
	}

	proj, pub := ResolvePHPProjectAndPublicRoot(laravelProj, "laravel")
	if proj != laravelProj || pub != laravelPub {
		t.Fatalf("from project root got (%q, %q), want (%q, %q)", proj, pub, laravelProj, laravelPub)
	}

	// Simulate SyncFromDisk storing .../public as RootPath
	proj2, pub2 := ResolvePHPProjectAndPublicRoot(laravelPub, "laravel")
	if proj2 != laravelProj || pub2 != laravelPub {
		t.Fatalf("from public root got (%q, %q), want (%q, %q)", proj2, pub2, laravelProj, laravelPub)
	}

	// Verify UpdateSite/resolveAndValidateTarget does not create .../public/public
	opts := CreateOptions{
		Domain:     "appsone.test",
		RootPath:   laravelPub,
		Framework:  "laravel",
		PHPVersion: "8.4",
	}
	eff, err := mgr.resolveAndValidateTarget(&opts, nil)
	if err != nil {
		t.Fatalf("resolveAndValidateTarget failed: %v", err)
	}
	if opts.RootPath != laravelProj || eff != laravelPub {
		t.Fatalf("expected normalized RootPath=%q effectiveRoot=%q, got (%q, %q)", laravelProj, laravelPub, opts.RootPath, eff)
	}
}

func TestDiscoverPHPWritableTargets(t *testing.T) {
	base := t.TempDir()
	proj := filepath.Join(base, "appsone")
	pub := filepath.Join(proj, "public")
	for _, rel := range []string{
		"storage/logs",
		"bootstrap/cache",
		"public/temp",
		"public/images/absensi",
		"public/files",
		"public/assets/uploads",
		"public/assets/css",
		"app/Http",
	} {
		if err := os.MkdirAll(filepath.Join(proj, rel), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// Symlink public/storage -> ../storage/app/public should not be included as a separate recursive target
	if err := os.MkdirAll(filepath.Join(proj, "storage", "app", "public"), 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink("../storage/app/public", filepath.Join(pub, "storage"))

	dirOnlyLocal, recLocal := DiscoverPHPWritableTargets(proj, pub, "laravel", "local")
	if !slices.Contains(dirOnlyLocal, pub) {
		t.Fatalf("expected public root %q in dirOnly for local mode, got %v", pub, dirOnlyLocal)
	}
	for _, wantRec := range []string{
		filepath.Join(proj, "storage"),
		filepath.Join(proj, "bootstrap", "cache"),
		filepath.Join(pub, "temp"),
		filepath.Join(pub, "images"),
		filepath.Join(pub, "files"),
		filepath.Join(pub, "assets", "uploads"),
	} {
		if !slices.Contains(recLocal, wantRec) {
			t.Fatalf("expected %q in recursive targets, got %v", wantRec, recLocal)
		}
	}
	for _, unexpected := range []string{
		filepath.Join(pub, "storage"),
		filepath.Join(pub, "assets", "css"),
		filepath.Join(proj, "app"),
	} {
		if slices.Contains(recLocal, unexpected) {
			t.Fatalf("did not expect %q in recursive targets: %v", unexpected, recLocal)
		}
	}

	dirOnlyVPS, _ := DiscoverPHPWritableTargets(proj, pub, "laravel", "vps")
	if len(dirOnlyVPS) != 0 {
		t.Fatalf("expected no dirOnly targets on public root in vps mode, got %v", dirOnlyVPS)
	}
}

func TestEnsureTargetWritablePreservesFileExecAndSetsSetgidAndACL(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions test only applies on Unix")
	}
	base := t.TempDir()
	tempDir := filepath.Join(base, "public", "temp")
	subDir := filepath.Join(tempDir, "nested")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	dataFile := filepath.Join(tempDir, "export.csv")
	if err := os.WriteFile(dataFile, []byte("a,b\n"), 0644); err != nil {
		t.Fatal(err)
	}
	scriptFile := filepath.Join(subDir, "hook.sh")
	if err := os.WriteFile(scriptFile, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}

	mgr, _, _ := newTestSiteManager(t)
	uid := os.Getuid()
	gid := os.Getgid()

	changed, err := mgr.ensureTargetWritable(tempDir, true, uid, "", "", "", uid, gid, false, false, "", "", false)
	if err != nil {
		t.Fatalf("ensureTargetWritable failed: %v", err)
	}
	if !changed {
		t.Fatal("expected changed=true on first run")
	}

	for _, d := range []string{tempDir, subDir} {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&os.ModeSetgid == 0 || fi.Mode().Perm() != 0o775 {
			t.Fatalf("expected dir %s to have 2775 (setgid + 0775), got mode=%v perm=%04o", d, fi.Mode(), fi.Mode().Perm())
		}
	}

	fiData, err := os.Stat(dataFile)
	if err != nil {
		t.Fatal(err)
	}
	if fiData.Mode().Perm() != 0o664 {
		t.Fatalf("expected non-exec dataFile to remain 0664 (no spurious +x), got %04o", fiData.Mode().Perm())
	}

	fiScript, err := os.Stat(scriptFile)
	if err != nil {
		t.Fatal(err)
	}
	if fiScript.Mode().Perm() != 0o775 {
		t.Fatalf("expected exec scriptFile to preserve +x and become 0775, got %04o", fiScript.Mode().Perm())
	}

	// Second call must be idempotent (changed == false)
	changed2, err := mgr.ensureTargetWritable(tempDir, true, uid, "", "", "", uid, gid, false, false, "", "", false)
	if err != nil {
		t.Fatalf("second ensureTargetWritable failed: %v", err)
	}
	if changed2 {
		t.Fatal("expected idempotent changed=false on second run")
	}

	// Verify SELinux type helper formatting does not crash on real path
	_ = strings.TrimSpace(readSELinuxType(tempDir))
}
