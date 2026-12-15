# EasyLab — Claude Code Rules

## Project Overview

EasyLab is a Go web application that provisions cloud-based lab environments using Pulumi IaC on OVHcloud. It deploys Kubernetes clusters with self-managed code-server workspaces for workshop participants.

Two main entry points:
1. A Pulumi program (`main.go`) for infrastructure provisioning
2. A web server (`cmd/server/main.go`) with an HTMX-powered admin/student UI

### Tech Stack

- Go 1.26 with `html/template` for server-side rendering
- HTMX for dynamic UI interactions (no frontend framework)
- Pulumi SDK v3 for infrastructure as code (Go-based programs)
- OVHcloud provider for cloud resources (network, k8s, node pools)
- client-go (Kubernetes API) for self-managed student IDE workspaces (`internal/providers/workspace`)
- `net/http` with `http.ServeMux` for routing (no external router)
- Playwright for E2E frontend testing
- Makefile for build, test, and CI tasks
- Docker + docker-compose for containerized deployment
- Kustomize manifests for Kubernetes deployment (`k8s-deployment/`)
- MkDocs for documentation (`docs/`)

### Folder Structure

```
main.go                  # Pulumi IaC entry point (OVH infra + k8s setup)
cmd/
  server/
    main.go              # Web server entry point (HTTP server with graceful shutdown)
internal/
  server/
    handler.go           # HTTP handlers (admin UI, student portal, credentials, labs)
    auth.go              # Authentication (admin password, student login, JWT cookies)
    credentials.go       # Provider credentials management (OVH, extensible)
    credential_vault.go  # Encrypted credential storage (passphrase or LAB_DATA_ENCRYPTION_KEY) + its admin handlers
    dns_profiles.go      # Saved DNS credential profiles (stored in the vault) + DNS admin page handlers
    cluster_profiles.go  # Saved cluster profiles: reusable kubeconfigs (stored in the vault) + Clusters admin page handlers
    job.go               # Job/lab lifecycle management (create, status, persist)
    pulumi.go            # Pulumi executor (preview, execute, destroy, retry)
    cleanup.go           # Background workspace cleanup goroutine (every 5 min)
    feedback.go          # Student feedback form + FeedbackStore (JSON persistence)
    azure_api.go         # Azure-specific admin API handlers
    azure_options.go     # Azure AD runtime config + AzureADConfig struct
    ovh_api.go           # OVH-specific admin API handlers
    ovh_options.go       # OVH options cache (regions, VM sizes) with admin filtering
  providers/
    dns/
      provider.go        # DNS provider interface (GetCredentialFields, SetupCertManagerDNS01, CreateARecord)
      registry.go        # DNS provider registry
      ovh/               # OVH DNS implementation
      azure/             # Azure DNS implementation
    workspace/
      provider.go        # Workspace backend interface (Workspace, Backend)
      registry.go        # Workspace backend registry
      kube/             # Self-managed Kubernetes backend (Deployment + Service + Ingress + PVC per student, code-server)
  tfparse/
    variables.go         # Terraform .tf file parser — extracts variable definitions from ZIP uploads
  clusterscan/           # Read-only cluster scan behind the "Detect from cluster" button (ingress, cert-manager, ClusterIssuers, StorageClass, permissions)
  pulumi/
    program.go           # Pulumi program builder
ingress/
  https.go               # HTTPS/TLS setup: ingress-nginx, cert-manager, DNS-01/HTTP-01 ACME
  externaldns.go         # external-dns setup
k8s/
  k8s.go                 # Kubernetes provider, namespace, external IP
  helm.go                # Helm release management
ovh/
  ovh.go                 # OVH resource provisioning (network, k8s cluster, node pools)
utils/
  config.go              # Pulumi config helpers and constants
  git.go                 # Git clone, zip utilities
  log.go                 # Logging helpers
web/
  base.html              # Shared HTML base template
  static/
    style.css            # Global styles
    *.js                 # Page-specific JS (HTMX interactions)
tests/
  *.spec.ts              # Playwright E2E tests
  chaos/                 # Chaos testing specs
docs/                    # MkDocs documentation source
Makefile                 # Build, test, coverage, CI targets
```

