package file

import (
	"errors"
	"path/filepath"
	"testing"
)

// Canonical storage://<backend-id>/... paths are produced by the resource
// catalog and consumed by backendScopedFileService. Providers reached bare
// (process-global env storage, legacy tenants) must tolerate the same form,
// otherwise storageurl outbound rewrites fail with "invalid ... file path" and
// internal handles leak to IM channels (#3151).
func TestStorageBackendInnerPath(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"canonical s3 path", "storage://be-1/s3://weknora/data/a.jpg", "s3://weknora/data/a.jpg"},
		{"canonical local path", "storage://be-1/local://7/data/a.jpg", "local://7/data/a.jpg"},
		{"bare provider path unchanged", "s3://weknora/data/a.jpg", "s3://weknora/data/a.jpg"},
		{
			"legacy URL unchanged",
			"https://bucket.storage.example/a.jpg",
			"https://bucket.storage.example/a.jpg",
		},
		{"resource handle unchanged", "resource://abc123", "resource://abc123"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := storageBackendInnerPath(tc.in); got != tc.want {
				t.Fatalf("storageBackendInnerPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseS3FilePathAcceptsCanonicalBackendPath(t *testing.T) {
	svc := &s3FileService{bucketName: "weknora"}

	got, err := svc.parseS3FilePath("storage://be-1/s3://weknora/data/10000/exports/a.jpg")
	if err != nil {
		t.Fatalf("canonical path rejected: %v", err)
	}
	if got != "data/10000/exports/a.jpg" {
		t.Fatalf("object key = %q, want %q", got, "data/10000/exports/a.jpg")
	}

	// Bare provider paths keep working.
	if got, err := svc.parseS3FilePath("s3://weknora/data/a.jpg"); err != nil || got != "data/a.jpg" {
		t.Fatalf("bare path: key=%q err=%v", got, err)
	}

	// A canonical path for another bucket must still be rejected.
	if _, err := svc.parseS3FilePath("storage://be-1/s3://other-bucket/data/a.jpg"); err == nil {
		t.Fatal("expected bucket mismatch error for foreign canonical path")
	}

	// resource:// handles are not provider paths and must stay rejected.
	if _, err := svc.parseS3FilePath("resource://abc123"); err == nil {
		t.Fatal("expected error for resource:// handle")
	}
}

func TestLocalCanonicalPathAndBarePathResolveToSameFile(t *testing.T) {
	service := &localFileService{baseDir: t.TempDir()}
	want := filepath.Join(service.baseDir, "7", "data", "a.jpg")
	for _, path := range []string{"local://7/data/a.jpg", "storage://be-1/local://7/data/a.jpg"} {
		if got := service.normalizePathForBase(path); got != want {
			t.Errorf("path %q resolved to %q, want %q", path, got, want)
		}
	}
}

func TestRetiredSchemesCannotBeUsedAsS3OrLocalPaths(t *testing.T) {
	s3 := &s3FileService{bucketName: "bucket"}
	local := NewLocalFileService(t.TempDir(), "")
	for _, provider := range []string{"cos", "tos", "oss", "obs", "ks3", "minio"} {
		path := provider + "://bucket/7/data/a.jpg"
		for _, ref := range []string{path, "storage://be-1/" + path} {
			if _, err := s3.parseS3FilePath(ref); err == nil {
				t.Errorf("S3 accepted %q", ref)
			}
			if _, err := local.CopyFile(t.Context(), ref, 7, "kb"); !errors.Is(err, ErrCrossBackendCopy) {
				t.Errorf("local copy of %q: %v", ref, err)
			}
		}
	}
}
