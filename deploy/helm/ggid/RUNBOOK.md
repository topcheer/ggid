# GGID Operations Runbook

Object names (production k3s, verified 2026-12-08): the Helm release `ggid` and the chart name
`ggid` give every service workload the prefix `ggid-ggid-` (`deploy/ggid-ggid-gateway`,
Service `ggid-ggid-auth`); infrastructure keeps the plain release name (`sts/ggid-postgresql`,
`deploy/ggid-redis`, Service `ggid-postgresql`).

## Deployment

### Install (first time)
```bash
# Development
helm install ggid ./deploy/helm/ggid -f deploy/helm/ggid/values-dev.yaml

# Staging
helm install ggid ./deploy/helm/ggid -f deploy/helm/ggid/values-staging.yaml

# Production (set secrets!)
helm install ggid ./deploy/helm/ggid -f deploy/helm/ggid/values-prod.yaml \
  --set jwt.secret=$(openssl rand -hex 32) \
  --set postgresql.auth.password=$(openssl rand -hex 16) \
  --set config.passwordPepper=$(openssl rand -hex 32) \
  --set config.auditHashSecret=$(openssl rand -hex 32)
```

### Upgrade
```bash
# Pull latest, build new images, then:
helm upgrade ggid ./deploy/helm/ggid -f deploy/helm/ggid/values-prod.yaml

# Verify rollout:
kubectl rollout status deployment/ggid-ggid-gateway -n ggid
kubectl rollout status deployment/ggid-ggid-auth -n ggid
```

`helm` is not on the PATH of the ops login on the prod host (checked 2026-12-08): run the Helm
commands in this runbook from a host that has `helm` and the cluster kubeconfig. Images pinned
with `kubectl set image` (see Image Rollback) are not recorded in the Helm release, so the next
`helm upgrade` re-applies the tags from the values file — bump them there first.

## Rollback

### Helm Rollback
```bash
# List revisions
helm history ggid -n ggid

# Rollback to previous revision
helm rollback ggid 0 -n ggid

# Rollback to specific revision
helm rollback ggid <REVISION> -n ggid
```

### Image Rollback (per-service)
```bash
# Pin a specific image tag for rollback. Release "ggid" + chart "ggid" => the
# deployments are ggid-ggid-<svc>; images live in the private ghcr.io/topcheer
# namespace and are tagged r<NNN>-<desc>-<sha>.
kubectl set image deployment/ggid-ggid-gateway gateway=ghcr.io/topcheer/ggid/gateway:<PREVIOUS_TAG> -n ggid
kubectl rollout status deployment/ggid-ggid-gateway -n ggid

kubectl set image deployment/ggid-ggid-oauth oauth=ghcr.io/topcheer/ggid/oauth:<PREVIOUS_TAG> -n ggid
kubectl rollout status deployment/ggid-ggid-oauth -n ggid
```

### Database Rollback (migrations)
Migrations are forward-only: `deploy/migrations/*.sql` has no `*_down.sql`. The
`ggid-ggid-db-migrate` Helm hook job applies them after install/upgrade and they are tracked in
`schema_migrations`. There is no automated down migration: undoing one means writing the reverse
SQL by hand or restoring a backup.

```bash
# See which migration versions are applied
kubectl exec -n ggid sts/ggid-postgresql -- psql -U ggid -d ggid -c \
  "SELECT version, applied_at FROM schema_migrations ORDER BY version DESC LIMIT 10;"

# WARNING: A hand-written rollback can cause data loss. Always backup first:
kubectl exec -n ggid sts/ggid-postgresql -- pg_dump -U ggid ggid > backup_$(date +%Y%m%d).sql
```

## Scaling

### Manual Scaling
```bash
# Scale a single service
kubectl scale deployment ggid-ggid-gateway --replicas=5 -n ggid
kubectl scale deployment ggid-ggid-auth --replicas=4 -n ggid

# Scale all services at once
for svc in gateway auth identity oauth policy audit; do
  kubectl scale deployment ggid-ggid-$svc --replicas=4 -n ggid
done
```

### Autoscaling (HPA)
```bash
# Check HPA status
kubectl get hpa -n ggid

# Adjust HPA limits
kubectl autoscale deployment ggid-ggid-gateway --min=3 --max=20 --cpu-percent=60 -n ggid
```

### Database Connection Scaling
```bash
# Check PostgreSQL connection count
kubectl exec -n ggid sts/ggid-postgresql -- psql -U ggid -d ggid -c \
  "SELECT count(*), state FROM pg_stat_activity GROUP BY state;"

# Increase max_connections (requires restart)
kubectl exec -n ggid sts/ggid-postgresql -- psql -U ggid -d ggid -c \
  "ALTER SYSTEM SET max_connections = '500';"
kubectl rollout restart statefulset/ggid-postgresql -n ggid
```

## Troubleshooting

