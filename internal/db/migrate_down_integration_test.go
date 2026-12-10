//go:build integration

package db_test

import (
	"errors"
	"log/slog"
	"testing"
	"testing/fstest"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
)

// A migration that fails part way leaves the schema dirty at its version.
// MigrateDown refuses to step from there and changes nothing.
func TestMigrateDownRefusesADirtySchema(t *testing.T) {
	ctx := t.Context()
	dsn := db.StartPostgres(t, ctx)
	set := fstest.MapFS{
		"m/1_a.up.sql":   {Data: []byte("CREATE TABLE public.step_a (id int);")},
		"m/1_a.down.sql": {Data: []byte("DROP TABLE public.step_a;")},
		"m/2_b.up.sql":   {Data: []byte("CREATE TABLE public.step_b (id int); SELECT no_such_function();")},
		"m/2_b.down.sql": {Data: []byte("DROP TABLE public.step_b;")},
	}
	if err := db.Migrate(set, "m", dsn, "schema_migrations_dirty", slog.Default()); err == nil {
		t.Fatal("the failing migration applied")
	}
	from, err := db.MigrateDown(set, "m", dsn, "schema_migrations_dirty", 1, slog.Default())
	if !errors.Is(err, db.ErrDirty) || from != 2 {
		t.Fatalf("from %d, err %v; want from 2 and ErrDirty", from, err)
	}
	if !(db.SchemaProbe{Schema: "public"}).HasTable(t, ctx, dsn, "step_a") {
		t.Fatal("the refused run changed the schema")
	}
}