---

## Guardrails

CRITICAL: Do NOT modify, refactor, rename, or restructure existing files unless the user EXPLICITLY asks for it. This applies to all code, tests, configs, and documentation. When in doubt, ASK before changing.

### Must NOT

- Modify files not directly related to the user's request
- Refactor or "improve" existing working code on own initiative
- Rename functions, variables, types, packages, or files without being asked
- Change API routes, request/response contracts, or HTTP status codes
- Alter Pulumi infrastructure code (`main.go`, `ovh/`, `k8s/`, `ingress/`, `internal/pulumi/`)
- Edit CI/CD pipelines (`.gitlab-ci.yml`, `.github/`), `Dockerfile`, or `docker-compose.yml`
- Add, remove, or upgrade Go or npm dependencies without explicit approval
- Change authentication or security logic (`internal/server/auth.go`)
- Modify the Makefile targets or build configuration
- Move files between directories or reorganize the project structure
- Remove backward-compatibility routes or aliases

### Should

- Limit changes to the minimum scope needed to fulfill the request
- Explain what is intended to change BEFORE making edits to multiple files
- Preserve existing code style, naming conventions, and patterns
- Add new code in the appropriate existing package rather than creating new ones
- Run `make test` or `make lint` after changes when relevant

---

## Architecture

- HTML templates use a base/child pattern: `web/base.html` defines layout, page templates define blocks (`title`, `content`, `scripts`). Serve via `handler.serveTemplate()`.
- HTTP handlers live in `internal/server/` — use `net/http.HandlerFunc` and `http.ServeMux`. Do NOT introduce external routers (no gorilla/mux, no chi).
- HTMX drives all dynamic UI — prefer `hx-get`, `hx-post`, `hx-target`, `hx-swap` over writing custom JavaScript. JS files in `web/static/` are only for page-specific logic that HTMX cannot handle (e.g. encryption, cookie management).
- Pulumi programs are pure Go — infrastructure changes go in `ovh/`, `k8s/`, or `ingress/`. Lab stacks run as **inline** Pulumi programs: `internal/pulumi/program.go`'s `CreateLabProgram(jobDir)` returns a `pulumi.RunFunc` that the executor passes to `auto.UpsertStackInlineSource` / `SelectStackInlineSource` (`internal/server/pulumi.go`). There is no per-job copy of the program on disk, so a change to `ovh/`, `k8s/` or `ingress/` takes effect on the next `up`, retry or recreate of **every existing stack**, not only labs created afterwards — weigh that blast radius before editing them. Cloud provider selection (OVH vs. Azure) is a hardcoded branch in `internal/pulumi/program.go`, not a registry — there are only two providers and no active plan for a third, so keep it that way rather than adding registry indirection speculatively.
- **DNS provider registry**: DNS providers (`internal/providers/dns/`) implement a `dns.Provider` interface for cert-manager DNS-01 challenges and A-record creation, self-registering via `init()` (see `internal/providers/dns/ovh/`, `internal/providers/dns/azure/`) and dispatched through `internal/providers/dns/registry.go`. Add a new DNS provider by implementing the interface and registering it — this one *is* a real, live registry, unlike cloud provider selection above.
- **Workspace backend registry**: `internal/providers/workspace/` defines the `Backend` interface for provisioning student IDE workspaces on a Kubernetes cluster, registered via `registry.go`. The `kube` backend (`internal/providers/workspace/kube/`) is the default and only backend today — it provisions one code-server workspace per student directly via client-go (Deployment + Service + Ingress + optional PVC).
- **Feedback system**: `internal/server/feedback.go` manages student ratings/comments (1–5 rating, difficulty, recommendation, free text) via `FeedbackStore` persisted to JSON. Admin view at `/admin/feedback?lab_id=`.
- **Workspace cleanup**: `internal/server/cleanup.go` runs a background goroutine every 5 minutes that probes the lab's cluster API reachability, enforces `WorkspaceLifetimeHours` per job, and records cleanup events for the stats dashboard.
- **Stats dashboard**: `ServeAdminStats` / `GetProjectStats` in `handler.go` aggregate deployment KPIs and monthly time-series data from job history (workspace snapshots + cleanup events).
- **BYO Kubernetes**: `LabConfig.UseExistingCluster` + `ExternalKubeconfig` fields allow skipping OVH provisioning when a cluster already exists. A kubeconfig can also be saved as a reusable named profile in the credential vault (`internal/server/cluster_profiles.go`, `/admin/clusters`) and picked in the wizard; `kubeconfigFromFormOrProfile` resolves pasted > profile > the lab's existing one, and copies the kubeconfig into `ExternalKubeconfig` so the lab is immune to the profile later changing.
- **HTTPS/TLS**: `ingress/https.go` handles ingress-nginx and cert-manager installation, DNS-01/HTTP-01 ACME challenge setup, wildcard domains, and LoadBalancer IP resolution for OVHcloud.
- **Terraform variable detection**: `internal/tfparse/variables.go` parses Terraform `.tf` files from ZIP uploads to extract variable definitions used by the `DetectTemplateVariables` handler.
- **Cluster detection**: `internal/clusterscan/` is a standalone read-only analysis package (like `internal/tfparse` and `internal/devcontainer`); `internal/server/cluster_detect.go` maps its `Report` onto the wizard's own form field names for the **Detect from cluster** button.
- **HTMX response helpers**: Use `writeToast()` for success/error toast notifications in HTMX responses; use `writeJSONError()` for JSON API error responses. Both are defined in `handler.go`.

