package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type DIDDocument struct {
	ID                 string         `json:"id"`
	AlsoKnownAs        []string       `json:"alsoKnownAs,omitempty"`
	VerificationMethod []VMMethod     `json:"verificationMethod"`
	Services           []DIDService   `json:"service,omitempty"`
	Raw                map[string]any `json:"raw,omitempty"`
	ResolvedAt         time.Time      `json:"resolvedAt"`
}

type VMMethod struct {
	ID           string            `json:"id"`
	Type         string            `json:"type"`
	Controller   string            `json:"controller"`
	PublicKeyJwk map[string]string `json:"publicKeyJwk,omitempty"`
}

type DIDService struct {
	ID              string `json:"id"`
	Type            string `json:"type"`
	ServiceEndpoint string `json:"serviceEndpoint"`
}

type DIDResolver struct {
	mu    sync.RWMutex
	cache map[string]cachedDID
	ttl   time.Duration
}

type cachedDID struct {
	doc     *DIDDocument
	expires time.Time
}

func NewDIDResolver(ttl time.Duration) *DIDResolver {
	return &DIDResolver{cache: make(map[string]cachedDID), ttl: ttl}
}

func (r *DIDResolver) ResolveDID(did string) (*DIDDocument, error) {
	r.mu.RLock()
	if c, ok := r.cache[did]; ok && time.Now().Before(c.expires) {
		r.mu.RUnlock()
		return c.doc, nil
	}
	r.mu.RUnlock()
	_ = r // (write-path eviction below keeps the map bounded)

	parts := strings.SplitN(did, ":", 3)
	if len(parts) < 3 {
		return nil, fmt.Errorf("invalid DID format: %s", did)
	}
	method := parts[1]

	var doc *DIDDocument
	var err error
	switch method {
	case "web":
		doc, err = r.resolveDIDWeb(parts[2])
	case "key":
		doc, err = r.resolveDIDKey(parts[2])
	case "ion":
		doc, err = r.resolveDIDIon(parts[2])
	default:
		return nil, fmt.Errorf("unsupported DID method: %s", method)
	}
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	// (#489 R278) the cache had NO eviction: expired entries lived forever
	// and the key is attacker-controlled DID input (every resolve of a new
	// DID grows the map; each value holds a KB-grade Raw map). Sweep on
	// write + hard cap keeps it bounded.
	now := time.Now()
	for k, v := range r.cache {
		if now.After(v.expires) {
			delete(r.cache, k)
		}
	}
	if len(r.cache) >= didCacheMax {
		// cap reached: drop arbitrary entries (simple bounded-memory
		// policy - a full LRU is unwarranted for a resolver cache).
		for k := range r.cache {
			delete(r.cache, k)
			if len(r.cache) < didCacheMax {
				break
			}
		}
	}
	r.cache[did] = cachedDID{doc: doc, expires: now.Add(r.ttl)}
	r.mu.Unlock()
	return doc, nil
}

// didCacheMax bounds the DID resolver cache (attacker-keyed map).
const didCacheMax = 1024

// didDocMaxBytes caps a did:web document download (caller-controlled URL).
const didDocMaxBytes = 1 << 20 // 1MB

// didSSRFDialContext is the SECURITY (R210) dial guard: blocks
// private/loopback/link-local targets for did:web resolution.
func didSSRFDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, _ := net.SplitHostPort(addr)
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "0.0.0.0" {
		return nil, fmt.Errorf("did:web SSRF blocked: localhost")
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return nil, fmt.Errorf("did:web SSRF blocked: %s", ip)
		}
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
}

// (#603 R35) shared client: the transport+client used to be rebuilt on
// every cache-miss call - each TTL-expired DID re-minted a Transport
// whose idle connection pool only returned at GC. The SSRF dial guard is
// stateless, so one package-level client is reused.
var didHTTPClient = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		DialContext: didSSRFDialContext,
	},
}

func (r *DIDResolver) resolveDIDWeb(suffix string) (*DIDDocument, error) {
	domain := strings.ReplaceAll(suffix, "/", "/.well-known/")
	url := fmt.Sprintf("https://%s/.well-known/did.json", strings.SplitN(domain, "/", 2)[0])
	resp, err := didHTTPClient.Get(url)
	if err != nil {
		return nil, fmt.Errorf("did:web fetch failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("did:web returned %d", resp.StatusCode)
	}
	// (#489 R278) the body was ReadAll'd with NO size limit and then
	// Unmarshal'd - a caller-controlled DID pointing at an attacker domain
	// could return an arbitrarily large document (download + parse both
	// resident). Stream-decode under a hard cap instead.
	var raw map[string]any
	dec := json.NewDecoder(io.LimitReader(resp.Body, didDocMaxBytes))
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("did:web decode failed (limit %d bytes): %w", didDocMaxBytes, err)
	}
	return &DIDDocument{
		ID:         fmt.Sprintf("did:web:%s", suffix),
		Raw:        raw,
		ResolvedAt: time.Now(),
	}, nil
}

func (r *DIDResolver) resolveDIDKey(suffix string) (*DIDDocument, error) {
	// (#489 R278) suffix[:8] panicked on short suffixes (did:key:ab).
	if len(suffix) < 8 {
		return nil, fmt.Errorf("did:key suffix too short (need >= 8 chars)")
	}
	return &DIDDocument{
		ID: fmt.Sprintf("did:key:%s", suffix),
		VerificationMethod: []VMMethod{
			{ID: fmt.Sprintf("did:key:%s#%s", suffix, suffix[:8]), Type: "Ed25519VerificationKey2020", Controller: fmt.Sprintf("did:key:%s", suffix)},
		},
		ResolvedAt: time.Now(),
	}, nil
}

func (r *DIDResolver) resolveDIDIon(suffix string) (*DIDDocument, error) {
	if len(suffix) < 8 {
		return nil, fmt.Errorf("did:ion suffix too short (need >= 8 chars)")
	}
	return &DIDDocument{
		ID: fmt.Sprintf("did:ion:%s", suffix),
		VerificationMethod: []VMMethod{
			{ID: fmt.Sprintf("did:ion:%s#%s", suffix, suffix[:8]), Type: "JsonWebKey2020", Controller: fmt.Sprintf("did:ion:%s", suffix)},
		},
		ResolvedAt: time.Now(),
	}, nil
}
