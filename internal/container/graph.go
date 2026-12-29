package container

import (
	"context"
	"fmt"
	"os"
	"strings"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository/retriever/pggraph"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type graphEngine string

const (
	graphPostgres graphEngine = "postgres"
	graphDisabled graphEngine = "disabled"
)

func resolveGraphEngine() (graphEngine, error) {
	engine := graphEngine(strings.ToLower(strings.TrimSpace(os.Getenv("GRAPH_ENGINE"))))
	switch engine {
	case "", graphPostgres, graphDisabled:
		if types.IsGraphEnabled() {
			return graphPostgres, nil
		}
		return graphDisabled, nil
	case "neo4j":
		return "", fmt.Errorf("Neo4j has been decommissioned; GRAPH_ENGINE supports postgres or disabled")
	default:
		return "", fmt.Errorf("invalid GRAPH_ENGINE %q: expected postgres or disabled", engine)
	}
}

func configureGraphEngine() (graphEngine, error) {
	engine, err := resolveGraphEngine()
	if err != nil {
		return "", err
	}
	return engine, os.Setenv("GRAPH_ENGINE", string(engine))
}

func graphRepositories(engine graphEngine, db *gorm.DB) (interfaces.RetrieveGraphRepository, interfaces.GraphSearchRepository) {
	if engine == graphPostgres {
		repo := pggraph.New(db)
		return repo, repo
	}
	repo := disabledGraphRepository{}
	return repo, repo
}

// Cleanup and browse callers still use both interfaces when extraction is disabled.
type disabledGraphRepository struct{}

func (disabledGraphRepository) AddGraph(context.Context, types.NameSpace, []*types.GraphData) error {
	return nil
}

func (disabledGraphRepository) DelGraph(context.Context, []types.NameSpace) error { return nil }

func (disabledGraphRepository) SearchNode(context.Context, types.NameSpace, []string) (*types.GraphData, error) {
	return nil, nil
}

func (disabledGraphRepository) SearchGraph(context.Context, types.NameSpace, string) (*types.GraphSearchCandidates, error) {
	return nil, nil
}

func (disabledGraphRepository) BrowseGraph(context.Context, types.NameSpace, types.GraphSearchRequest) (*types.GraphSearchCandidates, error) {
	return nil, nil
}
