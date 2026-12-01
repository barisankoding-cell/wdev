package installer

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestOSReleaseHelpers(t *testing.T) {
	tests := []struct {
		name     string
		info     osReleaseInfo
		ubuntu   bool
		codename string
		rhelMaj  string
	}{
		{
			name:     "Debian 12",
			info:     osReleaseInfo{ID: "debian", VersionID: "12", VersionCodename: "bookworm"},
			ubuntu:   false,
			codename: "bookworm",
		},
		{
			name:     "Ubuntu 24.04",
			info:     osReleaseInfo{ID: "ubuntu", IDLike: "debian", VersionID: "24.04", VersionCodename: "noble"},
			ubuntu:   true,
			codename: "noble",
		},
		{
			name:     "Pop!_OS 26.04",
			info:     osReleaseInfo{ID: "pop", IDLike: "ubuntu debian", VersionID: "26.04", VersionCodename: "resolute", UbuntuCodename: "resolute"},
			ubuntu:   true,
			codename: "resolute",
		},
		{
			name:     "Ubuntu 26.04 version fallback",
			info:     osReleaseInfo{ID: "ubuntu", VersionID: "26.04"},
			ubuntu:   true,
			codename: "resolute",
		},
		{
			name:     "Linux Mint",
			info:     osReleaseInfo{ID: "linuxmint", IDLike: "ubuntu debian", VersionID: "22", VersionCodename: "wilma", UbuntuCodename: "noble"},
			ubuntu:   true,
			codename: "noble",
		},
		{
			name:    "Fedora 41",
			info:    osReleaseInfo{ID: "fedora", VersionID: "41"},
			ubuntu:  false,
			rhelMaj: "41",
		},
		{
			name:    "Rocky 9.4",
			info:    osReleaseInfo{ID: "rocky", IDLike: "rhel centos fedora", VersionID: "9.4"},
			ubuntu:  false,
			rhelMaj: "9",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.info.isUbuntuBased(); got != tc.ubuntu {
				t.Fatalf("isUbuntuBased() = %v, want %v", got, tc.ubuntu)
			}
			if tc.codename != "" {
				if got := tc.info.debianCodename(); got != tc.codename {
					t.Fatalf("debianCodename() = %q, want %q", got, tc.codename)
				}
			}
			if tc.rhelMaj != "" {
				if got := tc.info.rhelMajor(); got != tc.rhelMaj {
					t.Fatalf("rhelMajor() = %q, want %q", got, tc.rhelMaj)
				}
			}
		})
	}
}

func TestNeedsSudoExtensions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needsSudo selalu false saat berjalan sebagai root")
	}
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{"/usr/sbin/alternatives", []string{"--set", "java", "/usr/lib/jvm/java-21-temurin/bin/java"}, true},
		{"/usr/pgsql-16/bin/postgresql-16-setup", []string{"initdb"}, true},
		{"mkdir", []string{"-p", "/usr/lib/jvm"}, true},
		{"cp", []string{"-f", "/tmp/a", "/etc/apt/sources.list.d/pgdg.list"}, true},
		{"mv", []string{"/tmp/jdk", "/usr/lib/jvm/java-21-temurin"}, true},
		{"tar", []string{"-xzf", "/tmp/a.tar.gz", "-C", "/tmp/out"}, false},
	}

	for _, tc := range cases {
		if got := needsSudo(tc.name, tc.args...); got != tc.want {
			t.Errorf("needsSudo(%q, %v) = %v, want %v", tc.name, tc.args, got, tc.want)
		}
	}
}

func TestNginxCompatibilityPatching(t *testing.T) {
	orig := `user  nginx;
http {
    include       /etc/nginx/mime.types;
    include /etc/nginx/conf.d/*.conf;
}
`
	patched, changed := patchNginxMainConfig(orig, true)
	if !changed {
		t.Fatal("expected patchNginxMainConfig to modify nginx.org default config")
	}
	if !strings.Contains(patched, "user  www-data;") || !strings.Contains(patched, "include /etc/nginx/sites-enabled/*;") {
		t.Fatalf("unexpected patched nginx.conf:\n%s", patched)
	}
	if _, changedAgain := patchNginxMainConfig(patched, true); changedAgain {
		t.Fatal("expected patchNginxMainConfig to be idempotent")
	}

	tmp := t.TempDir()
	confPath := filepath.Join(tmp, "nginx.conf")
	passwdPath := filepath.Join(tmp, "passwd")
	if err := os.WriteFile(confPath, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(passwdPath, []byte("www-data:x:33:33:www-data:/var/www:/usr/sbin/nologin\n"), 0644); err != nil {
		t.Fatal(err)
	}
	inst := &Installer{isDebian: true}
	inst.ensureNginxCompatibilityAt(t.Context(), func(string) {}, confPath, passwdPath)
	diskBytes, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(diskBytes), "user  www-data;") || !strings.Contains(string(diskBytes), "include /etc/nginx/sites-enabled/*;") {
		t.Fatalf("ensureNginxCompatibilityAt failed:\n%s", string(diskBytes))
	}
}

