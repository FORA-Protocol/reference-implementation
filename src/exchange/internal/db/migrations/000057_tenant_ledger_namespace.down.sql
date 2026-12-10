-- Removes the seat's ledger namespace: the insert trigger and its function,
-- the unique index, then the column with its CHECK.
--
-- The Exchange's one-time step current_seat_ledger_namespace sets the current
-- seat's namespace and is recorded in fora.one_time_steps, which survives this
-- down migration. Its record describes the column this migration drops, so it
-- goes with it: otherwise a second upgrade would add the column back NULL and
-- the Exchange would skip the step, leaving the current seat with no namespace.
-- No other record is touched.

DROP TRIGGER trg_tenants_default_ledger_namespace ON fora.tenants;

DROP FUNCTION fora.default_tenant_ledger_namespace();

DROP INDEX fora.tenants_ledger_namespace_key;

ALTER TABLE fora.tenants DROP COLUMN ledger_namespace;

DELETE FROM fora.one_time_steps WHERE name = 'current_seat_ledger_namespace';
