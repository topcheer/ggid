package crypto

// (#99 R43) Regression: ListFields must not leak the internal slice alias -
// concurrent RemoveField/RegisterField shift/append the same backing array
// while readers iterate. Run with -race.

import (
	"sync"
	"testing"
)

func TestFieldEncryption_ListFields_ConcurrentMutation(t *testing.T) {
	s := NewFieldEncryptionService(nil)
	s.RegisterField(FieldEncryptionConfig{ID: "f1", TenantID: "t1", TableName: "users", ColumnName: "email"})
	s.RegisterField(FieldEncryptionConfig{ID: "f2", TenantID: "t1", TableName: "users", ColumnName: "phone"})
	s.RegisterField(FieldEncryptionConfig{ID: "f3", TenantID: "t1", TableName: "hr", ColumnName: "ssn"})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			s.RemoveField("t1", "f2")
			s.RegisterField(FieldEncryptionConfig{ID: "f2", TenantID: "t1", TableName: "users", ColumnName: "phone"})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			fields := s.ListFields("t1")
			for _, f := range fields {
				_ = f.ColumnName
			}
		}
	}()
	wg.Wait()

	fields := s.ListFields("t1")
	if len(fields) != 3 {
		t.Fatalf("expected 3 fields after churn, got %d (#99)", len(fields))
	}
}
