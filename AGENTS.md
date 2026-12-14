# Tasks Expressive — Project Spec & Guardrails

## Goal
Turn `prototype/tasks_m3_expressive.html` into a self-hosted, multi-user Google Tasks replacement deployed on an ARM64 K3s cluster via FluxCD.

## UI & Design System (Preserve Strictly)
- Treat `prototype/tasks_m3_expressive.html` as the visual source of truth.
- Keep the Material 3 Expressive tokens, 4-seed Dynamic Color switcher (Frost, Sage, Terracotta, Iris), Light/Dark mode, floating ambient orbs (`--orb-1`..`--orb-4`), frosted surface translucency toggle, List/Board views, Detail Inspector, and Focus Mode overlay.
- Replace `localStorage` persistence with REST API calls; keep optimistic UI updates and the Undo snackbar intact.

## Backend & Storage
- Single-binary backend compiled for `linux/arm64` (prefer Rust with `loco-rs`/Axum or Go with `net/http` — confirm stack in the implementation plan before writing code).
- Serve the built frontend assets directly from the backend binary so the deployment is a single container image.
- Database: PostgreSQL (compatible with CloudNativePG) with migrations for `users`, `task_lists`, `tasks`, and `subtasks`.

## Authentication (OIDC)
- Implement standard OIDC Authorization Code Flow with PKCE (configured via env vars: `OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_REDIRECT_URL`, `SESSION_SECRET`).
- Compatible with Zitadel as the identity provider.
- Scope all lists, tasks, and theme preferences to the authenticated OIDC `sub` claim.
- Provide `GET /auth/login`, `GET /auth/callback`, `POST /auth/logout`, `GET /api/me`, and `GET /healthz`.

## Packaging & Home Lab Deployment
- Multi-stage `Dockerfile` targeting `linux/arm64` (and `linux/amd64` if trivial), running as a non-root distroless/scratch user.
- Provide FluxCD-ready Kubernetes manifests under `deploy/k8s/`:
  - `deployment.yaml` (with liveness/readiness probes on `/healthz` and low idle resource requests)
  - `service.yaml`
  - `httproute.yaml` using **Cilium Gateway API** (`gateway.networking.k8s.io/v1` `HTTPRoute`) targeting `tasks.ironstone.casa` (internal) with an optional commented section for `tasks.damacus.io` (external).
  - Externalized secrets placeholder (no hardcoded credentials in Git).

