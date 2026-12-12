package repository

// ChainVerifyQuery reads one tenant's events the way the hash chain covers
// them: the columns of canonicalEventData and nothing else, per tenant, in
// chain order.
//
// The address is read as host(ip_address): the bare text Insert hashes, and
// the form repair-chain and the tamper check read. ip_address::text carries the
// netmask ("/32" even for a full address), so a link that has an address would
// never verify through it.
const ChainVerifyQuery = `
	SELECT id, tenant_id, actor_type, NULLIF(actor_id, '00000000-0000-0000-0000-000000000000'), action,
	       COALESCE(resource_type,''), NULLIF(resource_id, '00000000-0000-0000-0000-000000000000'), result,
	       COALESCE(host(ip_address),''), COALESCE(prev_hash,''), COALESCE(hash,''), created_at
	FROM audit_events WHERE tenant_id = $1 ORDER BY created_at ASC, id ASC`