---

## Go Conventions

- Use `html/template` with the base/child template pattern (`web/base.html` + page-specific templates)
- **Template caching**: Parse all HTML templates once at startup using `handler.templatesMu`. Never parse per-request — it is both a performance and a correctness constraint.
- Implement `http.HandlerFunc` for handlers — register on `http.ServeMux`, do NOT add external routers
- Wrap errors with context: `fmt.Errorf("failed to X: %w", err)`
- **Sanitize errors before clients**: Never expose internal error details in HTTP responses. Log full context server-side with `log.Printf`; return a safe, generic message to the client.
- Use `encoding/json` for JSON API responses, `handler.renderHTMLError()` for HTMX error responses
- Log at handler level with `log.Printf`, not deep in business logic
- Use context for request cancellation and timeouts (especially in Pulumi execution)
- **Concurrency**: `sync.RWMutex` is the project-wide pattern — used in `Handler.templatesMu`, `JobManager.mu`, `AuthHandler.mu`, and `CredentialsManager`. Use `RLock/RUnlock` for reads, `Lock/Unlock` for writes.
- **Form helpers**: Reuse `getFormValue()`, `atoiForm()`, and `escapeHTML()` from `handler.go` for form parsing and HTML escaping — don't reimplement these inline.
- **Context keys**: Use typed unexported context key types (e.g. `studentEmailContextKey`) — never raw strings — to avoid collisions when passing values through `context.WithValue`.
- **Table-driven tests**: Default to `[]struct{ name, input, expected }` with `t.Run(tt.name, ...)`. Use `testify/require` for fatal assertions, `testify/assert` for non-fatal.
- Do NOT modify existing files unless explicitly asked

---

## HTML / HTMX Conventions

- Use semantic HTML5 elements with HTMX attributes (`hx-get`, `hx-post`, `hx-target`, `hx-swap`)
- Follow the base template pattern: extend `web/base.html`, define `{{block "title"}}`, `{{block "content"}}`, `{{block "scripts"}}`
- Prefer HTMX interactions over custom JavaScript — JS is only for logic HTMX can't handle
- Use `hx-trigger="load, every 10s"` for polling job status updates
- Keep page-specific JS in `web/static/{page-name}.js`
- Style with the existing `web/static/style.css` — use existing CSS classes (`btn`, `error-message`, `success-message`, etc.)
- Escape dynamic content with `template.HTMLEscapeString` to prevent XSS
- Do NOT modify existing templates unless explicitly asked

