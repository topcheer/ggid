// Package webauthntest provides a software authenticator for tests.
//
// It answers WebAuthn ceremonies the way a platform authenticator does - one
// passkey, ES256, attestation format "none" - so a test can register a real
// passkey and sign in with it, signature and all. The bodies are what a browser
// posts to the registration and authentication finish endpoints.
package webauthntest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"

	"github.com/fxamacker/cbor/v2"
)

// Bits of the authenticator data flags byte.
const (
	flagUserPresent  = 0x01
	flagUserVerified = 0x04
	flagAttested     = 0x40
)

const (
	aaguidLength  = 16 // the AAGUID field of attested credential data
	coordinateLen = 32 // an x or y of a P-256 key, in bytes
)

// ctap2 encodes CBOR the way an authenticator does: CTAP2's canonical form,
// map keys shortest first. The verifier decodes with the matching strictness.
var ctap2, _ = cbor.CTAP2EncOptions().EncMode()

// Authenticator holds one passkey: its private key, its credential id, and a
// counter that goes up by one with every assertion, as a real one does.
type Authenticator struct {
	// Origin is the origin the answers are made for, as a browser's would be.
	// Empty means https:// followed by the relying party id.
	Origin  string
	key     *ecdsa.PrivateKey
	id      []byte
	counter uint32
}

// New makes an authenticator with a fresh passkey.
func New() (*Authenticator, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("webauthntest: make key: %w", err)
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return nil, fmt.Errorf("webauthntest: make credential id: %w", err)
	}
	return &Authenticator{key: key, id: id}, nil
}

// Registration answers a creation ceremony for the relying party rpID and its
// challenge.
func (a *Authenticator) Registration(rpID, challenge string) (string, error) {
	clientData, err := json.Marshal(map[string]any{
		"type":        "webauthn.create",
		"challenge":   challenge,
		"origin":      a.origin(rpID),
		"crossOrigin": false,
	})
	if err != nil {
		return "", err
	}
	publicKey, err := ctap2.Marshal(map[int64]any{
		1:  int64(2),  // kty: EC2
		3:  int64(-7), // alg: ES256
		-1: int64(1),  // crv: P-256
		-2: leftPad(a.key.X.Bytes(), coordinateLen),
		-3: leftPad(a.key.Y.Bytes(), coordinateLen),
	})
	if err != nil {
		return "", err
	}

	// rpIdHash | flags (UP | UV | AT) | signCount | aaguid | credentialIdLength | credentialId | publicKey
	rpIDHash := sha256.Sum256([]byte(rpID))
	authData := append(rpIDHash[:], flagUserPresent|flagUserVerified|flagAttested, 0, 0, 0, 0)
	authData = append(authData, make([]byte, aaguidLength)...)
	var length [2]byte
	binary.BigEndian.PutUint16(length[:], uint16(len(a.id)))
	authData = append(authData, length[:]...)
	authData = append(authData, a.id...)
	authData = append(authData, publicKey...)

	attestation, err := ctap2.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData,
	})
	if err != nil {
		return "", err
	}
	return marshalBody(map[string]any{
		"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
		"attestationObject": base64.RawURLEncoding.EncodeToString(attestation),
	}, a.id, map[string]any{
		"transports": []string{"internal"},
	})
}

// Assertion answers a sign-in ceremony for the relying party rpID and its
// challenge. userHandle is the handle the passkey was made with (a UUID's 16
// bytes), or nil for an assertion that leaves it out.
func (a *Authenticator) Assertion(rpID, challenge string, userHandle []byte) (string, error) {
	clientData, err := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   challenge,
		"origin":      a.origin(rpID),
		"crossOrigin": false,
	})
	if err != nil {
		return "", err
	}
	a.counter++
	rpIDHash := sha256.Sum256([]byte(rpID))
	// rpIdHash | flags (UP | UV) | signCount
	authData := append(rpIDHash[:], flagUserPresent|flagUserVerified, byte(a.counter>>24), byte(a.counter>>16), byte(a.counter>>8), byte(a.counter))

	clientDataHash := sha256.Sum256(clientData)
	// ES256 signs the SHA-256 of authenticatorData || clientDataHash. (Go's
	// SignASN1 takes that digest, not the payload it was made from.)
	digest := sha256.Sum256(append(append([]byte{}, authData...), clientDataHash[:]...))
	signature, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		return "", err
	}
	response := map[string]any{
		"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
		"authenticatorData": base64.RawURLEncoding.EncodeToString(authData),
		"signature":         base64.RawURLEncoding.EncodeToString(signature),
	}
	if len(userHandle) > 0 {
		response["userHandle"] = base64.RawURLEncoding.EncodeToString(userHandle)
	}
	return marshalBody(response, a.id, nil)
}

func marshalBody(response map[string]any, id []byte, extra map[string]any) (string, error) {
	encoded := base64.RawURLEncoding.EncodeToString(id)
	body := map[string]any{
		"id":       encoded,
		"rawId":    encoded,
		"type":     "public-key",
		"response": response,
	}
	for k, v := range extra {
		body[k] = v
	}
	b, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (a *Authenticator) origin(rpID string) string {
	if a.Origin != "" {
		return a.Origin
	}
	return "https://" + rpID
}

func leftPad(b []byte, n int) []byte {
	if len(b) >= n {
		return b
	}
	return append(make([]byte, n-len(b)), b...)
}
