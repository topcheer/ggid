package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	ggidtenant "github.com/ggid/ggid/pkg/tenant"
	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/ggid/ggid/services/identity/internal/repository"
	"github.com/ggid/ggid/services/identity/internal/service"
)

// (#802 R41) the synchronous import loop must be deadline-bounded: past
// the 15s cap every remaining row is marked "deadline exceeded" (SCIM
// bulk 408 family) and the partial result still reaches the client -
// instead of the gateway's 20s header timeout eating the whole response
// while completed rows silently persisted.
type r802BulkRepo struct {
	repository.UserRepository // embed: CreateUser only; expect ZERO calls
	createCalls               int
}

func (m *r802BulkRepo) CreateUser(ctx context.Context, u *domain.User) error {
	m.createCalls++
	return nil
}

func TestBulkImport_DeadlineMarksRemainingRows_R802(t *testing.T) {
	old := bulkImportTimeout
	bulkImportTimeout = 0 // WithTimeout(ctx, 0): expired at first loop-head check
	defer func() { bulkImportTimeout = old }()

	repo := &r802BulkRepo{}
	h := &HTTPHandler{svc: service.NewIdentityService(repo)}

	body := `{"users":[
		{"email":"a@x.io","password":"pw1"},
		{"email":"b@x.io","password":"pw2"},
		{"password":"pw3"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/identity/users/bulk-import", strings.NewReader(body))
	req.Header.Set("X-Scopes", "tenant:admin")
	req = req.WithContext(ggidtenant.WithContext(req.Context(), &ggidtenant.Context{
		TenantID: uuid.MustParse("550e8400-e29b-41d4-a716-446655440000"),
	}))
	rr := httptest.NewRecorder()
	h.handleBulkImport(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("deadline result must still be 200 with per-row status, got %d: %s", rr.Code, rr.Body.String())
	}
	var res BulkImportResult
	if err := json.Unmarshal(rr.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if res.Imported != 0 {
		t.Fatalf("expired deadline must import nothing, got %d", res.Imported)
	}
	if res.Failed != 3 || len(res.Errors) != 3 {
		t.Fatalf("every row must be marked, got Failed=%d Errors=%d", res.Failed, len(res.Errors))
	}
	for i, e := range res.Errors {
		if !strings.Contains(e.Reason, "deadline exceeded") {
			t.Fatalf("row %d reason must cite deadline, got %q", i, e.Reason)
		}
	}
	if res.Errors[0].Email != "a@x.io" || res.Errors[2].Email != "row_2" {
		t.Fatalf("row identity must survive (email or row_N), got %q / %q", res.Errors[0].Email, res.Errors[2].Email)
	}
	if repo.createCalls != 0 {
		t.Fatalf("expired deadline must not attempt any CreateUser, got %d", repo.createCalls)
	}
}

func TestDetectHashType_Argon2id(t *testing.T) {
	if dt := DetectHashType("argon2id$1$4096$1$salt.hash", ""); dt != "argon2id" {
		t.Errorf("expected argon2id, got %s", dt)
	}
}

func TestDetectHashType_Bcrypt(t *testing.T) {
	if dt := DetectHashType("$2a$10$abc123def456", ""); dt != "bcrypt" {
		t.Errorf("expected bcrypt, got %s", dt)
	}
}

func TestDetectHashType_SSHA(t *testing.T) {
	if dt := DetectHashType("{SSHA}base64datahere", ""); dt != "ssha" {
		t.Errorf("expected ssha, got %s", dt)
	}
}

func TestDetectHashType_Plaintext(t *testing.T) {
	if dt := DetectHashType("shortpw", ""); dt != "plaintext" {
		t.Errorf("expected plaintext, got %s", dt)
	}
}

func TestDetectHashType_Explicit(t *testing.T) {
	// Explicit type must still validate against hash content (R291 fix).
	// Valid bcrypt hash with explicit type returns detected type.
	if dt := DetectHashType("$2a$10$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ012345", "bcrypt"); dt != "bcrypt" {
		t.Errorf("explicit type with matching content should return detected, got %s", dt)
	}
	// Explicit type with non-matching content returns "unknown" (R291 security fix).
	if dt := DetectHashType("somedata", "bcrypt"); dt != "unknown" {
		t.Errorf("explicit type with non-matching content should return unknown, got %s", dt)
	}
}

func TestDetectHashType_Unknown(t *testing.T) {
	if dt := DetectHashType("$unknown$hash$format$1234567890123456", ""); dt != "unknown" {
		t.Errorf("expected unknown, got %s", dt)
	}
}

func TestDetectHashType_UnrecognizedExplicitType(t *testing.T) {
	// R291 fix: attacker passes hash_type="custom" with garbage hash.
	// Must return "unknown" so production check rejects it (not pass through).
	if dt := DetectHashType("garbage_hash_not_real", "custom"); dt != "unknown" {
		t.Errorf("unrecognized explicitType with non-matching content should return unknown, got %s", dt)
	}
}

func TestVerifyMultiHash_NeedsRehash(t *testing.T) {
	// Non-argon2id hashes should flag needsRehash=true.
	_, needsRehash := VerifyMultiHash("password", "$2a$10$abc123def456")
	if !needsRehash {
		t.Error("bcrypt hash should require rehash")
	}
}

// (#802 R46) the role prefetch must dedupe: 10k users sharing one role yield
// a single-element id list (one ANY($1) query), malformed ids are skipped,
// and empty payloads yield no ids so Pool() is never touched.
func TestCollectDistinctRoleIDs_R802(t *testing.T) {
	r1 := "11111111-1111-1111-1111-111111111111"
	r2 := "22222222-2222-2222-2222-222222222222"
	users := []BulkImportUser{
		{Email: "a@x.io", RoleID: r1},
		{Email: "b@x.io", RoleID: r1},        // duplicate
		{Email: "c@x.io", RoleID: r2},
		{Email: "d@x.io", RoleID: "garbage"}, // malformed, skipped
		{Email: "e@x.io"},                    // no role
	}
	ids := collectDistinctRoleIDs(users)
	if len(ids) != 2 {
		t.Fatalf("expected 2 distinct parseable ids, got %d: %v", len(ids), ids)
	}
	got := map[string]bool{}
	for _, id := range ids {
		got[id.String()] = true
	}
	if !got[r1] || !got[r2] {
		t.Fatalf("both distinct ids must survive, got %v", got)
	}
	if all := collectDistinctRoleIDs(nil); len(all) != 0 {
		t.Fatalf("empty payload must yield no ids (Pool untouched), got %v", all)
	}
}
