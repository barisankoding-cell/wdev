//go:build windows

package windev

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"wdev/internal/updater"
	"wdev/internal/version"
)

// WinUpdaterStatus matches frontend UpdaterStatus schema.
type WinUpdaterStatus struct {
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"`
	HasUpdate bool   `json:"has_update"`
	Installed bool   `json:"installed"`
	AssetName string `json:"asset_name,omitempty"`
	Message   string `json:"message,omitempty"`
	Error     string `json:"error,omitempty"`
	Changelog string `json:"changelog,omitempty"`
}

func windowsReleaseAssetName() string {
	arch := "amd64"
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	return "wdev-windows-" + arch + ".exe"
}

// CheckWindowsUpdate queries GitHub Releases for the latest Windows binary release.
func CheckWindowsUpdate(ctx context.Context) WinUpdaterStatus {
	assetName := windowsReleaseAssetName()
	st := WinUpdaterStatus{
		Current:   version.Version,
		Installed: true,
		AssetName: assetName,
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+updater.RepoSlug+"/releases/latest", nil)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	req.Header.Set("User-Agent", "wdev-win-updater")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		st.Error = fmt.Sprintf("GitHub API HTTP %d", resp.StatusCode)
		return st
	}

	var rel struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		st.Error = err.Error()
		return st
	}

	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	st.Latest = latest
	st.Changelog = rel.Body
	st.HasUpdate = hasNewerVersion(version.Version, latest)
	if st.HasUpdate {
		st.Message = fmt.Sprintf("Pembaruan tersedia: v%s", latest)
	} else {
		st.Message = "wdev sudah versi terbaru"
	}
	return st
}

// ApplyWindowsUpdate downloads the latest Windows .exe, verifies SHA256 if available,
// and performs a Windows-safe rename-before-replace on the running executable.
func ApplyWindowsUpdate(ctx context.Context, cb LogCallback) error {
	if cb == nil {
		cb = func(string) {}
	}
	assetName := windowsReleaseAssetName()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+updater.RepoSlug+"/releases/latest", nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "wdev-win-updater")
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var rel struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		return err
	}

	var binURL, shaURL string
	for _, a := range rel.Assets {
		if a.Name == assetName {
			binURL = a.BrowserDownloadURL
		} else if a.Name == assetName+".sha256" {
			shaURL = a.BrowserDownloadURL
		}
	}
	if binURL == "" {
		return fmt.Errorf("aset rilis %s tidak ditemukan di %s", assetName, rel.TagName)
	}

	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	exePath, _ = filepath.EvalSymlinks(exePath)

	tmpNew := exePath + ".new"
	cb("==> Mengunduh " + assetName + " (" + rel.TagName + ")...")
	if err := downloadFile(ctx, binURL, tmpNew); err != nil {
		return err
	}

	if shaURL != "" {
		shaTmp := exePath + ".sha256"
		if downloadFile(ctx, shaURL, shaTmp) == nil {
			defer os.Remove(shaTmp)
			expectedRaw, _ := os.ReadFile(shaTmp)
			expected := strings.Fields(string(expectedRaw))
			if len(expected) > 0 {
				actual, hErr := fileSHA256Hex(tmpNew)
				if hErr != nil {
					_ = os.Remove(tmpNew)
					return hErr
				}
				if !strings.EqualFold(expected[0], actual) {
					_ = os.Remove(tmpNew)
					return fmt.Errorf("verifikasi SHA256 gagal: got %s, want %s", actual, expected[0])
				}
				cb("✓ Verifikasi SHA256 cocok")
			}
		}
	}

	backup := exePath + ".old"
	_ = os.Remove(backup)
	// Windows locks running .exe files from deletion/overwrite, but allows renaming them.
	if err := os.Rename(exePath, backup); err != nil {
		_ = os.Remove(tmpNew)
		return fmt.Errorf("gagal memindahkan biner aktif: %w", err)
	}
	if err := os.Rename(tmpNew, exePath); err != nil {
		_ = os.Rename(backup, exePath)
		return fmt.Errorf("gagal memasang biner baru: %w", err)
	}
	cb("✓ wdev.exe diperbarui ke " + rel.TagName + ". Silakan restart aplikasi.")
	return nil
}

func fileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