---

## No Inline Styles

NEVER use `style="..."` attributes in HTML templates. All styling must be CSS classes in `web/static/style.css`.

```html
<!-- BAD -->
<textarea style="width: 100%; font-family: monospace;"></textarea>

<!-- GOOD -->
<textarea class="monospace"></textarea>
```

The only acceptable inline style is `style="display: none;"` for elements toggled by JavaScript at runtime.

When new visual styles are needed:
1. Add a CSS class in `web/static/style.css`
2. Reuse existing classes when possible (check the file first)
3. Apply the class via the `class` attribute in HTML

---

## Error Handling

- Always wrap errors with context: `fmt.Errorf("failed to X: %w", err)`
- Return errors up the call stack; let the HTTP handler decide the response format
- For HTML responses (HTMX), use `handler.renderHTMLError()` for consistent styling
- For JSON API responses, use `writeJSONError()` or `json.NewEncoder(w).Encode()`
- Log errors with `log.Printf` at the handler level, not deep in business logic

---

## Testing

- Go unit tests go next to the code they test (`*_test.go` in the same package)
- **Default to table-driven tests**: structure test cases as `[]struct{ name, input, expected }`, iterate with `t.Run(tt.name, ...)`, and add `t.Parallel()` for independent cases.
- Use `testify/require` for assertions that must abort the test on failure; use `testify/assert` to collect multiple failures in a single run.
- When adding a new exported function or changing a signature, update or add a `_test.go` in the same package.
- Playwright E2E tests go in `tests/*.spec.ts`; chaos tests go in `tests/chaos/`
- Use `make test-backend` for Go tests, `make test-frontend` for Playwright
- Run `make test-race` before committing any concurrent code changes (`go test -race` is the enforcement gate for data races)
- Coverage threshold is 50% — check with `make coverage-check`

---

## Security

- Provider credentials (OVH keys, etc.) are held in memory by `CredentialsManager` and never written to job files. They, saved DNS profiles and saved cluster profiles (kubeconfigs) are persisted only through `CredentialVault` (`credential_vault.go`), AES-256-GCM, and only under a key that is not on disk beside the data: an explicit `LAB_DATA_ENCRYPTION_KEY` or an admin passphrase held in memory. Never save them under the auto-generated `<dataDir>/.encryption_key`
- Admin auth uses bcrypt-hashed passwords with cookie-based sessions
- Student passwords are generated server-side with `crypto/rand`
- Always sanitize user input in templates with `template.HTMLEscapeString()`
- Prevent directory traversal in static file serving (`strings.Contains(path, "..")`)
- **Error sanitization**: Never return internal error messages to HTTP clients. Log with `log.Printf` server-side; send a generic safe message to the user.
- **Backend authorization**: Auth checks happen in `auth.go` middleware (`authHandler.RequireAuth()`, `authHandler.RequireStudentAuth()`). Never bypass these by checking cookies manually in handlers.
- **Race detection**: Run `make test-race` on any PR that touches concurrent code. The `-race` flag in the Makefile is the enforcement gate.
- **Dependency auditing**: Run `govulncheck ./...` before adding or upgrading dependencies to catch known CVEs.

---

## Misc Conventions

- Keep backward compatibility for OVH-specific API routes alongside generic provider routes
- Job/lab state transitions: `pending -> running -> completed/failed`; `failed -> retry`; `completed -> destroyed -> recreated`
- Use the existing `LabConfig` struct for all lab configuration — extend it, don't replace it
- Run `make dev` for hot-reload development (requires `air`)

---

## Documentation

Documentation is a **deferred** step, done on request — NOT in the same response as the code change. I test features locally before they are final, so docs and screenshots written alongside the code are usually wasted work and slow the loop down.

While implementing a change:

- Do NOT open, edit, create or regenerate anything under `docs/` (including `docs/screens/`).
- Do NOT start the app or drive browser automation to capture a screenshot.
- Instead, end the response with one short line of **doc debt**: which doc files and which screenshots the change will need. That is the whole documentation obligation at this stage.
- A pending doc update never makes a code change "incomplete" — code + unit tests is the definition of done until I say otherwise.

