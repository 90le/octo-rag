package router

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

// Give every service method and every named dig handler its own signal. A
// shared but incorrectly wired registry must fail even if the two modes agree.
type registryProbe struct {
	calls chan string
}

func (p registryProbe) record(method string) error {
	p.calls <- method
	return nil
}

type registryHandler struct {
	registryProbe
	name string
}

func (h registryHandler) Handle(context.Context, *asynq.Task) error {
	return h.record(h.name)
}

type registryKnowledgeService struct {
	interfaces.KnowledgeService
	registryProbe
}

func (p registryKnowledgeService) ProcessDocument(context.Context, *asynq.Task) error {
	return p.record("ProcessDocument")
}

func (p registryKnowledgeService) ProcessManualUpdate(context.Context, *asynq.Task) error {
	return p.record("ProcessManualUpdate")
}

func (p registryKnowledgeService) ProcessFAQImport(context.Context, *asynq.Task) error {
	return p.record("ProcessFAQImport")
}

func (p registryKnowledgeService) ProcessQuestionGeneration(context.Context, *asynq.Task) error {
	return p.record("ProcessQuestionGeneration")
}

func (p registryKnowledgeService) ProcessSummaryGeneration(context.Context, *asynq.Task) error {
	return p.record("ProcessSummaryGeneration")
}

func (p registryKnowledgeService) ProcessKBClone(context.Context, *asynq.Task) error {
	return p.record("ProcessKBClone")
}

func (p registryKnowledgeService) ProcessKnowledgeMove(context.Context, *asynq.Task) error {
	return p.record("ProcessKnowledgeMove")
}

func (p registryKnowledgeService) ProcessKnowledgeListDelete(context.Context, *asynq.Task) error {
	return p.record("ProcessKnowledgeListDelete")
}

func (p registryKnowledgeService) ProcessKnowledgeListReparse(context.Context, *asynq.Task) error {
	return p.record("ProcessKnowledgeListReparse")
}

func (p registryKnowledgeService) ProcessKnowledgeListReembed(context.Context, *asynq.Task) error {
	return p.record("ProcessKnowledgeListReembed")
}

type registryKnowledgeBaseService struct {
	interfaces.KnowledgeBaseService
	registryProbe
}

func (p registryKnowledgeBaseService) ProcessKBDelete(context.Context, *asynq.Task) error {
	return p.record("ProcessKBDelete")
}

type registryTagService struct {
	interfaces.KnowledgeTagService
	registryProbe
}

func (p registryTagService) ProcessIndexDelete(context.Context, *asynq.Task) error {
	return p.record("ProcessIndexDelete")
}

type registryDataSourceService struct {
	interfaces.DataSourceService
	registryProbe
}

func (p registryDataSourceService) ProcessSync(context.Context, *asynq.Task) error {
	return p.record("ProcessSync")
}

func (p registryDataSourceService) ProcessRestartInterruptedRecovery(context.Context, *asynq.Task) error {
	return p.record("ProcessRestartInterruptedRecovery")
}

type registryTemporaryDocument struct {
	interfaces.TemporaryDocumentService
	registryProbe
}

func (p registryTemporaryDocument) Process(context.Context, *asynq.Task) error {
	return p.record("Process")
}

type registryMemoryService struct {
	interfaces.MemoryService
	registryProbe
}

func (p registryMemoryService) Handle(context.Context, *asynq.Task) error {
	return p.record("Handle")
}

func (p registryKnowledgeService) GetRepository() interfaces.KnowledgeRepository {
	return nil
}

func registryParams(probe registryProbe) (AsynqTaskParams, SyncTaskParams) {
	standard := AsynqTaskParams{
		KnowledgeService:     registryKnowledgeService{registryProbe: probe},
		KnowledgeBaseService: registryKnowledgeBaseService{registryProbe: probe},
		TagService:           registryTagService{registryProbe: probe},
		DataSourceService:    registryDataSourceService{registryProbe: probe},
		TemporaryDocument:    registryTemporaryDocument{registryProbe: probe},
		MemoryService:        registryMemoryService{registryProbe: probe},
		ChunkExtractor:       registryHandler{probe, "ChunkExtractor"},
		DataTableSummary:     registryHandler{probe, "DataTableSummary"},
		ImageMultimodal:      registryHandler{probe, "ImageMultimodal"},
		KnowledgePostProcess: registryHandler{probe, "KnowledgePostProcess"},
		KnowledgeAutoTag:     registryHandler{probe, "KnowledgeAutoTag"},
		KnowledgeBaseProfile: registryHandler{probe, "KnowledgeBaseProfile"},
		WikiIngest:           registryHandler{probe, "WikiIngest"},
		ProductTasks: []ProductTask{
			{Name: "octo:report:send", Handle: registryHandler{probe, "report"}.Handle},
			{Name: "octo:notify", Handle: registryHandler{probe, "notify"}.Handle},
		},
	}
	return standard, SyncTaskParams{
		Executor:             NewSyncTaskExecutor(),
		ProductTasks:         standard.ProductTasks,
		KnowledgeService:     standard.KnowledgeService,
		KnowledgeBaseService: standard.KnowledgeBaseService,
		TagService:           standard.TagService,
		DataSourceService:    standard.DataSourceService,
		TemporaryDocument:    standard.TemporaryDocument,
		MemoryService:        standard.MemoryService,
		ChunkExtractor:       standard.ChunkExtractor,
		DataTableSummary:     standard.DataTableSummary,
		ImageMultimodal:      standard.ImageMultimodal,
		KnowledgePostProcess: standard.KnowledgePostProcess,
		KnowledgeAutoTag:     standard.KnowledgeAutoTag,
		KnowledgeBaseProfile: standard.KnowledgeBaseProfile,
		WikiIngest:           standard.WikiIngest,
	}
}