func TestAptSafeConffileArgs(t *testing.T) {
	gotInstall := aptSafeConffileArgs("install", "nginx")
	wantInstall := []string{
		"-o", "Dpkg::Options::=--force-confdef",
		"-o", "Dpkg::Options::=--force-confold",
		"install", "-y", "nginx",
	}
	if !reflect.DeepEqual(gotInstall, wantInstall) {
		t.Fatalf("aptSafeConffileArgs(install) = %v, want %v", gotInstall, wantInstall)
	}

	gotUpgrade := aptSafeConffileArgs("upgrade")
	wantUpgrade := []string{
		"-o", "Dpkg::Options::=--force-confdef",
		"-o", "Dpkg::Options::=--force-confold",
		"upgrade", "-y",
	}
	if !reflect.DeepEqual(gotUpgrade, wantUpgrade) {
		t.Fatalf("aptSafeConffileArgs(upgrade) = %v, want %v", gotUpgrade, wantUpgrade)
	}
}

func TestResolveTargetUserAndHome(t *testing.T) {
	u, home := ResolveTargetUserAndHome()
	if u == "" || home == "" {
		t.Fatalf("ResolveTargetUserAndHome() returned empty: user=%q home=%q", u, home)
	}
}

func TestHasNewerVersionOrca(t *testing.T) {
	if !HasNewerVersion("1.4.261", "1.4.264") {
		t.Fatal("expected 1.4.264 to be newer than 1.4.261")
	}
	if HasNewerVersion("1.4.264", "1.4.264") {
		t.Fatal("expected same version not to report update")
	}
	if HasNewerVersion("1.4.265", "1.4.264") {
		t.Fatal("expected older release not to report update")
	}
}

func TestNetbirdRepoHelpers(t *testing.T) {
	debLine := netbirdDebianRepoLine("/etc/apt/keyrings/netbird-archive-keyring.gpg")
	wantDeb := "deb [signed-by=/etc/apt/keyrings/netbird-archive-keyring.gpg] https://pkgs.netbird.io/debian stable main\n"
	if debLine != wantDeb {
		t.Fatalf("netbirdDebianRepoLine() = %q, want %q", debLine, wantDeb)
	}
	for _, needle := range []string{"[NetBird]", "baseurl=https://pkgs.netbird.io/yum/", "gpgcheck=1", "repo_gpgcheck=1"} {
		if !strings.Contains(netbirdRPMRepoContent, needle) {
			t.Fatalf("netbirdRPMRepoContent missing %q", needle)
		}
	}
	if !HasNewerVersion("0.83.1", "0.83.2") {
		t.Fatal("expected 0.83.2 to be newer than 0.83.1")
	}
	if HasNewerVersion("0.83.2", "0.83.2") {
		t.Fatal("expected same netbird version not to report update")
	}
}

func TestPHPAptRepoCandidates(t *testing.T) {
	pop := osReleaseInfo{ID: "pop", IDLike: "ubuntu debian", VersionID: "26.04", UbuntuCodename: "resolute"}
	popRepos := phpAptRepoCandidates(pop)
	if len(popRepos) != 2 {
		t.Fatalf("expected 2 PHP repo candidates for Ubuntu-based OS, got %d", len(popRepos))
	}
	if popRepos[0].baseURL != "https://packages.sury.org/php" {
		t.Fatalf("expected Sury DEB first for Ubuntu-based OS, got %q", popRepos[0].baseURL)
	}
	if popRepos[1].baseURL != "https://ppa.launchpadcontent.net/ondrej/php/ubuntu" {
		t.Fatalf("expected Ondrej PPA fallback second, got %q", popRepos[1].baseURL)
	}

	deb := osReleaseInfo{ID: "debian", VersionID: "12", VersionCodename: "bookworm"}
	debRepos := phpAptRepoCandidates(deb)
	if len(debRepos) != 1 || debRepos[0].baseURL != "https://packages.sury.org/php" {
		t.Fatalf("expected only Sury DEB for Debian, got %+v", debRepos)
	}
}

