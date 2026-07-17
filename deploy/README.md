# Deploying batonboard to AWS EKS

Self-contained deploy assets for running batonboard on an EKS cluster.

```
deploy/
  Dockerfile is at the repo root (single image: Go API + embedded SPA)
  build_k8s.sh            build+push to ECR, then helm install/upgrade
  batonboard/
    chart/                Helm chart (deployment, service, ingress, configmap, hpa, pvc)
    values/values-example.yaml   starting point for your environment's values
```

## What you must replace before deploying

Copy `values/values-example.yaml` to `values/values-<env>.yaml` and fill in
everything marked `REPLACE`:

- ECR image repo (`<ACCOUNT_ID>`), `DB_SERVICE_HOST/USER/PASSWORD`, the public
  `SERVER_URL`/`DASHBOARD_URL` hostname, and the ACM `certificateArn` if you
  enable the ingress.
- `ENCRYPTION_KEY` is optional; without it, per-user integration-token storage
  is disabled (the server boots fine). To enable it, set a base64 key of 32
  bytes: `head -c 32 /dev/urandom | base64`. Prefer a K8s Secret
  (`secretName`) over the ConfigMap for it and the DB password.

## Prerequisites (one-time)

1. **ECR repo** for the image in the target account/region.
2. **RDS MySQL 8.0** reachable from the cluster. The configured user needs
   `CREATE` (the app runs `CREATE DATABASE IF NOT EXISTS batonboard` on boot)
   plus DDL+DML on that database. The app **self-migrates on boot** (creates
   all tables) — there is no separate migration job. MySQL 8.0 is required (the
   schema uses expression column defaults + CHECK constraints). TLS is
   supported (`DB_SERVICE_SSL=true`, `DB_SERVICE_SSL_VERIFY=true`; the Amazon
   RDS CA bundle is embedded in the binary, nothing to mount).
3. **ACM certificate** for the ingress host; **aws-load-balancer-controller**
   installed in the cluster (the ingress uses `ingress.class: alb`).

## Deploy

The `<env>` arg selects `values/values-<env>.yaml`; `NAMESPACE` defaults to the
env name:

```bash
ACCOUNT_ID=123456789012 \
bash deploy/build_k8s.sh deploy <eks-cluster> 1.0.0 <env> us-east-1 <aws-profile>
```

This builds the image, pushes to ECR, and `helm upgrade --install`s the chart
with `appVersion=<VERSION>` into the namespace.

## Notes

- **Singleton**: `replicaCount` must stay 1 — the daemon/dashboard WebSocket
  hub keeps all connections in process memory with no shared bus, so a second
  replica can't see the first's daemons. The chart uses the `Recreate`
  strategy and disables HPA for the same reason.
- **Auth**: email + password (self-registration). The first user registers via
  the login page. `COOKIE_SECURE=true` requires HTTPS (the ALB terminates TLS).
- **WebSockets**: external daemons connect to `wss://<host>/ws/daemon` and the
  dashboard to `wss://<host>/ws/dashboard`. Raise the ALB idle timeout (e.g.
  3600s) so these long-lived connections aren't dropped.
- **Local MySQL parity test** (validates the MySQL DDL without deploying):
  ```bash
  docker run --rm -d -p 3306:3306 -e MYSQL_ROOT_PASSWORD=pw mysql:8
  cd backend-go && DB_SERVICE_HOST=127.0.0.1 DB_SERVICE_USER=root DB_SERVICE_PASSWORD=pw \
    go test ./internal/db -run TestMySQLMigrations -count=1 -v
  ```
