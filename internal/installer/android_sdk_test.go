package installer

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestNormalizeAndroidSDKAPIVersion(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"36", "36", false},
		{"android-36", "36", false},
		{"API 35", "35", false},
		{"v34", "34", false},
		{"36.0.0", "36", false},
		{"36.0", "36", false},
		{"37.0", "37.0", false},
		{"", "", true},
		{"abc", "", true},
		{"../36", "", true},
	}

	for _, tc := range tests {
		got, err := NormalizeAndroidSDKAPIVersion(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("NormalizeAndroidSDKAPIVersion(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
		}
		if got != tc.want {
			t.Fatalf("NormalizeAndroidSDKAPIVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestScanInstalledAndroidPlatformsAndBuildTools(t *testing.T) {
	sdkDir := t.TempDir()
	for _, rel := range []string{
		"platforms/android-35",
		"platforms/android-34",
		"platforms/android-36",
		"platforms/ignored-dir",
		"build-tools/35.0.0",
		"build-tools/34.0.0",
		"build-tools/36.0.0",
	} {
		if err := os.MkdirAll(filepath.Join(sdkDir, rel), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
	}

	gotPlats := ScanInstalledAndroidPlatforms(sdkDir)
	wantPlats := []string{"34", "35", "36"}
	if !reflect.DeepEqual(gotPlats, wantPlats) {
		t.Fatalf("ScanInstalledAndroidPlatforms = %v, want %v", gotPlats, wantPlats)
	}

	gotBT := ScanInstalledAndroidBuildTools(sdkDir)
	wantBT := []string{"34.0.0", "35.0.0", "36.0.0"}
	if !reflect.DeepEqual(gotBT, wantBT) {
		t.Fatalf("ScanInstalledAndroidBuildTools = %v, want %v", gotBT, wantBT)
	}

	if bt := MatchingBuildToolsVersion(sdkDir, "36"); bt != "36.0.0" {
		t.Fatalf("MatchingBuildToolsVersion(36) = %q, want 36.0.0", bt)
	}
}

func TestParseSDKManagerPackagesFromList(t *testing.T) {
	sample := `
Installed packages:
  Path                 | Version | Description                    | Location
  build-tools;35.0.0   | 35.0.0  | Android SDK Build-Tools 35     | build-tools/35.0.0
Available Packages:
  build-tools;36.0.0     | 36.0.0  | Android SDK Build-Tools 36
  build-tools;36.1.0-rc1 | 36.1.0 rc1 | Android SDK Build-Tools 36.1.0-rc1
  platforms;android-35   | 2       | Android SDK Platform 35
  platforms;android-36   | 2       | Android SDK Platform 36
`
	plat, bt := parseSDKManagerPackagesFromList(sample, "36")
	if plat != "platforms;android-36" {
		t.Fatalf("platformPkg = %q, want platforms;android-36", plat)
	}
	if bt != "build-tools;36.0.0" {
		t.Fatalf("buildToolsPkg = %q, want build-tools;36.0.0", bt)
	}
}
