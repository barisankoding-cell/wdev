package switcher

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"wdev/internal/config"
	"wdev/internal/installer"
)

func TestNewWithInstallerAndGetPGInfo(t *testing.T) {
	inst := installer.New(&config.Config{}, nil)
	mgr := NewWithInstaller(inst)
	if mgr.getInstaller() != inst {
		t.Fatal("expected NewWithInstaller to attach provided installer")
	}

	info := mgr.GetPGInfo()
	if info.Name != "PostgreSQL" {
		t.Fatalf("Name = %q, want PostgreSQL", info.Name)
	}
	if len(info.AvailableVersions) < 3 {
		t.Fatalf("expected default available versions, got %v", info.AvailableVersions)
	}
	if err := mgr.SwitchPG("not-a-version"); err == nil {
		t.Fatal("expected invalid version error from SwitchPG")
	}
}

func TestGetAllIncludesSDKManagerWithVersion36(t *testing.T) {
	mgr := New()
	all := mgr.GetAll()
	sdk, ok := all["sdkmanager"]
	if !ok {
		t.Fatal("expected sdkmanager in GetAll()")
	}
	has36 := false
	for _, v := range sdk.AvailableVersions {
		if v == "36" {
			has36 = true
			break
		}
	}
	if !has36 {
		t.Fatalf("expected version 36 in sdkmanager AvailableVersions, got %v", sdk.AvailableVersions)
	}
}

func TestGetSDKManagerInfoStateAndInstalledVersions(t *testing.T) {
	sdkDir := t.TempDir()
	statePath := filepath.Join(t.TempDir(), "sdkmanager-active")

	emptyInfo := getSDKManagerInfo(sdkDir, statePath)
	if emptyInfo.ActiveVersion != "None" || emptyInfo.ActiveMajor != "" {
		t.Fatalf("unexpected empty sdkmanager info: %+v", emptyInfo)
	}
	if !reflect.DeepEqual(emptyInfo.AvailableVersions, []string{"33", "34", "35", "36"}) {
		t.Fatalf("AvailableVersions = %v, want [33 34 35 36]", emptyInfo.AvailableVersions)
	}

	for _, rel := range []string{
		"cmdline-tools/latest/bin",
		"platforms/android-34",
		"platforms/android-35",
		"platforms/android-36",
		"build-tools/34.0.0",
		"build-tools/35.0.0",
		"build-tools/36.0.0",
	} {
		if err := os.MkdirAll(filepath.Join(sdkDir, rel), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
	}
	if err := os.WriteFile(filepath.Join(sdkDir, "cmdline-tools/latest/bin/sdkmanager"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatalf("write stub sdkmanager: %v", err)
	}

	// Tanpa state file: otomatis pilih API tertinggi yang terpasang (36).
	info := getSDKManagerInfo(sdkDir, statePath)
	if info.ActiveMajor != "36" {
		t.Fatalf("ActiveMajor = %q, want 36", info.ActiveMajor)
	}
	if info.ActiveVersion != "API 36 (Build-Tools 36.0.0)" {
		t.Fatalf("ActiveVersion = %q, want API 36 (Build-Tools 36.0.0)", info.ActiveVersion)
	}
	if !reflect.DeepEqual(info.InstalledVersions, []string{"34", "35", "36"}) {
		t.Fatalf("InstalledVersions = %v, want [34 35 36]", info.InstalledVersions)
	}

	// Dengan state file menunjuk 35: ActiveMajor harus 35.
	if err := os.WriteFile(statePath, []byte("35\n"), 0644); err != nil {
		t.Fatalf("write state file: %v", err)
	}
	info35 := getSDKManagerInfo(sdkDir, statePath)
	if info35.ActiveMajor != "35" || info35.ActiveVersion != "API 35 (Build-Tools 35.0.0)" {
		t.Fatalf("unexpected info with state 35: %+v", info35)
	}
}

func TestGetNodeInfoAndMissingVersionError(t *testing.T) {
	mgr := New()
	info := mgr.GetNodeInfo()
	if info.Name != "Node.js" {
		t.Fatalf("Name = %q, want Node.js", info.Name)
	}
	if len(info.AvailableVersions) < 3 {
		t.Fatalf("expected default node available versions, got %v", info.AvailableVersions)
	}
	if err := mgr.SwitchNode("999"); err == nil {
		t.Fatal("expected error when switching to non-existent Node.js version")
	}
}
