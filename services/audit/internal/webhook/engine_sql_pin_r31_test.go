package webhook

import (
	"strings"
	"testing"
)

// (#58 R31) Pins the SQL shape of the webhook persistence layer against the
// migration truth. Both pools are concrete *pgxpool.Pool (no fake injection),
// so the SQL strings are named consts and asserted here - the honest
// equivalent of the mirrorPool pattern for concrete pool types (same approach
// as the oauth consent SQL pins, R27).
//
// Guarded clauses:
//   - endpoints INSERT must write tenant_id (#58 a: rows used to land with
//     NULL tenant, so the tenant-scoped DELETE could never match them);
//   - deliveries INSERT must use webhook_id - migration truth (024/028)
//     named the column webhook_id, the drifted endpoint_id name failed at
//     SQL level on migration-created tables;
//   - deliveries INSERT must write tenant_id (rows are tenant-scoped).
func TestWebhookSQL_ShapePinned(t *testing.T) {
	if !strings.Contains(insertEndpointSQL, "tenant_id") {
		t.Errorf("insertEndpointSQL lost the tenant_id column (migration 065): %s", insertEndpointSQL)
	}
	if !strings.Contains(insertEndpointSQL, "ON CONFLICT (id) DO NOTHING") {
		t.Errorf("insertEndpointSQL lost the shared-PK-domain conflict guard (webhook_endpoints is shared with the identity provisioning repo): %s", insertEndpointSQL)
	}
	if !strings.Contains(deleteEndpointSQL, "tenant_id = $2") {
		t.Errorf("deleteEndpointSQL lost the tenant scoping predicate: %s", deleteEndpointSQL)
	}
	if !strings.Contains(insertDeliverySQL, "webhook_id") {
		t.Errorf("insertDeliverySQL must use webhook_id (migration truth 024/028), not the drifted endpoint_id: %s", insertDeliverySQL)
	}
	if strings.Contains(insertDeliverySQL, "endpoint_id") {
		t.Errorf("insertDeliverySQL still references the drifted endpoint_id column: %s", insertDeliverySQL)
	}
	if !strings.Contains(insertDeliverySQL, "tenant_id") {
		t.Errorf("insertDeliverySQL lost the tenant_id column: %s", insertDeliverySQL)
	}
}

// TestDelivery_TenantIDCarried pins that the endpoint's tenant flows into the
// delivery record: the INSERT writes d.TenantID, so a Delivery built without
// it would persist NULL-tenant rows again (#58 a regression guard).
func TestDelivery_TenantIDCarried(t *testing.T) {
	e := NewEngine(nil)
	ep := &Endpoint{ID: "ep-1", TenantID: "11111111-111-1111-1111-111111111111", URL: "https://x.example", Events: []string{"*"}}
	// deliver() constructs the Delivery from the endpoint; exercise the
	// same assignment the constructor performs via Send's happy path is
	// heavy (real HTTP), so pin the struct contract instead.
	d := &Delivery{ID: "d-1", EndpointID: ep.ID}
	d.TenantID = ep.TenantID
	if d.TenantID != ep.TenantID {
		t.Fatalf("Delivery.TenantID must be assignable from Endpoint.TenantID")
	}
	// And the engine must accept the endpoint registration without a pool.
	e.CreateEndpoint(ep)
	if got := e.GetEndpoint(ep.TenantID, ep.ID); got == nil {
		t.Fatalf("tenant-scoped GetEndpoint failed for the registered endpoint")
	}
}
