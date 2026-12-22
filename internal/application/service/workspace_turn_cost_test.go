package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"
)

// Measure the service boundary only. No claim about an IM recipient, Docker,
// model cost or end-to-end timings follows from these isolated SQLite samples.
type turnCost struct {
	RestoreUS, SaveUS                      int64
	Reads, Writes                          int
	ReadBytes, WrittenBytes, RestoredBytes int64
}

type meteredWorkspaceFiles struct {
	interfaces.FileService
	workspaceDriver
	cost turnCost
}

type meteredWorkspaceReader struct {
	io.ReadCloser
	bytes *int64
}

func (r meteredWorkspaceReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	*r.bytes += int64(n)
	return n, err
}

func (s *meteredWorkspaceFiles) GetFile(ctx context.Context, key string) (io.ReadCloser, error) {
	f, err := s.FileService.GetFile(ctx, key)
	if err != nil {
		return nil, err
	}
	s.cost.Reads++
	return meteredWorkspaceReader{f, &s.cost.ReadBytes}, nil
}

type meteredWorkspaceObject struct {
	io.WriteCloser
	bytes *int64
}

func (w meteredWorkspaceObject) Sync() error { return w.WriteCloser.(interface{ Sync() error }).Sync() }

func (w meteredWorkspaceObject) Write(p []byte) (int, error) {
	n, err := w.WriteCloser.Write(p)
	*w.bytes += int64(n)
	return n, err
}

func (s *meteredWorkspaceFiles) CreateWorkspaceObject(ctx context.Context, tenant uint64, volume, key string) (io.WriteCloser, error) {
	w, err := s.workspaceDriver.CreateWorkspaceObject(ctx, tenant, volume, key)
	if err != nil {
		return nil, err
	}
	s.cost.Writes++
	return meteredWorkspaceObject{w, &s.cost.WrittenBytes}, nil
}

func turnCostDelta(id string, data []byte) WorkspaceDelta {
	return WorkspaceDelta{
		FileID: id, Path: "project/" + id, Kind: "document", Size: int64(len(data)), SHA256: workspaceDigest(data),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
	}
}

type costSeries struct {
	Mode                                             string
	Workers, Warmups, Samples, Replays               int
	RestoreP50US, RestoreP95US, SaveP50US, SaveP95US int64
	Measurements                                     []turnCost
}

func (r *costSeries) summarize() {
	r.Samples = len(r.Measurements)
	restore, save := make([]int64, r.Samples), make([]int64, r.Samples)
	for i, x := range r.Measurements {
		restore[i], save[i] = x.RestoreUS, x.SaveUS
	}
	slices.Sort(restore)
	slices.Sort(save)
	median, p95 := (r.Samples+1)/2-1, (r.Samples*95+99)/100-1
	r.RestoreP50US, r.RestoreP95US = restore[median], restore[p95]
	r.SaveP50US, r.SaveP95US = save[median], save[p95]
}

