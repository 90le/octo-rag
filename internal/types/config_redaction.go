package types

import (
	"errors"
	"strings"
)

// WebSearchConfigForResponse returns a copy safe for HTTP responses.
// When maskSecrets is true, api_key is omitted and a configured proxy_url
// is replaced with RedactedSecretPlaceholder.
func WebSearchConfigForResponse(cfg *WebSearchConfig, maskSecrets bool) *WebSearchConfig {
	if cfg == nil {
		return nil
	}
	out := *EffectiveWebSearchConfig(cfg)
	if !maskSecrets {
		return &out
	}
	out.APIKey = ""
	if strings.TrimSpace(out.ProxyURL) != "" {
		out.ProxyURL = RedactedSecretPlaceholder
	}
	return &out
}

// ParserEngineConfigForResponse returns a copy with secret fields redacted
// when maskSecrets is true.
func ParserEngineConfigForResponse(cfg *ParserEngineConfig, maskSecrets bool) *ParserEngineConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if !maskSecrets {
		return &out
	}
	if out.MinerUAPIKey != "" {
		out.MinerUAPIKey = RedactedSecretPlaceholder
	}
	if out.MinerUServerAPIKey != "" {
		out.MinerUServerAPIKey = RedactedSecretPlaceholder
	}
	if out.PaddleOCRVLCloudToken != "" {
		out.PaddleOCRVLCloudToken = RedactedSecretPlaceholder
	}
	return &out
}

// StorageEngineConfigForResponse returns a copy with provider secret fields
// redacted when maskSecrets is true.
func StorageEngineConfigForResponse(cfg *StorageEngineConfig, maskSecrets bool) *StorageEngineConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if !maskSecrets {
		return &out
	}
	if out.MinIO != nil {
		minio := *out.MinIO
		if minio.AccessKeyID != "" {
			minio.AccessKeyID = RedactedSecretPlaceholder
		}
		if minio.SecretAccessKey != "" {
			minio.SecretAccessKey = RedactedSecretPlaceholder
		}
		out.MinIO = &minio
	}
	if out.COS != nil {
		cos := *out.COS
		if cos.SecretID != "" {
			cos.SecretID = RedactedSecretPlaceholder
		}
		if cos.SecretKey != "" {
			cos.SecretKey = RedactedSecretPlaceholder
		}
		out.COS = &cos
	}
	if out.TOS != nil {
		tos := *out.TOS
		if tos.AccessKey != "" {
			tos.AccessKey = RedactedSecretPlaceholder
		}
		if tos.SecretKey != "" {
			tos.SecretKey = RedactedSecretPlaceholder
		}
		out.TOS = &tos
	}
	if out.S3 != nil {
		s3 := *out.S3
		if s3.AccessKey != "" {
			s3.AccessKey = RedactedSecretPlaceholder
		}
		if s3.SecretKey != "" {
			s3.SecretKey = RedactedSecretPlaceholder
		}
		out.S3 = &s3
	}
	if out.OSS != nil {
		oss := *out.OSS
		if oss.AccessKey != "" {
			oss.AccessKey = RedactedSecretPlaceholder
		}
		if oss.SecretKey != "" {
			oss.SecretKey = RedactedSecretPlaceholder
		}
		out.OSS = &oss
	}
	if out.KS3 != nil {
		ks3 := *out.KS3
		if ks3.AccessKey != "" {
			ks3.AccessKey = RedactedSecretPlaceholder
		}
		if ks3.SecretKey != "" {
			ks3.SecretKey = RedactedSecretPlaceholder
		}
		out.KS3 = &ks3
	}
	if out.OBS != nil {
		obs := *out.OBS
		if obs.AccessKey != "" {
			obs.AccessKey = RedactedSecretPlaceholder
		}
		if obs.SecretKey != "" {
			obs.SecretKey = RedactedSecretPlaceholder
		}
		out.OBS = &obs
	}
	return &out
}

// CredentialsConfigForResponse returns a copy with app_secret redacted when
// maskSecrets is true.
func CredentialsConfigForResponse(cfg *CredentialsConfig, maskSecrets bool) *CredentialsConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if !maskSecrets {
		return &out
	}
	if out.WeKnoraCloud != nil {
		cloud := *out.WeKnoraCloud
		if cloud.AppSecret != "" {
			cloud.AppSecret = RedactedSecretPlaceholder
		}
		out.WeKnoraCloud = &cloud
	}
	return &out
}

