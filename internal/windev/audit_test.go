//go:build windows

package windev

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func nonSystemTempDir(t *testing.T, prefix string) string {
	t.Helper()
	dir := t.TempDir()
	if isProtectedWindowsSystemPath(dir) {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			localTemp := filepath.Join(localAppData, "Temp")
			if err := os.MkdirAll(localTemp, 0755); err == nil {
				if d, mErr := os.MkdirTemp(localTemp, prefix); mErr == nil {
					t.Cleanup(func() { _ = os.RemoveAll(d) })
					return d
				}
			}
		}
	}
	return dir
}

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
	foreignRoot := nonSystemTempDir(t, "wdev-foreign-audit-*")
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
	foreignParent := nonSystemTempDir(t, "wdev-nasm-audit-*")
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

func TestAuditDetectsMissingGitAndDeadPathEntriesSafely(t *testing.T) {
	eng := newTestEngine(t)

	// 1. Missing git when neither canonical tools\git nor PATH entries have git.exe
	deadDir := filepath.Join(nonSystemTempDir(t, "wdev-dead-*"), "missing-drive-apps")
	f := eng.gitMissingFinding([]string{deadDir}, nil)
	if f == nil || f.Kind != "git-missing" || f.Tool != "git" || !f.Fixable {
		t.Fatalf("expected fixable git-missing finding, got %+v", f)
	}

	// 2. Dead PATH entry is detected, while %SystemRoot%\System32 template is preserved safely
	pathFindings := eng.auditPathEntries([]string{`%SystemRoot%\System32`, deadDir}, "System", true)
	var sawDead, sawSysRoot bool
	for _, pf := range pathFindings {
		if pf.Kind == "path-dead" && len(pf.Paths) == 1 && pf.Paths[0] == deadDir {
			sawDead = true
		}
		if strings.Contains(strings.ToLower(strings.Join(pf.Paths, " ")), "system32") {
			sawSysRoot = true
		}
	}
	if !sawDead {
		t.Fatalf("expected path-dead finding for %s, got %+v", deadDir, pathFindings)
	}
	if sawSysRoot {
		t.Fatalf("protected %%SystemRoot%%\\System32 must never be flagged: %+v", pathFindings)
	}

	// 3. filterRegistryPathEntries strips dead/foreign/dupe entries and keeps %SystemRoot%\System32
	existingDir := nonSystemTempDir(t, "wdev-existing-*")
	kept, changed := filterRegistryPathEntries(
		eng.paths,
		[]string{`%SystemRoot%\System32`, deadDir, existingDir, existingDir},
		map[string]bool{strings.ToLower(deadDir): true},
		false,
		"User",
		nil,
	)
	if !changed || len(kept) != 2 || kept[0] != `%SystemRoot%\System32` || !strings.EqualFold(kept[1], existingDir) {
		t.Fatalf("unexpected filtered PATH entries (changed=%v): %v", changed, kept)
	}

	// 3b. Dead-drive relocation adjusts non-conflicting moved dirs and refuses conflicting tool dirs
	relocTarget := nonSystemTempDir(t, "wdev-reloc-*")
	targetVol := filepath.VolumeName(relocTarget)
	targetRest := strings.TrimPrefix(relocTarget, targetVol)
	deadDrive := ""
	for c := 'Z'; c >= 'M'; c-- {
		cand := string(c) + ":"
		if !dirExists(cand + `\`) {
			deadDrive = cand
			break
		}
	}
	if deadDrive != "" && targetVol != "" && targetRest != "" {
		origDrivesFn := listFixedDrivesFn
		listFixedDrivesFn = func() []string { return []string{targetVol} }
		t.Cleanup(func() { listFixedDrivesFn = origDrivesFn })

		deadMoved := deadDrive + targetRest
		relocFindings := eng.auditPathEntries([]string{deadMoved}, "User", true)
		if len(relocFindings) != 1 || relocFindings[0].Kind != "path-relocate" || relocFindings[0].Paths[1] != relocTarget {
			t.Fatalf("expected path-relocate %q -> %q, got %+v", deadMoved, relocTarget, relocFindings)
		}
		relocKept, relocChanged := filterRegistryPathEntries(eng.paths, []string{deadMoved}, nil, true, "User", nil)
		if !relocChanged || len(relocKept) != 1 || !strings.EqualFold(relocKept[0], relocTarget) {
			t.Fatalf("expected filterRegistryPathEntries to relocate %q -> %q, got %v (changed=%v)", deadMoved, relocTarget, relocKept, relocChanged)
		}

		// Conflicting git.exe directory must NOT be relocated (stripped as path-dead instead)
		if err := os.WriteFile(filepath.Join(relocTarget, "git.exe"), []byte("foreign-git"), 0644); err != nil {
			t.Fatal(err)
		}
		deadFindings := eng.auditPathEntries([]string{deadMoved}, "User", true)
		if len(deadFindings) != 1 || deadFindings[0].Kind != "path-dead" {
			t.Fatalf("expected conflicting dir with git.exe to be flagged path-dead (not relocated), got %+v", deadFindings)
		}
	}

	// 4. External valid git.exe on PATH satisfies gitMissingFinding without flagging error
	extGitDir := nonSystemTempDir(t, "wdev-ext-git-*")
	if err := os.WriteFile(filepath.Join(extGitDir, "git.exe"), []byte("git"), 0644); err != nil {
		t.Fatal(err)
	}
	if f := eng.gitMissingFinding([]string{extGitDir}, nil); f != nil {
		t.Fatalf("did not expect git-missing when git.exe exists in PATH dir, got %+v", f)
	}

	// 5. Canonical C:\wdev\tools\git\cmd\git.exe satisfies FindTool, desiredUserPathDirs, and audit
	canonGitCmd := filepath.Join(eng.paths.ToolsDir, "git", "cmd")
	if err := os.MkdirAll(canonGitCmd, 0755); err != nil {
		t.Fatal(err)
	}
	canonGitExe := filepath.Join(canonGitCmd, "git.exe")
	if err := os.WriteFile(canonGitExe, []byte("git"), 0644); err != nil {
		t.Fatal(err)
	}
	if f := eng.gitMissingFinding(nil, nil); f != nil {
		t.Fatalf("did not expect git-missing when canonical tools\\git\\cmd\\git.exe exists, got %+v", f)
	}
	if found := eng.paths.FindTool("git"); !strings.EqualFold(found, canonGitExe) {
		t.Fatalf("expected FindTool(git) = %q, got %q", canonGitExe, found)
	}
	var hasGitCmdInDesired bool
	for _, d := range desiredUserPathDirs(eng.paths) {
		if strings.EqualFold(d, canonGitCmd) {
			hasGitCmdInDesired = true
			break
		}
	}
	if !hasGitCmdInDesired {
		t.Fatalf("expected %q in desiredUserPathDirs, got %v", canonGitCmd, desiredUserPathDirs(eng.paths))
	}
}

func TestRepairToolchainAutoFixesMissingGitAndOfflineFallback(t *testing.T) {
	eng := newTestEngine(t)

	// 1. Online path: RepairToolchain invokes installGitFn and creates canonical git.exe
	installedCalled := false
	eng.installGitFn = func(_ context.Context, _ LogCallback, _ string) error {
		installedCalled = true
		cmdDir := filepath.Join(eng.paths.ToolsDir, "git", "cmd")
		if err := os.MkdirAll(cmdDir, 0755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(cmdDir, "git.exe"), []byte("git-stub"), 0644)
	}
	if err := eng.RepairToolchain(context.Background(), nil, []AuditFinding{{Kind: "git-missing", Tool: "git", Fixable: true}}); err != nil {
		t.Fatalf("RepairToolchain(git-missing) failed: %v", err)
	}
	if !installedCalled {
		t.Fatalf("expected installGitFn to be called during RepairToolchain")
	}
	if f := eng.gitMissingFinding(nil, nil); f != nil {
		t.Fatalf("expected git-missing to clear after repair, got %+v", f)
	}

	// 2. Offline fallback: when installGitFn fails, RepairToolchain falls back to local existing git.exe
	engOffline := newTestEngine(t)
	engOffline.installGitFn = func(context.Context, LogCallback, string) error {
		return errors.New("offline")
	}
	fallbackDir := nonSystemTempDir(t, "wdev-git-fallback-*")
	if err := os.WriteFile(filepath.Join(fallbackDir, "git.exe"), []byte("fallback-git"), 0644); err != nil {
		t.Fatal(err)
	}
	origSearchFn := fallbackLocalGitSearchDirsFn
	fallbackLocalGitSearchDirsFn = func() []string { return []string{fallbackDir} }
	t.Cleanup(func() { fallbackLocalGitSearchDirsFn = origSearchFn })

	sysRoot := defaultStr(os.Getenv("SystemRoot"), `C:\Windows`)
	t.Setenv("PATH", filepath.Join(sysRoot, "System32"))
	if err := engOffline.RepairToolchain(context.Background(), nil, []AuditFinding{{Kind: "git-missing", Tool: "git", Fixable: true}}); err != nil {
		t.Fatalf("RepairToolchain offline fallback failed: %v", err)
	}
	if found := engOffline.paths.FindTool("git"); !strings.EqualFold(found, filepath.Join(fallbackDir, "git.exe")) {
		t.Fatalf("expected FindTool(git) to resolve fallback %q, got %q", filepath.Join(fallbackDir, "git.exe"), found)
	}

	// 3. Offline with no fallback anywhere returns the install error
	engNoGit := newTestEngine(t)
	engNoGit.installGitFn = func(context.Context, LogCallback, string) error {
		return errors.New("network unreachable")
	}
	fallbackLocalGitSearchDirsFn = func() []string { return nil }
	if err := engNoGit.RepairToolchain(context.Background(), nil, []AuditFinding{{Kind: "git-missing", Tool: "git", Fixable: true}}); err == nil {
		t.Fatalf("expected RepairToolchain to fail when offline and no fallback git exists")
	}
}

func TestAuditDetectsForeignPnpmAndIgnoresCanonicalOrStoreOnly(t *testing.T) {
	eng := newTestEngine(t)

	// 1. Canonical wdev pnpm + BinDir shim must NOT be flagged.
	pnpmDir := filepath.Join(eng.paths.ToolsDir, "pnpm")
	if err := os.MkdirAll(pnpmDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pnpmDir, "pnpm.cmd"), []byte("@echo off\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := ensureWindowsPnpmShims(eng.paths, pnpmDir); err != nil {
		t.Fatalf("ensureWindowsPnpmShims failed: %v", err)
	}

	// 2. Cache/store-only %LOCALAPPDATA%\pnpm\store without binaries must NOT be flagged.
	fakeRoot := nonSystemTempDir(t, "wdev-pnpm-audit-*")
	localAppData := filepath.Join(fakeRoot, "AppData", "Local")
	t.Setenv("LOCALAPPDATA", localAppData)
	storeDir := filepath.Join(localAppData, "pnpm", "store")
	if err := os.MkdirAll(storeDir, 0755); err != nil {
		t.Fatal(err)
	}

	findingsClean := eng.auditToolchainWith(
		context.Background(),
		nil,
		[]string{eng.paths.BinDir, pnpmDir},
		nil,
		filepath.Join(fakeRoot, "home"),
		false,
	)
	for _, f := range findingsClean {
		if f.Tool == "pnpm" {
			t.Fatalf("did not expect canonical pnpm or cache-only store to be flagged, got %+v", f)
		}
	}

	// 3. Foreign pnpm.exe in %LOCALAPPDATA%\pnpm MUST be flagged as both foreign-dir & foreign-binary.
	foreignPnpmDir := filepath.Join(localAppData, "pnpm")
	if err := os.WriteFile(filepath.Join(foreignPnpmDir, "pnpm.exe"), []byte("foreign-pnpm"), 0644); err != nil {
		t.Fatal(err)
	}
	findingsForeign := eng.auditToolchainWith(
		context.Background(),
		nil,
		[]string{eng.paths.BinDir, pnpmDir, foreignPnpmDir},
		nil,
		filepath.Join(fakeRoot, "home"),
		false,
	)
	var gotForeignBin, gotForeignDir bool
	for _, f := range findingsForeign {
		if f.Tool == "pnpm" && f.Kind == "foreign-binary" {
			gotForeignBin = true
		}
		if f.Tool == "pnpm" && f.Kind == "foreign-dir" {
			gotForeignDir = true
		}
	}
	if !gotForeignBin || !gotForeignDir {
		t.Fatalf("expected foreign-binary and foreign-dir findings for pnpm, got %+v", findingsForeign)
	}
}
