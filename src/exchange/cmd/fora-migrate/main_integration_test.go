//go:build integration

package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	exchangedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db"
	sordb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/sor/db"
)

// The command runs against one real Postgres that holds both schemas, as an
// operator's run against a deployment does. Version 52 is the last one before
// the seat migrations; stepping to it removes what they added.

func migrateBoth(t *testing.T, dsn string) {
	t.Helper()
	if err := db.Migrate(
		exchangedb.Migrations,
		exchangedb.MigrationsDir,
		dsn,
		exchangedb.MigrationsTable,
		slog.Default(),
	); err != nil {
		t.Fatalf("exchange up: %v", err)
	}
	if err := db.Migrate(sordb.Migrations, sordb.MigrationsDir, dsn, sordb.MigrationsTable, slog.Default()); err != nil {
		t.Fatalf("sor up: %v", err)
	}
}

func runCmd(dsn string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	env := map[string]string{"EXCHANGE_DSN": dsn, "EXCHANGE_SOR_DSN": dsn}
	code := run(args, func(k string) string { return env[k] }, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestStepsDownAndUpAgain(t *testing.T) {
	ctx := context.Background()
	dsn := db.StartPostgres(t, ctx)
	migrateBoth(t, dsn)
	fora := db.SchemaProbe{Schema: "fora"}
	sor := db.SchemaProbe{Schema: "sor"}

	code, out, errOut := runCmd(dsn, "exchange", "--to", "52")
	if code != 0 || !strings.HasSuffix(strings.TrimSpace(out), " to 52") {
		t.Fatalf("exchange down: exit %d, out %q, err %q", code, out, errOut)
	}
	if fora.HasTable(t, ctx, dsn, "agent_registrations") || fora.HasTable(t, ctx, dsn, "one_time_steps") ||
		fora.HasColumn(
			t,
			ctx,
			dsn,
			"tenants",
			"status",
		) || fora.HasColumn(t, ctx, dsn, "transaction_request_claims", "tenant_id") {
		t.Fatal("the seat schema is still there after the down migrations")
	}
	if !fora.HasColumn(t, ctx, dsn, "agents", "billing_ref") {
		t.Fatal("the down migrations removed a column the old release reads")
	}

	code, out, errOut = runCmd(dsn, "sor", "--to", "1")
	if code != 0 || !strings.HasSuffix(strings.TrimSpace(out), " to 1") {
		t.Fatalf("sor down: exit %d, out %q, err %q", code, out, errOut)
	}
	if sor.HasColumn(t, ctx, dsn, "agent_accounts", "tenant_id") {
		t.Fatal("the SoR seat column is still there")
	}

	// The newer release starts again on the stepped-down schema.
	migrateBoth(t, dsn)
	if !fora.HasTable(t, ctx, dsn, "agent_registrations") || !sor.HasColumn(t, ctx, dsn, "agent_accounts", "tenant_id") {
		t.Fatal("the up migrations did not apply again")
	}
}

func TestRefusesToGoUpOrStay(t *testing.T) {
	ctx := context.Background()
	dsn := db.StartPostgres(t, ctx)
	migrateBoth(t, dsn)
	if code, _, _ := runCmd(dsn, "exchange", "--to", "52"); code != 0 {
		t.Fatalf("exchange down: exit %d", code)
	}
	for _, to := range []string{"52", "59"} {
		code, _, errOut := runCmd(dsn, "exchange", "--to", to)
		if code != 1 || !strings.Contains(errOut, db.ErrNotDown.Error()) {
			t.Errorf("--to %s at 52: exit %d, err %q", to, code, errOut)
		}
	}
	// agent_registrations exists only above 52, so a run that went up shows here.
	if (db.SchemaProbe{Schema: "fora"}).HasTable(t, ctx, dsn, "agent_registrations") {
		t.Fatal("a refused run changed the schema")
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"broker", "--to", "1"},
		{"exchange"},
		{"exchange", "--to", "0"},
		{"exchange", "--to", "x"},
		{"exchange", "--to", "1", "extra"},
	} {
		if code, _, _ := runCmd("postgres://unused", args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
	var errOut bytes.Buffer
	if code := run([]string{"sor", "--to", "1"}, func(string) string { return "" }, &bytes.Buffer{}, &errOut); code != 2 ||
		!strings.Contains(errOut.String(), "EXCHANGE_SOR_DSN is required") {
		t.Fatalf("no DSN: exit %d, err %q", code, errOut.String())
	}
}
