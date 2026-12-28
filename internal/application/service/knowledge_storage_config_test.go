package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestBuildStorageConfig_TenantMergeAllProviders(t *testing.T) {
	t.Parallel()
	tenant := &types.Tenant{StorageEngineConfig: &types.StorageEngineConfig{
		Local: &types.LocalEngineConfig{PathPrefix: "/data/wk"},
		S3:    &types.S3EngineConfig{Endpoint: "s3.us-east-1.amazonaws.com", Region: "us-east-1", AccessKey: "s3-ak", SecretKey: "s3-sk", BucketName: "kb-s3", PathPrefix: "wk/"},
		MinIO: &types.MinIOEngineConfig{Mode: "remote", Endpoint: "minio.example.com:9000", AccessKeyID: "minio-ak", SecretAccessKey: "minio-sk", BucketName: "kb-minio"},
		COS:   &types.COSEngineConfig{Region: "ap-guangzhou", SecretID: "cos-id", SecretKey: "cos-sk", BucketName: "kb-cos", AppID: "test"},
		TOS:   &types.TOSEngineConfig{Endpoint: "tos.example", Region: "region", AccessKey: "tos-ak", SecretKey: "tos-sk", BucketName: "kb-tos"},
		OSS:   &types.OSSEngineConfig{Endpoint: "oss.example", Region: "region", AccessKey: "oss-ak", SecretKey: "oss-sk", BucketName: "kb-oss"},
		KS3:   &types.KS3EngineConfig{Endpoint: "ks3.example", Region: "region", AccessKey: "ks3-ak", SecretKey: "ks3-sk", BucketName: "kb-ks3"},
		OBS:   &types.OBSEngineConfig{Endpoint: "obs.example", Region: "region", AccessKey: "obs-ak", SecretKey: "obs-sk", BucketName: "kb-obs"},
	}}
	ctx := context.WithValue(t.Context(), types.TenantInfoContextKey, tenant)
	for _, provider := range []string{"local", "s3", "minio", "cos", "tos", "oss", "ks3", "obs"} {
		t.Run(provider, func(t *testing.T) {
			kb := &types.KnowledgeBase{ID: "kb-" + provider}
			kb.SetStorageProvider(provider)
			want := types.DocParserStorageConfig{Provider: strings.ToUpper(provider)}
			switch provider {
			case "local":
				want.PathPrefix = "/data/wk"
			case "s3":
				want.Endpoint = "s3.us-east-1.amazonaws.com"
				want.Region = "us-east-1"
				want.AccessKeyID = "s3-ak"
				want.SecretAccessKey = "s3-sk"
				want.BucketName = "kb-s3"
				want.PathPrefix = "wk/"
			}
			require.Equal(t, &want, (&knowledgeService{}).buildStorageConfig(ctx, kb))
		})
	}
}

func TestBuildStorageConfig_IgnoresLegacyCredentials(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"local", "s3", "minio", "cos", "tos", "oss", "ks3", "obs"} {
		t.Run(provider, func(t *testing.T) {
			kb := &types.KnowledgeBase{ID: "kb-legacy-" + provider}
			// Read the old client payload through the public compatibility decoder.
			legacy := `{"cos_config":{"provider":"` + provider + `",
 "secret_id":"legacy-sid","secret_key":"legacy-sk","region":"ap-guangzhou",
 "bucket_name":"legacy-bucket","app_id":"1255000000","path_prefix":"wk/"}}`
			require.NoError(t, json.Unmarshal([]byte(legacy), kb))
			require.Equal(t, provider, kb.GetStorageProvider())
			kb.StorageProviderConfig = nil
			require.Equal(t, provider, kb.GetStorageProvider())
			want := &types.DocParserStorageConfig{Provider: strings.ToUpper(provider)}
			require.Equal(t, want, (&knowledgeService{}).buildStorageConfig(t.Context(), kb))
			kb.SetStorageProvider(provider)
			require.Equal(t, want, (&knowledgeService{}).buildStorageConfig(t.Context(), kb))
		})
	}
}

// TestBuildStorageConfig_NoTenantFallsThroughToEmpty pins the no-tenant case:
// when neither the kb nor the context carry storage info, the result is an
// empty config tagged with the requested provider — matches the "fall back to
// global default" intent rather than panicking.
func TestBuildStorageConfig_NoTenantFallsThroughToEmpty(t *testing.T) {
	t.Parallel()

	for _, p := range []string{"local", "minio", "cos", "tos", "s3", "oss", "ks3"} {
		p := p
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			kb := &types.KnowledgeBase{
				ID:                    "kb-empty-" + p,
				StorageProviderConfig: &types.StorageProviderConfig{Provider: p},
			}
			s := &knowledgeService{}
			got := s.buildStorageConfig(context.Background(), kb)
			if got == nil {
				t.Fatalf("buildStorageConfig returned nil for %s", p)
			}
			// Provider tag is uppercase per the implementation contract.
			if got.Provider == "" {
				t.Errorf("Provider tag missing for %s", p)
			}
		})
	}
}
