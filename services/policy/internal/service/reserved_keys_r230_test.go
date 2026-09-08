package service

import "testing"

// (#441 R230) the four underscore variants must be rejected at the SERVICE
// layer so the gRPC path (which skips http checks) cannot mint them.
func TestReservedKeys_ServiceLayerCoversUnderscoreVariants(t *testing.T) {
	svc := &RoleService{}
	for _, key := range []string{"superadmin", "super_admin", "platform_admin", "tenant_admin", "platform:admin"} {
		if err := svc.validateReservedKey(key); err == nil {
			t.Fatalf("key %q must be reserved at service layer (#441)", key)
		}
	}
	// (#441 sa-83) commas rejected at service layer for the gRPC path too
	if err := svc.validateCommaFree("auditor,platform:admin", "n"); err == nil {
		t.Fatalf("comma key must be rejected at service layer (#441)")
	}

	// (#441 sa-83) commas rejected at service layer for the gRPC path too
	if err := svc.validateCommaFree("auditor,platform:admin", "n"); err == nil {
		t.Fatalf("comma key must be rejected at service layer (#441)")
	}

	// ordinary keys stay creatable
	for _, key := range []string{"auditor", "helpdesk_lvl1", "read-only"} {
		if err := svc.validateReservedKey(key); err != nil {
			t.Fatalf("key %q must NOT be reserved (#441): %v", key, err)
		}
	}
}
