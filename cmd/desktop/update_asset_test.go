package main

import "testing"

func TestDesktopReleaseAssetSelection(t *testing.T) {
	const (
		darwinServer = "WeKnora-lite_v1.2.3_darwin_amd64.tar.gz"
		linuxServer  = "WeKnora-lite_v1.2.3_linux_amd64.tar.gz"
		win          = "WeKnora-Lite-App_v1.2.3_windows_amd64_setup.exe"
		linux        = "WeKnora-Lite-App_v1.2.3_linux_amd64.tar.gz"
		macIntel     = "WeKnora-Lite-App_v1.2.3_macOS_amd64.dmg"
		macArm       = "WeKnora-Lite-App_v1.2.3_macOS_arm64.dmg"
		universal    = "WeKnora-Lite-App_v1.2.3_macOS_universal.dmg"
		branded      = "Octo-Lite-App_1.2.3_windows_amd64_setup.exe"
	)
	for _, tc := range []struct {
		name, goos, arch string
		files            []string
		want             string
	}{
		{"win ignores darwin and hash", "windows", "amd64", []string{darwinServer, win + ".sha256", win}, win},
		{"linux desktop only", "linux", "amd64", []string{linuxServer, linux + ".sha256", linux}, linux},
		{"mac native before universal", "darwin", "arm64", []string{macIntel, universal, macArm}, macArm},
		{"mac universal fallback", "darwin", "amd64", []string{macArm, universal}, universal},
		{"branded without v", "windows", "amd64", []string{branded}, branded},
		{"non installer", "windows", "amd64", []string{darwinServer, "WeKnora-Lite-App_v1.2.3_windows_amd64.exe"}, ""},
		{"server only", "linux", "amd64", []string{linuxServer}, ""},
		{"wrong platform", "darwin", "arm64", []string{win, linux}, ""},
		{"wrong architecture", "darwin", "amd64", []string{macArm}, ""},
		{"wrong release", "darwin", "amd64", []string{"WeKnora-Lite-App_v1.2.2_macOS_amd64.dmg"}, ""},
		{"unknown architecture", "darwin", "riscv64", []string{universal}, ""},
		{"unknown platform", "freebsd", "amd64", []string{linux, win, universal}, ""},
		{"ambiguous packages", "windows", "amd64", []string{win, branded}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var assets []githubAsset
			for _, name := range tc.files {
				assets = append(assets, githubAsset{Name: name, BrowserDownloadURL: "https://example.invalid/" + name})
			}
			url, got := findBestAsset(assets, tc.goos, tc.arch, "v1.2.3")
			if got != tc.want || (tc.want == "") != (url == "") || (got != "" && url != "https://example.invalid/"+got) {
				t.Fatalf("got %q (%q), want %q", got, url, tc.want)
			}
		})
	}
}
