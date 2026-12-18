#!/bin/bash
# End to end, on real services: connectors per app
# (docs/design/social-connectors-per-app.md).
#
# What it needs:
#   - identity, auth and gateway built from the repository into $E2E_OUT/bin
#     (cd services/<svc> && go build -o $E2E_OUT/bin/<svc> ./cmd/);
#   - a throwaway PostgreSQL built from deploy/migrations, with 085 applied,
#     reachable at E2E_DB_URL and - for the seeding and the checks - through
#     `docker exec $E2E_PG_CONTAINER psql` (the database name there is ggid_test);
#   - Docker for a throwaway Redis, and python3 with the cryptography package
#     to sign the administrator tokens with the key pair the services generate.
#
# The tenants and their apps are seeded with SQL; everything about the
# connectors goes through HTTP over the gateway: the management API with
# administrator tokens, the listing and the sign-in start as the public calls
# they are. Everything started or seeded here is removed on exit.
#
# Example, with the database of a container started for the purpose:
#   docker run -d --name ggid-cpa-pg -e POSTGRES_PASSWORD=test -e POSTGRES_DB=ggid_test \ #     -p 127.0.0.1:55432:5432 postgres:16
#   docker cp deploy/migrate.sh ggid-cpa-pg:/migrate.sh && docker cp deploy/migrations ggid-cpa-pg:/migrations
#   docker exec ggid-cpa-pg sh -c 'cd / && bash migrate.sh "postgres://postgres:test@127.0.0.1:5432/ggid_test?sslmode=disable"'
#   ./e2e-connectors-per-app.sh
set -u
OUT=${E2E_OUT:-/tmp/ggid-cpa}                       # holds bin/ (identity, auth, gateway built from the repository), keys/ and run/
PG_CONTAINER=${E2E_PG_CONTAINER:-ggid-cpa-pg}     # a PostgreSQL container built from deploy/migrations, reached with docker exec
REDIS_PORT=${E2E_REDIS_PORT:-26379}
ID_PORT=${E2E_IDENTITY_PORT:-28081}; GW_PORT=${E2E_GATEWAY_PORT:-28080}; AUTH_PORT=${E2E_AUTH_PORT:-29001}
ID_GRPC_PORT=${E2E_IDENTITY_GRPC_PORT:-25051}; AUTH_GRPC_PORT=${E2E_AUTH_GRPC_PORT:-25052}
DB=${E2E_DB_URL:-postgres://postgres:test@127.0.0.1:55432/ggid_test?sslmode=disable}
ID=http://127.0.0.1:$ID_PORT    # identity, as the gateway reaches it
GW=http://127.0.0.1:$GW_PORT    # the gateway
ENC_KEY=1111111111111111111111111111111111111111111111111111111111111111
PASS=0; FAIL=0

say()  { printf '\n== %s\n' "$*"; }
ok()   { PASS=$((PASS+1)); echo "  PASS  $*"; }
bad()  { FAIL=$((FAIL+1)); echo "  FAIL  $*"; }
# has "what" "haystack": PASS when the haystack holds the what, FAIL otherwise.
has() { if printf '%s' "$2" | grep -q -F -- "$1"; then ok "$3"; else bad "$3 (got: $(printf '%s' "$2" | head -c 300))"; fi; }
lacks() { if printf '%s' "$2" | grep -q -F -- "$1"; then bad "$3 (found '$1' in: $(printf '%s' "$2" | head -c 300))"; else ok "$3"; fi; }
sql()  { docker exec "$PG_CONTAINER" psql -U postgres -d ggid_test -At -v ON_ERROR_STOP=1 -c "$1"; }

PIDS=()
cleanup() {
  for p in "${PIDS[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null; done
  sleep 1
  for p in "${PIDS[@]:-}"; do [ -n "$p" ] && kill -9 "$p" 2>/dev/null; done
  docker rm -f ggid-cpa-redis >/dev/null 2>&1
  if [ -n "${T:-}" ]; then
    sql "DELETE FROM client_idp_configs WHERE tenant_id IN ('$T','$T2'); DELETE FROM tenant_idp_configs WHERE tenant_id IN ('$T','$T2'); DELETE FROM oauth_clients WHERE tenant_id = '$T'; DELETE FROM tenants WHERE id IN ('$T','$T2');" >/dev/null 2>&1
  fi
}
trap cleanup EXIT

say "starting"
docker rm -f ggid-cpa-redis >/dev/null 2>&1
docker run -d --name ggid-cpa-redis -p 127.0.0.1:$REDIS_PORT:6379 redis:7-alpine >/dev/null || { echo "redis did not start"; exit 1; }
rm -f "$OUT"/keys/*
T=$(uuidgen | tr 'A-Z' 'a-z'); T2=$(uuidgen | tr 'A-Z' 'a-z')
sql "INSERT INTO tenants (id, name, slug) VALUES ('$T', 'cpa-e2e-$T', 'cpa-e2e-$T'), ('$T2', 'cpa-e2e-$T2', 'cpa-e2e-$T2');
     INSERT INTO oauth_clients (tenant_id, client_id, name) VALUES ('$T', 'gcid_app_a', 'A'), ('$T', 'gcid_app_b', 'B'), ('$T', 'gcid_app_c', 'C');" >/dev/null || { echo "seeding failed"; exit 1; }

common=(GGID_ENV=dev GGID_DEV_MODE=true DATABASE_URL="$DB" GGID_ENCRYPTION_KEY="$ENC_KEY"
        JWT_PRIVATE_KEY_PATH="$OUT/keys/rsa_private.pem" JWT_PUBLIC_KEY_PATH="$OUT/keys/rsa_public.pem"
        INTERNAL_AUTH_SECRET=e2e-internal-secret REDIS_ADDR=127.0.0.1:$REDIS_PORT)
cd "$OUT/run"
env "${common[@]}" "$OUT/bin/identity" --http-addr=":$ID_PORT" --grpc-addr=":$ID_GRPC_PORT" > "$OUT/run/identity.log" 2>&1 & PIDS+=($!)
env "${common[@]}" AUTH_HTTP_ADDR=":$AUTH_PORT" AUTH_GRPC_ADDR=":$AUTH_GRPC_PORT" IDENTITY_SERVICE_URL="$ID" CONSOLE_BASE_URL=https://console.ggid.dev GGID_ALLOWED_REDIRECT_DOMAINS=console.ggid.dev,app.example "$OUT/bin/auth" > "$OUT/run/auth.log" 2>&1 & PIDS+=($!)
for i in $(seq 1 40); do
  a=$(curl -s -o /dev/null -w '%{http_code}' "$ID/healthz"); b=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:$AUTH_PORT/healthz)
  [ "$a" = 200 ] && [ "$b" = 200 ] && break; sleep 0.5
done
# The limiter is widened for this run only: the scenario makes many calls from one address.
env "${common[@]}" GATEWAY_RATE_LIMIT_TOKENS=100000 GATEWAY_RATE_LIMIT_REFILL=1000 GATEWAY_ADDR=":$GW_PORT" AUTH_SERVICE_URL=http://127.0.0.1:$AUTH_PORT USERS_SERVICE_URL="$ID" "$OUT/bin/gateway" > "$OUT/run/gateway.log" 2>&1 & PIDS+=($!)
for i in $(seq 1 40); do c=$(curl -s -o /dev/null -w '%{http_code}' "$GW/healthz"); { [ "$c" = 200 ] || [ "$c" = 404 ] || [ "$c" = 405 ]; } && break; sleep 0.5; done
echo "  health after ${i} polls: identity $a, auth $b, gateway $c"
for f in identity auth gateway; do
  grep -i -E "fatal|panic" "$OUT/run/$f.log" | head -n 2 | sed "s/^/  [$f log] /"
done
[ "$a" = 200 ] && [ "$b" = 200 ] && { [ "$c" = 200 ] || [ "$c" = 404 ] || [ "$c" = 405 ]; } || { echo "services did not come up"; tail -n 15 "$OUT"/run/*.log; exit 1; }

# Tokens signed with the key pair the services generated for this run (dev
# mode), carrying the admin scope: what the gateway verifies before it calls
# identity with the headers identity trusts. The key is read from the path the
# services wrote it to; its contents are never printed.
mint() { # tenant scopes
  E2E_KEY_PATH="$OUT/keys/rsa_private.pem" python3 - "$1" "$2" <<'PYM'
import base64, json, os, sys, time, uuid
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import padding
key = serialization.load_pem_private_key(open(os.environ['E2E_KEY_PATH'], 'rb').read(), None)
b64 = lambda b: base64.urlsafe_b64encode(b).rstrip(b'=').decode()
now = int(time.time())
header = b64(json.dumps({"alg": "RS256", "typ": "JWT"}).encode())
claims = {"iss": "ggid-e2e", "sub": str(uuid.uuid4()), "tenant_id": sys.argv[1], "scopes": sys.argv[2].split(","),
          "roles": ["Administrator"], "email": "e2e@example.com", "iat": now, "exp": now + 3600, "jti": str(uuid.uuid4())}
signing_input = f"{header}.{b64(json.dumps(claims).encode())}"
sig = key.sign(signing_input.encode(), padding.PKCS1v15(), hashes.SHA256())
print(f"{signing_input}.{b64(sig)}")
PYM
}
TOKEN=$(mint "$T" platform:admin)
TOKEN2=$(mint "$T2" tenant:admin)
[ -n "$TOKEN" ] && [ -n "$TOKEN2" ] || { echo "could not sign the tokens"; exit 1; }

# The management API through the gateway, as an administrator of the tenant.
admin() { # method path body
  curl -s -w '\n%{http_code}' -X "$1" "$GW$2" -H 'Content-Type: application/json' -H "Authorization: Bearer $TOKEN" -H "X-Tenant-ID: $T" ${3:+-d "$3"}
}
list() { # client_id ("" for none)
  curl -s "$GW/api/v1/auth/social/connectors?tenant_id=$T&client_id=$1"
}
# start signs in with Google for a client and answers the status and the Location.
start() { # client_id ("-" for the legacy flow without one)
  local q="tenant_id=$T&state=s1&nonce=n1&scope=openid&redirect_uri=https://app.example/cb&code_challenge=E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM&code_challenge_method=S256"
  if [ "$1" = "-" ]; then q="tenant_id=$T&redirect_uri=https://console.ggid.dev/auth/callback"; else q="$q&client_id=$1"; fi
  curl -s -o "$OUT/start.body" -w '%{http_code} %{redirect_url}' "$GW/api/v1/auth/social/google?$q"
}
# scope_of client provider: the scope the listing gives a provider through the gateway.
scope_of() { list "$1" | python3 -c 'import sys,json
cs = json.load(sys.stdin).get("connectors", [])
print(next((c.get("scope","-") for c in cs if c.get("provider") == sys.argv[1]), "absent"))' "$2"; }

say "1. the tenant keeps its own connector (the API as it was)"
r=$(admin POST "/api/v1/tenants/$T/idp-config" '{"idp_type":"oidc","name":"google","config_json":{"client_id":"TENANT-GOOGLE","client_secret":"tenant-secret"}}')
has '"name":"google"' "$r" "tenant-level create answers the entry"
has '201' "$(printf '%s' "$r" | tail -n 1)" "tenant-level create is 201"
lacks 'tenant-secret' "$r" "the tenant-level answer holds no secret"

say "2. an app owns a connector for the provider"
r=$(admin POST "/api/v1/tenants/$T/clients/gcid_app_a/idp-config" '{"idp_type":"oidc","name":"google","config_json":{"client_id":"APP-A-GOOGLE","client_secret":"app-a-secret"}}')
has '201' "$(printf '%s' "$r" | tail -n 1)" "create for the app is 201"
has '"client_id":"gcid_app_a"' "$r" "the answer names the app"
has '"has_secrets":true' "$r" "the answer says a secret is stored"
lacks 'app-a-secret' "$r" "the answer holds no secret"
A_ID=$(printf '%s' "$r" | head -n 1 | python3 -c 'import sys,json; print(json.load(sys.stdin).get("id",""))' 2>/dev/null)
[ -n "$A_ID" ] && ok "the entry has an id" || bad "no id in the answer"

say "3. another app owns one that is switched off"
r=$(admin POST "/api/v1/tenants/$T/clients/gcid_app_b/idp-config" '{"idp_type":"oidc","name":"google","enabled":false,"config_json":{}}')
has '201' "$(printf '%s' "$r" | tail -n 1)" "create switched off is 201"
has '"enabled":false' "$r" "the answer says it is off"
B_ID=$(printf '%s' "$r" | head -n 1 | python3 -c 'import sys,json; print(json.load(sys.stdin).get("id",""))' 2>/dev/null)

say "4. what the management API refuses"
r=$(admin POST "/api/v1/tenants/$T/clients/gcid_nobody/idp-config" '{"name":"google","config_json":{}}')
has '404' "$(printf '%s' "$r" | tail -n 1)" "an app the tenant does not have is 404"
r=$(admin POST "/api/v1/tenants/$T/clients/gcid_app_a/idp-config" '{"name":"Google","config_json":{}}')
has '409' "$(printf '%s' "$r" | tail -n 1)" "a second entry for the provider is 409"
r=$(curl -s -o /dev/null -w '%{http_code}' "$GW/api/v1/tenants/$T/clients/gcid_app_a/idp-config" -H "X-Tenant-ID: $T")
has '401' "$r" "a caller without a token is 401"
if [ -n "$A_ID" ]; then
  r=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "$GW/api/v1/tenants/$T/clients/gcid_app_a/idp-config/$A_ID" -H "Authorization: Bearer $TOKEN2" -H "X-Tenant-ID: $T2")
  has '403' "$r" "another tenant's administrator cannot delete it (403)"
fi

say "5. the tenant's own list is not touched by the apps'"
r=$(curl -s "$GW/api/v1/tenants/$T/idp-config" -H "Authorization: Bearer $TOKEN" -H "X-Tenant-ID: $T")
has '"count":1' "$r" "the tenant's list holds exactly its one entry"

say "6. the listing through the gateway answers the connector each app would use"
[ "$(scope_of gcid_app_a google)" = client ] && ok "app A: its own (scope client)" || bad "app A: scope $(scope_of gcid_app_a google)"
[ "$(scope_of gcid_app_b google)" = absent ] && ok "app B: switched off, so Google is not offered" || bad "app B: scope $(scope_of gcid_app_b google)"
[ "$(scope_of gcid_app_c google)" = tenant ] && ok "app C (owns none): the tenant's (scope tenant)" || bad "app C: scope $(scope_of gcid_app_c google)"
[ "$(scope_of "" google)" = tenant ] && ok "no app named: the tenant's (scope tenant)" || bad "no app: scope $(scope_of '' google)"
n=$(list "" | python3 -c 'import sys,json; print(len(json.load(sys.stdin).get("connectors", [])))')
[ "$n" = 1 ] && ok "no app named: one connector, as before" || bad "no app named: $n connectors"

say "7. the sign-in start goes to the provider with the connector of the app"
r=$(start gcid_app_a);      has 'client_id=APP-A-GOOGLE' "$r" "app A starts with its own Google client"; has '302' "$r" "app A is redirected"
r=$(start gcid_app_b);      has '404' "$r" "app B is refused (switched off)"; has 'switched off for this app' "$(cat "$OUT/start.body")" "app B is told it is switched off for this app"
r=$(start gcid_app_c);      has 'client_id=TENANT-GOOGLE' "$r" "app C starts with the tenant's Google client"
r=$(start -);               has 'client_id=TENANT-GOOGLE' "$r" "the flow without an app starts with the tenant's Google client"

say "8. switching off and removing fall back to the tenant's connector"
if [ -n "$A_ID" ]; then
  r=$(admin PUT "/api/v1/tenants/$T/clients/gcid_app_a/idp-config/$A_ID" '{"enabled":false}')
  has '200' "$(printf '%s' "$r" | tail -n 1)" "switch off is 200"
  [ "$(scope_of gcid_app_a google)" = absent ] && ok "app A switched off: Google is not offered to it" || bad "after off: scope $(scope_of gcid_app_a google)"
  r=$(start gcid_app_a); has '404' "$r" "app A switched off is refused at the start"
  r=$(admin PUT "/api/v1/tenants/$T/clients/gcid_app_a/idp-config/$A_ID" '{"enabled":true}')
  has '200' "$(printf '%s' "$r" | tail -n 1)" "switch on again is 200"
  has '"has_secrets":true' "$r" "switching kept the stored secret"
  r=$(start gcid_app_a); has 'client_id=APP-A-GOOGLE' "$r" "app A uses its own again"
  r=$(admin DELETE "/api/v1/tenants/$T/clients/gcid_app_a/idp-config/$A_ID" '')
  has '204' "$(printf '%s' "$r" | tail -n 1)" "delete is 204"
  [ "$(scope_of gcid_app_a google)" = tenant ] && ok "app A after delete: the tenant's" || bad "after delete: scope $(scope_of gcid_app_a google)"
  r=$(start gcid_app_a); has 'client_id=TENANT-GOOGLE' "$r" "app A starts with the tenant's Google client again"
fi
r=$(start gcid_app_c); has 'client_id=TENANT-GOOGLE' "$r" "app C never changed"

say "9. the secret is sealed at rest"
cnt=$(sql "SELECT count(*) FROM client_idp_configs WHERE tenant_id = '$T'")
[ "$cnt" = 1 ] && ok "one app entry remains (app B's), app A's is gone" || bad "client_idp_configs rows for the tenant: $cnt"
sealed=$(sql "SELECT config_json->>'client_secret' FROM tenant_idp_configs WHERE tenant_id = '$T' AND name = 'google'")
case "$sealed" in enc:*) ok "the tenant's secret is sealed in the database";; *) bad "tenant secret not sealed: $sealed";; esac

say "10. removing an app removes its connectors (the database's cascade)"
sql "INSERT INTO client_idp_configs (tenant_id, client_id, idp_type, name, config_json, enabled) VALUES ('$T','gcid_app_b','oidc','github','{}',true)" >/dev/null
before=$(sql "SELECT count(*) FROM client_idp_configs WHERE client_id = 'gcid_app_b'")
sql "DELETE FROM oauth_clients WHERE tenant_id = '$T' AND client_id = 'gcid_app_b'" >/dev/null
after=$(sql "SELECT count(*) FROM client_idp_configs WHERE client_id = 'gcid_app_b'")
[ "$before" = 2 ] && [ "$after" = 0 ] && ok "deleting the app removed its $before entries" || bad "cascade: before $before, after $after"

printf '\n==== %s passed, %s failed ====\n' "$PASS" "$FAIL"
[ "$FAIL" = 0 ]
