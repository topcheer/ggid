# GGID Helm Chart

## Quick Start

```bash
# Install with defaults
helm install ggid ./deploy/helm/ggid

# Install with custom values
helm install ggid ./deploy/helm/ggid \
  --set global.imageRegistry=registry.example.com \
  --set gateway.replicaCount=3 \
  --set ingress.enabled=true \
  --set ingress.hosts[0].host=iam.example.com

# Use an external database
helm install ggid ./deploy/helm/ggid \
  --set postgresql.enabled=false \
  --set externalDatabase.host=db.internal \
  --set externalDatabase.password=$DB_PASSWORD
```

## Production Checklist

- [ ] Set unique `postgresql.auth.password` and `redis.auth.password`
- [ ] Configure `ingress.enabled=true` with TLS
- [ ] Set `gateway.replicaCount >= 2` for HA
- [ ] Configure `global.storageClass` for persistent volumes
- [ ] Set `imagePullSecrets` for private registries
- [ ] Configure HPA (requires metrics-server)
- [ ] Put every credential in `secretEnv`, never in a service's `env` map

## Environment variables and secrets

Each service takes plain settings from its `env` map. Those render as
literal `value:` entries, so a password placed there ends up in plain text in
the release and in the rendered manifest.

For a variable that must come from a Secret, use the service's `secretEnv`
list. It renders a `secretKeyRef`, so the reference survives `helm upgrade`.
The Secret itself is created out of band - this chart does not manage it.

```yaml
auth:
  env:
    SMTP_HOST: mail.example.com
    SMTP_USER: ggid-noreply
  secretEnv:
    - name: SMTP_PASS
      secretRef:
        name: ggid-smtp      # existing Secret, any namespace-local name
        key: SMTP_PASS
```

## Values

| Key | Default | Description |
|-----|---------|-------------|
| `global.imageRegistry` | `""` | Docker registry override |
| `gateway.replicaCount` | `2` | Gateway pod replicas |
| `gateway.service.type` | `ClusterIP` | Service type |
| `ingress.enabled` | `false` | Enable ingress controller |
| `ingress.hosts[0].host` | `iam.example.com` | Ingress hostname |
| `postgresql.enabled` | `true` | Deploy bundled PostgreSQL |
| `<service>.env` | `{}` | Plain environment variables (literal values) |
| `<service>.secretEnv` | `[]` | Variables sourced from existing Secrets (`secretKeyRef`) |
