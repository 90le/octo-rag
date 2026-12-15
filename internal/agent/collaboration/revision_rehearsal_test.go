package collaboration

import (
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// Verify the committed revision, including the cancellation fence, using a
// cold database image rather than the live coordinator or its wakeup channel.
func TestRevisionRehearsalColdRead(t *testing.T) {
	store, base := testStore(t)
	scope := Scope{base.TenantID, "imc:rehearsal", base.SessionID, uuid.NewString()}
	r := New(store, nil)
	parent, err := r.AcquireLocalParent(t.Context(), scope)
	require.NoError(t, err)
	defer parent.End(false)
	ctx := parent.Context(t.Context())
	require.NoError(t, r.ConfigureLocal(ctx, scope, parent.ParentOwner, nil))
	_, err = r.SpawnBatch(ctx, scope, []SpawnRequest{{Name: "alpha", Key: "a", Query: "first"}, {Name: "beta", Key: "b", Query: "second"}})
	require.NoError(t, err)
	before := read(t, store, scope)
	tasks := before.StatusView().Tasks
	require.Len(t, tasks, 2)
	revision := WithRetainedRun(ctx, before.Revision, tasks[0].ID, tasks[0].RunID)
	require.NoError(t, r.Supplement(revision, scope, "select", "只保留第一项"))
	snapshot := filepath.Join(t.TempDir(), "snapshot.db")
	require.NoError(t, store.db.Exec("VACUUM INTO ?", snapshot).Error)
	db, err := gorm.Open(sqlite.Open(snapshot+"?mode=ro"), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, raw.Close()) })
	cold := read(t, NewStore(db), scope)
	require.Len(t, cold.Changes, 1)
	require.Greater(t, cold.Revision, before.Revision)
	require.Greater(t, cold.GoalFence, before.Revision)
	require.Equal(t, tasks[0].RunID, cold.Changes[0].RetainedRun)
	require.Equal(t, tasks[0], cold.StatusView().Tasks[0])
	require.Equal(t, "cancelled", cold.StatusView().Tasks[1].Status)
	require.Equal(t, before.Deadline, cold.Deadline)
	require.Equal(t, before.RootQuery, cold.RootQuery)
}
