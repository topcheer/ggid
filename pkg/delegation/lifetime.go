// Package delegation holds the cross-service delegation domain constants.
//
// (#533 A2, R31) auth (#177 R70) and identity (#262 R106) each introduced a
// local maxDelegationLifetime const when independently fixing the same
// permanent-delegation hole, and the two values drifted (7d vs 30d). The cap
// now lives here as the single truth; 7 days is the stricter of the two
// drifts, so adopting it only ever tightens.
package delegation

import "time"

// MaxLifetime is the maximum allowed delegation lifetime on every surface
// that creates delegations (auth /api/v1/auth/delegations and identity
// /api/v1/identity/delegations).
const MaxLifetime = 7 * 24 * time.Hour
