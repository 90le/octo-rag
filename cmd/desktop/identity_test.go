package main

import (
	"bytes"
	"encoding/json"
	"go/build"
	"image/png"
	"os"
	"strings"
	"testing"
)

func TestDesktopIdentityAndUpgradePaths(t *testing.T) {
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var project struct {
		Name, OutputFilename string
		Info                 struct{ CompanyName, ProductName string }
	}
	if err := json.Unmarshal(read("wails.json"), &project); err != nil {
		t.Fatal(err)
	}
	if project.Name != "WeKnora Lite" || project.OutputFilename != "WeKnora Lite" {
		t.Fatal("changing Wails artifact names also changes the bundle, updater and legacy client paths")
	}
	if project.Info.ProductName != desktopProductName || project.Info.CompanyName != "Miaozhen" {
		t.Fatal("installer branding and desktop menu disagree")
	}
	message := desktopAboutMessage("v1.2.3")
	for _, text := range []string{"业问 Octo Lite", "秒针 Miaozhen", "v1.2.3", "https://github.com/90le/octo-weknora", "Tencent/WeKnora"} {
		if !strings.Contains(message, text) {
			t.Errorf("missing About information %q", text)
		}
	}
	installer := string(read("build/windows/installer/project.nsi"))
	if !strings.Contains(installer, `!define UNINST_KEY_NAME "TencentWeKnora Lite"`) ||
		!strings.Contains(installer, `IfFileExists "$PROGRAMFILES64\Tencent\WeKnora Lite\${PRODUCT_EXECUTABLE}"`) {
		t.Error("the Windows installer must recognize existing installations")
	}
	icon, err := png.DecodeConfig(bytes.NewReader(read("build/appicon.png")))
	if err != nil || icon.Width != 1024 || icon.Height != 1024 {
		t.Fatalf("expected 1024x1024 Wails app icon: %+v, %v", icon, err)
	}
}

func TestDesktopIdentityAvailableDuringBindingGeneration(t *testing.T) {
	ctx := build.Default
	ctx.BuildTags = []string{"bindings", "desktop"}
	for _, file := range []string{"main_bindings.go", "identity.go", "update.go", "update_asset.go"} {
		ok, err := ctx.MatchFile(".", file)
		if err != nil || !ok {
			t.Errorf("binding generation excludes %s: %v", file, err)
		}
	}
}
