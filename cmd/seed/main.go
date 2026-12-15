// Command seed inserts fake dev users and spaces. Local only: it refuses any other APP_ENV and is not built into the prod image.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/minkgkyaw9899/zay-wal-server/internal/devseed"
	"github.com/minkgkyaw9899/zay-wal-server/internal/features/auth/adapter/crypto"
	"github.com/minkgkyaw9899/zay-wal-server/internal/platform/postgres"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func run() error {
	env := os.Getenv("APP_ENV")
	if env != "local" {
		return devseed.ErrNotLocal
	}
	url := os.Getenv("DATABASE_URL")
	pw := os.Getenv("SEED_PASSWORD")
	if url == "" || pw == "" {
		return fmt.Errorf("DATABASE_URL and SEED_PASSWORD are required")
	}
	if err := devseed.CheckTarget(url); err != nil {
		return err
	}
	ctx := context.Background()
	db, err := postgres.Open(ctx, url)
	if err != nil {
		return err
	}
	defer db.Close()
	res, err := devseed.Run(ctx, db, crypto.NewArgon2id(1), env, pw, time.Now().UTC())
	if err != nil {
		return err
	}
	fmt.Printf("seed ok: %d users, %d spaces, %d memberships, %d ledger rows added (0 means already seeded)\n", res.Users, res.Spaces, res.Memberships, res.Entries)
	return nil
}
