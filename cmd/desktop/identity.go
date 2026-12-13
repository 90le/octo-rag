package main

import "fmt"

// Keep the visible name independent of the executable, bundle and data paths.
// This file is also compiled by Wails while generating frontend bindings.
const (
	desktopProductName   = "Octo Lite"
	desktopWindowTitle   = "业问 " + desktopProductName
	desktopGitHubRepo    = "90le/octo-weknora"
	desktopGitHubRepoURL = "https://github.com/" + desktopGitHubRepo
)

func desktopAboutMessage(version string) string {
	return fmt.Sprintf("%s\nVersion %s\n\nSearch your documents and ask questions about your knowledge bases.\n\n秒针 Miaozhen\nBased on Tencent/WeKnora (© 2026 Tencent)\n%s",
		desktopWindowTitle, version, desktopGitHubRepoURL)
}
