package im

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type imTaskValueKey struct{}

func TestIMTaskContextDetachesObserverCancellation(t *testing.T) {
	observer, disconnect := context.WithCancel(context.WithValue(context.Background(), imTaskValueKey{}, "identity"))
	task, stop := imTaskContext(observer)
	disconnect()
	require.NoError(t, task.Err(), "channel or HTTP observer cancellation must not cancel the task")
	require.Equal(t, "identity", task.Value(imTaskValueKey{}), "task identity values must survive detachment")
	stop()
	require.ErrorIs(t, task.Err(), context.Canceled, "explicit stop must still cancel the task")
}
