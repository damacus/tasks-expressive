# Home-Ops Production Staging (`ironstone`)

These FluxCD manifests mirror the exact `home-ops/kubernetes/apps/home/` conventions (`bjw-s/app-template` `5.3.0`, CloudNativePG `ClusterImageCatalog` PG 18 with RustFS WAL/backups, `onepassword-connect` `ExternalSecret`, Traefik Gateway API `HTTPRoute`, and Ingress/Cilium Egress policies).

They are staged here and **NOT** yet copied into `home-ops`. Verify locally first via [deploy/local/README.md](../local/README.md).

## 1. Prerequisites in 1Password (`onepassword-connect`, vault: `home-ops`)

Create the following three 1Password items in the **`home-ops`** vault (configured in `ClusterSecretStore/onepassword-connect`):

| 1Password Item | Required Fields | Notes |
| --- | --- | --- |
| `tasks-expressive` | `session_secret` | Random string >= 32 bytes (`openssl rand -base64 32`). Optional later: `google_oauth_client_id`, `google_oauth_client_secret`. |
| `zitadel-tasks-expressive-oidc` | `client_id`, `client_secret` | Leave `client_secret` empty (or omit it) if using a **Public PKCE** client; populate if using a **Confidential Web** client. |
| `rustfs-cnpg-tasks-expressive` | `username`, `password` | RustFS S3 access key (e.g. `cnpgtasksexpressive`) & strong secret key for bucket `cnpg-tasks-expressive`. |

> **Database credentials & GHCR pull secret:** No manual DB password item is required in 1Password — CloudNativePG automatically creates Secret `tasks-expressive-db-app` (`uri`, `host`, `port`, `dbname`, `username`, `password`). `ghcr-credentials` is already reflected into namespace `home` from `external-secrets`.

## 2. RustFS Bucket & IAM Wiring (`home-ops`)

Provision bucket `cnpg-tasks-expressive` and its bucket-scoped IAM user `rustfs-cnpg-tasks-expressive` in the same `home-ops` PR by updating:

1. `kubernetes/apps/storage/rustfs/app/externalsecret.yaml` (`ExternalSecret/rustfs-app-credentials`):
   - Add `RUSTFS_CNPG_TASKS_EXPRESSIVE_ACCESS_KEY` and `RUSTFS_CNPG_TASKS_EXPRESSIVE_SECRET_KEY` to `spec.target.template.data` and matching `remoteRef` entries (`key: rustfs-cnpg-tasks-expressive`, `property: username` / `password`) in `spec.data`.
2. `kubernetes/apps/storage/rustfs-iam/app/bootstrap-script.yaml`:
   - Add `provision_single_bucket_identity "rustfs-cnpg-tasks-expressive" "$RUSTFS_CNPG_TASKS_EXPRESSIVE_ACCESS_KEY" "$RUSTFS_CNPG_TASKS_EXPRESSIVE_SECRET_KEY" "cnpg-tasks-expressive"` under the `all` scope.
3. `kubernetes/apps/storage/rustfs-iam/app/job-buckets.yaml`:
   - Bump Job `metadata.name` from `rustfs-iam-bootstrap-v7` to `rustfs-iam-bootstrap-v8` so Flux creates a new Job run (`rustfs-ssd-iam` inherits this manifest automatically).
4. `tests/mondoo/rustfs-iam-live.mql.yaml`:
   - Add `live-rustfs-cnpg-tasks-expressive` calling `scripts/rustfs_iam_live_check.sh rustfs-cnpg-tasks-expressive <access-key> cnpg-tasks-expressive`.

## 3. Zitadel Application Checklist (`https://zitadel.damacus.io`)

1. Create a new **Web** application (or **User Agent** for Public PKCE) in your Zitadel project:
   - **Authentication Method**: **PKCE** (Public client, `client_secret` empty) **or** **Basic / Post** (Confidential Web client with `client_secret`). Both use PKCE `S256`.
   - **Grant Types**: `Authorization Code` (with PKCE).
   - **Response Types**: `Code`.
   - **Redirect URIs**:
     - Production (internal): `https://tasks.ironstone.casa/auth/callback`
     - Optional external: `https://tasks.damacus.io/auth/callback`
     - Optional local testing: `http://localhost:8080/auth/callback` (requires enabling **Development Mode** on the app while testing on `http://localhost`).
   - **Post Logout Redirect URIs**:
     - `https://tasks.ironstone.casa`
   - **Token Settings**:
     - Enable **"User Info inside ID Token"** so `email`, `name`, and `picture` claims are included directly in the ID token (recommended even when the app also supports `/userinfo` fallback).
2. Copy the generated `ClientID` (and `ClientSecret` if Confidential) into the 1Password item `zitadel-tasks-expressive-oidc` (`client_id`, `client_secret`).

## 4. Copy into `home-ops` & Wire into Flux

Once local verification passes and the container image is published to `ghcr.io/damacus/tasks-expressive` (update `tag:` in `tasks-expressive/app/helmrelease.yaml` to a pinned release tag/digest):

```bash
cp -R deploy/home-ops/tasks-expressive-db /Users/damacus/repos/damacus/home-ops/kubernetes/apps/home/
cp -R deploy/home-ops/tasks-expressive    /Users/damacus/repos/damacus/home-ops/kubernetes/apps/home/
```

Add both Kustomizations to `home-ops/kubernetes/apps/home/kustomization.yaml`:

```yaml
resources:
  # ... existing entries ...
  - ./tasks-expressive-db/ks.yaml
  - ./tasks-expressive/ks.yaml
```

## 5. Optional Extensions

- **External exposure (`tasks.damacus.io`)**:
  1. Uncomment `route.external` (`external-dns.alpha.kubernetes.io/target: "traefik-ext.damacus.io"`) and `OIDC_ALLOWED_REDIRECT_URLS` in `tasks-expressive/app/helmrelease.yaml`.
  2. Add `https://tasks.damacus.io/auth/callback` to the Zitadel application's Redirect URIs.
- **Google Tasks two-way sync**:
  1. Add `google_oauth_client_id` and `google_oauth_client_secret` to 1Password item `tasks-expressive`.
  2. Uncomment the `GOOGLE_OAUTH_*` lines in `tasks-expressive/app/externalsecret.yaml`.
  3. Uncomment the `googleapis.com` FQDN egress rule in `tasks-expressive/app/networkpolicy.yaml`.
