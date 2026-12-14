package container

import (
	"github.com/redis/go-redis/v9"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Server and Lite sessions always use the remote shell service.
func newShellJobService(
	rdb *redis.Client,
	pinned *service.PinnedSessionSandbox,
	bg *service.BackgroundWork,
	streams interfaces.StreamManager,
	_ interfaces.ResourceCleaner,
	_ service.HostSandboxManager,
) (*service.ShellJobService, error) {
	return newRemoteShellJobService(rdb, pinned, bg, streams), nil
}
