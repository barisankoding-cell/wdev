package installer

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestToolchains(t *testing.T) {
	inst := &Installer{
		isDebian: true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. Initial call (refresh)
	start := time.Now()
	statuses, err := inst.GetToolchainStatuses(ctx, true)
	if err != nil {
		t.Fatalf("GetToolchainStatuses error: %v", err)
	}
	t.Logf("Initial fetch took %v", time.Since(start))

	if len(statuses) != 9 {
		t.Fatalf("expected 9 toolchain items, got %d", len(statuses))
	}

	// 2. Cached call
	startCached := time.Now()
	cachedStatuses, err := inst.GetToolchainStatuses(ctx, false)
	if err != nil {
		t.Fatalf("Cached GetToolchainStatuses error: %v", err)
	}
	cachedDuration := time.Since(startCached)
	t.Logf("Cached fetch took %v", cachedDuration)

	if cachedDuration > 500*time.Millisecond {
		t.Errorf("cached call took too long: %v", cachedDuration)
	}

	for _, s := range cachedStatuses {
		t.Logf("[%s] %s | Installed: %v (%s) | Latest: %s | HasUpdate: %v | Extra: %s",
			s.ID, s.Name, s.Installed, s.InstalledVersion, s.LatestVersion, s.HasUpdate, s.ExtraInfo)
	}
}

func TestNormalizeRuntimeInstallVersions(t *testing.T) {
	if got := normalizeNodeInstallVersion(""); got != "22" {
		t.Fatalf("empty node version = %q, want 22", got)
	}
	if got := normalizeNodeInstallVersion(" v22.14.0 "); got != "22.14.0" {
		t.Fatalf("node version with v prefix = %q, want 22.14.0", got)
	}
	if got := normalizeJavaInstallMajor(""); got != "21" {
		t.Fatalf("empty java version = %q, want 21", got)
	}
	if got := normalizeJavaInstallMajor("21.0.6+7"); got != "21" {
		t.Fatalf("java full version = %q, want 21", got)
	}
	if got := normalizeJavaInstallMajor("v17.0.14"); got != "17" {
		t.Fatalf("java v-prefixed version = %q, want 17", got)
	}
}

func TestParseNodeReleasesByMajorAndResolveBranchLatest(t *testing.T) {
	releases := []nodeDistRelease{
		{Version: "v26.1.0", LTS: false},
		{Version: "v24.22.3", LTS: "Krypton"},
		{Version: "v24.20.0", LTS: "Krypton"},
		{Version: "v22.23.5", LTS: "Jod"},
		{Version: "v20.20.2", LTS: "Iron"},
	}

	latestLTS, byMajor := parseNodeReleasesByMajor(releases)
	if latestLTS != "v24.22.3" {
		t.Fatalf("latestLTS = %q, want v24.22.3", latestLTS)
	}
	if byMajor["26"] != "v26.1.0" || byMajor["24"] != "v24.22.3" || byMajor["22"] != "v22.23.5" || byMajor["20"] != "v20.20.2" {
		t.Fatalf("unexpected byMajor map: %+v", byMajor)
	}

	latestMap := map[string]string{
		"node":    "v22.23.5",
		"node:24": "v24.22.3",
		"node:22": "v22.23.5",
		"node:20": "v20.20.2",
	}

	// Setelah switch dari Node 22 ke Node 24, resolveBranchLatest harus langsung mengembalikan v24.22.3.
	if got := resolveBranchLatest(latestMap, "node", "v24.22.3"); got != "v24.22.3" {
		t.Fatalf("resolveBranchLatest(v24.22.3) = %q, want v24.22.3", got)
	}
	if hasNewerVersion("v24.22.3", resolveBranchLatest(latestMap, "node", "v24.22.3")) {
		t.Fatal("expected v24.22.3 not to have update against v24.22.3")
	}
	if !hasNewerVersion("v24.20.0", resolveBranchLatest(latestMap, "node", "v24.20.0")) {
		t.Fatal("expected v24.20.0 to report update against v24.22.3")
	}
	if got := resolveBranchLatest(latestMap, "node", "v22.23.5"); got != "v22.23.5" {
		t.Fatalf("resolveBranchLatest(v22.23.5) = %q, want v22.23.5", got)
	}
	if got := resolveBranchLatest(latestMap, "node", ""); got != "v22.23.5" {
		t.Fatalf("resolveBranchLatest(empty) = %q, want fallback v22.23.5", got)
	}
}

func TestFindNodeInstallDirAndMergeMajors(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{
		"node-v2.0.0-linux-x64",
		"node-v22.23.5-linux-x64",
		"node-v24.20.0-linux-x64",
		"node-v24.22.3-linux-x64",
		"pnpm",
	} {
		if err := os.MkdirAll(filepath.Join(base, name, "bin"), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
	}
	if err := os.Symlink(filepath.Join(base, "node-v22.23.5-linux-x64"), filepath.Join(base, "current")); err != nil {
		t.Fatalf("symlink current: %v", err)
	}

	if got := FindNodeInstallDir(base, "24"); got != filepath.Join(base, "node-v24.22.3-linux-x64") {
		t.Fatalf("FindNodeInstallDir(24) = %q, want node-v24.22.3-linux-x64", got)
	}
	if got := FindNodeInstallDir(base, "v22"); got != filepath.Join(base, "node-v22.23.5-linux-x64") {
		t.Fatalf("FindNodeInstallDir(v22) = %q, want node-v22.23.5-linux-x64", got)
	}
	if got := FindNodeInstallDir(base, "2"); got != filepath.Join(base, "node-v2.0.0-linux-x64") {
		t.Fatalf("FindNodeInstallDir(2) = %q, want node-v2.0.0-linux-x64 (must not prefix-match 22/24)", got)
	}

	majors := mergeVersionMajorsDesc(scanInstalledNodeMajors(base), "24", "22", "20")
	want := []string{"24", "22", "20", "2"}
	if !reflect.DeepEqual(majors, want) {
		t.Fatalf("mergeVersionMajorsDesc = %v, want %v", majors, want)
	}
}

func TestInvalidateToolchainCacheFor(t *testing.T) {
	globalToolchainCache.mu.Lock()
	origCheckedAt := globalToolchainCache.checkedAt
	origLatest := make(map[string]string, len(globalToolchainCache.latest))
	for k, v := range globalToolchainCache.latest {
		origLatest[k] = v
	}
	now := time.Now()
	globalToolchainCache.checkedAt = now
	globalToolchainCache.latest = map[string]string{
		"node":    "v22.23.5",
		"node:22": "v22.23.5",
		"node:24": "v24.22.3",
		"rust":    "1.85.0",
	}
	globalToolchainCache.mu.Unlock()

	t.Cleanup(func() {
		globalToolchainCache.mu.Lock()
		globalToolchainCache.checkedAt = origCheckedAt
		globalToolchainCache.latest = origLatest
		globalToolchainCache.mu.Unlock()
	})

	// Jika node:24 sudah ada di cache, cache lain tetap utuh (tidak perlu refetch seluruh toolchain).
	InvalidateToolchainCacheFor("node", "24")
	globalToolchainCache.mu.RLock()
	if globalToolchainCache.checkedAt.IsZero() || globalToolchainCache.latest["node:24"] != "v24.22.3" || globalToolchainCache.latest["rust"] != "1.85.0" {
		globalToolchainCache.mu.RUnlock()
		t.Fatalf("expected cache preserved when node:24 exists, got checkedAt=%v latest=%v", globalToolchainCache.checkedAt, globalToolchainCache.latest)
	}
	globalToolchainCache.mu.RUnlock()

	// Jika target major belum ada di cache (mis. 26), entri node dihapus & checkedAt di-reset tanpa menghapus toolchain lain.
	InvalidateToolchainCacheFor("node", "26")
	globalToolchainCache.mu.RLock()
	if !globalToolchainCache.checkedAt.IsZero() {
		globalToolchainCache.mu.RUnlock()
		t.Fatal("expected checkedAt reset when target major missing from cache")
	}
	if _, ok := globalToolchainCache.latest["node:22"]; ok {
		globalToolchainCache.mu.RUnlock()
		t.Fatal("expected node:* cache entries cleared")
	}
	if globalToolchainCache.latest["rust"] != "1.85.0" {
		globalToolchainCache.mu.RUnlock()
		t.Fatalf("expected non-node cache entry preserved, got %v", globalToolchainCache.latest)
	}
	globalToolchainCache.mu.RUnlock()
}

func TestGetToolchainStatusesUsesCachedBranchVersion(t *testing.T) {
	globalToolchainCache.mu.Lock()
	origCheckedAt := globalToolchainCache.checkedAt
	origLatest := make(map[string]string, len(globalToolchainCache.latest))
	for k, v := range globalToolchainCache.latest {
		origLatest[k] = v
	}
	globalToolchainCache.checkedAt = time.Now()
	globalToolchainCache.latest = map[string]string{
		"node":    "v22.23.5",
		"node:22": "v22.23.5",
		"node:24": "v24.22.3",
		"java":    "21.0.13.1",
		"java:21": "21.0.13.1",
		"java:17": "17.0.18",
	}
	globalToolchainCache.mu.Unlock()

	t.Cleanup(func() {
		globalToolchainCache.mu.Lock()
		globalToolchainCache.checkedAt = origCheckedAt
		globalToolchainCache.latest = origLatest
		globalToolchainCache.mu.Unlock()
	})

	inst := &Installer{isDebian: true}
	statuses, err := inst.GetToolchainStatuses(context.Background(), false)
	if err != nil {
		t.Fatalf("GetToolchainStatuses failed: %v", err)
	}

	var nodeItem *ToolchainStatus
	for i := range statuses {
		if statuses[i].ID == "node" {
			nodeItem = &statuses[i]
			break
		}
	}
	if nodeItem == nil {
		t.Fatal("missing node toolchain item")
	}
	if len(nodeItem.AvailableVersions) < 3 {
		t.Fatalf("expected node AvailableVersions populated, got %v", nodeItem.AvailableVersions)
	}
	if maj := majorVersionToken(nodeItem.InstalledVersion); maj == "24" && nodeItem.LatestVersion != "v24.22.3" {
		t.Fatalf("expected node LatestVersion=v24.22.3 for installed %q, got %q", nodeItem.InstalledVersion, nodeItem.LatestVersion)
	}
}
