//go:build integration

package db_test

import (
	"context"
	"testing"

	sharedb "gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
)

// TestDropObligationQuantityToleranceMigration verifies 000060 and its inverse.
// 000060 drops fora.reporting_obligations.quantity_tolerance: a usage report is
// never refused for its quantity, so nothing reads a per-obligation tolerance.
// Its down migration restores the column in the shape 000008 created, NOT NULL
// NUMERIC with default 0.20, so a build that reads it works against the
// restored schema. estimated_quantity is untouched either way: the obligation
// keeps the estimate the agent bought under.
//
// The step names an explicit version rather than Steps(-1), so migrations
// stacked on top later do not shift the math.
func TestDropObligationQuantityToleranceMigration(t *testing.T) {
	ctx := context.Background()
	dsn := sharedb.AcquireTestDSN(t, ctx, sharedPG)

	if schemaProbe.HasColumn(t, ctx, dsn, "reporting_obligations", "quantity_tolerance") {
		t.Fatal("after up: fora.reporting_obligations still has the quantity_tolerance column 000060 drops")
	}
	if !schemaProbe.HasColumn(t, ctx, dsn, "reporting_obligations", "estimated_quantity") {
		t.Fatal("after up: fora.reporting_obligations lost the estimated_quantity column 000060 keeps")
	}

	if err := schemaProbe.Migrator(t, dsn).Migrate(59); err != nil {
		t.Fatalf("migrate to version 59 (reverse 000060): %v", err)
	}
	if !schemaProbe.HasColumn(t, ctx, dsn, "reporting_obligations", "quantity_tolerance") {
		t.Fatal("after down 000060: fora.reporting_obligations is missing the restored quantity_tolerance column")
	}
	if !schemaProbe.HasColumnType(t, ctx, dsn, "reporting_obligations", "quantity_tolerance", "numeric") {
		t.Error("after down 000060: quantity_tolerance is not NUMERIC")
	}
	if !schemaProbe.HasColumnNotNull(t, ctx, dsn, "reporting_obligations", "quantity_tolerance") {
		t.Error("after down 000060: quantity_tolerance is nullable")
	}
	if !schemaProbe.HasColumnDefault(t, ctx, dsn, "reporting_obligations", "quantity_tolerance", "0.20") {
		t.Error("after down 000060: quantity_tolerance does not default to 0.20")
	}
}
