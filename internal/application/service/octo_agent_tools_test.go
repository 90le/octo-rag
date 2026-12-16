package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type capturedAgentTools struct {
	visible, deferred []types.Tool
}

func (r *capturedAgentTools) RegisterTool(tool types.Tool) {
	r.visible = append(r.visible, tool)
}

func (r *capturedAgentTools) RegisterDeferredTool(tool types.Tool) {
	r.deferred = append(r.deferred, tool)
}

type productTestTool struct {
	types.Tool
	name string
}

func (t *productTestTool) Name() string { return t.name }

func TestAgentToolExtensionsWithoutProduct(t *testing.T) {
	var ext AgentToolExtensions
	tools := &capturedAgentTools{}
	ctx := octobusiness.WithFileDeliverySink(t.Context(), func(context.Context, *octobusiness.ReportArtifact) error {
		return nil
	}, func(context.Context) error { return nil })
	require.False(t, ext.registerGroup(tools, "octo_knowledge_operations"))
	ext.registerTurnTools(ctx, tools)
	require.Empty(t, tools.visible)
	require.Empty(t, tools.deferred)
	builtin := &productTestTool{name: "source_browse"}
	require.Same(t, builtin, ext.decorateBuiltin(builtin))
}

func TestOctoAgentToolExtensionRequiresNativeServices(t *testing.T) {
	db := &gorm.DB{}
	kbs := &struct {
		interfaces.KnowledgeBaseService
	}{}
	knowledge := &struct{ interfaces.KnowledgeService }{}
	connectors := datasource.NewConnectorRegistry()
	_, err := NewOctoAgentToolExtensions(nil, kbs, knowledge, connectors)
	require.Error(t, err)
	_, err = NewOctoAgentToolExtensions(db, nil, knowledge, connectors)
	require.Error(t, err)
	_, err = NewOctoAgentToolExtensions(db, kbs, nil, connectors)
	require.Error(t, err)
	_, err = NewOctoAgentToolExtensions(db, kbs, knowledge, nil)
	require.Error(t, err)
}

func TestOctoAgentToolExtensionLimitsAndIsolatesGroups(t *testing.T) {
	ext, err := NewOctoAgentToolExtensions(&gorm.DB{},
		&struct {
			interfaces.KnowledgeBaseService
		}{}, &struct{ interfaces.KnowledgeService }{}, datasource.NewConnectorRegistry())
	require.NoError(t, err)
	first, second := &capturedAgentTools{}, &capturedAgentTools{}
	require.False(t, ext.registerGroup(first, "unknown"))
	require.False(t, ext.registerGroup(first, "octo_report"))
	require.False(t, ext.registerGroup(first, "deliver_text_file"))
	require.True(t, ext.registerGroup(first, "octo_knowledge_operations"))
	require.True(t, ext.registerGroup(second, "octo_knowledge_operations"))
	require.Empty(t, first.deferred)
	require.Len(t, first.visible, 7)
	require.Len(t, second.visible, 7)
	var names []string
	for i, tool := range first.visible {
		names = append(names, tool.Name())
		require.NotSame(t, tool, second.visible[i], "separate engines must not share executable instances")
	}
	require.ElementsMatch(t, []string{
		"octo_configuration", "octo_contacts", "octo_issues", "octo_knowledge_preview",
		"octo_knowledge_confirm", "octo_knowledge_documents", "octo_report",
	}, names)

	search := &productTestTool{name: "source_browse"}
	tracked := ext.decorateBuiltin(search)
	require.NotSame(t, search, tracked)
	require.Equal(t, search.Name(), tracked.Name())
	unrelated := &productTestTool{name: "thinking"}
	require.Same(t, unrelated, ext.decorateBuiltin(unrelated))
}

func TestOctoAgentToolExtensionDeliveryIsTurnLocal(t *testing.T) {
	ext, err := NewOctoAgentToolExtensions(&gorm.DB{},
		&struct {
			interfaces.KnowledgeBaseService
		}{}, &struct{ interfaces.KnowledgeService }{}, datasource.NewConnectorRegistry())
	require.NoError(t, err)
	send := func(context.Context, *octobusiness.ReportArtifact) error {
		t.Fatal("registration must never send a file")
		return nil
	}
	validate := func(context.Context) error { return nil }
	turn := &capturedAgentTools{}
	ext.registerTurnTools(octobusiness.WithFileDeliverySink(t.Context(), send, validate), turn)
	require.Len(t, turn.visible, 1)
	require.Equal(t, "deliver_text_file", turn.visible[0].Name())
	require.Len(t, turn.deferred, 1)
	require.Equal(t, "octo_send_markdown", turn.deferred[0].Name())
	originalTurn := &capturedAgentTools{}
	ctx := octobusiness.WithFileDeliverySink(t.Context(), send, validate)
	ctx = octobusiness.WithSessionArtifacts(ctx, func(context.Context, string) (octobusiness.SessionArtifactResult, error) {
		t.Fatal("registration must not access saved files")
		return octobusiness.SessionArtifactResult{}, nil
	})
	ext.registerTurnTools(ctx, originalTurn)
	require.Len(t, originalTurn.visible, 3)
	require.Equal(t, "list_session_artifacts", originalTurn.visible[1].Name())
	require.Equal(t, "deliver_artifact", originalTurn.visible[2].Name())
	require.Len(t, originalTurn.deferred, 1)

	for _, ctx := range []context.Context{
		t.Context(),
		octobusiness.WithFileDeliverySink(t.Context(), send, nil),
		octobusiness.WithFileDeliverySink(t.Context(), nil, validate),
	} {
		later := &capturedAgentTools{}
		ext.registerTurnTools(ctx, later)
		require.Empty(t, later.visible)
		require.Empty(t, later.deferred)
	}
}
