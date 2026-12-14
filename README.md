# Tasks Expressive

A self-hosted, multi-user Google Tasks replacement with a Material 3 Expressive + Gemini Ambient interface, built as a single static Go binary for ARM64/AMD64 Kubernetes (K3s) clusters managed with FluxCD.

## Architecture

- **Single Container / Single Binary**: Go (`net/http` + `pgx/v5` + embedded `goose/v3` migrations) serving both the REST API and all frontend assets via `//go:embed` (zero external CDN requests at runtime — Tailwind CSS is precompiled and fonts are self-hosted).
- **UI & Design System**: Material 3 Expressive tokens, 4-seed Dynamic Color switcher (`Frost`, `Sage`, `Terracotta`, `Iris`), Light/Dark mode, floating ambient orbs with frosted translucency toggle, List & Kanban Board views, Detail Inspector, Focus Mode Pomodoro overlay, and optimistic UI with Undo snackbar.
- **Database**: PostgreSQL 17 (CloudNativePG compatible) with `users`, `task_lists`, `tasks`, `subtasks`, and `sessions` tables strictly scoped by authenticated user (`sub` claim).
- **Authentication**: Standard OpenID Connect (OIDC) Authorization Code Flow with PKCE (`S256`), compatible with any compliant IdP (Authentik, Authelia, Keycloak, Pocket ID, Zitadel, Google, Okta, etc.). Supports both public PKCE clients and confidential Web clients.
- **Runtime**: Non-root `gcr.io/distroless/static-debian12:nonroot` (`65532:65532`), `readOnlyRootFilesystem: true`, dropped Linux capabilities, and Cilium Gateway API (`HTTPRoute`).

## Local Development

### 1. Start PostgreSQL

```bash
docker compose up -d
```

### 2. Run Locally with Dev Auth Bypass (No OIDC Provider Required)

`DEV_AUTH_BYPASS=true` is an opt-in local development mode that refuses to start if `OIDC_ISSUER_URL` is configured. It lets you sign in via `/auth/login` (or `/auth/login?user=alice` / `/auth/login?user=bob` to test multi-user isolation) using real PostgreSQL sessions and CSRF protection:

```bash
DATABASE_URL="postgres://tasks:tasks_dev_password@127.0.0.1:5432/tasks?sslmode=disable" \
SESSION_SECRET="dev-only-secret-change-me-at-least-32-bytes-long" \
COOKIE_SECURE=false \
DEV_AUTH_BYPASS=true \
go run ./cmd/server
```

Open <http://localhost:8080>.

### 3. Run Tests

```bash
# Unit & HTTP tests (includes an in-process mock OIDC provider with PKCE/JWKS verification)
go test -race ./...

# Including PostgreSQL-backed store integration tests
TEST_DATABASE_URL="postgres://tasks:tasks_dev_password@127.0.0.1:5432/tasks?sslmode=disable" \
go test -race ./...
```

### 4. Rebuild Tailwind CSS (Optional)

Prebuilt CSS is committed to `web/css/tailwind.css` so `go build` / `go test` work immediately without Node. If you modify utility classes in `web/`:

```bash
cd web/build
npm install
npm run build
```

## OIDC Provider Setup

Configure an OIDC application in your identity provider (e.g., Authentik, Authelia, Keycloak, Pocket ID, Zitadel, Google, Okta):

- **Grant Type**: Authorization Code with **PKCE (`S256`)**
- **Client Type**:
  - **Public client (recommended)**: Leave `OIDC_CLIENT_SECRET` empty (`""`).
  - **Confidential client**: Set `OIDC_CLIENT_SECRET` to your provider's client secret.
- **Scopes**: `openid profile email` (customizable via `OIDC_SCOPES`)
- **Redirect URI**: `https://tasks.ironstone.casa/auth/callback` (add `https://tasks.damacus.io/auth/callback` as well if exposing both internal and external routes)

