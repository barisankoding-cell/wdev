package installer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeAVDAPILevel(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "35"},
		{"35", "35"},
		{"android-34", "34"},
		{"ANDROID-36", "36"},
		{"37.0", "37.0"},
		{"invalid!!", "35"},
	}
	for _, tc := range cases {
		if got := normalizeAVDAPILevel(tc.in); got != tc.want {
			t.Errorf("normalizeAVDAPILevel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseAVDInstallSpec(t *testing.T) {
	abi := hostAndroidABI()
	api, tag, gotABI, pkg := parseAVDInstallSpec("35;google_apis_playstore")
	if api != "35" || tag != "google_apis_playstore" || gotABI != abi || pkg != "system-images;android-35;google_apis_playstore;"+abi {
		t.Fatalf("unexpected parseAVDInstallSpec result: api=%s tag=%s abi=%s pkg=%s", api, tag, gotABI, pkg)
	}

	api2, tag2, _, pkg2 := parseAVDInstallSpec("system-images;android-34;default;x86_64")
	if api2 != "34" || tag2 != "default" || pkg2 != "system-images;android-34;default;x86_64" {
		t.Fatalf("unexpected full package parse: api=%s tag=%s pkg=%s", api2, tag2, pkg2)
	}

	merged := mergeAVDSystemImages(
		[]AVDSystemImage{{Package: "system-images;android-35;google_apis;x86_64", APILevel: "35", Tag: "google_apis", ABI: "x86_64", Installed: true}},
		curatedAVDSystemImageCatalog("x86_64"),
	)
	if len(merged) < 10 {
		t.Fatalf("expected merged catalog with Play Store and other tags, got %d", len(merged))
	}
}

func TestScanInstalledSystemImagesAndAVDs(t *testing.T) {
	tmp := t.TempDir()
	imgDir := filepath.Join(tmp, "system-images", "android-35", "google_apis", "x86_64")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Folder .installer tanpa source.properties tidak boleh dianggap terpasang.
	incompleteDir := filepath.Join(tmp, "system-images", "android-35", "google_apis_playstore", "x86_64", ".installer")
	if err := os.MkdirAll(incompleteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "source.properties"), []byte("Pkg.Revision=9\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	images := scanInstalledSystemImages(tmp)
	if len(images) != 1 {
		t.Fatalf("expected 1 system image, got %d", len(images))
	}
	if images[0].Package != "system-images;android-35;google_apis;x86_64" || images[0].APILevel != "35" {
		t.Fatalf("unexpected system image: %+v", images[0])
	}

	avdHome := filepath.Join(tmp, ".android", "avd")
	avdDir := filepath.Join(avdHome, "flutter_dev.avd")
	if err := os.MkdirAll(avdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	iniContent := "avd.ini.encoding=UTF-8\npath=" + avdDir + "\ntarget=android-35\n"
	if err := os.WriteFile(filepath.Join(avdHome, "flutter_dev.ini"), []byte(iniContent), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgContent := "hw.device.name=pixel_4\nhw.device.manufacturer=Google\nhw.ramSize=1536\nabi.type=x86_64\ntag.display=Google APIs\ndisk.dataPartition.size=6G\n"
	if err := os.WriteFile(filepath.Join(avdDir, "config.ini"), []byte(cfgContent), 0o644); err != nil {
		t.Fatal(err)
	}

	avds := scanAVDs(avdHome, map[string]string{"flutter_dev": "emulator-5554"})
	if len(avds) != 1 {
		t.Fatalf("expected 1 AVD, got %d", len(avds))
	}
	if avds[0].Name != "flutter_dev" || avds[0].RAMMB != 1536 || !avds[0].Running || avds[0].ADBSerial != "emulator-5554" {
		t.Fatalf("unexpected AVD info: %+v", avds[0])
	}

	emptyDir := t.TempDir()
	if emptyAVDs := scanAVDs(emptyDir, nil); emptyAVDs == nil || len(emptyAVDs) != 0 {
		t.Fatalf("scanAVDs on empty existing dir must return non-nil empty slice, got %#v", emptyAVDs)
	}
	if emptyImgs := scanInstalledSystemImages(emptyDir); emptyImgs == nil || len(emptyImgs) != 0 {
		t.Fatalf("scanInstalledSystemImages on empty dir must return non-nil empty slice, got %#v", emptyImgs)
	}
}

func TestAVDValidation(t *testing.T) {
	inst := &Installer{}
	ctx := context.Background()

	if _, err := inst.CreateAVD(ctx, CreateAVDRequest{Name: "../bad", SystemImage: "system-images;android-35;google_apis;x86_64"}); err == nil {
		t.Fatal("expected error for invalid AVD name")
	}
	if _, err := inst.CreateAVD(ctx, CreateAVDRequest{Name: "good_avd", SystemImage: "bad;pkg"}); err == nil {
		t.Fatal("expected error for invalid system image")
	}
	if _, err := inst.CreateAVD(ctx, CreateAVDRequest{Name: "good_avd", SystemImage: "system-images;android-31;google_apis_playstore;x86_64"}); err == nil || strings.Contains(err.Error(), "tidak valid") {
		t.Fatalf("expected missing image error instead of format invalid, got: %v", err)
	}
	if err := inst.DeleteAVD(ctx, "bad name!"); err == nil {
		t.Fatal("expected error for invalid AVD name on delete")
	}
	if err := inst.StartAVD(ctx, "bad name!", true); err == nil {
		t.Fatal("expected error for invalid AVD name on start")
	}
	if err := inst.StopAVD(ctx, "bad name!"); err == nil {
		t.Fatal("expected error for invalid AVD name on stop")
	}
}

func TestBuildAVDSystemdRunArgs(t *testing.T) {
	args := buildAVDSystemdRunArgs(
		"wdev-avd-1",
		"/home/rhee",
		"pixel_4",
		"/home/rhee/.android/avd/pixel_4.avd/emulator.log",
		"/usr/local/android-sdk/emulator/emulator",
		[]string{"-avd", "pixel_4"},
		map[string]string{
			"DISPLAY":                  ":0",
			"XAUTHORITY":               "/run/user/1000/.mutter-Xwaylandauth.ABC",
			"XDG_RUNTIME_DIR":          "/run/user/1000",
			"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus",
		},
	)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--user --collect --unit=wdev-avd-1",
		"--property=StandardOutput=file:/home/rhee/.android/avd/pixel_4.avd/emulator.log",
		"--setenv=QT_QPA_PLATFORM=xcb",
		"--setenv=DISPLAY=:0",
		"--setenv=XAUTHORITY=/run/user/1000/.mutter-Xwaylandauth.ABC",
		"-- /usr/local/android-sdk/emulator/emulator -avd pixel_4",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in systemd-run args: %s", want, joined)
		}
	}
}
