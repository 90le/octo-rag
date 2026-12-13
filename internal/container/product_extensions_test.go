package container

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/dig"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/handler/session"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/router"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

func TestOctoIMExtensionPhases(t *testing.T) {
	for _, count := range []int{0, 1, 2} {
		c := dig.New()
		var calls []string
		for i := range count {
			name := []string{"a", "b"}[i]
			err := c.Provide(func() imExtension {
				return imExtension{
					register: func(*im.Service) { calls = append(calls, "register "+name) },
					start:    func(*im.Service) { calls = append(calls, "start "+name) },
					stop:     func() { calls = append(calls, "stop "+name) },
				}
			}, dig.Group("imExtensions"))
			if err != nil {
				t.Fatal(err)
			}
		}
		err := c.Invoke(func(ext imExtensions) {
			ext.register(nil)
			calls = append(calls, "channels")
			ext.start(nil)
			ext.stop()
		})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"channels"}
		if count == 1 {
			want = []string{"register a", "channels", "start a", "stop a"}
		}
		if count == 2 {
			want = []string{"register a", "register b", "channels", "start a", "start b", "stop b", "stop a"}
			if len(calls) > 0 && calls[0] == "register b" {
				want = []string{"register b", "register a", "channels", "start b", "start a", "stop a", "stop b"}
			}
		}
		if !slices.Equal(calls, want) {
			t.Fatalf("modules=%d: got %v, want %v", count, calls, want)
		}
	}
}

func TestOctoReportTaskRegistration(t *testing.T) {
	task := newOctoReportTask(&octobusiness.Service{})
	if task.Name != octobusiness.TypeReportSend || task.Handle == nil {
		t.Fatal("Octo report task must retain its queue name and handler")
	}
}

func TestOctoWorkspaceRouteProviders(t *testing.T) {
	type inputs struct {
		dig.In
		Routes []router.WorkspaceRoutes `group:"workspaceRoutes"`
	}
	for _, tc := range []struct {
		name    string
		roots   func() *handler.LocalRootHandler
		wantErr string
	}{
		{"complete", func() *handler.LocalRootHandler { return &handler.LocalRootHandler{} }, ""},
		{"missing grant handler", nil, "LocalRootHandler"},
		{"nil grant handler", func() *handler.LocalRootHandler { return nil }, "local root handlers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := dig.New()
			registerProductExtensions(c)
			for _, provider := range []any{
				func() *gorm.DB { return &gorm.DB{} },
				func() interfaces.KnowledgeBaseService { return nil },
				func() interfaces.KnowledgeService { return nil },
				func() interfaces.SessionService { return nil },
				func() interfaces.ModelService { return nil },
				func() *handler.IMHandler { return &handler.IMHandler{} },
				func() *session.Handler { return &session.Handler{} },
				func() *handler.DataSourceHandler { return &handler.DataSourceHandler{} },
			} {
				require.NoError(t, c.Provide(provider))
			}
			if tc.roots != nil {
				require.NoError(t, c.Provide(tc.roots))
			}
			resolved := false
			err := c.Invoke(func(in inputs) {
				resolved = true
				require.Len(t, in.Routes, 4)
				for _, register := range in.Routes {
					require.NotNil(t, register)
				}
			})
			if tc.wantErr == "" {
				require.NoError(t, err)
				require.True(t, resolved)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
			require.False(t, resolved, "partial workspace registration must fail during startup")
		})
	}
}

// Agent consumers must resolve the product decorator on their first Invoke,
// even if no web handler or background task has been constructed yet.
func TestProductAgentToolsRequireKnowledgeProviders(t *testing.T) {
	c := dig.New()
	require.NoError(t, c.Provide(func() interfaces.AgentService { return nil }))
	require.NoError(t, c.Provide(func() *gorm.DB { return &gorm.DB{} }))
	require.NoError(t, c.Provide(datasource.NewConnectorRegistry))
	require.NoError(t, c.Provide(func() interfaces.KnowledgeBaseService { return nil }))
	registerProductExtensions(c)
	err := c.Invoke(func(interfaces.AgentService) {
		t.Fatal("missing knowledge service must prevent agent construction")
	})
	require.ErrorContains(t, err, "KnowledgeService")
}
