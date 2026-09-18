package alerting

// (#885 R75) pins: alert rules must be validated at the load boundary -
// threshold<=0 fired on EVERY matching event (alert storm) and window<=0
// either stormed or silenced the rule forever. AddRule keeps plain CRUD
// semantics; the filter lives in cmd/main.go at the load chokepoint.

import (
	"testing"
	"time"
)

func TestValidateAlertRule_R885(t *testing.T) {
	valid := &AlertRule{ID: "r1", Threshold: 3, Window: 5 * time.Minute}
	if err := ValidateAlertRule(valid); err != nil {
		t.Fatalf("valid rule rejected: %v", err)
	}

	for name, rule := range map[string]*AlertRule{
		"zero threshold": {ID: "r", Threshold: 0, Window: time.Minute},
		"neg threshold":  {ID: "r", Threshold: -1, Window: time.Minute},
		"zero window":    {ID: "r", Threshold: 1, Window: 0},
		"neg window":     {ID: "r", Threshold: 1, Window: -time.Minute},
		"empty id":       {ID: "", Threshold: 1, Window: time.Minute},
	} {
		if err := ValidateAlertRule(rule); err == nil {
			t.Errorf("%s must be rejected", name)
		}
	}
	if err := ValidateAlertRule(nil); err == nil {
		t.Error("nil rule must be rejected")
	}
}
