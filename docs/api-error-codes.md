# API Error Codes

How GGID services report errors over the wire, and how clients should react.

> **Source of truth (#442 R231)**: this document was rewritten to match the
> ACTUAL wire format produced by `pkg/errors` (`WriteSimpleAPIError` /
> `WriteAPIError`) and each service's `writeJSONError` status mapping.
> Earlier revisions documented three code systems (`AUTH_*` uppercase,
> dotted `auth.invalid_credentials`, and a flat top-level envelope) — none
> of which ever appeared on the wire. Codes are the GENERIC lowercase
> snake_case values below; there are no per-service code namespaces.

## Error Response Format

All errors share one nested JSON structure:

```json
{
  "error": {
    "code": "invalid_argument",
    "message": "role key/name must not contain commas"
  }
}
```

- `error.code` — machine-readable, one of the generic codes in the table below.
- `error.message` — human-readable detail (may change between releases; do not parse).

## Generic Error Codes ↔ HTTP Status

| Code | HTTP | Typical cause |
|------|------|---------------|
| `invalid_argument` | 400 | Malformed body, failed validation, bad UUID |
| `unauthenticated` | 401 | Missing/expired/invalid token or credentials |
| `permission_denied` | 403 | Authenticated but lacking role/scope/permission |
| `not_found` | 404 | Resource does not exist (or wrong tenant) |
| `already_exists` | 409 | UNIQUE constraint conflict (e.g. duplicate role key) |
| `resource_exhausted` | 429 | Rate limit exceeded |
| `failed_precondition` | 412 | Request conflicts with current resource state |
| `internal` | 500 | Unexpected server error (check logs) |
| `unavailable` | 502, 503 | Upstream/proxy unavailable |

Services map statuses via `httpStatusToCode` (e.g. policy
`http.go`): 400→`invalid_argument`, 401→`unauthenticated`,
403→`permission_denied`, 404→`not_found`, 409→`already_exists`,
429→`resource_exhausted`.

## Validation Errors (400)

Field-level detail is conveyed in `error.message` (e.g. `"name exceeds 128
characters"`, `"auth_mode must be one of: jwt, oidc, api_key"`). There is no
separate `details[]` array on the wire.

## Per-Service Semantics

The generic codes carry service-specific meaning via HTTP + message.
Representative examples (verified on the wire):

| Service | Trigger | HTTP | Wire code |
|---------|---------|------|-----------|
| policy | Duplicate role key (`UNIQUE (tenant_id, key)`) | 409 | `already_exists` |
| policy | Role ID does not exist | 404 | `not_found` |
| policy | Reserved/comma role key or name | 400 | `invalid_argument` |
| auth | Wrong username or password | 401 | `unauthenticated` |
| auth | Account locked (5+ failed logins) | 423 | see note¹ |
| auth | MFA challenge required | 403 | `permission_denied` |
| identity | Missing/invalid X-Tenant-ID on tenant-scoped route | 400 | `invalid_argument` |
| gateway | Admin scope required (exact-token X-Scopes match failed) | 403 | `permission_denied` |
| oauth | Invalid grant / expired refresh token | 400 | `invalid_argument` |
| any | Unhandled panic (recovered) | 500 | `internal` |

¹ Non-standard statuses (423, 418) fall back to the service's closest
mapping — treat any undocumented status as its 4xx/5xx class, keyed by the
`error.code` above.

## Retry Guidance

| HTTP Status | Retry? | Backoff Strategy |
|-------------|--------|-----------------|
| 400 | No | Fix request |
| 401 | No | Re-authenticate |
| 403 | No | Fix permissions |
| 404 | No | Check resource ID |
| 409 | No | Handle conflict |
| 429 | Yes | Exponential: 1s, 2s, 4s, 8s (max 60s) |
| 500 | Yes | Exponential: 1s, 2s, 4s (max 3 retries) |
| 502, 503 | Yes | Fixed 5s delay (up to 10 retries) |

## References

- [API Reference](./api-reference.md) — Endpoint documentation
- [Rate Limiting](./api-rate-limiting.md) — Rate limit details
- [SDK Guide](./sdk-guide.md) — SDK error handling
