package utils

import (
	"slices"
	"sort"
	"testing"
)

func TestNormalizeImportExtension(t *testing.T) {
	tests := []struct {
		ext  string
		want string
	}{
		{"pdf", "pdf"},
		{".PDF", "pdf"},
		{" .XLSX ", "xlsx"},
		{".", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := NormalizeImportExtension(tt.ext); got != tt.want {
			t.Errorf("NormalizeImportExtension(%q) = %q, want %q", tt.ext, got, tt.want)
		}
	}
}

func TestIsSupportedImportExtension(t *testing.T) {
	tests := []struct {
		ext  string
		want bool
	}{
		{"pdf", true},
		{" .XLSX ", true},
		{"XMIND", true},
		{" .WPS ", true},
		{"ET", true},
		{".dps", true},
		{"xlsm", true},
		{"docm", true},
		{"pptm", true},
		{"odt", true},
		{"ods", true},
		{"odp", true},
		{"rtf", true},
		{"bmp", true},
		{"tiff", true},
		{"webp", true},
		{"exe", false},
		{"mp4", false},
		{"unknown", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsSupportedImportExtension(tt.ext); got != tt.want {
			t.Errorf("IsSupportedImportExtension(%q) = %v, want %v", tt.ext, got, tt.want)
		}
	}
}

func TestSupportedImportExtensions(t *testing.T) {
	exts := SupportedImportExtensions()
	if len(exts) != len(supportedImportFileExtensions) {
		t.Fatalf("SupportedImportExtensions() has %d entries, want %d", len(exts), len(supportedImportFileExtensions))
	}
	if !sort.StringsAreSorted(exts) {
		t.Errorf("SupportedImportExtensions() is not sorted: %v", exts)
	}
	for _, ext := range exts {
		if !IsSupportedImportExtension(ext) {
			t.Errorf("SupportedImportExtensions() contains unsupported extension %q", ext)
		}
	}
}

func TestAgentFileTypeGroup(t *testing.T) {
	for _, group := range [][]string{
		{"doc", "docx", "wps"}, {"xls", "xlsx"}, {"et"}, {"dps"}, {"jpg", "jpeg", "png"},
	} {
		for _, ext := range group {
			if got := AgentFileTypeGroup(" ." + ext); !slices.Equal(got, group) {
				t.Errorf("AgentFileTypeGroup(%q) = %v, want %v", ext, got, group)
			}
		}
	}
}
