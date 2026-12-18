package repository

// ChainVerifyQuery reads one tenant's events the way the hash chain covers
// them: the columns of canonicalEventData and nothing else, per tenant, in
// chain order.
//
// The address is read as host(ip_address): the bare text Insert hashes, and
// the form repair-chain and the tamper check read. ip_address::text carries the
// netmask ("/32" even for a full address), so a link that has an address would
// never verify through it.
//
// The identifiers are read as stored. An event that names no actor, or names
// it as the zero UUID, was hashed with what the service held - "" against the
// zero UUID written out - and Insert stored just that: NULL against the zero
// UUID. NULLIF turned the zero UUID into NULL, so such a row read differently
// than it was hashed, and from the first one in a tenant every row after it
// failed verification.
const ChainVerifyQuery = `
	SELECT id, tenant_id, actor_type, actor_id, action,
	       COALESCE(resource_type,''), resource_id, result,
	       COALESCE(host(ip_address),''), COALESCE(prev_hash,''), COALESCE(hash,''), created_at
	FROM audit_events WHERE tenant_id = $1 ORDER BY created_at ASC, id ASC`
