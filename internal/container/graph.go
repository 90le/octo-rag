package container

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"gorm.io/gorm"

	neo4jRepo "github.com/Tencent/WeKnora/internal/application/repository/retriever/neo4j"
	"github.com/Tencent/WeKnora/internal/application/repository/retriever/pggraph"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type graphEngine string

const (
	graphPostgres graphEngine = "postgres"
	graphNeo4j    graphEngine = "neo4j"
	graphDisabled graphEngine = "disabled"
)

func resolveGraphEngine() (graphEngine, error) {
	engine := graphEngine(strings.ToLower(strings.TrimSpace(os.Getenv("GRAPH_ENGINE"))))
	switch engine {
	case "":
		if strings.EqualFold(strings.TrimSpace(os.Getenv("NEO4J_ENABLE")), "true") && strings.TrimSpace(os.Getenv("NEO4J_URI")) != "" {
			return graphNeo4j, nil
		}
		return graphPostgres, nil
	case graphPostgres, graphNeo4j, graphDisabled:
		return engine, nil
	default:
		return "", fmt.Errorf("invalid GRAPH_ENGINE %q", engine)
	}
}

func configureGraphEngine() (graphEngine, error) {
	engine, err := resolveGraphEngine()
	if err != nil {
		return "", err
	}
	// Publish the resolved engine for system information before synchronizing
	// the legacy extraction gate. Only the resolved enum controls Bolt.
	if err := os.Setenv("GRAPH_ENGINE", string(engine)); err != nil {
		return "", err
	}
	return engine, os.Setenv("NEO4J_ENABLE", strconv.FormatBool(engine != graphDisabled))
}

func selectGraphRepositories(engine graphEngine, db *gorm.DB, driver neo4j.Driver) (interfaces.RetrieveGraphRepository, interfaces.GraphSearchRepository) {
	switch engine {
	case graphPostgres:
		repo := pggraph.New(db)
		return repo, repo
	case graphNeo4j:
		return neo4jRepo.NewNeo4jRepository(driver), neo4jRepo.NewGraphSearchRepository(driver)
	default:
		return nil, nil
	}
}

func graphRepositories(engine graphEngine, db *gorm.DB, driver neo4j.Driver) (interfaces.RetrieveGraphRepository, interfaces.GraphSearchRepository) {
	write, read := selectGraphRepositories(engine, db, driver)
	if engine == graphDisabled {
		// Pre-transition delete/reprocess and browse callers dereference these
		// interfaces unconditionally. Preserve the nil-driver no-op adapters.
		return neo4jRepo.NewNeo4jRepository(nil), neo4jRepo.NewGraphSearchRepository(nil)
	}
	return write, read
}