Do the full documentation pass only when I explicitly ask for it — e.g. "update the docs", "I'm done testing", "ready to commit", "open the MR" — or when I ask for a commit or merge request on a feature I have finished testing. In that pass the rules below are mandatory and apply in full, including the screenshots.

| Area | Doc file |
|------|----------|
| Admin UI overview, login, provider credentials, credential storage, DNS profiles, cluster profiles | `docs/admin.md` |
| Lab creation wizard (infrastructure, workspace templates, HTTPS/DNS, cleaning policies) | `docs/admin-lab-creation.md` |
| Lab management (labs list, lab detail page, retry/recreate, workspace history, lab credentials) | `docs/admin-lab-management.md` |
| Student feedback collection and admin feedback view | `docs/feedbacks.md` |
| Help-request queue (admin) and student "Ask for help" | `docs/help-requests.md` |
| Stats / KPI dashboard | `docs/stats.md` |
| Audit log (admin/student/system action history) | `docs/audit-log.md` |
| Azure AD authentication setup and admin group configuration | `docs/azure-ad.md` |
| Azure cloud provider setup | `docs/azure.md` |
| Student portal, login, workspace access | `docs/student.md` |
| Run modes (`all`/`admin`/`student`), in-lab student portal, brokered sign-in | `docs/student-portal.md` |
| OVHcloud setup, regions, flavors, infra | `docs/ovhcloud.md` |
| DNS provider configuration and TLS/HTTPS setup | `docs/ovhcloud.md` |
| Workspace templates | `docs/templates.md` |
| Docker / docker-compose usage | `docs/docker.md` |
| Helm / Kubernetes deployment | `docs/helm.md` |
| Product overview, getting started | `docs/index.md` |

This table lists current mappings but is not exhaustive — if a doc file exists in `docs/` for the area you're touching and isn't listed, update it too rather than skipping documentation because the table doesn't name it.

Once I have asked for the documentation pass:

- **New feature**: Add a short section or bullet describing the feature and how to use it.
- **Changed behavior**: Update existing text, steps, or checklists to match current behavior — stale steps (e.g. a form field that no longer exists, a renamed button) are a doc bug, not a minor detail.
- **UI changes**: Required in that pass, never before it — if a change alters what a documented screen looks like (new/removed/renamed fields, buttons, copy, layout), replace the screenshot in `docs/screens/` so it matches. Do not leave a doc showing a stale UI.
  - Reuse the existing filename when updating a screenshot for a screen that's already documented — this keeps the markdown reference unchanged.
  - For a brand-new screen or flow, add a new, descriptively-named file to `docs/screens/` and reference it.
  - In that pass only, if you can run the app (`make dev`) and drive it with browser automation, capture the actual updated screen rather than leaving the old image in place or skipping the update.
- Docs use MkDocs (Markdown). Reference screenshots as `![Alt](screens/filename.png)`, optionally with an attr_list size hint matching the surrounding doc's convention, e.g. `![Alt](screens/filename.png){width=700}`.

When adding a new cloud provider or DNS provider, document its required credential fields and any setup steps in the relevant provider doc.

If the user explicitly asks not to touch docs, skip documentation updates for that change entirely — no doc-debt line needed either.

## Agent routing

Delegate to this project's subagents in `.claude/agents/` without being asked. This is a standing request, so it overrides the default of not spawning agents unprompted.

- Broad codebase searches (more than a couple of lookups) -> `code-scout`
- After implementing a feature or fix, its unit tests -> `test-and-docs` (tests only; tell it explicitly NOT to touch `docs/`). Call it again for the docs *after* I have asked for the documentation pass.
- Before any infrastructure change (Pulumi programs, cloud provisioning, Kubernetes, ingress, cert-manager, DNS), and to diagnose a failed deploy or destroy -> `infra-architect`
- New or changed screens, forms, templates, HTMX interactions or CSS -> `ui-htmx`
- Before commit or merge, when a change touches handlers, auth flows, templates, credential handling or dependencies -> `security-reviewer`
- Running the Playwright suite, or retaking documentation screenshots -> `e2e-runner`, only when I ask for it (screenshots belong to the deferred documentation pass, never to the implementation response)
- Committing, branching, pushing or opening a merge request, only once I have asked for that operation -> `git-ops`. Pass it the intent of the change and the attribution trailers to append.
- Never `reporter` for any of that: it pushes and opens a merge request on sight, which this project gates behind an explicit ask. See *Shared agents from TheJedis* below.

