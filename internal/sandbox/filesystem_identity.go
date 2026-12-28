package sandbox

import (
	"context"
)

// Only the server's skill installer may select the maintenance identity.
// Ordinary filesystem operations use the same account as shell/script exec.
type maintenanceFilesystemKey struct{}

func withMaintenanceFilesystem(ctx context.Context) context.Context {
	return context.WithValue(ctx, maintenanceFilesystemKey{}, true)
}

func remoteFileUser(ctx context.Context) string {
	if maintenance, _ := ctx.Value(maintenanceFilesystemKey{}).(bool); maintenance {
		return "root"
	}
	return DefaultSandboxExecUser
}
