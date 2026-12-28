package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowSink widens the read-modify-write window so an unserialized append
// reliably loses content instead of only doing so under unlucky timing.
type slowSink struct {
	mu    sync.Mutex
	files map[string][]byte
}

func (s *slowSink) StatSessionFile(_ context.Context, _, filePath string) (*sandbox.RemoteStatEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.files[filePath]
	if !ok {
		return nil, fmt.Errorf("no such file: %s", filePath)
	}
	return &sandbox.RemoteStatEntry{Path: filePath, Type: sandbox.RemoteEntryFile, Size: int64(len(data))}, nil
}

func (s *slowSink) ReadSessionFile(_ context.Context, _, filePath string) ([]byte, error) {
	s.mu.Lock()
	data, ok := s.files[filePath]
	out := append([]byte(nil), data...)
	s.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("no such file: %s", filePath)
	}
	// The real backend round-trips over the network here.
	time.Sleep(time.Millisecond)
	return out, nil
}

func (s *slowSink) WriteSessionWorkspaceFile(_ context.Context, _, filePath string, content []byte) error {
	time.Sleep(time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil {
		s.files = map[string][]byte{}
	}
	s.files[filePath] = append([]byte(nil), content...)
	return nil
}

// The engine runs a response's tool calls in parallel, and append is
// read-modify-write against a backend with no atomic append. Without
// serialization the second write overwrites the first from a stale base, and
// the symptom is the model's own output silently going missing.
func TestConcurrentAppendsToSameFileDoNotLoseContent(t *testing.T) {
	const path = "/workspace/output/deck.html"
	sink := &slowSink{}
	tool := NewWriteSandboxFileTool(sink, 0)

	first, err := tool.Execute(sandboxFileTestContext(), mustWriteSandboxArgs(path, "start"))
	require.NoError(t, err)
	require.True(t, first.Success, first.Error)

	const appenders = 8
	var wg sync.WaitGroup
	for i := 0; i < appenders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			result, err := tool.Execute(sandboxFileTestContext(), json.RawMessage(
				fmt.Sprintf(`{"path":%q,"content":"|%d","mode":"append"}`, path, i),
			))
			assert.NoError(t, err)
			assert.True(t, result.Success, result.Error)
		}(i)
	}
	wg.Wait()

	final := string(sink.files[path])
	assert.True(t, strings.HasPrefix(final, "start"))
	for i := 0; i < appenders; i++ {
		assert.Contains(t, final, fmt.Sprintf("|%d", i),
			"append %d was overwritten by a concurrent write", i)
	}
}

// Different paths must still run concurrently: serializing every mutation
// would remove the point of executing tool calls in parallel.
func TestMutationsToDifferentFilesDoNotBlockEachOther(t *testing.T) {
	release := lockSandboxFile("session-1", "/workspace/a.txt")
	defer release()

	done := make(chan struct{})
	go func() {
		lockSandboxFile("session-1", "/workspace/b.txt")()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a held lock on one path blocked an unrelated path")
	}
}

// The lock table must not grow one entry per file ever touched.
func TestFileMutationQueueReleasesEntries(t *testing.T) {
	queue := &fileMutationQueue{locks: map[string]*fileMutationLock{}}
	for i := 0; i < 100; i++ {
		queue.lockFile(fmt.Sprintf("/workspace/%d.txt", i))()
	}
	assert.Empty(t, queue.locks)
}

type sharedSink struct{ slowSink }

func (s *sharedSink) ListSessionFiles(context.Context, string, string) ([]sandbox.RemoteDirEntry, error) {
	return nil, nil
}

func (s *sharedSink) ReadSessionFile(ctx context.Context, id, p string) ([]byte, error) {
	if id != "parent" {
		return nil, fmt.Errorf("read hit %s", id)
	}
	return s.slowSink.ReadSessionFile(ctx, id, p)
}

