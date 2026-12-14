# Local Kubernetes Deployment (`docker-desktop`)

Deploys `tasks-expressive` into the `tasks-local` namespace on Docker Desktop's built-in Kubernetes cluster using the exact same `bjw-s/app-template` `5.3.0` Helm chart structure as `home-ops`, without requiring Flux, Traefik/Gateway API CRDs, CloudNativePG, or 1Password/ESO.

## Prerequisites

- Docker Desktop Kubernetes enabled (`kubectl --context docker-desktop cluster-info`)
- `helm` v3+
- Local image built as `tasks-expressive:local`:
  ```bash
  docker buildx build --load -t tasks-expressive:local .
  ```
- If Docker Desktop Kubernetes is running in `kind` mode (`desktop-control-plane`), import the image into its containerd so `pullPolicy: Never` can resolve it:
  ```bash
  docker save tasks-expressive:local | docker exec -i desktop-control-plane ctr --namespace k8s.io images import -
  ```

## 1. Deploy Local Postgres & Dev-Bypass Secret

```bash
kubectl --context docker-desktop apply -f deploy/local/postgres.yaml
kubectl --context docker-desktop apply -f deploy/local/secret-dev.yaml
kubectl --context docker-desktop -n tasks-local rollout status deployment/tasks-expressive-db
```

## 2. Install `tasks-expressive` via `bjw-s/app-template` 5.3.0

Matches the `HelmRepository` URL configured in `home-ops/kubernetes/flux/repositories/helm/bjws.yaml` (`https://bjw-s-labs.github.io/helm-charts`):

```bash
helm repo add bjw-s https://bjw-s-labs.github.io/helm-charts
helm repo update bjw-s

helm upgrade --install tasks-expressive bjw-s/app-template \
  --kube-context docker-desktop \
  --namespace tasks-local \
  --version 5.3.0 \
  --values deploy/local/values.yaml \
  --wait
```

## 3. Access Locally

```bash
kubectl --context docker-desktop -n tasks-local port-forward svc/tasks-expressive 8080:80
```

Open [http://localhost:8080](http://localhost:8080). With `secret-dev.yaml`, click **Sign in** (or visit `http://localhost:8080/auth/login?user=alice`) to exercise the full UI and API without an external IdP.

## 4. Test Real Zitadel OIDC Locally (Optional)

1. Copy the template outside the repo so secrets are never committed:
   ```bash
   cp deploy/local/secret-oidc.example.yaml /tmp/tasks-local-oidc.yaml
   ```
2. Fill in `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` (leave `""` for Public PKCE), and a 32+ byte `SESSION_SECRET` (`openssl rand -base64 32`).
3. Ensure `http://localhost:8080/auth/callback` is registered as a Redirect URI on your Zitadel application (with Zitadel's **Development Mode** enabled for non-HTTPS localhost callbacks). Always open the app via `http://localhost:8080` (not `127.0.0.1:8080`) so the `tasks_oidc` cookie host matches `OIDC_REDIRECT_URL`.
4. Replace the dev-bypass Secret and restart the pod:
   ```bash
   kubectl --context docker-desktop replace --force -f /tmp/tasks-local-oidc.yaml
   kubectl --context docker-desktop -n tasks-local rollout restart deployment/tasks-expressive
   kubectl --context docker-desktop -n tasks-local rollout status deployment/tasks-expressive
   ```
   > `replace --force` ensures `DEV_AUTH_BYPASS` is removed cleanly (the app refuses to start if both `DEV_AUTH_BYPASS=true` and `OIDC_ISSUER_URL` are set).

## 5. Teardown

```bash
helm uninstall tasks-expressive --kube-context docker-desktop --namespace tasks-local
kubectl --context docker-desktop delete namespace tasks-local
```