func runTurnCost(ctx context.Context, db *gorm.DB, admit WorkspaceAdmission, root, mode string, count int, initial []WorkspaceDelta, asset []byte) ([]turnCost, error) {
	inner := filesvc.NewResourceCatalogFileService(filesvc.NewLocalFileService(root, ""), NewResourceCatalog(repository.NewResourceRepository(db)))
	measured := &meteredWorkspaceFiles{FileService: inner, workspaceDriver: inner.(workspaceDriver)}
	open := func() (*WorkspaceManifestStore, WorkspaceScope, error) {
		return OpenWorkspaceProject(ctx, db, measured, "project", nil, admit)
	}
	store, scope, err := open()
	if err != nil {
		return nil, err
	}
	var total int64
	var all []string
	for _, file := range initial {
		total += file.Size
		all = append(all, file.FileID)
	}
	turn, err := store.BeginTurn(ctx, scope, workspaceRequest("", total), workingFence, nil)
	if err != nil {
		return nil, err
	}
	base, err := turn.Save(ctx, initial)
	if err != nil {
		return nil, err
	}
	used := total
	var samples []turnCost
	for i := 0; i < count; i++ {
		id := "008.bmp"
		data := slices.Clone(asset)
		data[len(data)-1] ^= byte(i + 1)
		if mode == "edit" {
			id = "data.csv"
			data = []byte(fmt.Sprintf("page,conversions\n8,%d\n", 5100+i))
		}
		changed := turnCostDelta(id, data)
		updates := []WorkspaceDelta{changed}
		load := []string{id}
		if mode == "full" || mode == "cold" || mode == "large-full" {
			load = all
			updates = slices.Clone(initial)
			for j := range updates {
				if updates[j].FileID == id {
					updates[j] = changed
				}
			}
		}
		req := workspaceRequest(base.RevisionID, changed.Size, load...)
		req.ScratchBytes = 256 << 20
		measured.cost = turnCost{}
		start := time.Now()
		if mode == "cold" {
			store, scope, err = open()
			if err != nil {
				return nil, err
			}
		}
		turn, err = store.BeginTurn(ctx, scope, req, workingFence, nil)
		if err != nil {
			return nil, err
		}
		var staged []string
		err = turn.Restore(ctx, func(file WorkspaceFile) (io.WriteCloser, error) {
			measured.cost.RestoredBytes += file.Size
			dst := filepath.Join(root, "scratch-"+file.FileID)
			staged = append(staged, dst)
			return os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		})
		if err != nil {
			return nil, err
		}
		measured.cost.RestoreUS = time.Since(start).Microseconds()
		if measured.cost.Reads != len(load) || len(staged) != len(load) || measured.cost.ReadBytes != measured.cost.RestoredBytes {
			return nil, fmt.Errorf("unexpected restore I/O in %s: %+v", mode, measured.cost)
		}
		start = time.Now()
		next, err := turn.Save(ctx, updates)
		if err != nil {
			return nil, err
		}
		measured.cost.SaveUS = time.Since(start).Microseconds()
		if measured.cost.Writes != 1 || measured.cost.WrittenBytes != changed.Size || next.Sequence != base.Sequence+1 ||
			len(next.Files) != len(initial) || measured.cost.ReadBytes-measured.cost.RestoredBytes > changed.Size {
			return nil, fmt.Errorf("non-incremental write in %s: %+v", mode, measured.cost)
		}
		for j, old := range base.Files {
			file := next.Files[j]
			if file.FileID != old.FileID || (file.FileID == id && file.SHA256 != changed.SHA256) ||
				(file.FileID != id && (file.Resource != old.Resource || file.VersionID != old.VersionID)) {
				return nil, fmt.Errorf("unexpected revision for %s", file.FileID)
			}
		}
		used += changed.Size
		if i == count-1 {
			replay, err := turn.Save(ctx, updates)
			if err != nil {
				return nil, err
			}
			bytesUsed, err := store.Usage(ctx, scope)
			if err != nil {
				return nil, err
			}
			var charged workspaceUsage
			if err := db.Where("tenant_id=? AND bucket=?", scope.TenantID, workspaceBuckets(scope)[2]).Take(&charged).Error; err != nil {
				return nil, err
			}
			if charged.UsedBytes != used {
				return nil, fmt.Errorf("session usage %d, expected %d", charged.UsedBytes, used)
			}
			if replay.RevisionID != next.RevisionID || measured.cost.Writes != 1 || bytesUsed != used {
				return nil, fmt.Errorf("replayed write diverged, bytes=%d want=%d", bytesUsed, used)
			}
		}
		samples = append(samples, measured.cost)
		for _, name := range staged {
			if err := os.Remove(name); err != nil {
				return nil, err
			}
		}
		base = next
	}
	return samples, nil
}