func (s *sharedSink) WriteSessionWorkspaceFile(ctx context.Context, id, p string, data []byte) error {
	if id != "parent" {
		return fmt.Errorf("write hit %s", id)
	}
	return s.slowSink.WriteSessionWorkspaceFile(ctx, id, p, data)
}

func (s *sharedSink) WriteSessionWorkspaceFileIfMatch(_ context.Context, id, p string, data []byte, previous string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "parent" || (previous != "" && sandboxSHA256(s.files[p]) != previous) {
		return sandbox.ErrSandboxFileConflict
	}
	if s.files == nil {
		s.files = map[string][]byte{}
	}
	s.files[p] = append([]byte(nil), data...)
	return nil
}

func (s *sharedSink) ReadWorkingProjectFile(ctx context.Context, id, p string, _ int64) ([]byte, error) {
	return s.ReadSessionFile(ctx, id, p)
}

func (s *sharedSink) WriteWorkingProjectFile(ctx context.Context, id, p string, data []byte, previous string) error {
	if previous != "" && previous != fmt.Sprintf("%x", sha256.Sum256(s.files[p])) {
		return fmt.Errorf("project digest mismatch")
	}
	return s.WriteSessionWorkspaceFile(ctx, id, p, data)
}

func TestSharedWorkspaceThreeSiblingMutations(t *testing.T) {
	const file = "/workspace/shared.md"
	for _, platform := range []string{"IM", "Web"} {
		t.Run(platform, func(t *testing.T) {
			parent := types.WithSessionID(context.Background(), "parent")
			if platform == "IM" {
				parent = types.WithIMKnowledgeScope(parent, nil)
				parent = types.WithIMSandboxGrant(parent, types.IMSandboxGrant{SessionID: "parent", ConfigID: "cfg", TenantID: 1, AllowShell: true, Revalidate: func(context.Context) error { return nil }})
			}
			sink := &sharedSink{}
			start := make(chan struct{})
			var wg sync.WaitGroup
			initial, err := NewWriteSandboxFileTool(sink, 0).Execute(parent, mustWriteSandboxArgs(file, "base"))
			require.NoError(t, err)
			require.True(t, initial.Success, initial.Error)
			for i := range 3 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					id := fmt.Sprintf("child-%d", i)
					meta := &ToolExecContext{SessionID: id}
					ctx := WithToolExecContext(types.WithSessionID(parent, id), meta)
					ctx = types.WithSharedSandboxSessionID(ctx, "parent")
					<-start
					var tool types.Tool = NewWriteSandboxFileTool(sink, 0)
					args := fmt.Sprintf(`{"path":"shared.md","mode":"append","content":"|%d","session_id":"other"}`, i)
					if i == 0 {
						tool = NewEditSandboxFileTool(sink)
						args = `{"path":"/workspace/shared.md","edits":[{"old_string":"base","new_string":"edited"}]}`
					}
					res, err := tool.Execute(ctx, json.RawMessage(args))
					assert.NoError(t, err)
					assert.True(t, res.Success, res.Error)
					assert.Equal(t, id, resolveSessionID(ctx))
					assert.Equal(t, "parent", res.Data["session_id"])
				}()
			}
			close(start)
			wg.Wait()
			assert.Contains(t, []string{"edited|1|2", "edited|2|1"}, string(sink.files[file]))
		})
	}
}