// MergeWebSearchConfigForUpdate applies preserve semantics to secret fields on
// tenant KV PUT.
func MergeWebSearchConfigForUpdate(incoming, existing *WebSearchConfig) *WebSearchConfig {
	out := *EffectiveWebSearchConfig(incoming)
	var prev WebSearchConfig
	if existing != nil {
		prev = *EffectiveWebSearchConfig(existing)
	}
	out.APIKey = PreserveIfRedacted(out.APIKey, prev.APIKey)
	out.ProxyURL = PreserveIfRedacted(out.ProxyURL, prev.ProxyURL)
	return &out
}

// MergeParserEngineConfigForUpdate applies preserve semantics to secret fields
// on tenant KV PUT.
func MergeParserEngineConfigForUpdate(incoming, existing *ParserEngineConfig) *ParserEngineConfig {
	if incoming == nil {
		return nil
	}
	out := *incoming
	var prev ParserEngineConfig
	if existing != nil {
		prev = *existing
	}
	out.MinerUAPIKey = PreserveIfRedacted(out.MinerUAPIKey, prev.MinerUAPIKey)
	out.MinerUServerAPIKey = PreserveIfRedacted(out.MinerUServerAPIKey, prev.MinerUServerAPIKey)
	out.PaddleOCRVLCloudToken = PreserveIfRedacted(out.PaddleOCRVLCloudToken, prev.PaddleOCRVLCloudToken)
	// Chat attachment parser rules are configured per agent; preserve any legacy
	// tenant-level rules when the settings UI omits this field on engine updates.
	if incoming.ChatParserEngineRules == nil && existing != nil {
		out.ChatParserEngineRules = existing.ChatParserEngineRules
	}
	return &out
}

// MergeStorageEngineConfigForUpdate applies preserve semantics to provider
// secret fields on tenant KV PUT.
func MergeStorageEngineConfigForUpdate(incoming, existing *StorageEngineConfig) *StorageEngineConfig {
	if incoming == nil {
		return nil
	}
	out := *incoming
	if out.MinIO != nil {
		minio := *out.MinIO
		var prev MinIOEngineConfig
		if existing != nil && existing.MinIO != nil {
			prev = *existing.MinIO
		}
		minio.AccessKeyID = PreserveIfRedacted(minio.AccessKeyID, prev.AccessKeyID)
		minio.SecretAccessKey = PreserveIfRedacted(minio.SecretAccessKey, prev.SecretAccessKey)
		out.MinIO = &minio
	}
	if out.COS != nil {
		cos := *out.COS
		var prev COSEngineConfig
		if existing != nil && existing.COS != nil {
			prev = *existing.COS
		}
		cos.SecretID = PreserveIfRedacted(cos.SecretID, prev.SecretID)
		cos.SecretKey = PreserveIfRedacted(cos.SecretKey, prev.SecretKey)
		out.COS = &cos
	}
	if out.TOS != nil {
		tos := *out.TOS
		var prev TOSEngineConfig
		if existing != nil && existing.TOS != nil {
			prev = *existing.TOS
		}
		tos.AccessKey = PreserveIfRedacted(tos.AccessKey, prev.AccessKey)
		tos.SecretKey = PreserveIfRedacted(tos.SecretKey, prev.SecretKey)
		out.TOS = &tos
	}
	if out.S3 != nil {
		s3 := *out.S3
		var prev S3EngineConfig
		if existing != nil && existing.S3 != nil {
			prev = *existing.S3
		}
		// Empty S3 credentials intentionally switch authentication to the AWS
		// default credential chain. Only the response placeholder means "keep
		// the stored value"; treating empty as preserve makes it impossible to
		// migrate an existing static AK/SK configuration to IAM roles.
		if s3.AccessKey == RedactedSecretPlaceholder {
			s3.AccessKey = prev.AccessKey
		}
		if s3.SecretKey == RedactedSecretPlaceholder {
			s3.SecretKey = prev.SecretKey
		}
		out.S3 = &s3
	}
	if out.OSS != nil {
		oss := *out.OSS
		var prev OSSEngineConfig
		if existing != nil && existing.OSS != nil {
			prev = *existing.OSS
		}
		oss.AccessKey = PreserveIfRedacted(oss.AccessKey, prev.AccessKey)
		oss.SecretKey = PreserveIfRedacted(oss.SecretKey, prev.SecretKey)
		out.OSS = &oss
	}
	if out.KS3 != nil {
		ks3 := *out.KS3
		var prev KS3EngineConfig
		if existing != nil && existing.KS3 != nil {
			prev = *existing.KS3
		}
		ks3.AccessKey = PreserveIfRedacted(ks3.AccessKey, prev.AccessKey)
		ks3.SecretKey = PreserveIfRedacted(ks3.SecretKey, prev.SecretKey)
		out.KS3 = &ks3
	}
	if out.OBS != nil {
		obs := *out.OBS
		var prev OBSEngineConfig
		if existing != nil && existing.OBS != nil {
			prev = *existing.OBS
		}
		obs.AccessKey = PreserveIfRedacted(obs.AccessKey, prev.AccessKey)
		obs.SecretKey = PreserveIfRedacted(obs.SecretKey, prev.SecretKey)
		out.OBS = &obs
	}
	return &out
}

