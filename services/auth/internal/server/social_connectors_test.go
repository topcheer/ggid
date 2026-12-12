package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ggid/ggid/pkg/social"
)

// The connectors listing and its native flag. Native sign-in is registered
// per OAuth client, so the flag is answered for the client a request names
// and says nothing about any other.

type listedConnector struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Native   *bool  `json:"native"`
}

// listing is GET /api/v1/auth/social/connectors on a handler whose tenant
// rows come from the test instead of a database.
type listing struct {
	handler *Handler
	rows    []socialConnectorRow
	err     error
	asked   string
}

func newListing(static ...social.Connector) *listing {
	l := &listing{handler: &Handler{socialReg: social.NewRegistry()}}
	for _, c := range static {
		l.handler.socialReg.Register(c)
	}
	l.handler.socialConnectorLister = func(_ context.Context, _ uuid.UUID, clientID string) ([]socialConnectorRow, error) {
		l.asked = clientID
		return l.rows, l.err
	}
	return l
}

func (l *listing) get(t *testing.T, query string) (int, []listedConnector) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/social/connectors"+query, nil)
	req.Header.Set("X-Tenant-ID", uuid.NewString())
	rr := httptest.NewRecorder()
	l.handler.listSocialConnectors(rr, req)
	var body struct {
		Connectors []listedConnector `json:"connectors"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rr.Body.String(), err)
	}
	return rr.Code, body.Connectors
}

// native answers, for the provider named, whether the flag is present and
// what it says.
func native(t *testing.T, items []listedConnector, provider string) (bool, bool) {
	t.Helper()
	for _, item := range items {
		if item.Provider == provider {
			return item.Native != nil, item.Native != nil && *item.Native
		}
	}
	t.Fatalf("provider %q is not listed: %+v", provider, items)
	return false, false
}

func TestSocialConnectors_NativeIsAnsweredForTheAskingClient(t *testing.T) {
	l := newListing()
	l.rows = []socialConnectorRow{
		{ID: "apple-row", Slug: "apple", Native: true},
		{ID: "google-row", Slug: "google", Native: false},
	}
	code, items := l.get(t, "?client_id=gcid_app")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if l.asked != "gcid_app" {
		t.Errorf("the listing was asked about %q; want gcid_app", l.asked)
	}
	if present, value := native(t, items, "apple"); !present || !value {
		t.Errorf("apple native = present %v, value %v; want the field, true", present, value)
	}
	if present, value := native(t, items, "google"); !present || value {
		t.Errorf("google native = present %v, value %v; want the field, false", present, value)
	}
}

func TestSocialConnectors_AnUnregisteredClientIsAnsweredFalse(t *testing.T) {
	l := newListing()
	l.rows = []socialConnectorRow{{ID: "apple-row", Slug: "apple"}}
	code, items := l.get(t, "?client_id=gcid_other")
	if code != http.StatusOK || len(items) != 1 {
		t.Fatalf("status %d, %d connectors; the connector stays listed either way", code, len(items))
	}
	if present, value := native(t, items, "apple"); !present || value {
		t.Errorf("apple native = present %v, value %v; want the field, false", present, value)
	}
}

func TestSocialConnectors_WithoutAClientTheFieldIsAbsent(t *testing.T) {
	l := newListing()
	l.rows = []socialConnectorRow{{ID: "apple-row", Slug: "apple", Native: true}}
	code, items := l.get(t, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if l.asked != "" {
		t.Errorf("the listing was asked about %q; want no client", l.asked)
	}
	if present, _ := native(t, items, "apple"); present {
		t.Errorf("apple carries a native field with no client named: %+v", items[0])
	}
}

func TestSocialConnectors_TheTenantRowAnswersForAStaticConnectorToo(t *testing.T) {
	l := newListing(social.NewAppleConnector("dev.example.signin", "pre-signed"))
	l.rows = []socialConnectorRow{{ID: "apple-row", Slug: "apple", Native: true}}
	code, items := l.get(t, "?client_id=gcid_app")
	if code != http.StatusOK || len(items) != 1 {
		t.Fatalf("status %d, %d connectors; the static one wins and the row is not repeated", code, len(items))
	}
	if items[0].ID != "apple" {
		t.Errorf("listed id = %q; the static connector's own", items[0].ID)
	}
	if present, value := native(t, items, "apple"); !present || !value {
		t.Errorf("apple native = present %v, value %v; want the field, true", present, value)
	}
}

func TestSocialConnectors_AClientThatIsNotShapedLikeOneIsIgnored(t *testing.T) {
	for _, query := range []string{
		"?client_id=" + strings.Repeat("g", 129),
		"?client_id=gcid+app",
		"?client_id=gcid%20app",
	} {
		l := newListing()
		l.rows = []socialConnectorRow{{ID: "apple-row", Slug: "apple", Native: true}}
		code, items := l.get(t, query)
		if code != http.StatusOK {
			t.Fatalf("%s: status = %d", query, code)
		}
		if present, _ := native(t, items, "apple"); present {
			t.Errorf("%s: apple carries a native field; a client that cannot be one counts as none", query)
		}
	}
}

func TestSocialConnectors_NoDatabaseStillListsTheStaticOnes(t *testing.T) {
	// No database and no lister: the static list alone, as on a dev instance.
	h := &Handler{socialReg: social.NewRegistry()}
	h.socialReg.Register(social.NewGoogleConnector("gid", "x"))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/social/connectors?client_id=gcid_app", nil)
	req.Header.Set("X-Tenant-ID", uuid.NewString())
	rr := httptest.NewRecorder()
	h.listSocialConnectors(rr, req)
	var body struct {
		Connectors []listedConnector `json:"connectors"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusOK || len(body.Connectors) != 1 {
		t.Fatalf("status %d, %d connectors", rr.Code, len(body.Connectors))
	}
	if present, value := native(t, body.Connectors, "google"); !present || value {
		t.Errorf("google native = present %v, value %v; want the field, false", present, value)
	}
}

func TestSocialConnectors_AFailingListingKeepsTheStaticOnes(t *testing.T) {
	l := newListing(social.NewGoogleConnector("gid", "x"))
	l.err = errors.New("database is away")
	l.rows = []socialConnectorRow{{ID: "apple-row", Slug: "apple", Native: true}}
	code, items := l.get(t, "?client_id=gcid_app")
	if code != http.StatusOK || len(items) != 1 || items[0].Provider != "google" {
		t.Fatalf("status %d, items %+v; a failed tenant query is not an error", code, items)
	}
}
