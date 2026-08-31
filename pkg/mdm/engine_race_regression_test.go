package mdm

// (#92 R41) Regression: SyncDevices' LastSync write must be synchronized
// with the pointer-sharing getters (GetConnector/ListConnectors return the
// same *Connector that json.Marshal reads concurrently). Run with -race.

import (
	"context"
	"encoding/json"
	"testing"
)

type fakeMDMAdapter92 struct{}

func (f *fakeMDMAdapter92) GetDevices(ctx context.Context) ([]Device, error) {
	return []Device{{ID: "d1", DeviceID: "dev-1"}}, nil
}
func (f *fakeMDMAdapter92) GetCompliance(ctx context.Context, id string) (*Device, error) {
	return &Device{ID: id}, nil
}
func (f *fakeMDMAdapter92) GetPosture(ctx context.Context, id string) (map[string]any, error) {
	return nil, nil
}
func (f *fakeMDMAdapter92) ConnectorType() string { return "fake" }

func TestEngine_SyncDevices_ConcurrentMarshal(t *testing.T) {
	engine := NewEngine(nil) // nil pool: persistDevice no-ops
	conn := engine.AddConnector(ConnectorConfig{Name: "c1", Type: "intune"})
	if conn == nil {
		t.Fatal("connector not created")
	}
	// Swap in a fake adapter (written once, before any concurrent access).
	conn.Adapter = &fakeMDMAdapter92{}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			for _, c := range engine.ListConnectors() {
				if _, err := json.Marshal(c); err != nil {
					t.Errorf("marshal: %v", err)
					return
				}
			}
		}
	}()
	for i := 0; i < 50; i++ {
		if _, err := engine.SyncDevices(context.Background(), "c1"); err != nil {
			t.Fatalf("sync: %v", err)
		}
	}
	<-done
	if conn.LastSync == nil {
		t.Fatal("LastSync should be set after sync")
	}
}