### Environment Variables

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `DATABASE_URL` | Yes | — | PostgreSQL connection URI (e.g., CNPG `<cluster>-app` secret `uri`) |
| `SESSION_SECRET` | Yes | — | Random secret (>= 32 bytes; generate with `openssl rand -base64 32`) |
| `OIDC_ISSUER_URL` | Yes* | — | OIDC Issuer base URL (`/.well-known/openid-configuration`) |
| `OIDC_CLIENT_ID` | Yes* | — | OIDC Client ID |
| `OIDC_CLIENT_SECRET` | No | `""` | Optional OIDC Client Secret (leave empty for public PKCE clients) |
| `OIDC_REDIRECT_URL` | Yes* | — | Primary OIDC callback URL (e.g., `https://tasks.ironstone.casa/auth/callback`) |
| `OIDC_ALLOWED_REDIRECT_URLS` | No | — | Optional comma-separated allowlist of callback URLs for multi-hostname deployments |
| `OIDC_SCOPES` | No | `openid profile email` | Space-separated OIDC scopes |
| `PORT` | No | `8080` | HTTP listen port |
| `COOKIE_SECURE` | No | `true` | Set `Secure` attribute on cookies (`false` only for local HTTP dev) |
| `TRUST_PROXY_HEADERS` | No | `true` | Trust `X-Forwarded-Proto` / `X-Forwarded-Host` from Cilium Gateway |
| `AUTO_MIGRATE` | No | `true` | Run embedded PostgreSQL migrations on startup (advisory-locked) |
| `DEV_AUTH_BYPASS` | No | `false` | Local dev bypass (blocked if `OIDC_ISSUER_URL` is set) |
| `GOOGLE_OAUTH_CLIENT_ID` | No | — | Optional Google OAuth2 Client ID for asynchronous two-way Google Tasks sync |
| `GOOGLE_OAUTH_CLIENT_SECRET` | No | — | Optional Google OAuth2 Client Secret (required when `GOOGLE_OAUTH_CLIENT_ID` is set) |
| `GOOGLE_OAUTH_REDIRECT_URL` | No | — | Optional Google OAuth2 callback URL (e.g., `https://tasks.ironstone.casa/api/integrations/google/callback`) |
| `GOOGLE_SYNC_INTERVAL` | No | `2m` | Periodic background Google Tasks sync interval for connected users |

\*Required unless `DEV_AUTH_BYPASS=true`.

## Optional: Two-Way Google Tasks Sync Setup

Tasks Expressive supports optional, **asynchronous two-way synchronization** with Google Tasks API v1. PostgreSQL remains the fast primary store — UI edits never block on Google, local Undo soft-deletes wait 6 seconds before propagating deletes to Google, and OAuth tokens are encrypted at rest with AES-256-GCM using an HKDF-SHA256 subkey derived from `SESSION_SECRET`.

When `GOOGLE_OAUTH_CLIENT_ID`, `GOOGLE_OAUTH_CLIENT_SECRET`, and `GOOGLE_OAUTH_REDIRECT_URL` are left unset, the integration is cleanly disabled.

### Google Cloud Console Configuration