// SandboxConfigForResponse returns a copy of cfg safe to serialize into an API
// response. When maskSecrets is true every secret-bearing field is replaced
// with RedactedSecretPlaceholder. Unset secrets stay empty so the UI can tell
// "configured" apart from "not configured".
func SandboxConfigForResponse(cfg *TenantSandboxConfig, maskSecrets bool) *TenantSandboxConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if !maskSecrets {
		return &out
	}
	// EnvVars values are encrypted at rest and may hold credentials, so they
	// are masked as a class rather than by name.
	if len(out.EnvVars) > 0 {
		envVars := make(map[string]string, len(out.EnvVars))
		for name, value := range out.EnvVars {
			if value != "" {
				value = RedactedSecretPlaceholder
			}
			envVars[name] = value
		}
		out.EnvVars = envVars
	}
	return &out
}

type sandboxDestinations struct {
	backend               string
	dockerHost, dockerTLS string
	private               bool
}

func destinationsOf(c *TenantSandboxConfig) sandboxDestinations {
	d := sandboxDestinations{backend: c.SandboxType, private: c.AllowPrivateEndpoints}
	if v := c.Docker; v != nil {
		d.dockerHost, d.dockerTLS = v.Host, v.TLSCertPath
	}
	return d
}

// MergeSandboxConfigForUpdate resolves redacted placeholders in incoming
// against the currently stored config, so a client that never received the
// real secret can submit the rest of the form without wiping it. Pointers
// the editor does not own (SkillImage, VolumeMount) are kept from existing.
func MergeSandboxConfigForUpdate(incoming, existing *TenantSandboxConfig) (*TenantSandboxConfig, error) {
	if incoming == nil {
		return nil, nil
	}
	out := *incoming
	changed := existing != nil && destinationsOf(incoming) != destinationsOf(existing)
	var mergeErr error
	resolve := func(value, prev string) string {
		if !IsRedactedOrEmpty(value) {
			return value
		}
		if (changed && prev != "") || (value == RedactedSecretPlaceholder && prev == "") {
			mergeErr = errors.New(
				"re-enter sandbox secrets after changing their destination or when no matching secret exists",
			)
			return ""
		}
		return prev
	}

	// Only keys present in incoming survive: deleting a row in the UI must
	// actually remove the variable rather than silently restore it.
	if len(out.EnvVars) > 0 {
		envVars := make(map[string]string, len(out.EnvVars))
		for name, value := range out.EnvVars {
			prev := ""
			if existing != nil {
				prev = existing.EnvVars[name]
			}
			envVars[name] = resolve(value, prev)
		}
		out.EnvVars = envVars
	}

	if out.Network != nil {
		out.Network = out.Network.Clone()
		out.Network.AllowPublicInbound = false
	}
	if mergeErr != nil {
		return nil, mergeErr
	}

	// SkillImage and VolumeMount are owned by the install / volume paths, not
	// by the sandbox settings form. The editor rebuilds the payload without
	// either field, so copying incoming as-is would wipe a live snapshot on
	// every runtime save and leave sessions booting the base template while the
	// skill rows still claim ready. Reading them from the stored row instead —
	// and clearing when there is no stored row — also means a crafted PUT can
	// neither plant nor wipe a pointer.
	out.SkillImage = nil
	out.VolumeMount = nil
	if existing != nil {
		if existing.SkillImage != nil {
			image := *existing.SkillImage
			out.SkillImage = &image
		}
		if existing.VolumeMount != nil {
			mount := *existing.VolumeMount
			out.VolumeMount = &mount
		}
		// The runtime form omits skill_rollout. An empty incoming value must
		// not reset a saved "new_session" choice; the skills panel sends the
		// explicit next_turn token when the admin switches back.
		if strings.TrimSpace(out.SkillRollout) == "" {
			out.SkillRollout = existing.SkillRollout
		}
		// The runtime form may omit the allocation policy. Only an explicit
		// "session" switches a user config back.
		if strings.TrimSpace(out.AllocationMode) == "" {
			out.AllocationMode = existing.AllocationMode
		}
		// 0 is indistinguishable from an omitted field here, so it keeps the
		// stored value. Returning to the default means sending 7 explicitly.
		if out.UserSandboxEmptyRetentionDays == 0 {
			out.UserSandboxEmptyRetentionDays = existing.UserSandboxEmptyRetentionDays
		}
	}

	return &out, nil
}
