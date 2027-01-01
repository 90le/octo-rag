package service

import (
	"context"
	"io"
	"testing"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type testAgentOriginalReader struct{}

func (testAgentOriginalReader) CanShowCandidates() bool          { return true }
func (testAgentOriginalReader) Revalidate(context.Context) error { return nil }
func (testAgentOriginalReader) Read(context.Context, *types.Knowledge, int, io.Writer) (types.KnowledgeOriginalRef, error) {
	return types.KnowledgeOriginalRef{}, nil
}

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
	noPrincipalTurn := &capturedAgentTools{}
	noPrincipalCtx := octobusiness.WithFileDeliverySink(t.Context(), send, validate)
	noPrincipalCtx = octobusiness.WithSessionArtifactsTurn(noPrincipalCtx, func(context.Context, string) (octobusiness.SessionArtifactResult, error) {
		t.Fatal("registration must not access saved files")
		return octobusiness.SessionArtifactResult{}, nil
	}, true)
	ext.registerTurnTools(noPrincipalCtx, noPrincipalTurn)
	require.Len(t, noPrincipalTurn.visible, 1)
	require.Equal(t, "deliver_text_file", noPrincipalTurn.visible[0].Name())
	require.Len(t, noPrincipalTurn.deferred, 1)

	cannotListTurn := &capturedAgentTools{}
	cannotListCtx := octobusiness.WithPrincipal(t.Context(), octobusiness.Principal{AllowFileDelivery: true})
	cannotListCtx = octobusiness.WithFileDeliverySink(cannotListCtx, send, validate)
	cannotListCtx = octobusiness.WithSessionArtifactsTurn(cannotListCtx, func(context.Context, string) (octobusiness.SessionArtifactResult, error) {
		t.Fatal("registration must not access saved files")
		return octobusiness.SessionArtifactResult{}, nil
	}, false)
	ext.registerTurnTools(cannotListCtx, cannotListTurn)
	require.Len(t, cannotListTurn.visible, 1)
	require.Equal(t, "deliver_text_file", cannotListTurn.visible[0].Name())
	require.Len(t, cannotListTurn.deferred, 1)

	originalTurn := &capturedAgentTools{}
	ctx := octobusiness.WithPrincipal(t.Context(), octobusiness.Principal{AllowFileDelivery: true})
	ctx = octobusiness.WithFileDeliverySink(ctx, send, validate)
	ctx = octobusiness.WithSessionArtifactsTurn(ctx, func(context.Context, string) (octobusiness.SessionArtifactResult, error) {
		t.Fatal("registration must not access saved files")
		return octobusiness.SessionArtifactResult{}, nil
	}, true)
	ext.registerTurnTools(ctx, originalTurn)
	require.Len(t, originalTurn.visible, 3)
	require.Equal(t, "deliver_text_file", originalTurn.visible[0].Name())
	require.Equal(t, "list_session_artifacts", originalTurn.visible[1].Name())
	require.Equal(t, "deliver_artifact", originalTurn.visible[2].Name())
	require.Len(t, originalTurn.deferred, 1)

	originalOnlyTurn := &capturedAgentTools{}
	originalOnlyCtx := octobusiness.WithPrincipal(t.Context(), octobusiness.Principal{AllowOriginalDelivery: true})
	originalOnlyCtx = types.WithIMOriginals(originalOnlyCtx, "policy")
	originalOnlyCtx = types.WithKnowledgeOriginals(originalOnlyCtx, testAgentOriginalReader{})
	originalOnlyCtx = octobusiness.WithFileDeliverySink(originalOnlyCtx, send, validate)
	originalOnlyCtx = octobusiness.WithSessionArtifacts(originalOnlyCtx, func(context.Context, string) (octobusiness.SessionArtifactResult, error) {
		t.Fatal("registration must not access saved files")
		return octobusiness.SessionArtifactResult{}, nil
	})
	ext.registerTurnTools(originalOnlyCtx, originalOnlyTurn)
	require.Len(t, originalOnlyTurn.visible, 1)
	require.Equal(t, "deliver_artifact", originalOnlyTurn.visible[0].Name())
	require.Empty(t, originalOnlyTurn.deferred)

	unauthorizedOriginalOnlyTurn := &capturedAgentTools{}
	unauthorizedOriginalOnlyCtx := octobusiness.WithPrincipal(t.Context(), octobusiness.Principal{AllowOriginalDelivery: true})
	unauthorizedOriginalOnlyCtx = octobusiness.WithFileDeliverySink(unauthorizedOriginalOnlyCtx, send, validate)
	unauthorizedOriginalOnlyCtx = octobusiness.WithSessionArtifacts(unauthorizedOriginalOnlyCtx, func(context.Context, string) (octobusiness.SessionArtifactResult, error) {
		t.Fatal("registration must not access saved files")
		return octobusiness.SessionArtifactResult{}, nil
	})
	ext.registerTurnTools(unauthorizedOriginalOnlyCtx, unauthorizedOriginalOnlyTurn)
	require.Empty(t, unauthorizedOriginalOnlyTurn.visible)
	require.Empty(t, unauthorizedOriginalOnlyTurn.deferred)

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

	// Turn-scoped read-only tools (such as octo_message_search) are exposed both
	// when file delivery is off and alongside file delivery tools when enabled.
	searchStub := &productTestTool{name: "octo_message_search"}
	readOnlySearchTurn := &capturedAgentTools{}
	ext.registerTurnTools(types.WithIMTurnTools(t.Context(), searchStub), readOnlySearchTurn)
	require.Len(t, readOnlySearchTurn.visible, 1)
	require.Equal(t, "octo_message_search", readOnlySearchTurn.visible[0].Name())
	require.Empty(t, readOnlySearchTurn.deferred)

	combinedSearchTurn := &capturedAgentTools{}
	combinedCtx := types.WithIMTurnTools(octobusiness.WithFileDeliverySink(t.Context(), send, validate), searchStub)
	ext.registerTurnTools(combinedCtx, combinedSearchTurn)
	require.Len(t, combinedSearchTurn.visible, 2)
	require.Equal(t, "deliver_text_file", combinedSearchTurn.visible[0].Name())
	require.Equal(t, "octo_message_search", combinedSearchTurn.visible[1].Name())
}