func TestSharedWorkspaceDigestPreconditions(t *testing.T) {
	for _, file := range []string{"/workspace/shared.md", "/workspace/project/shared.md"} {
		t.Run(file, func(t *testing.T) {
			ctx := types.WithSharedSandboxSessionID(types.WithSessionID(context.Background(), "child"), "parent")
			ctx = types.WithIMKnowledgeScope(ctx, nil)
			ctx = types.WithIMWorkspaceIdentity(ctx, types.IMWorkspaceIdentity{SessionID: "parent", TenantID: 1, Project: true})
			ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{SessionID: "parent", ConfigID: "cfg", TenantID: 1, AllowShell: true, AllowProject: true, Revalidate: func(context.Context) error { return nil }})
			sink := &sharedSink{}
			digest := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
			check := func(tool types.Tool, args string, want string, conflict bool) {
				t.Helper()
				r, err := tool.Execute(ctx, json.RawMessage(args))
				require.NoError(t, err)
				require.Equal(t, !conflict, r.Success, r.Error)
				require.Equal(t, digest(want), r.Data["sha256"])
				require.Equal(t, want, string(sink.files[file]))
				if conflict {
					require.Contains(t, r.Error, "current sha256="+digest(want)+", re-read")
				} else {
					require.Contains(t, r.Output, "sha256="+digest(want))
				}
			}
			w, e, r := NewWriteSandboxFileTool(sink, 0), NewEditSandboxFileTool(sink), NewReadFileTool(sink)
			check(w, string(mustWriteSandboxArgs(file, "old\nfull")), "old\nfull", false)
			check(r, fmt.Sprintf(`{"path":%q,"limit":1}`, file), "old\nfull", false)
			for _, bad := range []bool{true, false} {
				expected := digest("old\nfull")
				want := "next"
				if bad {
					expected = digest("stale")
					want = "old\nfull"
				}
				check(w, fmt.Sprintf(`{"path":%q,"content":"next","expected_sha256":%q}`, file, expected), want, bad)
			}
			for _, bad := range []bool{true, false} {
				expected, want := digest("next"), "done"
				if bad {
					expected = digest("old\nfull")
					want = "next"
				}
				check(e, fmt.Sprintf(`{"path":%q,"edits":[{"old_string":"next","new_string":"done"}],"expected_sha256":%q}`, file, expected), want, bad)
			}
			check(r, fmt.Sprintf(`{"path":%q}`, file), "done", false)
		})
	}
}

func TestCancelledWorkerLeavesMutationQueue(t *testing.T) {
	q := fileMutationQueue{locks: map[string]*fileMutationLock{}}
	release := q.lockFile("shared")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.Nil(t, q.acquire(ctx, "shared"))
	release()
	require.Empty(t, q.locks)
}

type replicaStore struct {
	mu               sync.Mutex
	data             []byte
	reads, conflicts int
	ready            chan struct{}
}

func (s *replicaStore) StatSessionFile(context.Context, string, string) (*sandbox.RemoteStatEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &sandbox.RemoteStatEntry{Type: sandbox.RemoteEntryFile, Size: int64(len(s.data))}, nil
}

