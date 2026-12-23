package domain

import "errors"

// ErrSessionNotFound is returned when no session matches the lookup key
// (id or jti). Defined in the domain layer so the repository can return it
// without importing the service package (service -> repository -> domain).
var ErrSessionNotFound = errors.New("session not found")
