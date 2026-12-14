// Command migrate applies or inspects the versioned PostgreSQL schema.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/zelodroid/control-plane/internal/db"
)

func main() {
	direction := flag.String("direction", "up", "up, down, status, version or reset")
	databaseURL := flag.String("database-url", os.Getenv("ZELODROID_DATABASE_URL"), "PostgreSQL connection URL (defaults to ZELODROID_DATABASE_URL)")
	flag.Parse()

	if *databaseURL == "" {
		fmt.Fprintln(os.Stderr, "fatal: ZELODROID_DATABASE_URL or -database-url is required")
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := db.Migrate(ctx, *databaseURL, *direction); err != nil {
		fmt.Fprintln(os.Stderr, "migration failed:", err)
		os.Exit(1)
	}
}