func (s *replicaStore) ReadSessionFile(ctx context.Context, _, _ string) ([]byte, error) {
	s.mu.Lock()
	data := append([]byte(nil), s.data...)
	s.reads++
	if s.reads == 2 {
		close(s.ready)
	}
	s.mu.Unlock()
	select {
	case <-s.ready:
		return data, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *replicaStore) WriteSessionWorkspaceFile(context.Context, string, string, []byte) error {
	return fmt.Errorf("unguarded write")
}

func (s *replicaStore) WriteSessionWorkspaceFileIfMatch(_ context.Context, _, _ string, data []byte, expected string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fmt.Sprintf("%x", sha256.Sum256(s.data)) != expected {
		s.conflicts++
		return sandbox.ErrSandboxFileConflict
	}
	s.data = append([]byte(nil), data...)
	return nil
}

func TestSharedSandboxReplicaContention(t *testing.T) {
	for _, mode := range []string{"append", "edit", "overwrite"} {
		t.Run(mode, func(t *testing.T) {
			store := &replicaStore{data: []byte("ab"), ready: make(chan struct{})}
			ctx, cancel := context.WithTimeout(types.WithSharedSandboxSessionID(t.Context(), "parent"), 5*time.Second)
			defer cancel()
			results := make(chan *types.ToolResult, 2)
			for _, letter := range []string{"a", "b"} {
				go func() {
					queue := &fileMutationQueue{locks: make(map[string]*fileMutationLock)}
					var tool types.Tool
					var args []byte
					if mode == "edit" {
						e := NewEditSandboxFileTool(store)
						e.mutations = queue
						tool = e
						args, _ = json.Marshal(EditSandboxFileInput{Path: "shared.md", Edits: sandboxEditList{{OldString: letter, NewString: strings.ToUpper(letter)}}})
					} else {
						w := NewWriteSandboxFileTool(store, 0)
						w.mutations = queue
						tool = w
						in := WriteSandboxFileInput{Path: "shared.md", Content: strings.ToUpper(letter), Mode: mode}
						if mode == "overwrite" {
							in.ExpectedSHA256 = sandboxSHA256([]byte("ab"))
						}
						args, _ = json.Marshal(in)
					}
					r, err := tool.Execute(ctx, args)
					assert.NoError(t, err)
					results <- r
				}()
			}
			a, b := <-results, <-results
			require.Equal(t, 1, store.conflicts)
			if mode == "overwrite" {
				require.NotEqual(t, a.Success, b.Success)
				if a.Success {
					a = b
				}
				require.Equal(t, sandboxSHA256(store.data), a.Data["sha256"])
				require.Contains(t, a.Error, "modified concurrently")
			} else {
				require.True(t, a.Success && b.Success, a.Error+b.Error)
				if mode == "append" {
					require.Contains(t, []string{"abAB", "abBA"}, string(store.data))
				} else {
					require.Equal(t, "AB", string(store.data))
				}
			}
		})
	}
}

func TestSharedSandboxAsyncFailsClosed(t *testing.T) {
	ctx := types.WithSharedSandboxSessionID(t.Context(), "parent")
	r, err := NewShellExecAsyncTool(nil, nil, nil).Execute(ctx, json.RawMessage(`{}`))
	require.NoError(t, err)
	require.False(t, r.Success)
	require.Contains(t, r.Error, "synchronous shell_exec")
}

type unsupportedCASStore struct{ *fakeSandboxFileSink }

func (*unsupportedCASStore) WriteSessionWorkspaceFileIfMatch(context.Context, string, string, []byte, string) error {
	return sandbox.ErrSandboxCASUnsupported
}

func TestSandboxCASFallbackBoundaries(t *testing.T) {
	const file = "/workspace/sample.md"
	for _, unsupported := range []bool{false, true} {
		for _, shared := range []bool{false, true} {
			for _, explicit := range []bool{false, true} {
				for _, op := range []string{"append", "edit", "overwrite"} {
					t.Run(fmt.Sprintf("%s/unsupported=%t/shared=%t/explicit=%t", op, unsupported, shared, explicit), func(t *testing.T) {
						ctx := sandboxFileTestContext()
						if shared {
							ctx = types.WithSharedSandboxSessionID(ctx, "parent")
						}
						base := &fakeSandboxFileSink{files: map[string][]byte{file: []byte("old")}}
						var sink SandboxFileSink = base
						if unsupported {
							sink = &unsupportedCASStore{base}
						}
						expected := ""
						if explicit {
							expected = sandboxSHA256([]byte("old"))
						}
						var tool types.Tool
						var input any
						if op == "edit" {
							tool = NewEditSandboxFileTool(sink)
							input = EditSandboxFileInput{Path: file, ExpectedSHA256: expected, Edits: sandboxEditList{{OldString: "old", NewString: "new"}}}
						} else {
							tool = NewWriteSandboxFileTool(sink, 0)
							input = WriteSandboxFileInput{Path: file, Content: "new", ExpectedSHA256: expected, Mode: op}
						}
						args, err := json.Marshal(input)
						require.NoError(t, err)
						result, err := tool.Execute(ctx, args)
						require.NoError(t, err)
						if explicit || shared {
							require.False(t, result.Success)
							require.Contains(t, result.Error, "atomic")
							require.Zero(t, base.calls)
							require.Equal(t, "old", string(base.files[file]))
						} else {
							require.True(t, result.Success, result.Error)
							require.Equal(t, 1, base.calls)
						}
					})
				}
			}
		}
	}
}

type parentRaceStore struct {
	slowSink
	childRead        chan struct{}
	replaced         chan struct{}
	plain, conflicts int
}

func (s *parentRaceStore) ReadSessionFile(ctx context.Context, id, file string) ([]byte, error) {
	data, err := s.slowSink.ReadSessionFile(ctx, id, file)
	if string(data) == "old" {
		close(s.childRead)
		select {
		case <-s.replaced:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return data, err
}

func (*parentRaceStore) WriteSessionWorkspaceFile(context.Context, string, string, []byte) error {
	return fmt.Errorf("raw write bypassed CAS")
}

func (s *parentRaceStore) WriteSessionWorkspaceFileIfMatch(_ context.Context, sid, file string, body []byte, expected string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sid != "parent" {
		return fmt.Errorf("wrong sandbox")
	}
	if expected == "" {
		s.plain++
		if s.plain == 1 {
			return sandbox.ErrSandboxFileConflict
		}
		defer close(s.replaced)
	} else if sandboxSHA256(s.files[file]) != expected {
		s.conflicts++
		return sandbox.ErrSandboxFileConflict
	}
	s.files[file] = append([]byte(nil), body...)
	return nil
}

func TestSandboxParentOverwriteAgainstSiblingAppend(t *testing.T) {
	const file = "/workspace/shared.md"
	store := &parentRaceStore{slowSink: slowSink{files: map[string][]byte{file: []byte("old")}}, childRead: make(chan struct{}), replaced: make(chan struct{})}
	parent, child := NewWriteSandboxFileTool(store, 0), NewWriteSandboxFileTool(store, 0)
	parent.mutations = &fileMutationQueue{locks: map[string]*fileMutationLock{}}
	child.mutations = &fileMutationQueue{locks: map[string]*fileMutationLock{}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan *types.ToolResult, 1)
	go func() {
		worker := types.WithSharedSandboxSessionID(types.WithSessionID(ctx, "child"), "parent")
		result, err := child.Execute(worker, []byte(`{"path":"shared.md","mode":"append","content":"-child"}`))
		assert.NoError(t, err)
		done <- result
	}()
	select {
	case <-store.childRead:
	case <-ctx.Done():
		t.Fatal("child did not read base")
	}
	res, err := parent.Execute(types.WithSessionID(ctx, "parent"), mustWriteSandboxArgs(file, "new"))
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	result := <-done
	require.True(t, result.Success, result.Error)
	require.Equal(t, 2, store.plain)
	require.Equal(t, 1, store.conflicts)
	require.Equal(t, "new-child", string(store.files[file]))
}

func TestSandboxIMPythonFallback(t *testing.T) {
	const file = "/workspace/shared.md"
	for _, shared := range []bool{false, true} {
		for _, explicit := range []bool{false, true} {
			ctx := types.WithIMKnowledgeScope(types.WithSessionID(t.Context(), "parent"), nil)
			ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{TenantID: 7, SessionID: "parent", ConfigID: "cfg", AllowShell: true, Revalidate: func(context.Context) error { return nil }})
			if shared {
				ctx = types.WithSharedSandboxSessionID(ctx, "parent")
			}
			base := &fakeSandboxFileSink{files: map[string][]byte{file: []byte("old")}}
			in := WriteSandboxFileInput{Path: file, Content: "new"}
			if explicit {
				in.ExpectedSHA256 = sandboxSHA256(base.files[file])
			}
			args, err := json.Marshal(in)
			require.NoError(t, err)
			result, err := NewWriteSandboxFileTool(&unsupportedCASStore{base}, 0).Execute(ctx, args)
			require.NoError(t, err)
			if shared || explicit {
				require.False(t, result.Success)
				require.Contains(t, result.Error, sandbox.ErrSandboxCASUnsupported.Error())
				require.Zero(t, base.calls)
			} else {
				require.True(t, result.Success, result.Error)
				require.Equal(t, 1, base.calls)
			}
		}
	}
}
