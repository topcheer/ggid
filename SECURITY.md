# Security Policy

## Supported Versions

| Version | Supported          |
| ------- | ------------------ |
| 1.0.x   | :white_check_mark: |

## Reporting a Vulnerability

We take the security of GGID seriously. If you believe you have found a security vulnerability, please report it to us as described below.

**Please do NOT report security vulnerabilities through public GitHub issues.**

Instead, report them via one of:

1. **GitHub Security Advisories** — use the "Report a vulnerability" button under the Security tab of this repository
2. **Email** — send details to the maintainers (see repository owner contact in the GitHub organization profile)

Include the following information where possible:

- Type of issue (e.g. buffer overflow, SQL injection, or cross-site scripting)
- Full paths of source file(s) related to the manifestation of the issue
- The location of the affected source code (tag/branch/commit or direct URL)
- Any special configuration required to reproduce the issue
- Step-by-step instructions to reproduce the issue
- Proof-of-concept or exploit code (if possible)
- Impact of the issue, including how an attacker might exploit it

You should receive a response within 72 hours. If for some reason you do not, please follow up via another channel.

## Preferred Languages

We prefer all communications in English or Chinese (Simplified).

## Scope

GGID is a large codebase. The following areas are in scope:

- Authentication and authorization flows (OAuth 2.1, SAML, SCIM, WebAuthn)
- Multi-tenant isolation (tenant_id enforcement across all services)
- Token lifecycle (issuance, refresh, revocation, device flow)
- Cryptographic operations (password hashing, TOTP secret encryption, JWT signing)
- Gateway middleware chain (rate limiting, RBAC, CORS, CSRF)

Out of scope:

- Vulnerabilities in third-party dependencies not reachable through GGID code paths
- Attacks requiring physical access to infrastructure
- Social engineering
- DoS via resource exhaustion on single-node deployments without configured limits

## Security Hardening

See [deploy/PRODUCTION.md](deploy/PRODUCTION.md) for production hardening guidance, including:

- TLS configuration
- Secret management (secretKeyRef patterns)
- Internal service authentication (GGID_INTERNAL_SECRET)
- Rate limiting and body size limits
