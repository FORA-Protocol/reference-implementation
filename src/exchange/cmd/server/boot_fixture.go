package main

import (
	"context"
	"fmt"
	"log/slog"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/service"
)

// applyBootFixture creates the rows the fixture declares that are not stored
// yet, before the Exchange serves anything. A refused fixture stops the boot. A
// stored row whose settings differ from the fixture is kept, with a warning
// naming the settings, because an operator or a product surface may have
// changed it on purpose since the row was created.
func applyBootFixture(ctx context.Context, logger *slog.Logger, b tenantBoot) error {
	if b.fixture == nil {
		return nil
	}
	svc := service.NewBootFixtureServiceFromPool(b.pool, b.queries, b.keys)
	report, err := svc.Apply(ctx, *b.fixture)
	if err != nil {
		return fmt.Errorf("EXCHANGE_BOOT_FIXTURE_FILE %s: %w", b.fixture.Path, err)
	}
	for _, d := range report.Drift {
		logger.Warn("boot fixture: a stored row differs from the fixture; the stored values are kept",
			"row", d.Row, "fields", d.Fields)
	}
	logger.Info("boot fixture applied",
		"path", b.fixture.Path, "created", report.Created, "kept", len(report.Kept), "drifted", len(report.Drift))
	return nil
}
