-- (#968 R62) Platform-dashboard / global audit list queries sort by
-- created_at across ALL tenants (the platform path has no tenant predicate),
-- but every existing index on audit_events leads with tenant_id / actor_id /
-- action (001_all_up.sql:479-484) - the platform path could not hit any
-- index and degenerated into a full multi-partition Top-N heapsort whose
-- cost grows linearly - and permanently, the table being append-only WORM -
-- with audit volume. Deep OFFSET pages re-scanned the whole range.
--
-- Partitioned parent index: cascades to every monthly partition (PG 11+).
-- Plain CREATE INDEX follows the 003_audit_hash_chain.sql precedent (the
-- migrate runner applies files outside a wrapping transaction).
CREATE INDEX IF NOT EXISTS idx_audit_events_created_at
    ON audit_events (created_at DESC);
