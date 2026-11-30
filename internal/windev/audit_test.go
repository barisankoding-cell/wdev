//go:build windows

package windev

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditDetectsAndRepairsForeignToolchainsSafely(t *testing.T) {
	eng := newTestEngine(t)

	// 1. Create canonical wdev Go binary (must NOT be flagged or deleted)
	canonGoDir := filepath.Join(eng.paths.ToolsDir, "go", "bin")
	if err := os.MkdirAll(canonGoDir, 0755); err != nil {
		t.Fatal(err)
	}
	canonGo := filepath.Join(canonGoDir, "go.exe")
	if err := os.WriteFile(canonGo, []byte("canonical-go"), 0644); err != nil {
		t.Fatal(err)
	}

	// 2. Create simulated foreign toolchain directory & binaries outside wdev
	foreignRoot := t.TempDir()
	foreignGoDir := filepath.Join(foreignRoot, "foreign-go", "bin")
	foreignNodeDir := filepath.Join(foreignRoot, "foreign-node")
	if err := os.MkdirAll(foreignGoDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(foreignNodeDir, 0755); err != nil {
		t.Fatal(err)
	}
	foreignGo := filepath.Join(foreignGoDir, "go.exe")
	foreignNode := filepath.Join(foreignNodeDir, "node.exe")
	if err := os.WriteFile(foreignGo, []byte("foreign-go"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(foreignNode, []byte("foreign-node"), 0644); err != nil {
		t.Fatal(err)
	}

	// 3. Audit against the simulated PATH (skip real HKCU/HKLM mutation in unit test)
	findings := eng.auditToolchainWith(
		context.Background(),
		nil,
		[]string{canonGoDir, foreignGoDir, foreignNodeDir},
		nil,
		filepath.Join(foreignRoot, "empty-home"),
		false,
	)

	var foundGo, foundNode bool
	for _, f := range findings {
		if f.Kind == "foreign-binary" && f.Tool == "go" {
			foundGo = true
			if f.Paths[0] != foreignGo {
				t.Fatalf("expected foreign go path %s, got %v", foreignGo, f.Paths)
			}
		}
		if f.Kind == "foreign-binary" && f.Tool == "node" {
			foundNode = true
		}
	}
	if !foundGo || !foundNode {
		t.Fatalf("expected foreign go and node findings, got %+v", findings)
	}

	// 4. Verify canonical path recognition and protected system path guards
	if !eng.paths.isCanonicalWdevPath(canonGo) {
		t.Fatalf("expected %s to be recognized as canonical wdev path", canonGo)
	}
	if eng.paths.isCanonicalWdevPath(foreignGo) {
		t.Fatalf("did not expect %s to be canonical", foreignGo)
	}
	if !isProtectedWindowsSystemPath(`C:\Windows\System32`) {
		t.Fatalf("expected System32 to be protected")
	}
	if isSafeForeignDirToDelete(`C:\Windows`) {
		t.Fatalf("expected C:\\Windows to NEVER be safe to delete")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if isSafeForeignDirToDelete(home) {
			t.Fatalf("expected user home root %s to NEVER be safe to delete", home)
		}
	}

	// 5. Simulate deleting foreign binaries directly as RepairToolchain does for foreign-binary findings
	for _, f := range findings {
		if f.Kind == "foreign-binary" {
			for _, p := range f.Paths {
				if eng.paths.isCanonicalWdevPath(p) || isProtectedWindowsSystemPath(p) {
					t.Fatalf("unsafe path queued for deletion: %s", p)
				}
				if err := os.Remove(p); err != nil {
					t.Fatalf("failed removing foreign binary %s: %v", p, err)
				}
			}
		}
	}

	if !fileExists(canonGo) {
		t.Fatalf("canonical wdev go.exe was deleted!")
	}
	if fileExists(foreignGo) || fileExists(foreignNode) {
		t.Fatalf("expected foreign binaries to be removed")
	}
}

func TestAuditIgnoresCacheOnlyDotBunAndSetsBunInstallEnv(t *testing.T) {
	eng := newTestEngine(t)
	bunDir := filepath.Join(eng.paths.ToolsDir, "bun")
	if err := os.MkdirAll(bunDir, 0755); err != nil {
		t.Fatal(err)
	}
	envMap := canonicalProcessEnvMap(eng.paths)
	if envMap["BUN_INSTALL"] != bunDir {
		t.Fatalf("expected BUN_INSTALL=%q, got %q", bunDir, envMap["BUN_INSTALL"])
	}

	home := t.TempDir()
	cacheOnlyBun := filepath.Join(home, ".bun", "install", "cache")
	if err := os.MkdirAll(cacheOnlyBun, 0755); err != nil {
		t.Fatal(err)
	}
	findings := eng.auditToolchainWith(context.Background(), nil, nil, nil, home, false)
	for _, f := range findings {
		if f.Tool == "bun" {
			t.Fatalf("did not expect cache-only ~/.bun to be flagged as foreign SDK, got %+v", f)
		}
	}

	// If an actual foreign bun.exe exists inside ~/.bun/bin, it MUST still be flagged.
	bunBinDir := filepath.Join(home, ".bun", "bin")
	if err := os.MkdirAll(bunBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bunBinDir, "bun.exe"), []byte("foreign-bun"), 0644); err != nil {
		t.Fatal(err)
	}
	findingsWithBin := eng.auditToolchainWith(context.Background(), nil, nil, nil, home, false)
	var foundBun bool
	for _, f := range findingsWithBin {
		if f.Kind == "foreign-dir" && f.Tool == "bun" {
			foundBun = true
		}
	}
	if !foundBun {
		t.Fatalf("expected ~/.bun with bin/bun.exe to be flagged as foreign-dir, got %+v", findingsWithBin)
	}
}

func TestAuditIgnoresWindowsAppsPythonAliasAndIncludesPythonPaths(t *testing.T) {
	eng := newTestEngine(t)

	// 1. WindowsApps python.exe alias must NOT be flagged by audit or returned by FindTool("python")
	winAppsDir := filepath.Join(t.TempDir(), "AppData", "Local", "Microsoft", "WindowsApps")
	if err := os.MkdirAll(winAppsDir, 0755); err != nil {
		t.Fatal(err)
	}
	winAppsPy := filepath.Join(winAppsDir, "python.exe")
	if err := os.WriteFile(winAppsPy, []byte{}, 0644); err != nil {
		t.Fatal(err)
	}

	findings := eng.auditToolchainWith(
		context.Background(),
		nil,
		[]string{winAppsDir},
		nil,
		filepath.Join(t.TempDir(), "empty-home"),
		false,
	)
	for _, f := range findings {
		if f.Tool == "python" {
			t.Fatalf("did not expect WindowsApps python.exe alias to be flagged, got %+v", f)
		}
	}

	// 2. Real installed wdev Python dirs must be included in desiredUserPathDirs
	pyDir := filepath.Join(eng.paths.ToolsDir, "python", "3.13.17")
	pyScripts := filepath.Join(pyDir, "Scripts")
	if err := os.MkdirAll(pyScripts, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pyDir, "python.exe"), []byte("py"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := CreateJunction(filepath.Join(eng.paths.ToolsDir, "python", "current"), pyDir); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", winAppsDir)
	if found := eng.paths.FindTool("python"); found != "" {
		// Wait: tools/python/current exists now, so FindTool("python") must resolve canonical python/current/python.exe (NOT WindowsApps!)
		if !strings.Contains(strings.ToLower(found), filepath.Join("python", "current", "python.exe")) {
			t.Fatalf("expected FindTool(python) to prefer canonical python/current/python.exe, got %q", found)
		}
	} else {
		t.Fatalf("expected FindTool(python) to find canonical python/current/python.exe")
	}

	desired := desiredUserPathDirs(eng.paths)
	wantCur := filepath.Join(eng.paths.ToolsDir, "python", "current")
	wantScripts := filepath.Join(wantCur, "Scripts")
	var hasCur, hasScripts bool
	for _, p := range desired {
		if strings.EqualFold(p, wantCur) {
			hasCur = true
		}
		if strings.EqualFold(p, wantScripts) {
			hasScripts = true
		}
	}
	if !hasCur || !hasScripts {
		t.Fatalf("expected python/current and python/current/Scripts in desiredUserPathDirs, got %v", desired)
	}

	// Verify FindTool returns empty when only WindowsApps alias is on PATH and no canonical python exists
	_ = os.Remove(filepath.Join(eng.paths.ToolsDir, "python", "current"))
	if found := eng.paths.FindTool("python"); found != "" {
		t.Fatalf("expected FindTool(python) to ignore WindowsApps alias, got %q", found)
	}
}

func TestAuditDetectsAndRepairsRustupWithoutDefaultToolchain(t *testing.T) {
	eng := newTestEngine(t)

	cargoBinDir := filepath.Join(eng.paths.ToolsDir, "cargo", "bin")
	rustupDir := filepath.Join(eng.paths.ToolsDir, "rustup")
	if err := os.MkdirAll(cargoBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rustupDir, 0755); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(rustupDir, "default-set.txt")
	rustupBat := filepath.Join(cargoBinDir, "rustup.bat")
	script := "@echo off\r\n" +
		"if \"%1\"==\"show\" (\r\n" +
		"  if exist \"" + marker + "\" (\r\n" +
		"    echo stable-x86_64-pc-windows-msvc ^(default^)\r\n" +
		"    exit /b 0\r\n" +
		"  )\r\n" +
		"  echo error: rustup could not choose a version of cargo to run, because one wasn't specified explicitly, and no default is configured.\r\n" +
		"  exit /b 1\r\n" +
		")\r\n" +
		"if \"%1\"==\"toolchain\" (\r\n" +
		"  if exist \"" + marker + "\" (\r\n" +
		"    echo stable-x86_64-pc-windows-msvc ^(default^)\r\n" +
		"    exit /b 0\r\n" +
		"  )\r\n" +
		"  echo no installed toolchains\r\n" +
		"  exit /b 0\r\n" +
		")\r\n" +
		"if \"%1\"==\"default\" (\r\n" +
		"  echo %2> \"" + marker + "\"\r\n" +
		"  exit /b 0\r\n" +
		")\r\n" +
		"exit /b 0\r\n"
	if err := os.WriteFile(rustupBat, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	findings := eng.auditToolchainWith(context.Background(), nil, nil, nil, filepath.Join(t.TempDir(), "empty-home"), false)
	var sawNoDefault bool
	for _, f := range findings {
		if f.Kind == "rustup-no-default" && f.Tool == "rust" && f.Fixable {
			sawNoDefault = true
		}
	}
	if !sawNoDefault {
		t.Fatalf("expected rustup-no-default audit finding, got %+v", findings)
	}

	if err := eng.RepairToolchain(context.Background(), nil, findings); err != nil {
		t.Fatalf("RepairToolchain failed: %v", err)
	}
	if !fileExists(marker) {
		t.Fatalf("expected RepairToolchain to invoke rustup default stable")
	}

	after := eng.auditToolchainWith(context.Background(), nil, nil, nil, filepath.Join(t.TempDir(), "empty-home"), false)
	for _, f := range after {
		if f.Kind == "rustup-no-default" {
			t.Fatalf("did not expect rustup-no-default after repair, got %+v", after)
		}
	}
}

func TestAuditDetectsForeignNasmMissingNasmForRustAndStaleTempPath(t *testing.T) {
	eng := newTestEngine(t)

	// 1. Canonical Rust without BinDir/nasm.exe triggers rustMissingNasmFinding
	if f := eng.rustMissingNasmFinding(); f != nil {
		t.Fatalf("did not expect rust-missing-nasm when rust is not installed, got %+v", f)
	}
	cargoBinDir := filepath.Join(eng.paths.ToolsDir, "cargo", "bin")
	if err := os.MkdirAll(cargoBinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cargoBinDir, "rustc.exe"), []byte("stub"), 0644); err != nil {
		t.Fatal(err)
	}
	missingFinding := eng.rustMissingNasmFinding()
	if missingFinding == nil || missingFinding.Kind != "rust-missing-nasm" || !missingFinding.Fixable {
		t.Fatalf("expected fixable rust-missing-nasm finding, got %+v", missingFinding)
	}

	// Once canonical nasm.exe exists in BinDir, finding clears
	if err := os.MkdirAll(eng.paths.BinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(eng.paths.BinDir, "nasm.exe"), []byte("stub"), 0644); err != nil {
		t.Fatal(err)
	}
	if f := eng.rustMissingNasmFinding(); f != nil {
		t.Fatalf("did not expect rust-missing-nasm when nasm.exe exists in BinDir, got %+v", f)
	}

	// 2. Foreign NASM binary on PATH is detected as foreign-binary + path-foreign
	foreignParent := t.TempDir()
	if isProtectedWindowsSystemPath(foreignParent) {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			localTemp := filepath.Join(localAppData, "Temp")
			if err := os.MkdirAll(localTemp, 0755); err == nil {
				if dir, mErr := os.MkdirTemp(localTemp, "wdev-nasm-audit-*"); mErr == nil {
					foreignParent = dir
					t.Cleanup(func() { _ = os.RemoveAll(dir) })
				}
			}
		}
	}
	foreignNasmDir := filepath.Join(foreignParent, "foreign-nasm")
	if err := os.MkdirAll(foreignNasmDir, 0755); err != nil {
		t.Fatal(err)
	}
	foreignNasm := filepath.Join(foreignNasmDir, "nasm.exe")
	if err := os.WriteFile(foreignNasm, []byte("foreign-nasm"), 0644); err != nil {
		t.Fatal(err)
	}
	findings := eng.auditToolchainWith(context.Background(), nil, []string{foreignNasmDir}, nil, filepath.Join(t.TempDir(), "empty-home"), false)
	var sawForeignNasm bool
	for _, f := range findings {
		if f.Kind == "foreign-binary" && f.Tool == "nasm" && len(f.Paths) == 1 && f.Paths[0] == foreignNasm {
			sawForeignNasm = true
		}
	}
	if !sawForeignNasm {
		t.Fatalf("expected foreign-binary finding for nasm.exe, got %+v", findings)
	}

	// 3. Stale Go test Temp PATH detector only flags non-existent \Temp\Test* directories
	staleTestPath := filepath.Join(os.TempDir(), "TestGetSwitchersDefaultsAndMultiVersionSwitching999999", "001", "tools", "bin")
	if !isStaleTestTempPath(staleTestPath) {
		t.Fatalf("expected %q to be recognized as stale test temp path", staleTestPath)
	}
	existingTestDir := filepath.Join(t.TempDir(), "tools", "bin")
	if err := os.MkdirAll(existingTestDir, 0755); err != nil {
		t.Fatal(err)
	}
	if isStaleTestTempPath(existingTestDir) {
		t.Fatalf("did not expect existing temp dir %q to be flagged as stale", existingTestDir)
	}
	if isStaleTestTempPath(`C:\wdev\tools\bin`) || isStaleTestTempPath(`C:\DoesNotExist\tools\bin`) {
		t.Fatalf("did not expect non-temp dir to be flagged as stale test temp path")
	}
}
