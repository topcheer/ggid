package server

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// jsonUnmarshalBody decodes a JSON request body into the given interface.
// (#407 R210) enforce the package-wide 1MB body limit here so every
// readJSONBody caller inherits it - the helper previously bypassed the
// MaxBytesReader convention 15+ sibling handlers apply inline.
func jsonUnmarshalBody(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1MB
	return json.NewDecoder(r.Body).Decode(v)
}

// suppress unused import
var _ = fmt.Sprintf
