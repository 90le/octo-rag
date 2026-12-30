package router

import (
	"context"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
)

// Keep the dig inputs flat so existing providers and keyed literals stay compatible.
type taskHandlerDeps struct {
	KnowledgeService     interfaces.KnowledgeService
	KnowledgeBaseService interfaces.KnowledgeBaseService
	ProductTasks         []ProductTask
	TagService           interfaces.KnowledgeTagService
	DataSourceService    interfaces.DataSourceService
	ChunkExtractor       interfaces.TaskHandler
	DataTableSummary     interfaces.TaskHandler
	ImageMultimodal      interfaces.TaskHandler
	KnowledgePostProcess interfaces.TaskHandler
	KnowledgeAutoTag     interfaces.TaskHandler
	KnowledgeBaseProfile interfaces.TaskHandler
	WikiIngest           interfaces.TaskHandler
	TemporaryDocument    interfaces.TemporaryDocumentService
	MemoryService        interfaces.MemoryService
}

func (p AsynqTaskParams) taskHandlerDeps() taskHandlerDeps {
	return taskHandlerDeps{
		KnowledgeService:     p.KnowledgeService,
		KnowledgeBaseService: p.KnowledgeBaseService,
		ProductTasks:         p.ProductTasks,
		TagService:           p.TagService,
		DataSourceService:    p.DataSourceService,
		ChunkExtractor:       p.ChunkExtractor,
		DataTableSummary:     p.DataTableSummary,
		ImageMultimodal:      p.ImageMultimodal,
		KnowledgePostProcess: p.KnowledgePostProcess,
		KnowledgeAutoTag:     p.KnowledgeAutoTag,
		KnowledgeBaseProfile: p.KnowledgeBaseProfile,
		WikiIngest:           p.WikiIngest,
		TemporaryDocument:    p.TemporaryDocument,
		MemoryService:        p.MemoryService,
	}
}

func (p SyncTaskParams) taskHandlerDeps() taskHandlerDeps {
	return taskHandlerDeps{
		KnowledgeService:     p.KnowledgeService,
		KnowledgeBaseService: p.KnowledgeBaseService,
		ProductTasks:         p.ProductTasks,
		TagService:           p.TagService,
		DataSourceService:    p.DataSourceService,
		ChunkExtractor:       p.ChunkExtractor,
		DataTableSummary:     p.DataTableSummary,
		ImageMultimodal:      p.ImageMultimodal,
		KnowledgePostProcess: p.KnowledgePostProcess,
		KnowledgeAutoTag:     p.KnowledgeAutoTag,
		KnowledgeBaseProfile: p.KnowledgeBaseProfile,
		WikiIngest:           p.WikiIngest,
		TemporaryDocument:    p.TemporaryDocument,
		MemoryService:        p.MemoryService,
	}
}

type taskRegistration struct {
	pattern string
	handler func(context.Context, *asynq.Task) error
}

func builtinTaskRegistrations(deps taskHandlerDeps) []taskRegistration {
	return []taskRegistration{
		{types.TypeChunkExtract, deps.ChunkExtractor.Handle},
		{types.TypeDataTableSummary, deps.DataTableSummary.Handle},
		{types.TypeDocumentProcess, deps.KnowledgeService.ProcessDocument},
		{types.TypeTemporaryDocumentProcess, deps.TemporaryDocument.Process},
		{types.TypeManualProcess, deps.KnowledgeService.ProcessManualUpdate},
		{types.TypeFAQImport, deps.KnowledgeService.ProcessFAQImport},
		{types.TypeQuestionGeneration, deps.KnowledgeService.ProcessQuestionGeneration},
		{types.TypeSummaryGeneration, deps.KnowledgeService.ProcessSummaryGeneration},
		{types.TypeKBClone, deps.KnowledgeService.ProcessKBClone},
		{types.TypeKnowledgeMove, deps.KnowledgeService.ProcessKnowledgeMove},
		{types.TypeKnowledgeListDelete, deps.KnowledgeService.ProcessKnowledgeListDelete},
		{types.TypeKnowledgeListReparse, deps.KnowledgeService.ProcessKnowledgeListReparse},
		{types.TypeKnowledgeListReembed, deps.KnowledgeService.ProcessKnowledgeListReembed},
		{types.TypeIndexDelete, deps.TagService.ProcessIndexDelete},
		{types.TypeKBDelete, deps.KnowledgeBaseService.ProcessKBDelete},
		{types.TypeImageMultimodal, deps.ImageMultimodal.Handle},
		{types.TypeKnowledgePostProcess, deps.KnowledgePostProcess.Handle},
		{types.TypeKnowledgeAutoTag, deps.KnowledgeAutoTag.Handle},
		{types.TypeKnowledgeBaseProfile, deps.KnowledgeBaseProfile.Handle},
		{types.TypeDataSourceSync, deps.DataSourceService.ProcessSync},
		{types.TypeDataSourceRestartRecovery, deps.DataSourceService.ProcessRestartInterruptedRecovery},
		{types.TypeWikiIngest, deps.WikiIngest.Handle},
		{types.TypeWikiFinalize, deps.WikiIngest.Handle},
		{types.TypeMemoryExtract, deps.MemoryService.Handle},
	}
}

// Preflight the entire group before mutating either destination. Lite otherwise
// overwrites duplicates and Asynq may already have installed part of the group.
func registerTaskHandlers(deps taskHandlerDeps, register func(string, func(context.Context, *asynq.Task) error)) {
	builtins := builtinTaskRegistrations(deps)
	seen := make(map[string]bool, len(builtins)+len(deps.ProductTasks))
	validate := func(kind, name string, handler func(context.Context, *asynq.Task) error) {
		if strings.TrimSpace(name) == "" || handler == nil || seen[name] {
			panic("invalid or duplicate " + kind + " task: " + name)
		}
		seen[name] = true
	}
	for _, task := range builtins {
		validate("built-in", task.pattern, task.handler)
	}
	for _, task := range deps.ProductTasks {
		validate("product", task.Name, task.Handle)
	}
	for _, task := range builtins {
		register(task.pattern, task.handler)
	}
	registerProductTasks(deps.ProductTasks, register)
}
