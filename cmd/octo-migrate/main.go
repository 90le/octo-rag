// Command octo-migrate runs the same forward migrations as the server.
// Connection details come from the environment, never command line arguments.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/Tencent/WeKnora/internal/database"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "up" {
		fmt.Fprintln(os.Stderr, "usage: octo-migrate up")
		os.Exit(2)
	}
	dsn := os.Getenv("DB_URL")
	if dsn == "" {
		for _, key := range []string{"DB_HOST", "DB_PORT", "DB_USER", "DB_PASSWORD", "DB_NAME", "DB_SSLMODE"} {
			if os.Getenv(key) == "" {
				fmt.Fprintln(os.Stderr, "missing", key)
				os.Exit(2)
			}
		}
		switch os.Getenv("DB_SSLMODE") {
		case "disable", "require", "verify-ca", "verify-full":
		default:
			fmt.Fprintln(os.Stderr, "unsupported DB_SSLMODE")
			os.Exit(2)
		}
		dsn = database.BuildPostgresURL(os.Getenv("DB_USER"), os.Getenv("DB_PASSWORD"), os.Getenv("DB_HOST"), os.Getenv("DB_PORT"), os.Getenv("DB_NAME"), os.Getenv("DB_SSLMODE"), "")
	}
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		fmt.Fprintln(os.Stderr, "expected a PostgreSQL URL")
		os.Exit(2)
	}
	opts := database.MigrationOptions{StopOnMigrationError: true, MigrationsDir: os.Getenv("MIGRATIONS_DIR")}
	if err := database.RunMigrationsWithOptions(dsn, opts); err != nil {
		fmt.Fprintln(os.Stderr, "migration failed; check version, dirty state and schema before retrying")
		os.Exit(1)
	}
	version, dirty, err := database.GetMigrationVersionWithOptions(dsn, opts)
	if err != nil || dirty || version < 181 {
		fmt.Fprintln(os.Stderr, "migration result not confirmed")
		os.Exit(1)
	}
	fmt.Printf("migration verified: %d|false\n", version)
}
