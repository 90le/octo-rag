package main

import (
	"strings"

	"golang.org/x/mod/semver"
)

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Match the desktop artifacts built by release-lite.yml. A release also
// contains server archives and checksums, sometimes before the installers.
// An OS substring (notably "win" in "darwin") cannot identify a client.
func findBestAsset(assets []githubAsset, goos, goarch, version string) (string, string) {
	tag := strings.TrimPrefix(version, "v")
	if !semver.IsValid("v"+tag) || (goarch != "amd64" && goarch != "arm64") {
		return "", ""
	}

	var platform, extension string
	switch goos {
	case "windows":
		platform, extension = "windows", "_setup.exe"
	case "linux":
		platform, extension = "linux", ".tar.gz"
	case "darwin":
		platform, extension = "macOS", ".dmg"
	default:
		return "", ""
	}

	// Prefer the exact architecture to a universal disk image, regardless
	// of GitHub's asset ordering. Multiple equally valid candidates require
	// the user to choose from the release page.
	arches := []string{goarch}
	if goarch == "arm64" {
		arches = append(arches, "aarch64")
	}
	if goos == "darwin" {
		arches = append(arches, "universal")
	}
	for _, arch := range arches {
		suffix := tag + "_" + platform + "_" + arch + extension
		var match *githubAsset
		for i := range assets {
			asset := &assets[i]
			if asset.BrowserDownloadURL == "" {
				continue
			}
			for _, prefix := range []string{"WeKnora-Lite-App_", "Octo-Lite-App_"} {
				if strings.EqualFold(asset.Name, prefix+"v"+suffix) || strings.EqualFold(asset.Name, prefix+suffix) {
					if match != nil {
						return "", ""
					}
					match = asset
					break
				}
			}
		}
		if match != nil {
			return match.BrowserDownloadURL, match.Name
		}
	}
	return "", ""
}
