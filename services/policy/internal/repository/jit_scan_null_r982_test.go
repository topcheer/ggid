package repository

// (#982 R67) revoked_reason is nullable and every non-revoked row stores
// NULL in it (Create omits the column). scanJITRequest used to scan it into
// a plain string, which makes pgx fail the whole row ("cannot scan NULL into
// *string"), silently killing ListExpired (time-bound privileges never
// revoked), GetByID and List. The fake row below models those exact pgx
// scan semantics positionally.

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

// jitNullReasonRow mimics pgx scan semantics for one jit_requests row.
// dest[14] is revoked_reason: NULL scans into **string as nil, but into
// *string it errors (pgtype/text.go NULL handling).
type jitNullReasonRow struct{ reason *string }

func (row jitNullReasonRow) Scan(dest ...any) error {
	for i, d := range dest {
		if i == 14 {
			switch p := d.(type) {
			case **string:
				*p = row.reason
			case *string:
				if row.reason == nil {
					return fmt.Errorf("cannot scan NULL into *string")
				}
				*p = *row.reason
			default:
				return fmt.Errorf("unexpected dest type %T", d)
			}
			continue
		}
		switch p := d.(type) {
		case *uuid.UUID:
			*p = uuid.MustParse("00000000-0000-0000-0000-000000000001")
		case **uuid.UUID: // nullable columns: NULL is fine
		case *string:
			*p = "active"
		case *int:
			*p = 30
		case *time.Time:
			*p = time.Unix(0, 0).UTC()
		case **time.Time: // nullable columns: NULL is fine
		default:
			return fmt.Errorf("unexpected dest type %T", d)
		}
	}
	return nil
}

func TestScanJITRequest_NullRevokedReason_R982(t *testing.T) {
	// Every pending/active row has revoked_reason = NULL. Pre-fix this
	// failed the entire row; post-fix it must scan cleanly.
	req, err := scanJITRequest(jitNullReasonRow{reason: nil})
	if err != nil {
		t.Fatalf("NULL revoked_reason must scan cleanly, got: %v", err)
	}
	if req == nil || req.RevokedReason != "" {
		t.Fatalf("expected empty RevokedReason, got %+v", req)
	}
}

func TestScanJITRequest_PresentRevokedReason_R982(t *testing.T) {
	reason := "revoked: expired cleanup"
	req, err := scanJITRequest(jitNullReasonRow{reason: &reason})
	if err != nil {
		t.Fatalf("present revoked_reason must scan cleanly, got: %v", err)
	}
	if req == nil || req.RevokedReason != reason {
		t.Fatalf("expected RevokedReason %q, got %+v", reason, req)
	}
}