func TestTaskRegistryDispatchParity(t *testing.T) {
	probe := registryProbe{calls: make(chan string, 2)}
	standard, lite := registryParams(probe)
	t.Cleanup(lite.Executor.Stop)
	mux := newAsynqServeMux(standard)
	RegisterSyncHandlers(lite)

	want := map[string]string{
		types.TypeDocumentProcess:           "ProcessDocument",
		types.TypeManualProcess:             "ProcessManualUpdate",
		types.TypeTemporaryDocumentProcess:  "Process",
		types.TypeFAQImport:                 "ProcessFAQImport",
		types.TypeQuestionGeneration:        "ProcessQuestionGeneration",
		types.TypeSummaryGeneration:         "ProcessSummaryGeneration",
		types.TypeKBClone:                   "ProcessKBClone",
		types.TypeKnowledgeMove:             "ProcessKnowledgeMove",
		types.TypeKnowledgeListDelete:       "ProcessKnowledgeListDelete",
		types.TypeKnowledgeListReparse:      "ProcessKnowledgeListReparse",
		types.TypeKnowledgeListReembed:      "ProcessKnowledgeListReembed",
		types.TypeIndexDelete:               "ProcessIndexDelete",
		types.TypeKBDelete:                  "ProcessKBDelete",
		types.TypeChunkExtract:              "ChunkExtractor",
		types.TypeDataTableSummary:          "DataTableSummary",
		types.TypeImageMultimodal:           "ImageMultimodal",
		types.TypeKnowledgePostProcess:      "KnowledgePostProcess",
		types.TypeKnowledgeAutoTag:          "KnowledgeAutoTag",
		types.TypeKnowledgeBaseProfile:      "KnowledgeBaseProfile",
		types.TypeDataSourceSync:            "ProcessSync",
		types.TypeDataSourceRestartRecovery: "ProcessRestartInterruptedRecovery",
		types.TypeWikiIngest:                "WikiIngest",
		types.TypeWikiFinalize:              "WikiIngest",
		types.TypeMemoryExtract:             "Handle",
	}
	var declared, registered []string
	for _, def := range types.QueueDefinitions() {
		declared = append(declared, def.TaskTypes...)
	}
	for _, entry := range builtinTaskRegistrations(standard.taskHandlerDeps()) {
		registered = append(registered, entry.pattern)
		require.Contains(t, want, entry.pattern)
	}
	require.Len(t, declared, 24)
	require.ElementsMatch(t, declared, registered)
	require.Len(t, want, 24)
	want["octo:report:send"] = "report"
	want["octo:notify"] = "notify"
	require.Len(t, lite.Executor.handlers, len(want))
	for typ, method := range want {
		task := asynq.NewTask(typ, nil)
		_, pattern := mux.Handler(task)
		require.Equal(t, typ, pattern)
		require.NoError(t, mux.ProcessTask(context.Background(), task))
		select {
		case got := <-probe.calls:
			require.Equal(t, method, got, typ)
		default:
			t.Fatalf("Standard failed to dispatch %q", typ)
		}
		_, err := lite.Executor.Enqueue(task, asynq.MaxRetry(0))
		require.NoError(t, err)
		select {
		case got := <-probe.calls:
			require.Equal(t, method, got, typ)
		case <-time.After(2 * time.Second):
			t.Fatalf("Lite failed to dispatch %q", typ)
		}
	}
}

func TestTaskRegistryRejectsInvalidGroupBeforeRegistration(t *testing.T) {
	standard, lite := registryParams(registryProbe{})
	t.Cleanup(lite.Executor.Stop)
	valid := standard.ProductTasks[0]
	for _, invalid := range []ProductTask{
		{Handle: valid.Handle},
		{Name: "  ", Handle: valid.Handle},
		{Name: "missing:handler"},
		valid,
		{Name: types.TypeMemoryExtract, Handle: valid.Handle},
	} {
		standard.ProductTasks = []ProductTask{valid, invalid}
		lite.ProductTasks = standard.ProductTasks
		want := "invalid or duplicate product task: " + invalid.Name
		var calls int
		require.PanicsWithValue(t, want, func() {
			registerTaskHandlers(standard.taskHandlerDeps(), func(string, func(context.Context, *asynq.Task) error) {
				calls++
			})
		})
		require.Zero(t, calls)
		require.PanicsWithValue(t, want, func() { newAsynqServeMux(standard) })
		require.PanicsWithValue(t, want, func() { RegisterSyncHandlers(lite) })
		require.Empty(t, lite.Executor.handlers)
	}
}
