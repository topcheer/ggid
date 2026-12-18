package service

// Device authorization limits. (#850 R57) the limit check used to run in its
// own critical section, bracketing the GetClientByID DB round-trip: N
// concurrent CreateDeviceAuthorization calls all saw the budget unspent and
// all wrote. The check and the store write are one critical section.
//
// r263 moved the budget from the client to the source address. The old cap
// of 10 per client per hour bounded concurrent user logins, not abuse: every
// device of an integration shares one client_id, so the eleventh user of the
// hour was refused for the whole client.

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

const limitClient = "limit-client"

// resetDeviceCodeStore empties the package-level device code store, which
// every test of the package shares.
func resetDeviceCodeStore() {
	deviceCodeMu.Lock()
	deviceCodeStore = make(map[string]*DeviceCodeInfo)
	userCodeIndex = make(map[string]string)
	deviceCodeMu.Unlock()
}

func newDeviceLimitService(t *testing.T) *OAuthService {
	t.Helper()
	repo := newMockClientRepo()
	svc := NewOAuthService(repo, newMockCodeRepo(), &mockTokenRepo{}, newMockKeyProvider(), "https://test.ggid.dev")
	seedDeviceClientID(t, repo, limitClient)
	resetDeviceCodeStore()
	t.Cleanup(resetDeviceCodeStore)
	return svc
}

// createDevice requests one authorization for the tenant under test, from ip.
func createDevice(svc *OAuthService, ip string) error {
	_, err := svc.CreateDeviceAuthorization(&DeviceAuthorizationRequest{
		TenantID: testTenantID,
		ClientID: limitClient,
		ClientIP: ip,
	})
	return err
}

// seedDeviceCode puts an entry straight into the store, as a request an hour
// ago would have.
func seedDeviceCode(code string, createdAt time.Time) {
	deviceCodeMu.Lock()
	defer deviceCodeMu.Unlock()
	info := &DeviceCodeInfo{
		DeviceCode: code,
		UserCode:   "SEED-" + code,
		ClientID:   limitClient,
		TenantID:   testTenantID,
		Status:     "pending",
		CreatedAt:  createdAt,
		ExpiresAt:  createdAt.Add(15 * time.Minute),
	}
	deviceCodeStore[code] = info
	userCodeIndex[info.UserCode] = code
}

// One public address spends its own budget and no other's.
func TestDeviceAuthorization_PerAddressBudget(t *testing.T) {
	svc := newDeviceLimitService(t)

	for i := 0; i < DeviceAuthPerIPHour; i++ {
		if err := createDevice(svc, "203.0.113.10"); err != nil {
			t.Fatalf("request %d from the address must succeed, got: %v", i+1, err)
		}
	}
	if err := createDevice(svc, "203.0.113.10"); !errors.Is(err, ErrDeviceRateLimited) {
		t.Fatalf("request %d from the address must be rate limited, got: %v", DeviceAuthPerIPHour+1, err)
	}
	if err := createDevice(svc, "203.0.113.11"); err != nil {
		t.Fatalf("another address has a budget of its own, got: %v", err)
	}
}

// The users of one shared client do not eat each other's budget. This is the
// regression of the old 10-per-client cap.
func TestDeviceAuthorization_UsersOfOneClientDoNotShareABudget(t *testing.T) {
	svc := newDeviceLimitService(t)

	for i := 0; i < 25; i++ {
		if err := createDevice(svc, fmt.Sprintf("198.51.100.%d", i)); err != nil {
			t.Fatalf("user %d of the shared client must get a code, got: %v", i+1, err)
		}
	}
}

// A private address is an in-cluster caller, or a gateway that could not
// resolve a client address; giving it a budget would put every public client
// back onto one small budget.
func TestDeviceAuthorization_PrivateAddressHasNoBudgetOfItsOwn(t *testing.T) {
	svc := newDeviceLimitService(t)

	for i := 0; i < DeviceAuthPerIPHour+5; i++ {
		if err := createDevice(svc, "10.42.0.250"); err != nil {
			t.Fatalf("request %d from a private address must not be rate limited, got: %v", i+1, err)
		}
	}
}

// The per-client ceiling still bounds the store: once the client spent it,
// another address changes nothing. (The per-tenant ceiling is the same
// count one level up and is not exercised separately - it would need 2000
// seeded entries.)
func TestDeviceAuthorization_ClientCeiling(t *testing.T) {
	svc := newDeviceLimitService(t)
	now := time.Now()
	for i := 0; i < deviceAuthPerClientHour; i++ {
		seedDeviceCode(fmt.Sprintf("seeded-%04d", i), now)
	}

	err := createDevice(svc, "203.0.113.10")
	if !errors.Is(err, ErrDeviceRateLimited) {
		t.Fatalf("a client that spent its ceiling must be refused, got: %v", err)
	}
	if err := createDevice(svc, "203.0.113.11"); !errors.Is(err, ErrDeviceRateLimited) {
		t.Fatalf("the refusal is the client's, so another address changes nothing, got: %v", err)
	}
}

// Entries past their expiry are dropped when the next request arrives: most
// device codes are never polled to the end, and nothing else removed them.
func TestDeviceAuthorization_ExpiredCodesAreSwept(t *testing.T) {
	svc := newDeviceLimitService(t)
	now := time.Now()
	seedDeviceCode("expired-code", now.Add(-time.Hour))
	seedDeviceCode("live-code", now)

	if err := createDevice(svc, "203.0.113.10"); err != nil {
		t.Fatalf("create: %v", err)
	}
	deviceCodeMu.RLock()
	_, expiredKept := deviceCodeStore["expired-code"]
	_, indexKept := userCodeIndex["SEED-expired-code"]
	_, liveKept := deviceCodeStore["live-code"]
	deviceCodeMu.RUnlock()
	if expiredKept || indexKept {
		t.Fatal("an expired device code must be swept from the store and its user code from the index")
	}
	if !liveKept {
		t.Fatal("a code that has not expired must stay")
	}
}

// Concurrent requests for one address get exactly the rest of its budget.
func TestDeviceAuthorization_ConcurrentRequestsCannotOverspend(t *testing.T) {
	svc := newDeviceLimitService(t)
	const left = 7
	for i := 0; i < DeviceAuthPerIPHour-left; i++ {
		if err := createDevice(svc, "203.0.113.10"); err != nil {
			t.Fatalf("prefill %d: %v", i+1, err)
		}
	}

	var mu sync.Mutex
	accepted := 0
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := createDevice(svc, "203.0.113.10")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				accepted++
			case !errors.Is(err, ErrDeviceRateLimited):
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if accepted != left {
		t.Fatalf("exactly %d of the concurrent requests may be accepted, got %d", left, accepted)
	}
}