func TestParseInReleaseHasPackages(t *testing.T) {
	emptyPPA := `Origin: LP-PPA-ondrej-php
Suite: resolute
MD5Sum:
 d41d8cd98f00b204e9800998ecf8427e                0 main/binary-amd64/Packages
 fa9ac5a217b5547bc7dd4e6e894fe135               20 main/binary-amd64/Packages.gz
 8dc5aea5b03dff8595f096f9e368e888               32 main/binary-amd64/Packages.xz
`
	if parseInReleaseHasPackages(emptyPPA, "main", "amd64") {
		t.Fatal("expected 0-byte Packages index to report false")
	}

	populatedSury := `Origin: deb.sury.org
Suite: resolute
MD5Sum:
 a0686629ca70e712415fce2c12214bcb 1929514 main/binary-amd64/Packages
 9b9c8d1acd53dc1f0b4ecad8dddf56e1 442636 main/binary-amd64/Packages.gz
`
	if !parseInReleaseHasPackages(populatedSury, "main", "amd64") {
		t.Fatal("expected non-empty Packages index to report true")
	}
	if parseInReleaseHasPackages(populatedSury, "main", "riscv64") {
		t.Fatal("expected unlisted arch to report false")
	}

	onlyCompressed := `SHA256:
 abcdef0123456789 230584 main/binary-amd64/Packages.xz
`
	if !parseInReleaseHasPackages(onlyCompressed, "main", "amd64") {
		t.Fatal("expected compressed-only non-empty Packages.xz to report true")
	}

	onlyEmptyCompressed := `SHA256:
 abcdef0123456789 32 main/binary-amd64/Packages.xz
`
	if parseInReleaseHasPackages(onlyEmptyCompressed, "main", "amd64") {
		t.Fatal("expected 32-byte empty Packages.xz to report false")
	}
}

func TestAptRepoHasPackagesHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sury/dists/resolute/InRelease":
			_, _ = w.Write([]byte("MD5Sum:\n a0686629ca70e712415fce2c12214bcb 1929514 main/binary-amd64/Packages\n"))
		case "/ppa/dists/resolute/InRelease":
			_, _ = w.Write([]byte("MD5Sum:\n d41d8cd98f00b204e9800998ecf8427e 0 main/binary-amd64/Packages\n"))
		case "/legacy/dists/bookworm/Release":
			_, _ = w.Write([]byte("MD5Sum:\n a0686629ca70e712415fce2c12214bcb 999999 main/binary-amd64/Packages\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	has, defEmpty := aptRepoHasPackages(t.Context(), srv.URL+"/sury", "resolute", "main", "amd64")
	if !has || defEmpty {
		t.Fatalf("sury resolute: got has=%v defEmpty=%v, want true/false", has, defEmpty)
	}

	has, defEmpty = aptRepoHasPackages(t.Context(), srv.URL+"/ppa", "resolute", "main", "amd64")
	if has || !defEmpty {
		t.Fatalf("ppa resolute: got has=%v defEmpty=%v, want false/true", has, defEmpty)
	}

	has, defEmpty = aptRepoHasPackages(t.Context(), srv.URL+"/legacy", "bookworm", "main", "amd64")
	if !has || defEmpty {
		t.Fatalf("legacy Release fallback: got has=%v defEmpty=%v, want true/false", has, defEmpty)
	}

	has, defEmpty = aptRepoHasPackages(t.Context(), srv.URL+"/missing", "questing", "main", "amd64")
	if has || !defEmpty {
		t.Fatalf("missing suite: got has=%v defEmpty=%v, want false/true", has, defEmpty)
	}
}

func TestParseAptPolicyCandidate(t *testing.T) {
	avail := `php8.4-fpm:
  Installed: (none)
  Candidate: 8.4.28-3+debsuryorg26.04.1+1
  Version table:
     8.4.28-3+debsuryorg26.04.1+1 500
`
	if got := parseAptPolicyCandidate(avail); got != "8.4.28-3+debsuryorg26.04.1+1" {
		t.Fatalf("parseAptPolicyCandidate(avail) = %q", got)
	}

	none := `php8.4-fpm:
  Installed: (none)
  Candidate: (none)
`
	if got := parseAptPolicyCandidate(none); got != "" {
		t.Fatalf("parseAptPolicyCandidate(none) = %q, want empty", got)
	}

	if got := parseAptPolicyCandidate("N: Unable to locate package php8.4-fpm\n"); got != "" {
		t.Fatalf("parseAptPolicyCandidate(missing) = %q, want empty", got)
	}
}

func TestParseAptAvailablePHPVersions(t *testing.T) {
	searchOut := `php8.3-fpm - server-side scripting
php8.5-fpm - server-side scripting
php8.4-fpm - server-side scripting
php8.4-fpm-dbgsym - debug symbols
`
	got := parseAptAvailablePHPVersions(searchOut)
	want := []string{"8.5", "8.4", "8.3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseAptAvailablePHPVersions() = %v, want %v", got, want)
	}
}
