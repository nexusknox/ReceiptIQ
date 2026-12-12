// Command migrate applies or rolls back ReceiptIQ database migrations.
//
//	go run ./cmd/migrate up       apply all pending migrations
//	go run ./cmd/migrate down     roll back the most recent migration
//	go run ./cmd/migrate status   list migrations and whether they are applied
//
// Only DATABASE_URL is required. A .env file in the working directory is
// loaded for local development.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nexusknox/receiptiq/internal/config"
	"github.com/nexusknox/receiptiq/internal/database"
	"github.com/nexusknox/receiptiq/migrations"
)

const usage = "usage: migrate up|down|status"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 {
		return errors.New(usage)
	}
	action := args[0]
	if action != "up" && action != "down" && action != "status" {
		return fmt.Errorf("unknown action %q; %s", action, usage)
	}

	if err := config.LoadDotEnv(".env"); err != nil && !errors.Is(err, config.ErrNoEnvFile) {
		return err
	}
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := database.Open(ctx, database.Options{DSN: dsn, MaxOpenConns: 2, MaxIdleConns: 1})
	if err != nil {
		return err
	}
	defer db.Close()

	m, err := database.NewMigrator(db, migrations.FS)
	if err != nil {
		return err
	}

	switch action {
	case "up":
		applied, err := m.Up(ctx)
		if err != nil {
			return err
		}
		if len(applied) == 0 {
			fmt.Println("database is up to date")
		}
		for _, mig := range applied {
			fmt.Printf("applied %04d_%s\n", mig.Version, mig.Name)
		}
	case "down":
		mig, err := m.Down(ctx)
		if err != nil {
			return err
		}
		if mig == nil {
			fmt.Println("nothing to roll back")
		} else {
			fmt.Printf("rolled back %04d_%s\n", mig.Version, mig.Name)
		}
	case "status":
		status, err := m.Status(ctx)
		if err != nil {
			return err
		}
		for _, s := range status {
			state := "pending"
			if s.AppliedAt != nil {
				state = "applied " + s.AppliedAt.Format(time.RFC3339)
			}
			fmt.Printf("%04d_%-30s %s\n", s.Version, s.Name, state)
		}
	}
	return nil
}
