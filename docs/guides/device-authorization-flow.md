# Device Authorization Flow (RFC 8628)

device_code lifecycle, polling strategy, user_code UX, QR code, TV/IoT/CLI scenarios, and security.

## Overview

The Device Authorization Grant enables devices without a browser (smart TVs, IoT, CLI tools) to obtain tokens by directing the user to authorize on a separate device (phone/laptop).

## Flow

```
┌─────────┐                     ┌──────────┐                    ┌──────────┐
│ Device  │                     │  GGID    │                    │ User's   │
│ (TV/CLI)│                     │  Auth    │                    │ Browser  │
└────┬────┘                     └────┬─────┘                    └────┬─────┘
     │                                │                               │
     │ 1. POST /device_authorization  │                               │
     │───────────────────────────────▶│                               │
     │  {device_code, user_code,      │                               │
     │   verification_uri}            │                               │
     │◀───────────────────────────────│                               │
     │                                │                               │
     │ 2. Display "Visit ggid.dev/    │                               │
     │    device and enter CODE"      │                               │
     │                                │                               │
     │                                │  3. User visits URL + enters  │
     │                                │◀──────────────────────────────│
     │                                │  4. User logs in + approves    │
     │                                │──────────────────────────────▶│
     │                                │                               │
     │ 5. POST /token (polling)       │                               │
     │───────────────────────────────▶│                               │
     │  {error: authorization_pending}│                               │
     │◀───────────────────────────────│                               │
     │                                │                               │
     │ 6. POST /token (polling)       │                               │
     │───────────────────────────────▶│                               │
     │  {access_token, refresh_token} │                               │
     │◀───────────────────────────────│                               │
```

## Step 1: Request Device Code

```bash
POST /api/v1/oauth/device_authorization
Content-Type: application/x-www-form-urlencoded
X-Tenant-ID: <tenant-id>

client_id=client-123
&scope=openid+profile
```

The request is anonymous: the device has no credentials yet. It carries the tenant in the `X-Tenant-ID` header or as a `tenant_id` form field. `/api/v1/oauth/device_authorize` and `/api/v1/oauth/device` are other names of the same endpoint and return the same response.

| Status | `error` | Cause |
|--------|---------|-------|
| 400 | `invalid_client` | `client_id` is unknown in the tenant |
| 400 | `unauthorized_client` | The client is disabled |
| 400 | - | `client_id` missing, or the tenant missing or not a UUID |
| 429 | `too_many_requests` | A rate limit below is exhausted |

### Response

```json
{
  "device_code": "GmRh...long-opaque-code",
  "user_code": "WDJB-MJHQ",
  "verification_uri": "https://auth.ggid.dev/device?tenant_id=<tenant-id>",
  "verification_uri_complete": "https://auth.ggid.dev/device?tenant_id=<tenant-id>&user_code=WDJB-MJHQ",
  "expires_in": 900,
  "interval": 5
}
```

| Field | Description |
|-------|-------------|
| `device_code` | Internal code for token polling (never shown to user) |
| `user_code` | Short code user enters (human-readable) |
| `verification_uri` | URL the user visits to enter the code. It carries the tenant, which the hosted page has no other way of learning |
| `verification_uri_complete` | Same URL with the code filled in, so the user only has to log in and approve (QR code target) |
| `expires_in` | Device code TTL (seconds) |
| `interval` | Minimum seconds between poll requests |

## Step 2: Display to User

### TV Screen

```
┌────────────────────────────────────┐
│         Authorize Your Device       │
│                                    │
│   Visit:  ggid.dev/device          │
│   Enter:  WDJB-MJHQ                │
│                                    │
│   ┌─────────────────────┐          │
│   │   [QR Code Image]    │          │
│   └─────────────────────┘          │
│                                    │
│   Or scan QR code with your phone   │
└────────────────────────────────────┘
```

### CLI

```
$ ggid login
Open this URL in your browser: https://auth.ggid.dev/device?tenant_id=<tenant-id>
And enter the code: WDJB-MJHQ

Waiting for authorization...
```

### QR Code

```python
# Generate QR from verification_uri_complete
import qrcode
img = qrcode.make("https://auth.ggid.dev/device?tenant_id=<tenant-id>&user_code=WDJB-MJHQ")
img.save("device_qr.png")
```

## Step 3: User Authorization

The user opens `verification_uri` (or the complete URL, or the QR code, which opens it with the code already filled in), logs in, and approves or denies. The code is matched without regard to case:

```bash
GET /device?tenant_id=<tenant-id>&user_code=WDJB-MJHQ
# → Hosted page, the code pre-entered:
#   "Smart TV is requesting access to your account.
#    Scopes: openid, profile
#    [Deny]  [Allow]"
```

