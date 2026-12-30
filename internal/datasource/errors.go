package datasource

import "errors"

// Error definitions for datasource operations
var (
	// Connector errors
	ErrConnectorNil       = errors.New("connector is nil")
	ErrConnectorTypeEmpty = errors.New("connector type is empty")
	ErrConnectorNotFound  = errors.New("connector type not found in registry")

	// DataSource errors
	ErrDataSourceNotFound  = errors.New("data source not found")
	ErrDataSourceInvalid   = errors.New("data source configuration is invalid")
	ErrDataSourceNotActive = errors.New("data source is not active")

	// Configuration errors
	ErrInvalidConfig      = errors.New("invalid configuration")
	ErrInvalidCredentials = errors.New("invalid credentials")

	// Sync errors
	ErrSyncFailed         = errors.New("sync operation failed")
	ErrSyncCanceled       = errors.New("sync operation was canceled")
	ErrSyncAlreadyRunning = errors.New("a sync is already running for this data source")
	// ErrRestartRecoveryInProgress is returned before a manual or scheduled
	// source sync can fetch remote content while a local-file-only restart
	// recovery owns the source. Callers may retry after the short lease ends.
	ErrRestartRecoveryInProgress = errors.New("restart recovery is in progress for this data source")
	ErrFetchFailed               = errors.New("failed to fetch items from source")
	ErrResourceNotFound          = errors.New("resource not found in source system")
	// ErrItemIngestFailed is returned by StreamHandler.Emit when one item failed
	// to ingest while the stream can still process other items. Connectors that
	// implement ItemFailureIsolatingConnector keep the item unadvanced in their
	// cursor and continue syncing remaining items and resources.
	ErrItemIngestFailed = errors.New("item ingest failed")

	// Knowledge base errors
	ErrKnowledgeBaseNotFound = errors.New("knowledge base not found")

	// Sync log errors
	ErrSyncLogNotFound = errors.New("sync log not found")
)