1. Open [Google Cloud Console](https://console.cloud.google.com/) and create or select a project.
2. **Enable the Google Tasks API**: Navigate to **APIs & Services → Library**, search for **Google Tasks API**, and click **Enable**.
3. **Configure OAuth Consent Screen**:
   - Navigate to **Google Auth Platform → Audience / Branding** (or **APIs & Services → OAuth consent screen**).
   - Add the scopes `https://www.googleapis.com/auth/tasks` and `https://www.googleapis.com/auth/userinfo.email`.
   - If using **External** user type in **Testing** mode, add your Google account(s) under **Test users**.
   - **Important (7-day Testing-mode refresh token expiry)**: Google OAuth apps left in **Testing** publishing status automatically expire refresh tokens after **7 days** (causing Tasks Expressive to display `"Google authorization expired — please reconnect"`). For long-lived home-lab sync without weekly reconnects, either use a Google Workspace **Internal** app, or publish the OAuth app to **Production** (personal use does not require passing public Google verification — you can click through the "Advanced → Go to app (unsafe)" warning once for your own account).
4. **Create OAuth 2.0 Client Credentials**:
   - Navigate to **APIs & Services → Credentials → Create Credentials → OAuth client ID**.
   - Application type: **Web application**.
   - Add **Authorized redirect URI**:
     - Production: `https://tasks.ironstone.casa/api/integrations/google/callback`
     - Local dev: `http://localhost:8080/api/integrations/google/callback`
5. Set `GOOGLE_OAUTH_CLIENT_ID`, `GOOGLE_OAUTH_CLIENT_SECRET`, and `GOOGLE_OAUTH_REDIRECT_URL` in your Kubernetes Secret (`deploy/k8s/secret.example.yaml`) or local environment.

## Multi-Arch Container Build (`linux/arm64` + `linux/amd64`)

The multi-stage `Dockerfile` cross-compiles natively on the build host via BuildKit (`$BUILDPLATFORM` + `$TARGETOS`/`$TARGETARCH`) with zero QEMU emulation:

```bash
docker buildx build \
  --platform linux/arm64,linux/amd64 \
  -t ghcr.io/damacus/tasks-expressive:latest \
  --push .
```

For a local single-arch image load:

```bash
docker buildx build --load -t tasks-expressive:local .
```

## FluxCD + K3s + Cilium Gateway Deployment

FluxCD-ready manifests live under `deploy/k8s/`:

- `deploy/k8s/kustomization.yaml` — Base Kustomize entry point (omits `namespace` so Flux `targetNamespace` or an overlay places resources cleanly).
- `deploy/k8s/deployment.yaml` — Non-root `65532:65532`, `readOnlyRootFilesystem: true`, `livenessProbe` on `/healthz`, `readinessProbe` + `startupProbe` on `/healthz?ready=1`, frugal ARM64 idle resources (`10m` CPU / `32Mi` RAM request, `128Mi` limit).
- `deploy/k8s/service.yaml` — `ClusterIP` on port `80` targeting container port `8080`.
- `deploy/k8s/httproute.yaml` — Cilium Gateway API (`gateway.networking.k8s.io/v1`) `HTTPRoute` for `tasks.ironstone.casa` plus a separate commented `HTTPRoute` for optional external exposure (`tasks.damacus.io`).
- `deploy/k8s/secret.example.yaml` — Unapplied template for `tasks-expressive-oidc` documenting Flux + SOPS (age) and External Secrets Operator (ESO).
- `deploy/k8s/cnpg-cluster.example.yaml` — Optional dedicated CloudNativePG `Cluster` generating the `tasks-expressive-db-app` Secret (`key: uri`).

### Deploy Steps

1. **Provision PostgreSQL**: Apply `cnpg-cluster.example.yaml` (or create a `Database` + managed role on your shared CloudNativePG cluster and update `secretKeyRef` in an overlay).
2. **Create Externalized OIDC Secret**: Copy `deploy/k8s/secret.example.yaml` into your cluster GitOps overlay, populate real values, and encrypt with SOPS (`sops --encrypt --in-place secret.sops.yaml`) or manage via an `ExternalSecret`.
3. **Configure Gateway `parentRefs`**: Patch or update `deploy/k8s/httproute.yaml` with your internal Cilium `Gateway` `name`, `namespace`, and `sectionName` (and ensure the Gateway's `allowedRoutes.namespaces` permits your namespace).
4. **Validate locally**:
   ```bash
   kubectl kustomize deploy/k8s
   ```
5. **Reconcile with FluxCD**: Point a Flux `Kustomization` at `./deploy/k8s` (or your cluster overlay) with `targetNamespace: tasks-expressive`.
