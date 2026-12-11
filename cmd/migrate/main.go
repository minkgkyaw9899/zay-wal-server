// Command migrate runs goose migrations with the migration DB user.
// It is a separate binary so the API never holds DDL credentials and
// migrations never run on the request path.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"

	"github.com/pressly/goose/v3"

	"github.com/minkgkyaw9899/zay-wal-server/db/migrations"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 || (args[0] != "up" && args[0] != "down" && args[0] != "status" && args[0] != "reset-down") {
		return fmt.Errorf("usage: migrate up|down|status|reset-down")
	}
	url := os.Getenv("MIGRATE_DATABASE_URL")
	if url == "" {
		return fmt.Errorf("MIGRATE_DATABASE_URL is required")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		return fmt.Errorf("invalid MIGRATE_DATABASE_URL")
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		return fmt.Errorf("cannot connect to the database")
	}
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	ctx := context.Background()
	switch args[0] {
	case "up":
		return goose.UpContext(ctx, db, ".")
	case "down":
		return goose.DownContext(ctx, db, ".")
	case "reset-down": // roll back everything, used to prove Down works
		return goose.DownToContext(ctx, db, ".", 0)
	default:
		return goose.StatusContext(ctx, db, ".")
	}
}