The other agents this project ships (`go-backend`, `guardrails-checker`, `kube-workspace-ops`, `penetration-tester`) apply per their own descriptions.

Do the work inline when it is a single lookup or a small edit. Do not fall back to a generic agent just to satisfy this rule.

### Shared agents from TheJedis (not in this repo)

A Claude Code session here starts by running `.claude/hooks/session-start.sh`,
which deploys seven further agents — `po`, `architect`, `reporter`,
`challenger`, `reviewer`, `finaliser`, `cleaner` — plus the `punisher` skill,
from the public `jedicouncil/TheJedis` project at the commit `pollen.yaml`
pins, using [pollen](https://github.com/groupbees/pollen). The hook installs
pollen through mise, held to the checksums in `mise.lock`. Without mise, or
offline, the session starts anyway and says in one line that they were not
deployed, or not refreshed if an earlier session left a copy.

That hook is why `.claude/settings.json` is committed. Keep your own settings in
`.claude/settings.local.json`, which stays ignored. A personal `settings.json`
from before the hook has to move there **before** you pull the hook: git
overwrites an ignored file without a word, and it cannot be recovered.

The agents and the skill are **deliberately not committed here**: `pollen.yaml` is the lock, and
nothing in this project depends on them. The same by hand:

```sh
mise run pollen:update    # installs pollen if missing; no credentials needed
mise run pollen:check     # is my copy stale against the pin?
mise run pollen:outdated  # a newer TheJedis release?
```

Avoid a bare `mise install` — `mise.toml` says why, and what the lockfile does
and does not protect.

The deployed files are gitignored, so **git never shows a change of agents**: a
new pin in `pollen.yaml` reaches your disk at the next session start or
`pollen:update`. `pollen:check` says whether your copy is stale;
`pollen:outdated` only compares the pin with TheJedis release tags.

Three things matter.

**Do not edit those files.** `pollen update` overwrites them. Change them in
TheJedis, then move the pin in `pollen.yaml`.

**This project's own agents still win here** — they say nothing about being
proactive while five of the shared seven say "Use PROACTIVELY", so the shared
ones would otherwise be picked first:

- Commits, branches, pushes, merge requests -> `git-ops`, never `reporter`.
- Merging a merge request -> only when I ask for it. `finaliser` refuses in any
  case unless this clone has opted in with
  `git config --local claude.forge.automerge true`; do not set that here.
- `cleaner` -> only when I ask for it. It reports what a finished branch left
  on this machine and deletes almost nothing.
- Security review -> `security-reviewer`. `challenger` is wider (correctness and
  quality as well as security); use it only when you want that wider sweep.
- Writing tests or docs -> `test-and-docs`. `reviewer` is read-only and cannot
  write either; it only judges whether they are good enough.
- Infrastructure design -> `infra-architect`, which knows this project's Pulumi
  and Kubernetes layout. It overlaps `architect`, which does not.
- `po` has no local counterpart. If you ever write a project-owned agent under
  one of the seven shared names, remove that path from the pollen block in
  `.gitignore` first, or `git add .` will skip it without comment.

**They need a binary this project does not ship.** All seven shell out to
`~/.claude/bin/forge` to open the chain's issue, open its merge request, record
verdicts, merge and tidy up. Neither this repo, nor pollen, nor mise installs
it; TheJedis' README says how. Without it `po`, `architect`, `challenger` and
`reviewer` still produce their analysis and only lose the trail; `reporter`,
`finaliser` and `cleaner` produce nothing useful, since the forge is their
output.
