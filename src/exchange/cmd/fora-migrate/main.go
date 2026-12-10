// Command fora-migrate puts the Exchange's schema, or the SoR's, back to an
// earlier version by applying the down migrations this binary embeds. The
// Exchange applies its up migrations itself when it starts, and an Exchange
// whose migrations are older than the database's does not start. So to run an
// older release again, the operator first steps the schema down with the image
// of the newer release, the one that holds the down files.
//
//	fora-migrate exchange --to <version>
//	fora-migrate sor --to <version>
//
// It only goes down, and it refuses a dirty schema. Run it while nothing
// writes: a down migration drops what the newer release added, the data in it
// included.
//
// Configuration is environment only:
//
//	EXCHANGE_DSN       the Exchange database (for exchange)
//	EXCHANGE_SOR_DSN   the SoR database (for sor)
//
// Exit: 0 done; 1 the migration failed or was refused; 2 bad usage.
package main

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	exchangedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db"
	sordb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor/db"
)

type target struct {
	env        string
	migrations fs.FS
	dir, table string
}

var targets = map[string]target{
	"exchange": {"EXCHANGE_DSN", exchangedb.Migrations, exchangedb.MigrationsDir, exchangedb.MigrationsTable},
	"sor":      {"EXCHANGE_SOR_DSN", sordb.Migrations, sordb.MigrationsDir, sordb.MigrationsTable},
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	usage := func() int {
		_, _ = fmt.Fprintln(stderr, "usage: fora-migrate exchange|sor --to <version>")
		return 2
	}
	if len(args) == 0 {
		return usage()
	}
	t, ok := targets[args[0]]
	if !ok {
		return usage()
	}
	flags := flag.NewFlagSet("fora-migrate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	to := flags.Uint("to", 0, "the version to step down to")
	if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || *to == 0 {
		return usage()
	}
	dsn := getenv(t.env)
	if dsn == "" {
		_, _ = fmt.Fprintf(stderr, "%s is required\n", t.env)
		return 2
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	from, err := db.MigrateDown(t.migrations, t.dir, dsn, t.table, *to, logger)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", args[0], err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "%s: from %d to %d\n", args[0], from, *to)
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}
