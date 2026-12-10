-- Restore fora.reporting_obligations.quantity_tolerance in the shape 000008
-- created.
--
-- No value is carried back, because the up migration kept none: every row takes
-- the column default, 0.20. A build that reads the column treats that as the
-- 20 percent tolerance it refused reports outside, so rolling back to such a
-- build brings that refusal back with it.

ALTER TABLE fora.reporting_obligations
    ADD COLUMN quantity_tolerance NUMERIC(5,4) NOT NULL DEFAULT 0.20;
