-- Drop fora.reporting_obligations.quantity_tolerance.
--
-- The column held how far a usage report's consumed quantity could stray from
-- the obligation's estimate before the report was refused. The pinned protocol
-- never refuses a usage report for its quantity: the reported quantity is
-- unrestricted, and fora.admin.v1.ReportingPolicy.quantity_tolerance, which the
-- tolerance came from, is deprecated and ignored. The Exchange no longer reads
-- or writes the column, so dropping it loses nothing a reader uses.
--
-- estimated_quantity stays. It records the estimate the agent bought under,
-- beside the quantity it reports, which is what any monitoring of how far
-- reports fall from estimates reads.

ALTER TABLE fora.reporting_obligations
    DROP COLUMN quantity_tolerance;
