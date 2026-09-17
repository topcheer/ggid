package server

import (
	"testing"

	"github.com/google/uuid"
)

func TestEvaluatePosture_AllCompliant(t *testing.T) {
	dp := &DevicePosture{
		Checks: map[string]any{
			"disk_encrypted":      true,
			"screen_lock_enabled": true,
			"antivirus_active":    true,
			"firewall_enabled":    true,
			"os_up_to_date":       true,
			"jailbroken":          false,
			"managed":             true,
		},
	}
	evaluatePosture(dp)
	if dp.ComplianceScore != 100 {
		t.Errorf("expected score 100, got %d", dp.ComplianceScore)
	}
	if !dp.Compliant {
		t.Error("should be compliant")
	}
	if dp.TrustLevel != "trusted" {
		t.Errorf("expected trusted, got %s", dp.TrustLevel)
	}
}

func TestEvaluatePosture_Jailbroken(t *testing.T) {
	dp := &DevicePosture{
		Checks: map[string]any{
			"disk_encrypted":   true,
			"antivirus_active": true,
			"os_up_to_date":    true,
			"jailbroken":       true, // critical fail
			"managed":          true,
		},
	}
	evaluatePosture(dp)
	if dp.Compliant {
		t.Error("jailbroken device should not be compliant")
	}
	if dp.TrustLevel != "untrusted" {
		t.Errorf("expected untrusted, got %s", dp.TrustLevel)
	}
}

func TestEvaluatePosture_NoEncryption(t *testing.T) {
	dp := &DevicePosture{
		Checks: map[string]any{
			"disk_encrypted":   false, // critical fail
			"antivirus_active": true,
			"os_up_to_date":    true,
			"jailbroken":       false,
		},
	}
	evaluatePosture(dp)
	if dp.Compliant {
		t.Error("unencrypted disk should not be compliant")
	}
}

func TestEvaluatePosture_EmptyChecks(t *testing.T) {
	dp := &DevicePosture{Checks: map[string]any{}}
	evaluatePosture(dp)
	if dp.ComplianceScore != 0 {
		t.Errorf("empty checks should have score 0, got %d", dp.ComplianceScore)
	}
	if dp.Compliant {
		t.Error("empty checks should not be compliant")
	}
}

func TestEvaluatePosture_PartialCompliance(t *testing.T) {
	dp := &DevicePosture{
		Checks: map[string]any{
			"disk_encrypted":      true,
			"screen_lock_enabled": true,
			"jailbroken":          false,
			// missing: antivirus, os_update, firewall, managed
		},
	}
	evaluatePosture(dp)
	if dp.ComplianceScore >= 85 {
		t.Errorf("partial compliance should be < 85, got %d", dp.ComplianceScore)
	}
	if dp.ComplianceScore < 30 {
		t.Errorf("3 checks should give >= 30, got %d", dp.ComplianceScore)
	}
}

func TestDevicePostureRepo_NilPool(t *testing.T) {
	repo := newDevicePostureRepo(nil, nil)
	dp, err := repo.GetByDevice(nil, uuid.New(), "dev-1")
	if err != nil {
		t.Fatalf("nil pool should not error: %v", err)
	}
	if dp != nil {
		t.Error("nil pool should return nil posture")
	}
}

// (#840 R55) the CAEP device-compliance-change event must carry the
// compliance flip (esp. compliant=false for stolen/jailbroken devices) -
// downstream CAEP consumers key off it.
func TestCAEPComplianceEvent_R840(t *testing.T) {
	tenantID, actorID := uuid.New(), uuid.New()
	owner := uuid.New()

	// Security-relevant direction: non-compliant flip must be visible.
	dp := &DevicePosture{
		DeviceID:        "dev-jailbroken",
		Compliant:       false,
		ComplianceScore: 40,
		TrustLevel:      "untrusted",
		UserID:          &owner,
	}
	ev := caepComplianceEvent(dp, "dev-jailbroken", tenantID, actorID)
	if ev.Action != "device.posture_compliance_change" {
		t.Errorf("action: got %q", ev.Action)
	}
	if ev.TenantID != tenantID || ev.ActorID != actorID {
		t.Errorf("tenant/actor not bound: %v/%v", ev.TenantID, ev.ActorID)
	}
	if ev.ResourceType != "device" || ev.ResourceName != "dev-jailbroken" {
		t.Errorf("resource: %q/%q", ev.ResourceType, ev.ResourceName)
	}
	if ev.Metadata["compliant"] != false {
		t.Errorf("compliant flip must be false, metadata=%v", ev.Metadata)
	}
	if ev.Metadata["trust_level"] != "untrusted" || ev.Metadata["device_id"] != "dev-jailbroken" {
		t.Errorf("metadata drift: %v", ev.Metadata)
	}
	if ev.Metadata["device_user_id"] != owner.String() {
		t.Errorf("device owner must ride along, metadata=%v", ev.Metadata)
	}

	// Compliant direction + no owner: no device_user_id key.
	dpOK := &DevicePosture{DeviceID: "dev-ok", Compliant: true, ComplianceScore: 100, TrustLevel: "trusted"}
	evOK := caepComplianceEvent(dpOK, "dev-ok", tenantID, actorID)
	if evOK.Metadata["compliant"] != true {
		t.Errorf("compliant=true expected, metadata=%v", evOK.Metadata)
	}
	if _, present := evOK.Metadata["device_user_id"]; present {
		t.Errorf("no owner: device_user_id must be absent, metadata=%v", evOK.Metadata)
	}
}
