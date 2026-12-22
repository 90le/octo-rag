package sandbox

import (
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

//go:embed office_pdf.py
var officePDFScript string

type officePDFJob struct {
	input   io.Reader
	source  types.KnowledgeOriginalRef
	numbers []int
	result  struct {
		Pages          []types.PDFPage `json:"pages"`
		InputDiskBytes int64           `json:"input_disk_bytes"`
		PeakRSSKiB     int64           `json:"peak_rss_kib"`
	}
	check func() error
}

func (r *tenantSandboxResolver) RenderIMOfficePDF(ctx context.Context, tenant uint64, config string, validate func(context.Context) error, input io.Reader, source types.KnowledgeOriginalRef, numbers []int) ([]types.PDFPage, error) {
	if validate == nil || input == nil || source.TenantID != tenant || source.Size <= 0 || source.Size > 240<<20 || len(source.SHA256) != 64 || len(numbers) < 1 || len(numbers) > 16 {
		return nil, types.ErrIMSandboxDenied
	}
	for i, n := range numbers {
		if n < 1 || n > 100000 || (i > 0 && n <= numbers[i-1]) {
			return nil, types.ErrIMSandboxDenied
		}
	}
	// Recheck the admitted parent context, never the synthetic private binding.
	check := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return validate(ctx)
	}
	job := &officePDFJob{input: io.LimitReader(input, source.Size), source: source, numbers: numbers, check: check}
	_, err := r.runOffice(ctx, tenant, config, func(context.Context) error { return check() }, job)
	if err != nil {
		return nil, err
	}
	if check() != nil {
		return nil, types.ErrIMSandboxDenied
	}
	return job.result.Pages, nil
}

func (j *officePDFJob) run(ctx context.Context, m *SessionBoundManager, sid, id, image string) error {
	if j.check() != nil || getIMTrustedImage() != image {
		return types.ErrIMSandboxDenied
	}
	nums, _ := json.Marshal(j.numbers)
	out, err := m.execIMRequest(ctx, sid, id, RemoteExecRequest{
		Command: "/usr/local/bin/python3", Args: []string{"-I", "-B", "-c", officePDFScript, strconv.FormatInt(j.source.Size, 10), j.source.SHA256, string(nums)},
		WorkDir: SessionWorkspaceRoot, Timeout: IMMaxCommandTime, officeInput: j.input,
	})
	if err != nil {
		return err
	}
	if out == nil || !out.IsSuccess() || getIMTrustedImage() != image || j.check() != nil {
		return types.ErrIMSandboxDenied
	}
	if json.Unmarshal([]byte(out.Stdout), &j.result) != nil || len(j.result.Pages) != len(j.numbers) {
		return errOfficeProbe
	}
	for i, page := range j.result.Pages {
		if page.Number != j.numbers[i] || len(page.Text) > 4096 {
			return errOfficeProbe
		}
		switch page.Problem {
		case "":
			if page.Method != "render" || len(page.RenderedSHA256) != 64 || strings.TrimSpace(page.Text) == "" {
				return errOfficeProbe
			}
		case "missing", "encrypted", "damaged", "no_text", "oversized":
			if page.Text != "" {
				return errOfficeProbe
			}
		default:
			return errOfficeProbe
		}
	}
	return nil
}
