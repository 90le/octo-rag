//go:build docker_integration

package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestDockerOfficePDFPagesIntegration(t *testing.T) {
	isolateDockerEnabled(t)
	t.Setenv(DockerBackendEnabledEnv, "true")
	_ = integrationEnv(t, IMTrustedImageEnv)
	cfg := dockerIntegrationConfig(t)
	config := &types.TenantSandboxConfig{
		ManagedProfile: "office", SandboxType: "docker",
		Docker: &types.DockerSandboxConfig{Image: cfg.DockerImage, Host: cfg.DockerHost, NetworkMode: "none"},
	}
	checker := &officeFailAfterCreate{allow: true}
	resolver, err := NewTenantSandboxResolver(TenantSandboxResolverDeps{
		GlobalConfig: cfg, DefaultManager: NewDisabledManager(), Store: NewMemorySessionSandboxBindingStore(),
		Checker: officeProbeSession{}, Loader: &stubTenantConfigLoader{result: ResolvedTenantSandboxConfig{Found: true, Config: config}},
		IMDiskVerifier: checker,
	})
	require.NoError(t, err)
	backend := resolver.(*tenantSandboxResolver)
	observer := newDockerIntegrationManager(t, cfg)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	check := func(context.Context) error { return nil }
	file, err := os.Open(integrationEnv(t, "OCTO_TEST_PDF_INPUT"))
	require.NoError(t, err)
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	require.NoError(t, err)
	require.Greater(t, size, int64(100<<20))
	_, err = file.Seek(0, io.SeekStart)
	require.NoError(t, err)
	ref := types.KnowledgeOriginalRef{TenantID: dockerIntegrationTenantID, Size: size, SHA256: fmt.Sprintf("%x", hash.Sum(nil))}
	numbers := make([]int, 16)
	for i := range numbers {
		numbers[i] = 15 + i
	}
	_, err = backend.RenderIMOfficePDF(ctx, dockerIntegrationTenantID, "office", func(context.Context) error { return types.ErrIMSandboxDenied }, file, ref, numbers)
	require.Error(t, err)
	require.Empty(t, checker.id)
	job := &officePDFJob{input: io.LimitReader(file, size), source: ref, numbers: numbers, check: func() error { return nil }}
	_, err = backend.runOffice(ctx, dockerIntegrationTenantID, "office", check, job)
	require.NoError(t, err)
	require.NotEmpty(t, checker.id)
	requireOfficeDeleted(t, ctx, observer, checker.id)
	t.Logf("U03 admitted bytes=%d temporary input disk bytes=%d isolated Python peak RSS KiB=%d", size, job.result.InputDiskBytes, job.result.PeakRSSKiB)
	require.GreaterOrEqual(t, job.result.InputDiskBytes, size)
	require.Less(t, job.result.InputDiskBytes, size+4096)
	require.Positive(t, job.result.PeakRSSKiB)
	require.Less(t, job.result.PeakRSSKiB, IMMaxMemoryBytes/1024)
	require.Len(t, job.result.Pages, len(numbers))
	rendered := map[string]bool{}
	for i, row := range job.result.Pages {
		require.Equal(t, numbers[i], row.Number)
		require.Contains(t, row.Text, fmt.Sprintf("Page %d: AutoLab conversions = %d", row.Number, 3100+row.Number))
		require.Empty(t, row.Problem)
		require.Len(t, row.RenderedSHA256, 64)
		rendered[row.RenderedSHA256] = true
	}
	require.Len(t, rendered, len(numbers))
	_, err = file.Seek(0, io.SeekStart)
	require.NoError(t, err)
	rows, err := backend.RenderIMOfficePDF(ctx, dockerIntegrationTenantID, "office", check, file, ref, []int{201})
	require.NoError(t, err)
	require.Equal(t, "missing", rows[0].Problem)
	requireOfficeDeleted(t, ctx, observer, checker.id)
	encrypted, err := os.ReadFile(integrationEnv(t, "OCTO_TEST_PDF_ENCRYPTED"))
	require.NoError(t, err)
	for problem, data := range map[string][]byte{"encrypted": encrypted, "damaged": []byte("invalid pdf")} {
		ref.Size = int64(len(data))
		ref.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
		rows, err = backend.RenderIMOfficePDF(ctx, dockerIntegrationTenantID, "office", check, bytes.NewReader(data), ref, []int{1})
		require.NoError(t, err)
		require.Equal(t, problem, rows[0].Problem)
		require.Empty(t, rows[0].Text)
		requireOfficeDeleted(t, ctx, observer, checker.id)
	}
}
