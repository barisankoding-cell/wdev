//go:build windows

package siteapp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInspectDirectoryWindowsRustAndGo(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("WDEV_WIN_ROOT", tmp)
	t.Setenv("PATH", "")

	cargoExe := filepath.Join(tmp, "tools", "cargo", "bin", "cargo.exe")
	if err := os.MkdirAll(filepath.Dir(cargoExe), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cargoExe, []byte("stub"), 0644); err != nil {
		t.Fatal(err)
	}

	rustDir := filepath.Join(tmp, "apps", "my rust svc")
	if err := os.MkdirAll(rustDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rustDir, "Cargo.toml"), []byte("[package]\nname = \"edge-worker\"\nversion = \"0.1.0\"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	rustRes, err := InspectDirectory(rustDir)
	if err != nil {
		t.Fatalf("inspect rust failed: %v", err)
	}
	if !rustRes.ToolchainInstalled || rustRes.ToolchainBinary != cargoExe {
		t.Fatalf("expected FindTool(cargo) to detect %q, got installed=%v bin=%q", cargoExe, rustRes.ToolchainInstalled, rustRes.ToolchainBinary)
	}
	if rustRes.RecommendedBuild != "cargo build --release" || rustRes.RecommendedStart != `.\target\release\edge-worker.exe` {
		t.Fatalf("unexpected Windows rust commands: build=%q start=%q", rustRes.RecommendedBuild, rustRes.RecommendedStart)
	}

	goDir := filepath.Join(tmp, "apps", "go-svc")
	if err := os.MkdirAll(goDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goDir, "go.mod"), []byte("module example.com/gosvc\n\ngo 1.24\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goDir, "main.go"), []byte("package main\nfunc main(){}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	goRes, err := InspectDirectory(filepath.ToSlash(goDir))
	if err != nil {
		t.Fatalf("inspect go failed: %v", err)
	}
	if goRes.RecommendedBuild != `go build -o .\bin\app.exe .` || goRes.RecommendedStart != `.\bin\app.exe` {
		t.Fatalf("unexpected Windows go commands: build=%q start=%q", goRes.RecommendedBuild, goRes.RecommendedStart)
	}

	if _, err := InspectDirectory(`relative\path`); err == nil {
		t.Fatalf("expected relative path to fail validation")
	}
	if _, err := InspectDirectory(`C:\Windows\System32`); err == nil {
		t.Fatalf("expected Windows SystemRoot path to fail validation")
	}
}