### Service Down
```bash
# 1. Check pod status
kubectl get pods -n ggid --no-headers | grep -v Running

# 2. Check pod logs
kubectl logs -n ggid <POD_NAME> -c <CONTAINER> --tail=50

# 3. Check service connectivity
# Workloads carry the Helm release prefix (<release>-ggid-<service>). On a
# service's direct port only /healthz is exempt from internal auth; /healthz/live
# answers 403 there. Plain HTTP on purpose: it is the in-cluster service DNS the
# kube probes themselves use (httpGet), never a public endpoint.
kubectl exec -n ggid deploy/ggid-ggid-gateway -- curl -s http://ggid-ggid-auth:9001/healthz

# 4. Check database connectivity
# Run it from the postgres pod: the service images do not ship pg_isready.
kubectl exec -n ggid sts/ggid-postgresql -- pg_isready -U ggid
```

### Login Failures (Credential Sync)
```bash
# Symptom: admin login returns invalid_grant after auth pod restart
# Cause: bootstrap credential hash race condition
# Fix: reset password hash
HASH=$(go run -mod=mod ./scripts/gen_hash.go)
kubectl exec -n ggid sts/ggid-postgresql -- psql -U ggid -d ggid -c \
  "UPDATE credentials SET secret = '$HASH' WHERE identifier = 'admin';"
```

### RBAC Permission Issues
```bash
# The dynamic RBAC resolver is always compiled in and falls back to the
# hardcoded prefix list when it has no data. Its rules come from
# role_route_permissions. Startup log lines are rotated away on a
# long-running pod, so check the data, not the log (0 rows = no dynamic
# rule can match and the static prefix logic decides):
kubectl exec -n ggid sts/ggid-postgresql -- psql -U ggid -d ggid -c \
  "SELECT count(*) FROM role_route_permissions;"

# Flush the Redis copy of the route snapshot (rbacCacheKey in
# services/gateway/internal/middleware/rbac_dynamic.go). The memory and
# Redis copies both expire after 60s and the services normally propagate
# permission changes over the ggid:rbac:invalidate pub/sub channel — a
# manual flush is only immediate together with the restart below.
kubectl exec -n ggid deploy/ggid-redis -- redis-cli DEL rbac:routes:v2:all

# Restart gateway to drop the in-memory copy
kubectl rollout restart deployment/ggid-ggid-gateway -n ggid
```

## Backup & Restore

### Database Backup
```bash
# Full backup
kubectl exec -n ggid sts/ggid-postgresql -- pg_dump -U ggid ggid | gzip > ggid_$(date +%Y%m%d_%H%M).sql.gz

# Restore
gunzip -c ggid_20260723_1200.sql.gz | kubectl exec -i -n ggid sts/ggid-postgresql -- psql -U ggid -d ggid
```

> **Warning:** let the dump run to the end. Never truncate the pipe (`| head`) and never
> let the `kubectl exec` side disappear mid-dump: `pg_dump` is then left orphaned inside
> the postgres pod, blocked on a full stdout pipe, holding an `ACCESS SHARE` lock on every
> table and an old snapshot for as long as it lives. The identity service runs
> `ALTER TABLE ... ADD COLUMN IF NOT EXISTS` at startup, so a new identity pod hangs on
> that lock, never opens :8080 and is killed by the liveness probe (seen 2026-12-08: a
> 3.5 h old orphan blocked a rollout; no data was affected). Check with
> `select pid, state, backend_start from pg_stat_activity where application_name='pg_dump';`
> and end a stuck one with `select pg_terminate_backend(<pid>);`, then `kill` the leftover
> `pg_dump` process in the pod.

### Redis Backup
```bash
kubectl exec -n ggid deploy/ggid-redis -- redis-cli SAVE
kubectl cp ggid/<REDIS_POD>:/data/dump.rdb ./redis_backup_$(date +%Y%m%d).rdb
```

## Health Checks

The commands in this section were verified on the production k3s cluster (2026-12-08, run as
written).

```bash
# 1. Readiness as Kubernetes sees it: works for every service and needs no
#    shell inside the image
kubectl get pods -n ggid -o custom-columns='POD:.metadata.name,READY:.status.containerStatuses[*].ready,RESTARTS:.status.containerStatuses[*].restartCount'

# 2. Through the ingress (served by the gateway): the public health surface
curl -s https://auth.ggid.dev/healthz/live    # {"status":"alive"}
curl -s https://auth.ggid.dev/readyz          # {"status":"healthy"}
# /healthz/deep is NOT routed through the ingress (404). /readyz is the
# public readiness check; there is no public dependency-level deep check.

# 3. Direct port inside a pod. Each service listens on its own port and only
#    /healthz skips internal auth (/healthz/live -> 403). curl ships in the
#    auth and oauth images; for the others use step 1.
kubectl exec -n ggid deploy/ggid-ggid-auth  -- curl -s http://localhost:9001/healthz   # {"status":"ok"}
kubectl exec -n ggid deploy/ggid-ggid-oauth -- curl -s http://localhost:9005/healthz   # {"status":"ok"}
# ports: gateway 8080, identity 8080, org 8071, policy 8070, audit 8072
# (the gateway's direct port answers 403 on every health path; use step 2)
```
