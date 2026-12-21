package collaboration

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParentTextOnlyUsesCurrentPlanWithoutConflatingCancellation(t *testing.T) {
	require.False(t, (*Binding)(nil).ParentTextOnly())
	cancelled := &Group{Status: "cancelled"}
	b := &Binding{plan: cancelled, webParent: true}
	require.False(t, b.ParentTextOnly())
	b.planUnreadable = true
	require.True(t, b.ParentTextOnly())
	b.webParent = false
	require.False(t, b.ParentTextOnly(), "local channels own their delivery policy")
	b.plan = &Group{PlanRevision: 1, Goals: &GoalPlan{NoFiles: true}}
	require.True(t, b.ParentTextOnly())
	b.plan.LocalOwner = "channel"
	require.False(t, b.ParentTextOnly())
	b.plan.LocalOwner = ""
	b.Child = &Work{}
	require.False(t, b.ParentTextOnly())
}

func TestEndReadsUnpolledTextOnlyRevision(t *testing.T) {
	runtime, scope, _ := goalFixture(t, "review")
	b, err := runtime.AcquireParent(t.Context(), scope)
	require.NoError(t, err)
	require.NoError(t, runtime.ReviseGoals(t.Context(), scope, GoalRevision{
		RequestID: "narrow", Goal: "text only", NoFiles: true,
	}))
	// Complete without polling the new instruction, as on interrupted exits.
	require.False(t, b.ParentTextOnly())
	b.End(false)
	require.True(t, b.ParentTextOnly())
}