func TestWorkspaceTurnIncrementalCost(t *testing.T) {
	corpus := os.Getenv("OCTO_TEST_WORKSPACE_CORPUS")
	report := os.Getenv("OCTO_TEST_WORKSPACE_REPORT")
	var output struct {
		Topology     string       `json:"topology"`
		SampleSHA256 string       `json:"sample_sha256"`
		DeckSHA256   string       `json:"deck_sha256"`
		Results      []costSeries `json:"results"`
	}
	output.Topology = "service/web SQLite WAL, local objects, serialized database, independent sessions"
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(corpus, name))
		require.NoError(t, err)
		return data
	}
	iterations, warmups := 2, 0
	chart, other, csv := []byte("asset1"), []byte("asset2"), []byte("page,conversions\n8,3108\n")
	frozen := map[string]string{}
	if corpus != "" {
		raw := read("manifest.json")
		output.SampleSHA256 = workspaceDigest(raw)
		require.Equal(t, "4c7f754468cf77104850d1d410deca28eefb0dfd8fc9b0ea2daed577f0a4415d", output.SampleSHA256)
		var records []struct{ Path, SHA256 string }
		require.NoError(t, json.Unmarshal(raw, &records))
		for _, record := range records {
			frozen[record.Path] = record.SHA256
		}
		chart, other, csv = read("assets/008.bmp"), read("assets/009.bmp"), read("open/data.csv")
		require.Equal(t, frozen["assets/008.bmp"], workspaceDigest(chart))
		require.Equal(t, frozen["assets/009.bmp"], workspaceDigest(other))
		require.Equal(t, frozen["open/data.csv"], workspaceDigest(csv))
		iterations, warmups = 30, 3
	}
	var slides strings.Builder
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&slides, "<section>AutoLab %d</section>", i)
	}
	initial := []WorkspaceDelta{turnCostDelta("deck.html", []byte(slides.String())), turnCostDelta("008.bmp", chart), turnCostDelta("009.bmp", other), turnCostDelta("data.csv", csv)}
	output.DeckSHA256 = initial[0].SHA256
	for _, mode := range []string{"cold", "edit", "asset", "full", "large", "large-full"} {
		input := slices.Clone(initial)
		levels := []int{1, 4}
		n, warm := iterations, warmups
		if mode == "large" || mode == "large-full" {
			if corpus == "" {
				continue
			}
			levels = []int{1}
			n, warm = 1, 0
			name := filepath.Join(corpus, "open", "auto.pptx")
			open := func() (io.ReadCloser, error) { return os.Open(name) }
			f, err := open()
			require.NoError(t, err)
			h := sha256.New()
			size, err := io.Copy(h, f)
			require.NoError(t, f.Close())
			require.NoError(t, err)
			require.EqualValues(t, 120<<20, size)
			require.Equal(t, frozen["open/auto.pptx"], fmt.Sprintf("%x", h.Sum(nil)))
			input = append(input, WorkspaceDelta{FileID: "auto.pptx", Path: "project/auto.pptx", Kind: "document", SHA256: fmt.Sprintf("%x", h.Sum(nil)), Size: size, Open: open})
		}
		for _, workers := range levels {
			db, ctx, _, admit := workspaceAccessFixture(t)
			pool, err := db.DB()
			require.NoError(t, err)
			pool.SetMaxOpenConns(1)
			require.NoError(t, db.Exec(`UPDATE workspace_policies SET settings=json_set(settings,'$.defaults.file_bytes',134217728,'$.defaults.versions',100) WHERE tenant_id=7`).Error)
			allowance := func(c context.Context, tx *gorm.DB, sc WorkspaceScope, action string, m *WorkspaceManifest) (WorkspacePolicyInput, error) {
				policy, err := admit(c, tx, sc, action, m)
				policy.StorageRemaining = 1 << 30
				return policy, err
			}
			var g errgroup.Group
			rows := make([][]turnCost, workers)
			start := make(chan struct{})
			for j := 0; j < workers; j++ {
				id := fmt.Sprintf("cost-%d", j)
				require.NoError(t, db.Model(&types.Session{}).Create(map[string]any{
					"id": id, "tenant_id": 7, "user_id": "operator", "created_at": time.Now().UTC(), "owner_auth_source": types.AuthSourceWeb,
					"sandbox_config_id": "cfg", "agent_config": `{"agent_id":"agent","agent_enabled":true}`,
				}).Error)
				call := types.WithSessionID(ctx, id)
				dir := t.TempDir()
				g.Go(func() error {
					<-start
					samples, err := runTurnCost(call, db, allowance, dir, mode, n+warm, input, chart)
					if err != nil {
						return fmt.Errorf("%s/%d worker %d: %w", mode, workers, j, err)
					}
					rows[j] = samples[warm:]
					return nil
				})
			}
			close(start)
			require.NoError(t, g.Wait())
			series := costSeries{Mode: mode, Workers: workers, Warmups: warm, Replays: workers}
			for _, r := range rows {
				series.Measurements = append(series.Measurements, r...)
			}
			series.summarize()
			t.Logf("W13 service-only %s/%d n=%d restore p50/p95=%d/%d us save=%d/%d us sample=%+v", mode, workers, series.Samples, series.RestoreP50US, series.RestoreP95US, series.SaveP50US, series.SaveP95US, series.Measurements[0])
			output.Results = append(output.Results, series)
		}
	}
	if report != "" {
		require.NotEmpty(t, corpus)
		data, err := json.MarshalIndent(output, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(report), 0o700))
		require.NoError(t, os.WriteFile(report, data, 0o600))
	}
}