Both buttons require a signed-in user: the page sends the login's access token with the decision, and the server takes the user from that token, never from the page.

## Step 4: Polling (Token Request)

```bash
POST /api/v1/oauth/token
grant_type=urn:ietf:params:oauth:grant-type:device_code
&device_code=GmRh...
&client_id=client-123
```

### Polling Responses

| Response | Meaning | Action |
|----------|---------|--------|
| 200 `{access_token}` | Approved | Use tokens |
| `authorization_pending` | User hasn't approved yet | Wait `interval` seconds, retry |
| `slow_down` | Polling too fast | Increase interval by 5s |
| `expired_token` | Device code expired | Restart flow |
| `access_denied` | User denied | Stop, show error |
| `invalid_grant` | Bad device_code | Restart flow |

### Polling Implementation

```go
func pollForToken(deviceCode, clientID string, interval int) (*TokenResponse, error) {
    for {
        time.Sleep(time.Duration(interval) * time.Second)

        resp, err := requestToken(deviceCode, clientID)
        if err == nil {
            return resp, nil // Success
        }

        switch resp.Error {
        case "authorization_pending":
            continue // Wait and retry
        case "slow_down":
            interval += 5 // Back off
            continue
        case "expired_token":
            return nil, ErrDeviceCodeExpired
        case "access_denied":
            return nil, ErrAccessDenied
        }
    }
}
```

## User Code Format

| Format | Example |
|--------|---------|
| 8 chars (XXXX-XXXX) | `WDJB-MJHQ` |
| Charset | `BCDFGHJKLMNPQRSTVWXZ` (no vowels, no ambiguous chars) |
| Length | 8 characters |
| Case | Issued uppercase; the lookup ignores case, so the user may type it in any case |
| Hyphen | After 4th char for readability |

### Design Rules

- No vowels → prevents accidental profanity
- No `0/O`, `1/I/S/5` → prevents confusion
- Case-insensitive matching → user can type lowercase
- Auto-uppercase in UI
- Retry if collision with existing code

## Security

### Device Code Binding

```go
// Device code is bound to the client_id
// Only the original client can poll with it
func validateDeviceCode(deviceCode, clientID string) error {
    stored := getDeviceCode(deviceCode)
    if stored.ClientID != clientID {
        return ErrClientMismatch
    }
    return nil
}
```

### Rate Limiting

| Endpoint | Rate | Notes |
|----------|------|-------|
| `POST /api/v1/oauth/device_authorization` | 60 per hour per source address, 1000 per hour per client, 2000 per hour per tenant | Counted per instance in memory; requests from internal addresses are not counted |
| `POST /token` (device poll) | Per `interval` | Slow_down if faster |
| `GET /device` (confirmation page), with every other anonymous request | The gateway's budget for anonymous requests: a burst of 20, then 120 per minute | One bucket per source address |

The per-address budgets need the gateway to know the caller's address. Behind an ingress that does not hand it on, two things change and nothing reports it: every anonymous request from the Internet lands in one bucket, so about 120 requests a minute are shared by everybody; and the device authorization budget per source address is not in effect, because the address the gateway sees is an internal one, which is not counted. The per-client and per-tenant ceilings still apply. Check the deployment before relying on the first column: from one address, the 61st device authorization request within an hour has to answer `429`.

### Phishing Prevention

- User code expires in 15-30 minutes
- Consent screen shows device name (if provided)
- User can deny authorization
- Audit log records device authorization

## Use Cases

### Smart TV

```
TV app → Request device code → Display on TV screen
User → Opens browser → Enters code → Approves
TV app → Polls → Gets tokens → Streams content
```

### CLI Tool

```bash
$ ggid device-login
# Opens browser automatically if possible
# Otherwise shows URL + code
# Polls until authorized
```

### IoT Device

```
Raspberry Pi → Requests device code → Displays on LED panel
User → Enters code in mobile app → Approves
Pi → Gets tokens → Accesses API
```

## Monitoring

| Metric | Alert |
|--------|-------|
| Completion rate (approve/pending) | <50% → UX issue |
| Average time to authorize | >2min → too complex |
| Device code expiry rate | >20% → code too hard to enter |
| Polling rate violations | Spike → misconfigured client |

## See Also

- [OAuth Client Lifecycle](oauth-client-lifecycle.md)
- [OAuth PKCE Deep Dive](oauth-pkce-deep-dive.md)
- [Token Introspection Design](token-introspection-design.md)
- [SDK Integration Guide](sdk-integration-guide.md)
