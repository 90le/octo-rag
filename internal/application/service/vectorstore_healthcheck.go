package service

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	_ "github.com/jackc/pgx/v5/stdlib" // pgx driver for database/sql
	"github.com/milvus-io/milvus/client/v2/milvusclient"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const connectionTestTimeout = 10 * time.Second

// TestConnection tests connectivity to a vector database.
// Returns the detected server version on success (e.g., "7.10.1"), empty string if unknown.
func (s *vectorStoreService) TestConnection(
	ctx context.Context,
	engineType types.RetrieverEngineType,
	config types.ConnectionConfig,
) (string, error) {
	switch engineType {
	case types.PostgresRetrieverEngineType:
		return testPostgresConnection(ctx, config)
	case types.MilvusRetrieverEngineType:
		return testMilvusConnection(ctx, config)
	case types.SQLiteRetrieverEngineType:
		// SQLite is file-based, no remote connection to test
		return "", nil
	default:
		return "", errors.NewBadRequestError(
			fmt.Sprintf("connection test not supported for engine type: %s", engineType))
	}
}

func testPostgresConnection(ctx context.Context, config types.ConnectionConfig) (string, error) {
	testCtx, cancel := context.WithTimeout(ctx, connectionTestTimeout)
	defer cancel()

	if config.UseDefaultConnection {
		// Using the default app DB connection — always reachable if the app is running.
		// Cannot query version without a DB handle; return empty.
		return "", nil
	}

	db, err := sql.Open("pgx", config.Addr)
	if err != nil {
		return "", errors.NewBadRequestError("failed to create postgres connection: invalid configuration")
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.Warnf(ctx, "Failed to close PostgreSQL probe: %v", err)
		}
	}()

	if err := db.PingContext(testCtx); err != nil {
		logger.Warnf(ctx, "Postgres connection test failed: %v", err)
		return "", errors.NewBadRequestError("failed to connect to postgres: connection refused or authentication failed")
	}

	// Detect version
	var version string
	if err := db.QueryRowContext(testCtx, "SHOW server_version").Scan(&version); err != nil {
		logger.Warnf(ctx, "Postgres version detection failed: %v", err)
		return "", nil // connected but version unknown
	}

	return version, nil
}

func testMilvusConnection(ctx context.Context, config types.ConnectionConfig) (string, error) {
	// The same SDK handshake used by the runtime is needed here: a TCP dial can
	// succeed even when Milvus rejects the configured credentials or database.
	testCtx, cancel := context.WithTimeout(ctx, connectionTestTimeout)
	defer cancel()

	addr := config.Addr
	if addr == "" {
		addr = "localhost:19530"
	}

	client, err := milvusclient.New(testCtx, &milvusclient.ClientConfig{
		Address:  addr,
		Username: config.Username,
		Password: config.Password,
		DBName:   config.Database,
		DialOptions: []grpc.DialOption{
			grpc.WithContextDialer(secutils.SSRFSafeGRPCDialer),
		},
	})
	if err != nil {
		logger.Warnf(ctx, "Milvus connection test failed (gRPC status: %s)", status.Code(err))
		switch status.Code(err) {
		case codes.Unauthenticated:
			return "", errors.NewBadRequestError(
				"failed to connect to milvus: authentication failed; check username and password",
			)
		case codes.PermissionDenied:
			return "", errors.NewBadRequestError("failed to connect to milvus: permission denied; check user access")
		case codes.NotFound:
			return "", errors.NewBadRequestError("failed to connect to milvus: database not found; check database name")
		default:
			return "", errors.NewBadRequestError(
				"failed to connect to milvus: server unreachable or connection configuration invalid",
			)
		}
	}
	defer func() {
		if closeErr := client.Close(context.Background()); closeErr != nil {
			logger.Warnf(ctx, "Failed to close Milvus connection test client: %v", closeErr)
		}
	}()

	return "", nil
}
