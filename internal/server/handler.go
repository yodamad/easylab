package server

import (
	"context"
	"easylab/internal/clusterscan"
	"easylab/internal/providers/workspace"
	"easylab/internal/tfparse"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	dnsregistry "easylab/internal/providers/dns"
	"easylab/utils"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// Handler handles HTTP requests
type Handler struct {
	jobManager *JobManager
	pulumiExec *PulumiExecutor
	// newWorkspaceBackend builds the workspace backend for a lab from its kubeconfig
	// and namespace. Overridable in tests to inject a fake backend.
	newWorkspaceBackend func(kubeconfig, namespace string) (workspace.Backend, error)
	// scanCluster reads the cluster behind DetectCluster with a kubeconfig an admin
	// has just supplied. Deliberately unlike newWorkspaceBackend, it hands back the
	// findings rather than a client: a scan runs before any lab exists, and the
	// client built from those credentials is used once and dropped rather than
	// cached, so a kubeconfig that turns out to be wrong leaves nothing behind.
	// Overridable in tests.
	scanCluster func(ctx context.Context, kubeconfig string, opts clusterscan.Options) (*clusterscan.Report, []error)
	// listClusterIssuers reads just the ClusterIssuers of the cluster a lab is
	// being created on, to check that the issuer it is about to reuse is really
	// there. Separate from scanCluster because it runs on every lab creation that
	// joins an occupied cluster, not only behind the admin's "Detect from cluster"
	// button, and so answers the one question instead of running every probe.
	// Overridable in tests.
	listClusterIssuers func(ctx context.Context, kubeconfig string) ([]clusterscan.ClusterIssuerInfo, error)
	// workspaceBackends caches one built backend per lab (keyed by lab ID) so
	// concurrent requests against the same lab reuse a single Kubernetes client
	// instead of each building its own from scratch. A kubeconfig or namespace
	// change (lab recreation) is detected as a cache miss and rebuilds it.
	workspaceBackends   map[string]*cachedWorkspaceBackend
	workspaceBackendsMu sync.RWMutex
	// workspaceCreateSem bounds how many workspace create/delete requests (see
	// RequestWorkspace and the bulk path in DeleteWorkspace) run at once, so a
	// burst of students/admins acting on workspaces together is smoothed into a
	// steady rate instead of hitting the cluster's API server all at once.
	// Sized by workspaceCreateConcurrency.
	workspaceCreateSem chan struct{}
	// pulumiExecSem bounds how many Pulumi executions (preview/up/destroy) run
	// at once. Each spawns a full Pulumi engine process plus its resource
	// provider plugins, so an unbounded burst of concurrent lab creates,
	// destroys, retries, or recreations can exhaust host CPU/memory well before
	// the number of labs involved gets large. Sized by pulumiExecutionConcurrency.
	pulumiExecSem chan struct{}
	// bakeExecSem bounds how many pre-bake builds (BakeTemplate) run at once.
	// Admin-triggered and rare, unlike workspaceCreateSem/pulumiExecSem, so a small
	// size is enough headroom.
	bakeExecSem chan struct{}
	// bakeStatuses tracks an in-flight or last-failed bake, keyed by
	// "<labID>/<template>". Deliberately not persisted — a restart mid-bake just
	// leaves the admin needing to click "Rebuild" again, matching how in-flight
	// Pulumi job state isn't durably tracked either. A successful bake is recorded
	// on LabConfig.BakedImages instead (see updateJobConfig call sites), which is
	// persisted; this map only ever holds "building" or "failed".
	bakeStatuses   map[string]*bakeStatus
	bakeStatusesMu sync.RWMutex
	// statsCache holds GetProjectStats results keyed by "<project>|<range>",
	// since computing one walks every job's full event history — cheap
	// enough for an on-demand admin view, wasteful to repeat within seconds of
	// the last call (e.g. flipping the project or time-span filter back and forth).
	statsCache         map[string]statsCacheEntry
	statsCacheMu       sync.Mutex
	templates          map[string]*template.Template
	templatesMu        sync.RWMutex
	credentialsManager *CredentialsManager
	// credentialVault keeps provider credentials and saved DNS profiles across
	// restarts (see credential_vault.go). Nil unless SetCredentialVault is called.
	credentialVault     *CredentialVault
	ovhOptionsManager   *OVHOptionsManager
	azureOptionsManager *AzureOptionsManager
	feedbackStore       *FeedbackStore
	// auditStore records admin/student/system actions (lab create/destroy,
	// workspace create/delete, credential changes, ...). Optional — nil unless
	// SetAuditStore is called, matching the other optional dependencies below.
	auditStore *AuditStore
	// pendingSecrets holds credentials captured in the creation wizard until the
	// lab's cluster exists to receive them (see pending_secrets.go).
	pendingSecrets              *pendingSecretStore
	azureADConfigurer           func(clientID, clientSecret, tenantID string)
	classicLoginConfigurer      func(disabled bool)
	adminGroupIDConfigurer      func(groupID string)
	classicAdminLoginConfigurer func(disabled bool)
	// studentPasswordConfigurer applies the password this instance's own student
	// area accepts, as an admin saving one on the Student portals page does. It
	// takes the stored hash, not the password (see applyStudentPassword).
	studentPasswordConfigurer func(hash string)
	// githubAuthStore persists the GitHub student login settings; githubAuthConfigurer
	// pushes them to the live AuthHandler. Both nil unless SetGitHubAuth is called.
	githubAuthStore      *GitHubAuthStore
	githubAuthConfigurer func(cfg GitHubAuthConfig)
	// Same pair for GitLab student login. Both nil unless SetGitLabAuth is called.
	gitlabAuthStore      *GitLabAuthStore
	gitlabAuthConfigurer func(cfg GitLabAuthConfig)
	// mode is which areas this process serves (see Mode). The zero value behaves
	// as ModeAll, so a Handler built without SetMode — every test — is unchanged.
	mode Mode
	// portal is set only on an in-lab student portal (ModeStudent): what the
	// student handlers record is then reported to the admin through it instead of
	// being stored locally. See portal_runtime.go.
	portal *PortalRuntime
	// publicURL is this instance's own address as students reach it, and
	// studentAuthSnapshot reads its live student sign-in settings. Together they
	// are what an in-lab portal is told about signing in (see portal.go). Both
	// optional: without them a portal offers password login only, or none.
	publicURL           string
	studentAuthSnapshot func() StudentAuthSnapshot
	// portalSettings holds the public URL and portal image an admin saved from
	// the Student portals page; they take precedence over the environment (see
	// portal_settings.go). Nil unless SetPortalSettingsStore is called.
	portalSettings *PortalSettingsStore
	// brandingStore holds the logo, name, tagline and accent colour an admin saved
	// from the Branding page (see branding.go). Nil unless SetBrandingStore is
	// called — an in-lab portal has none and renders the branding it was synced.
	brandingStore *BrandingStore
	// portalErrors holds the last deployment failure of each lab's portal, keyed
	// by lab ID, for the lab detail page. Not persisted: the next reconcile
	// either clears or reproduces it.
	portalErrors   map[string]string
	portalErrorsMu sync.RWMutex
	// idleStrikes holds the workspaces ("labID/workspaceID") the last idle pass
	// found idle without pausing them yet (see stopIdleWorkspaces). Not persisted:
	// losing it on restart only delays a pause by one pass.
	idleStrikes   map[string]bool
	idleStrikesMu sync.RWMutex
	// portalURLs caches each lab's portal URL as its last deployment reported it,
	// so brokering a sign-in does not cost a cluster call. Guarded by portalErrorsMu.
	portalURLs map[string]string
	// helpDrainAt remembers when each lab's portal outbox was last collected on
	// behalf of the admin's help-request poll, which every admin page runs (see
	// drainPortalsForHelp). It is a rate limiter, not state worth keeping: a
	// restart simply means the next poll collects once more.
	helpDrainAt map[string]time.Time
	helpDrainMu sync.Mutex
	// portalLocks holds one *sync.Mutex per lab ID, serializing that lab's portal
	// deployments and state syncs: two racing writers could otherwise leave the
	// older state in the cluster.
	portalLocks sync.Map
	// slidesErrors holds the last deployment failure of each template's SliDesk
	// deck, keyed "<labID>/<template>". Not persisted, and deliberately narrow:
	// it covers only what EnsureSlides itself refused (a host already taken, an
	// unreachable cluster). A failure of the clone or the build is visible in the
	// cluster, so SlidesStatus reads that live rather than caching it here.
	slidesErrors   map[string]string
	slidesErrorsMu sync.RWMutex
	// slidesLocks holds one *sync.Mutex per lab ID, serializing that lab's deck
	// reconciles for the same reason portalLocks does its portal's.
	slidesLocks sync.Map
	// slidesSuppress holds the labs no reconcile may deploy decks into: a lab whose
	// destroy has taken them down but which still reads as Completed, because
	// DestroyStack only marks it Destroyed once Pulumi returns, minutes later.
	// Without it the cleanup ticker would put the decks straight back, and on a BYO
	// cluster — whose namespace outlives the lab — nothing would ever prune them.
	slidesSuppress sync.Map
}

// SetMode sets which areas this process serves.
func (h *Handler) SetMode(mode Mode) {
	h.mode = mode
}

// SetPortalAuth wires what in-lab student portals need to sign students in:
// this instance's public URL, for the brokered providers, and a reader of its
// current student sign-in settings.
func (h *Handler) SetPortalAuth(publicURL string, snapshot func() StudentAuthSnapshot) {
	h.publicURL = strings.TrimRight(strings.TrimSpace(publicURL), "/")
	h.studentAuthSnapshot = snapshot
}

// SetAzureADConfigurer wires a callback so the handler can update Azure AD OAuth config at runtime.
func (h *Handler) SetAzureADConfigurer(fn func(clientID, clientSecret, tenantID string)) {
	h.azureADConfigurer = fn
}

// SetClassicLoginConfigurer wires a callback to enable/disable password-based student login at runtime.
func (h *Handler) SetClassicLoginConfigurer(fn func(disabled bool)) {
	h.classicLoginConfigurer = fn
}

// SetStudentPasswordConfigurer wires a callback so the handler can replace the
// password this instance's student area accepts at runtime.
func (h *Handler) SetStudentPasswordConfigurer(fn func(hash string)) {
	h.studentPasswordConfigurer = fn
}

// SetAdminGroupIDConfigurer wires a callback so the handler can update the admin Azure AD group ID at runtime.
func (h *Handler) SetAdminGroupIDConfigurer(fn func(groupID string)) {
	h.adminGroupIDConfigurer = fn
}

// SetClassicAdminLoginConfigurer wires a callback to enable/disable password-based admin login at runtime.
func (h *Handler) SetClassicAdminLoginConfigurer(fn func(disabled bool)) {
	h.classicAdminLoginConfigurer = fn
}

// SetAuditStore wires the audit log store. Not required — audit recording is
// a no-op when this is never called (e.g. in tests).
func (h *Handler) SetAuditStore(store *AuditStore) {
	h.auditStore = store
}

// recordAudit appends an audit entry if an audit store is configured. The
// actual write happens off the response's critical path (a goroutine),
// consistent with this codebase's convention for disk I/O triggered by a
// request (see the SaveJob comment in UploadTemplateToLab) — an audit-log
// write must never add latency to, or fail, the action it's recording.
func (h *Handler) recordAudit(actor, role, action, labID, detail string) {
	if h.auditStore == nil && h.portal == nil {
		return
	}
	entry := AuditEntry{
		At:     time.Now(),
		Actor:  actor,
		Role:   role,
		Action: action,
		LabID:  labID,
		Detail: detail,
	}
	// An in-lab portal has no audit log of its own: the entry goes to the admin's.
	if h.portal != nil {
		h.portal.reportAudit(entry)
		return
	}
	go func() {
		if err := h.auditStore.Record(entry); err != nil {
			log.Printf("[audit] failed to record %s: %v", action, err)
		}
	}()
}

// emailRegex is a simple email validation regex
var emailRegex = regexp.MustCompile(`^[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}$`)

// validateEmail validates an email address format
func validateEmail(email string) bool {
	if email == "" {
		return false
	}
	return emailRegex.MatchString(email)
}

// validateURL validates a URL format. This only checks shape (scheme + host
// present) — it is used for template git_repo/dotfiles_repo/config_repo
// fields that are cloned inside the student's own Kubernetes pod (see
// internal/providers/workspace/kube/kube.go's gitCloneInit), not by the
// EasyLab server itself, so ssh:// and other non-http(s) schemes are
// legitimately allowed here. For a URL the server itself will fetch, use
// validateServerFetchURL instead.
func validateURL(urlStr string) bool {
	if urlStr == "" {
		return false
	}
	u, err := url.Parse(urlStr)
	return err == nil && u.Scheme != "" && u.Host != ""
}

// maxResourceLinkLength bounds the lab resource link so a pasted blob cannot
// bloat every job file and student API response.
const maxResourceLinkLength = 2048

// errInvalidResourceLink is the client-safe message for a rejected resource link.
var errInvalidResourceLink = fmt.Errorf("the resource link must be a full http:// or https:// URL (for example https://example.com/slides), without a username or password")

// validateResourceLink checks the optional lab resource link (slides/website)
// shown to students. The server never fetches it, so there is no SSRF check:
// it only has to be a plain http(s) link a browser can open safely. Anything
// else (javascript:, data:, credentials in the URL) is rejected. Empty is allowed.
//
// url.Parse (and the browser's WHATWG parser) accept characters such as " ( ) =
// in a host, so a link like http://a"onmouseover=... would parse fine yet break
// out of an HTML attribute on the student page. Quote/markup characters,
// whitespace and control characters are therefore rejected anywhere in the
// link, and the hostname must be a plain DNS name or an IP address.
func validateResourceLink(link string) error {
	if link == "" {
		return nil
	}
	if len(link) > maxResourceLinkLength {
		return errInvalidResourceLink
	}
	for _, c := range link {
		if c <= ' ' || c == 0x7f || strings.ContainsRune("\"'<>`\\", c) {
			return errInvalidResourceLink
		}
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errInvalidResourceLink
	}
	if host := u.Hostname(); net.ParseIP(host) == nil && !resourceLinkHostRe.MatchString(host) {
		return errInvalidResourceLink
	}
	return nil
}

// resourceLinkHostRe matches a plain DNS hostname (internationalized names
// must be entered in their punycode xn-- form).
var resourceLinkHostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// validateServerFetchURL validates that a URL is safe for the EasyLab server
// itself to fetch (e.g. detectVariablesFromGit's git clone): http/https only,
// and not pointed at a loopback/link-local/private address (cloud metadata
// endpoints, internal-network hosts), to prevent SSRF via an admin-supplied
// URL. Do not use this for template git fields cloned inside a student pod —
// use validateURL there instead, since those legitimately support ssh://.
func validateServerFetchURL(urlStr string) bool {
	if urlStr == "" {
		return false
	}
	u, err := url.Parse(urlStr)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}

	host := u.Hostname()
	if host == "" {
		return false
	}
	if ips, err := net.LookupIP(host); err == nil {
		for _, ip := range ips {
			if isDisallowedTargetIP(ip) {
				return false
			}
		}
	} else if ip := net.ParseIP(host); ip != nil && isDisallowedTargetIP(ip) {
		// Host was a literal IP that didn't resolve via LookupIP.
		return false
	}

	return true
}

// isDisallowedTargetIP reports whether ip is a loopback, link-local, or
// private address that a server-side request should never be allowed to
// reach (this blocks e.g. 169.254.169.254 cloud metadata and RFC1918 hosts).
func isDisallowedTargetIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsPrivate() || ip.IsUnspecified()
}

// getFormValue gets a form value, trying PostFormValue first, then FormValue
func getFormValue(r *http.Request, key string) string {
	value := r.PostFormValue(key)
	if value == "" {
		value = r.FormValue(key)
	}
	return value
}

// atoiForm parses s as an int; returns 0 on empty or invalid input.
func atoiForm(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// cachedWorkspaceBackend pairs a built workspace.Backend with the kubeconfig and
// namespace it was built from, so a change (lab recreation) is detected as a
// cache miss instead of silently reusing a stale client.
type cachedWorkspaceBackend struct {
	kubeconfig string
	namespace  string
	backend    workspace.Backend
}

// workspaceCreateConcurrency returns the maximum number of workspace create/delete
// requests allowed to run at once, configurable via WORKSPACE_CREATE_CONCURRENCY
// env var. Defaults to 20.
func workspaceCreateConcurrency() int {
	if v := os.Getenv("WORKSPACE_CREATE_CONCURRENCY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 20
}

// pulumiExecutionConcurrency returns the maximum number of Pulumi executions
// (preview/up/destroy) allowed to run at once, configurable via
// PULUMI_EXECUTION_CONCURRENCY env var. Defaults to 5.
func pulumiExecutionConcurrency() int {
	if v := os.Getenv("PULUMI_EXECUTION_CONCURRENCY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 5
}

// NewHandler creates a new HTTP handler
func NewHandler(jobManager *JobManager, pulumiExec *PulumiExecutor, credentialsManager *CredentialsManager, ovhOptionsManager *OVHOptionsManager, azureOptionsManager *AzureOptionsManager, feedbackStore *FeedbackStore) *Handler {
	h := &Handler{
		jobManager:          jobManager,
		pulumiExec:          pulumiExec,
		newWorkspaceBackend: workspace.Default,
		scanCluster:         clusterscan.ScanKubeconfig,
		listClusterIssuers:  clusterscan.ListClusterIssuers,
		workspaceBackends:   make(map[string]*cachedWorkspaceBackend),
		workspaceCreateSem:  make(chan struct{}, workspaceCreateConcurrency()),
		pulumiExecSem:       make(chan struct{}, pulumiExecutionConcurrency()),
		bakeExecSem:         make(chan struct{}, bakeExecutionConcurrency()),
		bakeStatuses:        make(map[string]*bakeStatus),
		statsCache:          make(map[string]statsCacheEntry),
		templates:           make(map[string]*template.Template),
		credentialsManager:  credentialsManager,
		ovhOptionsManager:   ovhOptionsManager,
		azureOptionsManager: azureOptionsManager,
		feedbackStore:       feedbackStore,
		pendingSecrets:      newPendingSecretStore(),
		portalErrors:        make(map[string]string),
		portalURLs:          make(map[string]string),
		helpDrainAt:         make(map[string]time.Time),
		slidesErrors:        make(map[string]string),
	}
	// Credentials captured in the wizard are written once the lab's cluster is up.
	// The executor owns that moment; the handler owns the cluster connection — so
	// the executor calls back here rather than growing a backend of its own.
	if pulumiExec != nil {
		pulumiExec.afterProvision = func(jobID string) {
			h.applyPendingSecrets(jobID)
			// After the secrets, which the pre-pull may need to pull with. Async so a
			// slow cluster does not hold back the lab being reported ready.
			go h.reconcilePrepull(jobID)
			// Likewise for the lab's own student portal, when it asked for one.
			go h.reconcilePortal(jobID)
			// And for the devcontainer images, when the lab asked for them to be
			// baked up front. After the secrets too: a bake clones and pulls with them.
			go h.autoBakeLab(jobID)
			// Likewise the templates' SliDesk decks: the clone may need one of those
			// secrets, and a deck is served from the cluster that has just come up.
			// A lab coming up is the one thing that means it is not going down, so
			// this is where a destroy's suppression of its decks is lifted — which is
			// what gives a recreated lab its decks back.
			h.allowSlides(jobID)
			go h.reconcileSlidesProvisioned(jobID)
		}
	}
	return h
}

// workspaceBackendFor returns a cached workspace.Backend for labID, building and
// caching one via newWorkspaceBackend on a cache miss (including a kubeconfig or
// namespace change). Reusing the backend avoids rebuilding a Kubernetes client —
// and its TLS handshake — on every request that touches a lab's workspaces.
func (h *Handler) workspaceBackendFor(labID, kubeconfig, namespace string) (workspace.Backend, error) {
	h.workspaceBackendsMu.RLock()
	cached, ok := h.workspaceBackends[labID]
	h.workspaceBackendsMu.RUnlock()
	if ok && cached.kubeconfig == kubeconfig && cached.namespace == namespace {
		return cached.backend, nil
	}

	backend, err := h.newWorkspaceBackend(kubeconfig, namespace)
	if err != nil {
		return nil, err
	}

	h.workspaceBackendsMu.Lock()
	h.workspaceBackends[labID] = &cachedWorkspaceBackend{kubeconfig: kubeconfig, namespace: namespace, backend: backend}
	h.workspaceBackendsMu.Unlock()

	return backend, nil
}

// evictWorkspaceBackend drops any cached backend for labID. Called when a lab is
// permanently removed (DeleteLab) so the cache does not grow unbounded over the
// server's lifetime.
func (h *Handler) evictWorkspaceBackend(labID string) {
	h.workspaceBackendsMu.Lock()
	delete(h.workspaceBackends, labID)
	h.workspaceBackendsMu.Unlock()
}

// Upload size limits, named so the same value is easy to recognize (and keep
// consistent) across every call site that needs one, instead of repeating the
// bit-shift literal.
const (
	maxUploadSizeSmall  = 10 << 20 // 10MB — small form submissions with no large attachment
	maxUploadSizeMedium = 32 << 20 // 32MB — moderate attachments
	maxUploadSizeLarge  = 50 << 20 // 50MB — full template/devcontainer archive uploads
)

// parseForm handles both multipart and urlencoded form data parsing
func (h *Handler) parseForm(w http.ResponseWriter, r *http.Request, maxSize int64) error {
	if maxSize == 0 {
		maxSize = maxUploadSizeLarge // default (increased for template file uploads)
	}

	contentType := r.Header.Get("Content-Type")
	log.Printf("Content-Type: %s", contentType)

	// Handle multipart/form-data
	if strings.HasPrefix(contentType, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxSize); err != nil {
			log.Printf("Failed to parse multipart form: %v", err)
			return fmt.Errorf("failed to parse multipart form: %w", err)
		}
		log.Printf("Form parsed successfully (multipart)")
		return nil
	}

	// Handle application/x-www-form-urlencoded or missing Content-Type
	// ParseForm works for both urlencoded forms and can handle missing Content-Type
	// by detecting the form data in the request body
	if err := r.ParseForm(); err != nil {
		log.Printf("Failed to parse form: %v", err)
		return fmt.Errorf("failed to parse form: %w", err)
	}
	log.Printf("Form parsed successfully (urlencoded or auto-detected)")
	return nil
}

// getOVHCredentials retrieves OVH credentials and returns an HTML error if not configured (backward compatibility)
func (h *Handler) getOVHCredentials(w http.ResponseWriter) (*OVHCredentials, error) {
	creds, err := h.credentialsManager.GetCredentials("ovh")
	if err != nil {
		log.Printf("OVH credentials not configured: %v", err)
		h.renderHTMLError(w, "OVH Credentials Not Configured", "Please configure your OVH credentials first.", `<a href="/credentials?provider=ovh" class="btn btn-primary">Configure OVH Credentials</a>`)
		return nil, err
	}
	return creds.(*OVHCredentials), nil
}

// getProviderCredentials retrieves provider credentials based on provider name
func (h *Handler) getProviderCredentials(w http.ResponseWriter, providerName string) (ProviderCredentials, error) {
	if providerName == "" {
		providerName = "ovh" // Default to OVH for backward compatibility
	}

	creds, err := h.credentialsManager.GetCredentials(providerName)
	if err != nil {
		log.Printf("%s credentials not configured: %v", providerName, err)
		h.renderHTMLError(w, fmt.Sprintf("%s Credentials Not Configured", strings.ToUpper(providerName)),
			fmt.Sprintf("Please configure your %s credentials first.", strings.ToUpper(providerName)),
			fmt.Sprintf(`<a href="/credentials?provider=%s" class="btn btn-primary">Configure Credentials</a>`, providerName))
		return nil, err
	}
	return creds, nil
}

// rehydrateProviderCredentials repopulates the provider API credentials on a
// LabConfig from the in-memory CredentialsManager. Credentials are no longer
// persisted with the job, so any operation that runs Pulumi against a lab loaded
// from disk (destroy, recreate, retry, and the background auto-deletion) must
// call this first. It returns a plain error rather than writing an HTTP
// response, so it is usable from both HTTP handlers and the cleanup goroutine.
//
// A BYO-Kubernetes lab needs no provider credentials, so it is a no-op.
func (h *Handler) rehydrateProviderCredentials(config *LabConfig) error {
	if config == nil || config.UseExistingCluster {
		return nil
	}

	provider := config.Provider
	if provider == "" {
		provider = "ovh" // Default to OVH for backward compatibility
	}

	switch provider {
	case "ovh":
		creds, err := h.credentialsManager.GetOVHCredentials()
		if err != nil {
			return fmt.Errorf("OVH credentials not configured: %w", err)
		}
		config.OvhApplicationKey = creds.ApplicationKey
		config.OvhApplicationSecret = creds.ApplicationSecret
		config.OvhConsumerKey = creds.ConsumerKey
		config.OvhServiceName = creds.ServiceName
		config.OvhEndpoint = creds.Endpoint
	case "azure":
		creds, err := h.credentialsManager.GetAzureCredentials()
		if err != nil {
			return fmt.Errorf("Azure credentials not configured: %w", err)
		}
		config.AzureClientID = creds.ClientID
		config.AzureClientSecret = creds.ClientSecret
		config.AzureTenantID = creds.TenantID
		config.AzureSubscriptionID = creds.SubscriptionID
	}

	return nil
}

// parseNodeSelectorFromForm reads repeated key/value form fields (e.g. from
// keyField="traefik_nodeselector_key") into a node selector map, skipping
// blank keys. Returns nil if no keys were submitted.
func parseNodeSelectorFromForm(r *http.Request, keyField, valueField string) map[string]string {
	keys := r.Form[keyField]
	if len(keys) == 0 {
		return nil
	}
	values := r.Form[valueField]
	selector := make(map[string]string)
	for i, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		v := ""
		if i < len(values) {
			v = values[i]
		}
		selector[k] = v
	}
	if len(selector) == 0 {
		return nil
	}
	return selector
}

// parseWorkspaceTemplatesFromForm extracts workspace template entries from the form.
// Expects template_N_name, template_N_ide, template_N_image, template_N_git_repo,
// template_N_cpu, template_N_memory, template_N_cpu_limit, template_N_memory_limit,
// template_N_disk_size, template_N_draft, template_N_ephemeral,
// template_N_storage_class, template_N_home_dir, template_N_auto_run_tasks,
// repeated template_N_env_name / template_N_env_value pairs,
// and repeated template_N_nodeselector_key / template_N_nodeselector_value pairs.
func parseWorkspaceTemplatesFromForm(r *http.Request) []WorkspaceTemplate {
	var templates []WorkspaceTemplate
	for i := 0; ; i++ {
		name := getFormValue(r, fmt.Sprintf("template_%d_name", i))
		if name == "" {
			break
		}
		t := WorkspaceTemplate{
			Name:          name,
			Description:   strings.TrimSpace(getFormValue(r, fmt.Sprintf("template_%d_description", i))),
			ResourceLink:  strings.TrimSpace(getFormValue(r, fmt.Sprintf("template_%d_resource_link", i))),
			IDE:           getFormValue(r, fmt.Sprintf("template_%d_ide", i)),
			HomeDir:       strings.TrimSpace(getFormValue(r, fmt.Sprintf("template_%d_home_dir", i))),
			Image:         getFormValue(r, fmt.Sprintf("template_%d_image", i)),
			GitRepo:       getFormValue(r, fmt.Sprintf("template_%d_git_repo", i)),
			GitBranch:     getFormValue(r, fmt.Sprintf("template_%d_git_branch", i)),
			GitFolder:     getFormValue(r, fmt.Sprintf("template_%d_git_folder", i)),
			GitShallow:    getFormValue(r, fmt.Sprintf("template_%d_git_shallow", i)) != "",
			CPU:           getFormValue(r, fmt.Sprintf("template_%d_cpu", i)),
			Memory:        getFormValue(r, fmt.Sprintf("template_%d_memory", i)),
			CPULimit:      getFormValue(r, fmt.Sprintf("template_%d_cpu_limit", i)),
			MemoryLimit:   getFormValue(r, fmt.Sprintf("template_%d_memory_limit", i)),
			DiskSize:      getFormValue(r, fmt.Sprintf("template_%d_disk_size", i)),
			Draft:         getFormValue(r, fmt.Sprintf("template_%d_draft", i)) != "",
			Ephemeral:     getFormValue(r, fmt.Sprintf("template_%d_ephemeral", i)) != "",
			StorageClass:  getFormValue(r, fmt.Sprintf("template_%d_storage_class", i)),
			StartupScript: getFormValue(r, fmt.Sprintf("template_%d_startup_script", i)),
			DotfilesRepo:  getFormValue(r, fmt.Sprintf("template_%d_dotfiles_repo", i)),
			Extensions:    splitList(getFormValue(r, fmt.Sprintf("template_%d_extensions", i))),
			AutoRunTasks:  getFormValue(r, fmt.Sprintf("template_%d_auto_run_tasks", i)) != "",
			GitAuthSecret: getFormValue(r, fmt.Sprintf("template_%d_git_auth_secret", i)),
		}

		envNames := r.Form[fmt.Sprintf("template_%d_env_name", i)]
		envValues := r.Form[fmt.Sprintf("template_%d_env_value", i)]
		if len(envNames) > 0 {
			t.Env = make(map[string]string)
			for j, en := range envNames {
				en = strings.TrimSpace(en)
				if en == "" {
					continue
				}
				ev := ""
				if j < len(envValues) {
					ev = envValues[j]
				}
				t.Env[en] = ev
			}
		}

		nsKeys := r.Form[fmt.Sprintf("template_%d_nodeselector_key", i)]
		nsValues := r.Form[fmt.Sprintf("template_%d_nodeselector_value", i)]
		if len(nsKeys) > 0 {
			t.NodeSelector = make(map[string]string)
			for j, nk := range nsKeys {
				nk = strings.TrimSpace(nk)
				if nk == "" {
					continue
				}
				nv := ""
				if j < len(nsValues) {
					nv = nsValues[j]
				}
				t.NodeSelector[nk] = nv
			}
		}

		t.Sidecars = parseSidecarsFromForm(r, i)
		t.Mounts = parseMountsFromForm(r, i)
		t.Slides = parseSlidesFromForm(r, i)

		templates = append(templates, t)
	}
	return templates
}

// parseSlidesFromForm reads template i's SliDesk block, or nil when the admin
// gave no repository. Nil rather than an empty struct on purpose: a lab that asks
// for no deck must serialize exactly as it did before the field existed, so an
// untouched templates export does not start carrying an empty slides: {}.
//
// url is deliberately not read from the form. It is EasyLab's output, written by
// the slides reconcile; taking it from a request would let a replayed form claim a
// deck exists at an address nothing served.
func parseSlidesFromForm(r *http.Request, i int) *SlidesConfig {
	return slidesFromForm(r, fmt.Sprintf("template_%d_", i))
}

// slidesFromForm reads one template's deck from prefixed form fields. The wizard
// numbers its rows, so it passes "template_<i>_"; the devcontainer import panel
// describes a single template and passes "". The prefix is the only difference
// between them, and the rule above — no repo means nil, never an empty struct —
// lives here so both inherit it rather than restating it and drifting apart.
func slidesFromForm(r *http.Request, prefix string) *SlidesConfig {
	repo := strings.TrimSpace(getFormValue(r, prefix+"slides_repo"))
	if repo == "" {
		return nil
	}
	return &SlidesConfig{
		Repo:       repo,
		Branch:     strings.TrimSpace(getFormValue(r, prefix+"slides_branch")),
		Folder:     strings.TrimSpace(getFormValue(r, prefix+"slides_folder")),
		AuthSecret: strings.TrimSpace(getFormValue(r, prefix+"slides_auth_secret")),
	}
}

// splitList splits a comma/newline-separated string into trimmed, non-empty items.
func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// parseSidecarsFromForm reads index-aligned template_N_sidecar_* arrays.
// Ports are comma-separated ints; env is comma-separated KEY=VAL pairs.
func parseSidecarsFromForm(r *http.Request, i int) []WorkspaceSidecar {
	names := r.Form[fmt.Sprintf("template_%d_sidecar_name", i)]
	images := r.Form[fmt.Sprintf("template_%d_sidecar_image", i)]
	ports := r.Form[fmt.Sprintf("template_%d_sidecar_ports", i)]
	envs := r.Form[fmt.Sprintf("template_%d_sidecar_env", i)]
	privileged := r.Form[fmt.Sprintf("template_%d_sidecar_privileged", i)]
	capabilities := r.Form[fmt.Sprintf("template_%d_sidecar_capabilities", i)]
	var sidecars []WorkspaceSidecar
	for j, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		sc := WorkspaceSidecar{Name: n}
		if j < len(images) {
			sc.Image = strings.TrimSpace(images[j])
		}
		if j < len(ports) {
			for _, p := range splitList(ports[j]) {
				if n, err := strconv.Atoi(p); err == nil {
					sc.Ports = append(sc.Ports, n)
				}
			}
		}
		if j < len(envs) {
			for _, kv := range splitList(envs[j]) {
				if k, v, ok := strings.Cut(kv, "="); ok {
					if sc.Env == nil {
						sc.Env = map[string]string{}
					}
					sc.Env[strings.TrimSpace(k)] = strings.TrimSpace(v)
				}
			}
		}
		if j < len(privileged) {
			sc.Privileged = privileged[j] == "true"
		}
		if j < len(capabilities) {
			sc.Capabilities = splitList(capabilities[j])
		}
		sidecars = append(sidecars, sc)
	}
	return sidecars
}

// parseMountsFromForm reads index-aligned template_N_mount_* arrays.
func parseMountsFromForm(r *http.Request, i int) []WorkspaceMount {
	types := r.Form[fmt.Sprintf("template_%d_mount_type", i)]
	names := r.Form[fmt.Sprintf("template_%d_mount_name", i)]
	paths := r.Form[fmt.Sprintf("template_%d_mount_path", i)]
	var mounts []WorkspaceMount
	for j, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		m := WorkspaceMount{Name: n}
		if j < len(types) {
			m.Type = strings.TrimSpace(types[j])
		}
		if j < len(paths) {
			m.Path = strings.TrimSpace(paths[j])
		}
		if m.Path == "" {
			continue
		}
		mounts = append(mounts, m)
	}
	return mounts
}

// toWorkspaceSidecars maps server sidecar structs to backend types.
func toWorkspaceSidecars(in []WorkspaceSidecar) []workspace.Sidecar {
	if len(in) == 0 {
		return nil
	}
	out := make([]workspace.Sidecar, 0, len(in))
	for _, s := range in {
		out = append(out, workspace.Sidecar{
			Name:         s.Name,
			Image:        s.Image,
			Ports:        s.Ports,
			Env:          s.Env,
			Privileged:   s.Privileged,
			Capabilities: s.Capabilities,
		})
	}
	return out
}

// toWorkspaceMounts maps server mount structs to backend types.
func toWorkspaceMounts(in []WorkspaceMount) []workspace.Mount {
	if len(in) == 0 {
		return nil
	}
	out := make([]workspace.Mount, 0, len(in))
	for _, m := range in {
		out = append(out, workspace.Mount{Type: m.Type, Name: m.Name, Path: m.Path})
	}
	return out
}

// toWorkspaceDevcontainer maps the template's devcontainer config to the backend
// type. A disabled block is the same as none: the template's image is used.
func toWorkspaceDevcontainer(in *DevcontainerConfig) *workspace.DevcontainerSpec {
	if in == nil || !in.Enabled {
		return nil
	}
	return &workspace.DevcontainerSpec{
		Dir:                in.Dir,
		CacheRepo:          in.CacheRepo,
		RegistryAuthSecret: in.RegistryAuthSecret,
		FallbackImage:      in.FallbackImage,
		Insecure:           in.Insecure,
		ConfigRepo:         in.ConfigRepo,
		ConfigBranch:       in.ConfigBranch,
		ConfigAuthSecret:   in.ConfigAuthSecret,
	}
}

// createLabConfigFromForm creates a LabConfig from form data and provider credentials.
func (h *Handler) createLabConfigFromForm(r *http.Request, providerCreds ProviderCredentials) *LabConfig {
	// Get stack name with default
	stackName := r.FormValue("stack_name")
	if stackName == "" {
		stackName = "dev"
	}

	useExistingCluster := r.FormValue("use_existing_cluster") == "true"

	templates := parseWorkspaceTemplatesFromForm(r)

	config := &LabConfig{
		StackName:          stackName,
		Description:        strings.TrimSpace(r.FormValue("description")),
		UseExistingCluster: useExistingCluster,

		WorkspaceNamespace: r.FormValue("workspace_namespace"),
		WorkspaceTemplates: templates,

		Domain:         r.FormValue("domain"),
		AcmeEmail:      r.FormValue("acme_email"),
		WildcardDomain: r.FormValue("wildcard_domain"),

		DNSProvider:          r.FormValue("dns_provider"),
		DNSZone:              r.FormValue("dns_zone"),
		UseExternalDNS:       r.FormValue("use_external_dns") == "true",
		StudentPortal:        r.FormValue("student_portal") == "true",
		AutoBake:             r.FormValue("auto_bake") == "true",
		DNSAlreadyConfigured: r.FormValue("dns_already_configured") == "true",
	}

	installNginx := r.FormValue("install_nginx_ingress") == "true"
	config.InstallNginxIngress = &installNginx
	// Read in both modes: reusing a controller it says where to find it,
	// installing one it says where to put it. Trimmed because on the install path
	// it becomes a Kubernetes namespace name, which cannot carry whitespace.
	config.NginxIngressNamespace = strings.TrimSpace(r.FormValue("nginx_ingress_namespace"))
	if !installNginx {
		config.NginxIngressServiceName = r.FormValue("nginx_ingress_service_name")
		// Only read when reusing a controller: one EasyLab installs itself is
		// always Traefik, so there is no class to choose.
		config.IngressClassName = strings.TrimSpace(r.FormValue("ingress_class_name"))
	} else {
		config.TraefikNodeSelector = parseNodeSelectorFromForm(r, "traefik_nodeselector_key", "traefik_nodeselector_value")
	}
	installCertM := r.FormValue("install_cert_manager") == "true"
	config.InstallCertManager = &installCertM
	// Same as the ingress namespace above: the target namespace on the install
	// path, the lookup namespace when reusing.
	config.CertManagerNamespace = strings.TrimSpace(r.FormValue("cert_manager_namespace"))
	if !installCertM {
		config.ClusterIssuerName = r.FormValue("cluster_issuer_name")
	} else {
		config.CertManagerNodeSelector = parseNodeSelectorFromForm(r, "certmanager_nodeselector_key", "certmanager_nodeselector_value")
	}

	if config.DNSProvider != "" {
		if dnsP, _ := dnsregistry.Get(config.DNSProvider); dnsP != nil {
			config.DNSCredentials = make(map[string]string)
			for _, f := range dnsP.GetCredentialFields() {
				config.DNSCredentials[f.Name] = r.FormValue("dns_cred_" + f.Name)
			}
		}
	}

	workspaceLifetime, _ := strconv.Atoi(r.FormValue("workspace_lifetime_hours"))
	if r.FormValue("workspace_lifetime_unit") == "days" {
		workspaceLifetime *= 24
	}
	config.WorkspaceLifetimeHours = workspaceLifetime
	config.WorkspaceIdleTimeoutMinutes = normalizeIdleTimeout(atoiForm(r.FormValue("workspace_idle_timeout_minutes")))

	if labDeletionDateStr := r.FormValue("lab_deletion_date"); labDeletionDateStr != "" {
		if d, err := time.Parse("2006-01-02", labDeletionDateStr); err == nil {
			hour, minute := 23, 59
			if labDeletionTimeStr := r.FormValue("lab_deletion_time"); labDeletionTimeStr != "" {
				if t, err := time.Parse("15:04", labDeletionTimeStr); err == nil {
					hour, minute = t.Hour(), t.Minute()
				}
			}
			deletion := time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, time.Local)
			config.LabDeletionDate = &deletion
		}
	}

	// A close date that is malformed or already past is dropped rather than
	// rejected, the same way the deletion date above ignores a date it cannot
	// parse: a lab is created to be used, so it is never born closed.
	if closeDate, err := parseLabCloseDate(r); err == nil {
		config.LabCloseDate = closeDate
	}

	if !useExistingCluster {
		// Parse integer fields only for new infrastructure
		desiredNodeCount, _ := strconv.Atoi(r.FormValue("nodepool_desired_node_count"))
		minNodeCount, _ := strconv.Atoi(r.FormValue("nodepool_min_node_count"))
		maxNodeCount, _ := strconv.Atoi(r.FormValue("nodepool_max_node_count"))

		// Get provider from form (default to "ovh" for backward compatibility)
		provider := r.FormValue("provider")
		if provider == "" {
			provider = "ovh"
		}

		config.Provider = provider
		config.NetworkGatewayName = r.FormValue("network_gateway_name")
		config.NetworkGatewayModel = r.FormValue("network_gateway_model")
		config.NetworkPrivateNetworkName = r.FormValue("network_private_network_name")
		config.NetworkRegion = r.FormValue("network_region")
		config.NetworkMask = r.FormValue("network_mask")
		config.NetworkStartIP = r.FormValue("network_start_ip")
		config.NetworkEndIP = r.FormValue("network_end_ip")
		config.NetworkID = r.FormValue("network_id")
		config.K8sClusterName = r.FormValue("k8s_cluster_name")
		config.NodePoolName = r.FormValue("nodepool_name")
		config.NodePoolFlavor = r.FormValue("nodepool_flavor")
		config.NodePoolDesiredNodeCount = desiredNodeCount
		config.NodePoolMinNodeCount = minNodeCount
		config.NodePoolMaxNodeCount = maxNodeCount

		// Copy provider-specific credentials into config
		switch c := providerCreds.(type) {
		case *OVHCredentials:
			config.OvhApplicationKey = c.ApplicationKey
			config.OvhApplicationSecret = c.ApplicationSecret
			config.OvhConsumerKey = c.ConsumerKey
			config.OvhServiceName = c.ServiceName
			config.OvhEndpoint = c.Endpoint
		case *AzureCredentials:
			config.AzureClientID = c.ClientID
			config.AzureClientSecret = c.ClientSecret
			config.AzureTenantID = c.TenantID
			config.AzureSubscriptionID = c.SubscriptionID
			config.AzureLocation = r.FormValue("azure_location")
		}
	}

	// Validate ACME email if provided
	if config.AcmeEmail != "" && !validateEmail(config.AcmeEmail) {
		log.Printf("Warning: Invalid email format in AcmeEmail: %s", config.AcmeEmail)
	}

	// Validate Git repository URLs for workspace templates
	for i, t := range config.WorkspaceTemplates {
		if t.GitRepo != "" && !validateURL(t.GitRepo) {
			log.Printf("Warning: Invalid Git repository URL for template %d: %s", i, t.GitRepo)
		}
	}

	return config
}

// namespacedDNSIssuerScope returns the DNS issuer scope a newly created lab is
// deployed with: utils.DNSIssuerScopeNamespace when the admin picked "Set it up
// for me" with a DNS provider and supplied credentials, so the lab's DNS-01
// Issuer and credential Secret live in its own workspace namespace and another
// lab can use a different DNS account or zone. Empty otherwise, which keeps the
// ClusterIssuer behaviour:
//
//   - "Already configured" reuses an existing ClusterIssuer by name;
//   - without credentials there is nothing to build an issuer from, and a lab
//     joining a shared cluster that way reuses the sitting lab's ClusterIssuer
//     (see adoptIssuer).
//
// Only ever called at creation: an existing lab keeps the scope it was deployed
// with, since changing it replaces the issuer under the lab's certificate.
func namespacedDNSIssuerScope(cfg *LabConfig) string {
	if cfg == nil || cfg.DNSProvider == "" || cfg.DNSAlreadyConfigured {
		return ""
	}
	if len(cfg.DNSCredentials) == 0 || allValuesEmpty(cfg.DNSCredentials) {
		return ""
	}
	return utils.DNSIssuerScopeNamespace
}

// validateDNSConfig rejects a DNS-provider selection that cannot produce a valid
// A record: a missing zone, or a domain that does not sit inside the zone. Without
// this check the empty/mismatched zone only surfaces as an OVH 404 deep inside
// pulumi up (ingress/https.go strips the zone off the domain to derive the subdomain).
func validateDNSConfig(cfg *LabConfig) error {
	if cfg.DNSProvider == "" {
		return nil
	}
	zone := strings.TrimSpace(cfg.DNSZone)
	if zone == "" {
		return fmt.Errorf("DNS Zone is required when a DNS provider is selected")
	}
	if cfg.Domain != "" && cfg.Domain != zone && !strings.HasSuffix(cfg.Domain, "."+zone) {
		return fmt.Errorf("domain %q is not inside DNS zone %q", cfg.Domain, zone)
	}
	if cfg.UseExternalDNS && cfg.Domain == "" {
		return fmt.Errorf("ExternalDNS requires a domain")
	}
	return nil
}

// labConfigWarnings reports configurations that deploy successfully but do not
// work, so the admin hears about them at creation time rather than from a student.
// These are warnings, not errors: managing DNS by hand outside EasyLab is a
// legitimate setup, and refusing it would break existing labs.
func labConfigWarnings(cfg *LabConfig) []string {
	var warnings []string
	if cfg == nil || cfg.Domain == "" {
		return nil
	}

	if cfg.DNSProvider == "" {
		// Workspace hostnames are "{workspace}.{domain}", so without a wildcard
		// record none of them resolve — and cert-manager's HTTP-01 self-check fails
		// on the same lookup, leaving every workspace certificate pending.
		warnings = append(warnings, fmt.Sprintf(
			"No DNS provider selected: create a wildcard A record %q pointing at the lab's ingress IP, "+
				"or workspace URLs will not resolve and their certificates will stay pending.",
			"*."+cfg.Domain))

		// Per-workspace certificates are only used on this path; the wildcard
		// certificate needs a DNS-01 challenge, which needs a DNS provider.
		warnings = append(warnings, "Without a DNS provider each workspace requests its own Let's Encrypt "+
			"certificate, which is capped at 50 per registered domain per week across every subdomain.")
	}

	return warnings
}

// executeLabJob creates a job and starts execution, returning the job ID and HTML response
func (h *Handler) executeLabJob(config *LabConfig, isDryRun bool) (string, string) {
	// Create job
	jobID := h.jobManager.CreateJob(config)
	return h.executeLabJobWithID(config, isDryRun, jobID)
}

// executeLabJobWithID starts execution for an existing job, returning the job ID and HTML response
func (h *Handler) executeLabJobWithID(config *LabConfig, isDryRun bool, jobID string) (string, string) {
	if isDryRun {
		log.Printf("Dry run job started: %s", jobID)
	} else {
		log.Printf("Job started: %s", jobID)
	}

	// Start execution in a goroutine
	go func() {
		h.pulumiExecSem <- struct{}{}
		defer func() { <-h.pulumiExecSem }()
		if isDryRun {
			log.Printf("Starting Pulumi preview for job: %s", jobID)
			if err := h.pulumiExec.Preview(jobID); err != nil {
				log.Printf("Pulumi preview failed for job %s: %v", jobID, err)
				return
			}
			log.Printf("Pulumi preview completed for job: %s", jobID)
		} else {
			log.Printf("Starting Pulumi execution for job: %s", jobID)
			if err := h.pulumiExec.Execute(jobID); err != nil {
				log.Printf("Pulumi execution failed for job %s: %v", jobID, err)
				return
			}
			log.Printf("Pulumi execution completed for job: %s", jobID)
		}
	}()

	// Prepare response
	title := fmt.Sprintf("Job Created: %s", template.HTMLEscapeString(jobID))
	if isDryRun {
		title = fmt.Sprintf("Dry Run Started: %s", template.HTMLEscapeString(jobID))
	}

	html := fmt.Sprintf(`
		<div class="job-created">
			<h3>%s</h3>
			<div id="job-status" hx-get="/api/jobs/%s/status" hx-trigger="load" hx-swap="innerHTML">
				<p>Loading status...</p>
			</div>
		</div>`, title, template.HTMLEscapeString(jobID))

	return jobID, html
}

// serveTemplate serves a template with optional data and no-cache headers
func (h *Handler) serveTemplate(w http.ResponseWriter, templateName string, data interface{}) error {
	// Use cached template
	tmpl, err := h.getTemplate(templateName)
	if err != nil {
		log.Printf("Failed to load template %s: %v", templateName, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return err
	}

	// Prevent caching
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	// Execute the base template which includes all page-specific blocks
	if err := tmpl.ExecuteTemplate(w, "base", data); err != nil {
		log.Printf("Failed to execute template %s: %v", templateName, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return err
	}

	return nil
}

// renderHTMLError renders a standardized HTML error message
func (h *Handler) renderHTMLError(w http.ResponseWriter, title, message string, optionalLink ...string) {
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `<div class="error-message">`)
	fmt.Fprintf(w, `<h3>%s</h3>`, template.HTMLEscapeString(title))
	fmt.Fprintf(w, `<p>%s</p>`, template.HTMLEscapeString(message))
	if len(optionalLink) > 0 {
		fmt.Fprint(w, optionalLink[0])
	}
	fmt.Fprintf(w, `</div>`)
}

// getTemplate retrieves a cached template by filename, loading it lazily if needed
func (h *Handler) getTemplate(filename string) (*template.Template, error) {
	// Fast path: check cache first
	h.templatesMu.RLock()
	tmpl, ok := h.templates[filename]
	h.templatesMu.RUnlock()
	if ok {
		return tmpl, nil
	}

	// Slow path: load template
	h.templatesMu.Lock()
	defer h.templatesMu.Unlock()

	// Double-check after acquiring write lock
	if tmpl, ok := h.templates[filename]; ok {
		return tmpl, nil
	}

	// Map filename to full path
	templatePaths := map[string]string{
		"index.html":               "web/index.html",
		"admin.html":               "web/admin.html",
		"student-dashboard.html":   "web/student-dashboard.html",
		"student-workspaces.html":  "web/student-workspaces.html",
		"student-feedback.html":    "web/student-feedback.html",
		"admin-feedback.html":      "web/admin-feedback.html",
		"admin-audit-log.html":     "web/admin-audit-log.html",
		"admin-help-requests.html": "web/admin-help-requests.html",
		"credentials.html":         "web/credentials.html",
		"dns-profiles.html":        "web/dns-profiles.html",
		"cluster-profiles.html":    "web/cluster-profiles.html",
		"ovh-credentials.html":     "web/ovh-credentials.html", // Keep for backward compatibility
		"ovh-options.html":         "web/ovh-options.html",
		"azure-options.html":       "web/azure-options.html",
		"azure-provider.html":      "web/azure-provider.html",
		"azure-ad.html":            "web/azure-ad.html",
		"github-auth.html":         "web/github-auth.html",
		"gitlab-auth.html":         "web/gitlab-auth.html",
		"portal-settings.html":     "web/portal-settings.html",
		"branding.html":            "web/branding.html",
		"labs-list.html":           "web/labs-list.html",
		"lab-detail.html":          "web/lab-detail.html",
		"admin-stats.html":         "web/admin-stats.html",
		"promote-new-lab.html":     "web/promote-new-lab.html",
	}

	tmplPath, ok := templatePaths[filename]
	if !ok {
		return nil, fmt.Errorf("template %s not found", filename)
	}

	// Shared partials a page pulls in with {{template "..."}}. They have to be
	// parsed alongside the page or the define is unknown at execution time.
	extraPartials := map[string][]string{
		"admin.html":            {"web/partials/template-editor.html"},
		"lab-detail.html":       {"web/partials/template-editor.html"},
		"credentials.html":      {"web/partials/credential-storage.html"},
		"dns-profiles.html":     {"web/partials/credential-storage.html"},
		"cluster-profiles.html": {"web/partials/credential-storage.html"},
		"promote-new-lab.html":  {"web/partials/credential-storage.html"},
	}

	var err error
	// Parse base template, page template and any shared partials together
	files := append([]string{"web/base.html", tmplPath}, extraPartials[filename]...)
	tmpl, err = template.New("base.html").Funcs(templateFuncMap).ParseFiles(files...)
	if err != nil {
		return nil, fmt.Errorf("failed to load template %s: %w", tmplPath, err)
	}

	// Execute the base template which will include the page-specific blocks
	h.templates[filename] = tmpl
	return tmpl, nil
}

// ServeUI serves the main HTML UI (homepage)
func (h *Handler) ServeUI(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	// An in-lab portal has a single audience: skip the "who are you" page.
	if h.mode == ModeStudent {
		http.Redirect(w, r, "/student/dashboard", http.StatusSeeOther)
		return
	}

	h.serveTemplate(w, "index.html", map[string]interface{}{
		// False only on an admin-only instance, where students have no space here.
		"ShowStudentSpace": h.mode != ModeAdmin,
	})
}

// ServeAdminUI serves the admin HTML UI
func (h *Handler) ServeAdminUI(w http.ResponseWriter, r *http.Request) {
	// Check if credentials are configured
	hasCredentials := h.credentialsManager.HasCredentials("ovh")

	data := map[string]interface{}{
		"HasCredentials": hasCredentials,
		// A new lab gets its own student portal unless this build has no image
		// to run one from (see portalImage).
		"PortalAvailable": h.effectivePortalImage() != "",
		// Ready-made starting points offered above the workspace template form.
		"WorkspacePresets": workspacePresets(),
	}
	// Saved DNS profiles the wizard offers in place of typing DNS credentials.
	data["DNSProfiles"], data["DNSProfilesLocked"] = h.wizardDNSProfiles()
	// Saved cluster profiles the wizard offers in place of uploading a kubeconfig.
	data["ClusterProfiles"], data["ClusterProfilesLocked"] = h.wizardClusterProfiles()
	// Credential storage state: a locked or unreadable vault means saved provider
	// credentials and DNS profiles cannot be reused in this lab, so the wizard warns
	// about it up front instead of letting the admin find out step by step.
	data["Storage"] = h.credentialStorageView()
	if h.ovhOptionsManager != nil {
		cfg := h.ovhOptionsManager.GetConfig()
		data["FlavorMinVCPUs"] = cfg.FlavorMinVCPUs
		data["FlavorMaxVCPUs"] = cfg.FlavorMaxVCPUs
		data["FlavorMinRAM"] = cfg.FlavorMinRAM
		data["FlavorMaxRAM"] = cfg.FlavorMaxRAM
	} else {
		data["FlavorMinVCPUs"] = 0
		data["FlavorMaxVCPUs"] = 0
		data["FlavorMinRAM"] = 0
		data["FlavorMaxRAM"] = 0
	}

	h.serveTemplate(w, "admin.html", data)
}

// processLabRequest handles common lab request processing logic
func (h *Handler) processLabRequest(w http.ResponseWriter, r *http.Request, isDryRun bool) {
	// Parse form data - handle both multipart and urlencoded (50MB for template files)
	if err := h.parseForm(w, r, maxUploadSizeLarge); err != nil {
		log.Printf("Failed to parse form: %v", err)
		h.renderHTMLError(w, "Form Parse Error", "Failed to parse form data, please try again.")
		return
	}

	useExistingCluster := r.FormValue("use_existing_cluster") == "true"

	// Resolve the workspace templates up front: a mistake in the YAML editor must
	// fail here, before any job or directory exists.
	templates, err := workspaceTemplatesFromRequest(r)
	if err != nil {
		log.Printf("Invalid workspace templates YAML: %v", err)
		h.renderHTMLError(w, "Invalid Workspace Templates YAML", err.Error())
		return
	}
	// An admin who validates first sees these in the editor's toast; one who goes
	// straight to Create does not, so leave a trail here. The message names the key
	// and template, never the URL, which is what carries the token.
	for _, warn := range gitCredentialWarnings(templates) {
		log.Printf("Workspace template warning (%s): %s", warn.Key, warn.Message)
	}
	for _, warn := range providerKeyWarnings(templates) {
		log.Printf("Workspace template warning (%s): %s", warn.Key, warn.Message)
	}

	// Credentials the admin entered in the wizard. Parsed here so a mistake fails
	// before any job exists; held aside and applied once the cluster is up (a lab
	// has no cluster to receive them yet). A dry run provisions nothing, so it
	// keeps none.
	wizardSecrets, err := parseWizardSecrets(r)
	if err != nil {
		log.Printf("Invalid wizard credentials: %v", err)
		h.renderHTMLError(w, "Invalid Credentials", err.Error())
		return
	}

	// Form path only: with no per-template field naming a credential, point every
	// template that clones a private repo at the wizard's git credential when there
	// is exactly one. The YAML path names git_auth_secret itself and is authoritative.
	if getFormValue(r, "templates_mode") != "yaml" {
		autolinkGitCredential(templates, wizardSecrets)
	}

	var providerCreds ProviderCredentials
	if !useExistingCluster {
		// Get provider from form (default to "ovh" for backward compatibility)
		provider := r.FormValue("provider")
		if provider == "" {
			provider = "ovh"
		}

		// Get provider credentials from in-memory storage
		var err error
		providerCreds, err = h.getProviderCredentials(w, provider)
		if err != nil {
			return
		}
	}

	// Create the lab config from the form. Workspace templates are pure
	// configuration (image + optional git repo + resources), so there are no
	// files to upload.
	initialConfig := h.createLabConfigFromForm(r, providerCreds)
	initialConfig.WorkspaceTemplates = templates

	if err := h.applyDNSProfile(r, initialConfig); err != nil {
		log.Printf("Failed to apply DNS profile: %v", err)
		h.renderHTMLError(w, "DNS Profile Error", dnsProfileErrorMessage(err), `<a href="/admin/dns" class="btn btn-primary">Open DNS profiles</a>`)
		return
	}

	// Decided once, here at creation and never from the edit form: see
	// namespacedDNSIssuerScope.
	initialConfig.DNSIssuerScope = namespacedDNSIssuerScope(initialConfig)

	// A DNS-provider selection with no (or a mismatched) zone can only fail deep
	// inside pulumi up, after minutes of provisioning. Reject it here, before any
	// job or job directory exists.
	if err := validateDNSConfig(initialConfig); err != nil {
		log.Printf("Invalid DNS configuration: %v", err)
		h.renderHTMLError(w, "DNS Configuration Error", err.Error())
		return
	}

	// Create job and job directory
	jobID := h.jobManager.CreateJob(initialConfig)
	// A dry run provisions no cluster, so its credentials would never be applied
	// and would only sit in memory. Keep them only for a real run.
	if !isDryRun {
		h.pendingSecrets.Put(jobID, wizardSecrets)
	}
	jobDir := filepath.Join(h.pulumiExec.GetWorkDir(), jobID)
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		log.Printf("Failed to create job directory: %v", err)
		h.renderHTMLError(w, "Job Creation Error", "Failed to initialize job, please try again.")
		return
	}

	// Handle kubeconfig for BYOK mode
	//
	// clusterKeyForLab identifies the cluster this lab lands on, for comparing it
	// against the labs already there. It stays empty for a lab that provisions
	// its own cluster, which is alone on it by construction.
	var clusterKeyForLab string
	if useExistingCluster {
		kubeconfigContent, clusterProfile, err := h.kubeconfigFromFormOrProfile(r)
		if err != nil {
			log.Printf("Failed to read kubeconfig: %v", err)
			h.renderHTMLError(w, "Kubeconfig Error", clusterProfileErrorMessage(err))
			return
		}
		if kubeconfigContent == "" {
			h.renderHTMLError(w, "Kubeconfig Required", "Please provide a kubeconfig file, paste its content, or pick a saved cluster")
			return
		}
		kubeconfigPath := filepath.Join(jobDir, "external-kubeconfig.yaml")
		if err := os.WriteFile(kubeconfigPath, []byte(kubeconfigContent), 0600); err != nil {
			log.Printf("Failed to write kubeconfig: %v", err)
			h.renderHTMLError(w, "Kubeconfig Error", "Failed to save kubeconfig, please try again.")
			return
		}
		h.updateJobConfig(jobID, func(config *LabConfig) {
			config.ExternalKubeconfig = kubeconfigContent
			config.ClusterProfile = clusterProfile
		})
		clusterKeyForLab = clusterKey(&LabConfig{
			UseExistingCluster: true,
			ExternalKubeconfig: kubeconfigContent,
			ClusterProfile:     clusterProfile,
		})
	}

	// Joining a cluster that already has labs on it means giving this one a
	// namespace of its own and reusing the shared ingress/cert-manager/DNS-01
	// plumbing rather than installing a second copy. Runs here because it needs
	// the kubeconfig resolved above to tell which cluster this is, and before
	// executeLabJobWithID below, which turns the config into Pulumi settings.
	//
	// The neighbours are collected before the config is locked for writing:
	// gathering them takes a read lock on every other job, and taking those
	// while holding this job's write lock would invert the lock order.
	var clusterNotices []string
	neighbours := clusterNeighbours(h.jobManager.GetAllJobs(), clusterKeyForLab, jobID)
	if len(neighbours) > 0 {
		// What the job records cannot say: whether the ClusterIssuer those labs
		// set up is still on the cluster. A lab that failed or was destroyed takes
		// it with it and leaves cert-manager standing, and reusing an issuer that
		// is gone yields a lab whose certificates never issue.
		issuers := h.observeClusterIssuers(r.Context(), jobID)
		h.updateJobConfig(jobID, func(config *LabConfig) {
			clusterNotices = adoptSharedCluster(config, jobID, neighbours, issuers)
		})
		for _, notice := range clusterNotices {
			log.Printf("Lab %s joining a shared cluster: %s", jobID, notice)
		}
	}

	auditAction := "lab.create"
	if isDryRun {
		auditAction = "lab.dry_run"
	}
	h.recordAudit(adminActor(r), "admin", auditAction, jobID, initialConfig.StackName)

	// A lab created by promoting a template records the promotion too. A no-op for
	// every other creation path — see recordPromotedLabAudit in promote_new_lab.go.
	h.recordPromotedLabAudit(r, jobID)

	_, html := h.executeLabJobWithID(initialConfig, isDryRun, jobID)

	// Return job status div for HTMX to display with proper polling, preceded by
	// any warning about a configuration that deploys but will not work.
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, renderClusterNotices(clusterNotices))
	fmt.Fprint(w, renderConfigWarnings(labConfigWarnings(initialConfig)))
	fmt.Fprint(w, html)
}

// renderConfigWarnings renders lab configuration warnings as an HTML fragment,
// returning "" when there is nothing to warn about.
func renderConfigWarnings(warnings []string) string {
	if len(warnings) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<div class="warning-message"><h3>Check your DNS setup</h3><ul>`)
	for _, warning := range warnings {
		fmt.Fprintf(&b, `<li>%s</li>`, template.HTMLEscapeString(warning))
	}
	b.WriteString(`</ul></div>`)
	return b.String()
}

// renderClusterNotices renders what joining an already-occupied cluster changed
// about a lab's configuration, returning "" for the ordinary case of a lab that
// has the cluster to itself. Separate from renderConfigWarnings because these
// are not DNS warnings: they are settings EasyLab altered on the admin's behalf,
// and saying so is the whole point.
func renderClusterNotices(notices []string) string {
	if len(notices) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<div class="warning-message"><h3>This cluster already hosts another lab</h3><ul>`)
	for _, notice := range notices {
		fmt.Fprintf(&b, `<li>%s</li>`, template.HTMLEscapeString(notice))
	}
	b.WriteString(`</ul></div>`)
	return b.String()
}

// readKubeconfigFromForm reads kubeconfig content from either a file upload or textarea
func (h *Handler) readKubeconfigFromForm(r *http.Request) (string, error) {
	// Try file upload first
	file, _, err := r.FormFile("kubeconfig_file")
	if err == nil {
		defer file.Close()
		content, err := io.ReadAll(file)
		if err != nil {
			return "", fmt.Errorf("failed to read kubeconfig file: %w", err)
		}
		if len(content) > 0 {
			return string(content), nil
		}
	}

	// Fall back to textarea content
	return r.FormValue("kubeconfig_content"), nil
}

// updateJobConfig updates a job's configuration using a callback function
func (h *Handler) updateJobConfig(jobID string, updater func(*LabConfig)) {
	job, exists := h.jobManager.GetJob(jobID)
	if exists {
		job.mu.Lock()
		if job.Config != nil {
			updater(job.Config)
		}
		job.mu.Unlock()
		// A lab with its own student portal serves students from a copy of this
		// config: every change has to reach it. A no-op for every other lab.
		go h.reconcilePortal(jobID)
	}
}

// CreateLab handles lab creation requests
func (h *Handler) CreateLab(w http.ResponseWriter, r *http.Request) {
	log.Printf("CreateLab called: method=%s, path=%s", r.Method, r.URL.Path)

	if r.Method != http.MethodPost {
		log.Printf("Method not allowed: %s", r.Method)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	h.processLabRequest(w, r, false)
}

// DryRunLab handles dry run requests
func (h *Handler) DryRunLab(w http.ResponseWriter, r *http.Request) {
	log.Printf("DryRunLab called: method=%s, path=%s", r.Method, r.URL.Path)

	if r.Method != http.MethodPost {
		log.Printf("Method not allowed: %s", r.Method)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	h.processLabRequest(w, r, true)
}

// LaunchLab handles launching a real deployment after a successful dry run
func (h *Handler) LaunchLab(w http.ResponseWriter, r *http.Request) {
	log.Printf("LaunchLab called: method=%s, path=%s", r.Method, r.URL.Path)

	if r.Method != http.MethodPost {
		log.Printf("Method not allowed: %s", r.Method)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse form data
	if err := r.ParseForm(); err != nil {
		log.Printf("Failed to parse form: %v", err)
		http.Error(w, "Failed to parse form data", http.StatusBadRequest)
		return
	}

	jobID := r.FormValue("job_id")
	if jobID == "" {
		http.Error(w, "job_id is required", http.StatusBadRequest)
		return
	}

	// Get the job
	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	// Check if job is in dry-run-completed status
	job.mu.RLock()
	status := job.Status
	job.mu.RUnlock()

	if status != JobStatusDryRunCompleted {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Invalid Job Status</h3>
				<p>This job is not in dry-run-completed status. Current status: %s</p>
				<p>Only jobs that have completed a successful dry run can be launched.</p>
			</div>`, status)
		return
	}

	// Reset job status to pending and start execution
	h.jobManager.UpdateJobStatus(jobID, JobStatusPending)
	h.jobManager.AppendOutput(jobID, fmt.Sprintf("Launching real deployment at %s", time.Now().Format(time.RFC3339)))
	h.recordAudit(adminActor(r), "admin", "lab.launch", jobID, "")

	// Start Pulumi execution in a goroutine
	go func() {
		h.pulumiExecSem <- struct{}{}
		defer func() { <-h.pulumiExecSem }()
		log.Printf("Starting Pulumi execution for job: %s", jobID)
		if err := h.pulumiExec.Execute(jobID); err != nil {
			log.Printf("Pulumi execution failed for job %s: %v", jobID, err)
			return
		}
		log.Printf("Pulumi execution completed for job: %s", jobID)
	}()

	// Return job status div for HTMX to display with proper polling
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `
		<div class="job-created">
			<h3>Deployment Launched: %s</h3>
			<div id="job-status" hx-get="/api/jobs/%s/status" hx-trigger="load" hx-swap="innerHTML">
				<p>Loading status...</p>
			</div>
		</div>`, jobID, jobID)
}

// GetJobStatus returns the current status of a job
func (h *Handler) GetJobStatus(w http.ResponseWriter, r *http.Request) {
	// Extract job ID from path like /api/jobs/{id}/status or /api/labs/{id}/status
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 3 || pathParts[0] != "api" {
		log.Printf("Invalid path for job status: %s", r.URL.Path)
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	// Accept both "jobs" and "labs" as the second path segment
	if pathParts[1] != "jobs" && pathParts[1] != "labs" {
		log.Printf("Invalid path for job status: %s", r.URL.Path)
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	jobID := pathParts[2]
	log.Printf("GetJobStatus called for job: %s", jobID)

	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		log.Printf("Job not found: %s", jobID)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	status := job.Status
	output := job.Output
	errorMsg := job.Error
	kubeconfig := job.Kubeconfig
	job.mu.RUnlock()

	w.Header().Set("Content-Type", "text/html")

	escapedJobID := template.HTMLEscapeString(jobID)

	var statusHTML strings.Builder
	// While the job is still moving, the panel refreshes itself: the polling
	// attributes go on the root element with an outerHTML swap so each poll
	// replaces the whole panel. Polling from a nested element instead (with the
	// root left in place) made every refresh append a second copy of the badge
	// and log inside the previous one.
	if status == JobStatusPending || status == JobStatusRunning {
		statusHTML.WriteString(fmt.Sprintf(`<div class="job-status" hx-get="/api/jobs/%s/status" hx-trigger="every 10s" hx-swap="outerHTML">`, escapedJobID))
	} else {
		statusHTML.WriteString(`<div class="job-status">`)
	}
	statusHTML.WriteString(fmt.Sprintf(`<div class="status-badge status-%s">%s</div>`, status, status))

	// Show launch button if dry run completed successfully
	if status == JobStatusDryRunCompleted {
		statusHTML.WriteString(`<form class="job-status-action" hx-post="/api/labs/launch" hx-target="#job-status" hx-swap="outerHTML">`)
		statusHTML.WriteString(fmt.Sprintf(`<input type="hidden" name="job_id" value="%s">`, escapedJobID))
		statusHTML.WriteString(`<button type="submit" class="btn btn-success">`)
		statusHTML.WriteString(`<span class="btn-icon">🚀</span> Launch Real Deployment`)
		statusHTML.WriteString(`</button>`)
		statusHTML.WriteString(`</form>`)
	}

	// Show retry button if job failed
	if status == JobStatusFailed {
		statusHTML.WriteString(`<button type="button" class="btn btn-primary job-status-action" onclick="retryJob('` + template.JSEscapeString(jobID) + `')">`)
		statusHTML.WriteString(`<span class="btn-icon">🔄</span> Retry Job`)
		statusHTML.WriteString(`</button>`)
	}

	// Once the lab is up, link to its administration page
	if status == JobStatusCompleted {
		statusHTML.WriteString(fmt.Sprintf(`<a href="/labs/%s" class="btn btn-primary job-status-action">`, escapedJobID))
		statusHTML.WriteString(`<span class="btn-icon">🛠</span> Go to Lab Administration`)
		statusHTML.WriteString(`</a>`)
	}

	// Show download button if kubeconfig is available (for both completed and failed jobs)
	if kubeconfig != "" && (status == JobStatusCompleted || status == JobStatusFailed) {
		statusHTML.WriteString(fmt.Sprintf(`<a href="/api/jobs/%s/kubeconfig" class="btn btn-download" download="kubeconfig-%s.yaml">`, escapedJobID, escapedJobID))
		statusHTML.WriteString(`<span class="btn-icon">⬇</span> Download Kubeconfig`)
		statusHTML.WriteString(`</a>`)
	}

	if errorMsg != "" {
		statusHTML.WriteString(fmt.Sprintf(`<div class="error-message">%s</div>`, template.HTMLEscapeString(errorMsg)))
	}

	statusHTML.WriteString(`<div class="output-container">`)
	statusHTML.WriteString(`<pre class="output">`)
	for _, line := range output {
		statusHTML.WriteString(template.HTMLEscapeString(line))
		statusHTML.WriteString("\n")
	}
	statusHTML.WriteString(`</pre>`)
	statusHTML.WriteString(`</div>`)

	statusHTML.WriteString(`</div>`)

	fmt.Fprint(w, statusHTML.String())
}

// GetJobStatusJSON returns job status as JSON (for API clients)
func (h *Handler) GetJobStatusJSON(w http.ResponseWriter, r *http.Request) {
	// Extract job ID from path like /api/jobs/{id}/status or /api/labs/{id}/status
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 3 || pathParts[0] != "api" {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	// Accept both "jobs" and "labs" as the second path segment
	if pathParts[1] != "jobs" && pathParts[1] != "labs" {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	jobID := pathParts[2]

	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	defer job.mu.RUnlock()

	// Redact credentials and kubeconfigs from the status response — the raw job
	// carries provider secrets and cluster-admin kubeconfigs that must not leave.
	sanitized, err := job.sanitizedCopy(false)
	if err != nil {
		log.Printf("Failed to sanitize job %s for status response: %v", jobID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(sanitized)
}

// ServeStatic serves static files
func (h *Handler) ServeStatic(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/static/")
	filePath := filepath.Join("web", "static", path)

	// Security: prevent directory traversal
	if strings.Contains(path, "..") {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	file, err := os.Open(filePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Set content type based on file extension
	if strings.HasSuffix(path, ".css") {
		w.Header().Set("Content-Type", "text/css")
	} else if strings.HasSuffix(path, ".js") {
		w.Header().Set("Content-Type", "application/javascript")
	} else if strings.HasSuffix(path, ".png") {
		w.Header().Set("Content-Type", "image/png")
	}

	// http.ServeContent honours an Etag we set but never generates one, and on its
	// own it emits no Cache-Control at all. A Last-Modified-only response is
	// heuristically cacheable (RFC 9111 4.2.2, commonly 10% of the file's age), so
	// browsers used to hold a months-old style.css for days without revalidating —
	// which is why fixes shipped in a new build did not reach users. Setting both
	// headers explicitly is what closes that.
	if fingerprint := assetFingerprint(path); fingerprint != "" {
		w.Header().Set("ETag", `"`+fingerprint+`"`)
	}
	if r.URL.Query().Get("v") != "" {
		// Fingerprinted URL (see assetURL): the path changes whenever the bytes do,
		// so this exact URL can be cached forever.
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		// Un-fingerprinted request — cacheable, but revalidate every time. The ETag
		// above keeps that a cheap 304 rather than a full re-send.
		w.Header().Set("Cache-Control", "no-cache")
	}

	// ServeContent handles the conditional GET (If-None-Match / If-Modified-Since ->
	// 304) and Range support from here.
	http.ServeContent(w, r, filePath, info.ModTime(), file)
}

// DownloadKubeconfig serves the kubeconfig file for download
func (h *Handler) DownloadKubeconfig(w http.ResponseWriter, r *http.Request) {
	// Extract job ID from path like /api/jobs/{id}/kubeconfig or /api/labs/{id}/kubeconfig
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 4 || pathParts[0] != "api" || pathParts[3] != "kubeconfig" {
		log.Printf("Invalid path for kubeconfig download: %s", r.URL.Path)
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	// Accept both "jobs" and "labs" as the second path segment
	if pathParts[1] != "jobs" && pathParts[1] != "labs" {
		log.Printf("Invalid path for kubeconfig download: %s", r.URL.Path)
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	jobID := pathParts[2]
	log.Printf("DownloadKubeconfig called for job: %s", jobID)

	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		log.Printf("Job not found: %s", jobID)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	kubeconfig := job.Kubeconfig
	status := job.Status
	job.mu.RUnlock()

	// Allow download for completed or failed jobs if kubeconfig is available
	if status != JobStatusCompleted && status != JobStatusFailed {
		http.Error(w, "Job not completed or failed", http.StatusBadRequest)
		return
	}

	if kubeconfig == "" {
		http.Error(w, "Kubeconfig not available", http.StatusNotFound)
		return
	}

	// Set headers for file download
	w.Header().Set("Content-Type", "application/x-yaml")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=kubeconfig-%s.yaml", jobID))
	w.Header().Set("Content-Length", strconv.Itoa(len(kubeconfig)))

	w.Write([]byte(kubeconfig))
}

// GetLabEndpointInfo returns the lab's public workspace base URL and the
// namespace student workspaces run in for a completed lab.
func (h *Handler) GetLabEndpointInfo(w http.ResponseWriter, r *http.Request) {
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 4 || pathParts[0] != "api" || pathParts[3] != "endpoint-info" {
		log.Printf("Invalid path for lab endpoint info: %s", r.URL.Path)
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	if pathParts[1] != "jobs" && pathParts[1] != "labs" {
		log.Printf("Invalid path for lab endpoint info: %s", r.URL.Path)
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	jobID := pathParts[2]

	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		log.Printf("Job not found: %s", jobID)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	status := job.Status
	domain := ""
	if job.Config != nil {
		domain = job.Config.Domain
	}
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	job.mu.RUnlock()

	if status != JobStatusCompleted {
		http.Error(w, "Lab is not completed", http.StatusBadRequest)
		return
	}

	// Ask the backend where workspaces are actually served: a lab without a domain
	// is exposed via nip.io on the ingress LoadBalancer IP, which is only known at
	// runtime. An empty base URL means workspaces are in-cluster only.
	baseURL := ""
	if kubeconfig != "" {
		backend, err := h.workspaceBackendFor(jobID, kubeconfig, namespace)
		if err != nil {
			log.Printf("Failed to build workspace backend for lab %s: %v", jobID, err)
		} else if d, scheme := backend.Routing(r.Context(), domain); d != "" {
			baseURL = scheme + "://" + d
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"url":       baseURL,
		"namespace": namespace,
	})
}

// ServeStudentDashboard serves the student dashboard page
func (h *Handler) ServeStudentDashboard(w http.ResponseWriter, r *http.Request) {
	email := studentEmailFromContext(r)
	initial := "?"
	if len(email) > 0 {
		initial = strings.ToUpper(string(email[0]))
	}
	h.serveTemplate(w, "student-dashboard.html", map[string]interface{}{
		"Email":           email,
		"Initial":         initial,
		"FeedbackSuccess": r.URL.Query().Get("feedback") == "1",
	})
}

// ServeStudentWorkspaces serves the "My Workspaces" page, which lists the student's
// workspaces. The list itself is fetched client-side from ListStudentWorkspaces;
// the page only needs the student's identity for the header.
func (h *Handler) ServeStudentWorkspaces(w http.ResponseWriter, r *http.Request) {
	email := studentEmailFromContext(r)
	initial := "?"
	if len(email) > 0 {
		initial = strings.ToUpper(string(email[0]))
	}
	h.serveTemplate(w, "student-workspaces.html", map[string]interface{}{
		"Email":   email,
		"Initial": initial,
	})
}

// ListLabTemplates returns the workspace templates configured for a lab.
// Templates are pure configuration (no external API call): the template ID is
// its name.
func (h *Handler) ListLabTemplates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	labID := r.URL.Query().Get("lab_id")
	if labID == "" {
		http.Error(w, "lab_id is required", http.StatusBadRequest)
		return
	}

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		http.Error(w, "Lab not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	status := job.Status
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	labDisabled := false
	var disabledTemplates map[string]bool
	var templates []WorkspaceTemplate
	if job.Config != nil {
		templates = job.Config.GetWorkspaceTemplates()
		labDisabled = job.Config.IsClosed()
		disabledTemplates = job.Config.DisabledTemplates
	}
	job.mu.RUnlock()

	if status != JobStatusCompleted {
		http.Error(w, "Lab is not ready yet", http.StatusBadRequest)
		return
	}

	// A closed template is only offered to students who already have a workspace
	// on it. The cluster is asked only when something is closed, and a failed
	// lookup hides the closed templates rather than exposing them.
	var owned map[string]bool
	if labDisabled || len(disabledTemplates) > 0 {
		var err error
		owned, err = h.ownedTemplates(r.Context(), labID, kubeconfig, namespace, studentEmailFromContext(r))
		if err != nil {
			log.Printf("Failed to look up workspaces on lab %s with closed templates: %v", labID, err)
		}
	}

	type templateOption struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		// ResourceLink is the template's slides/website link, "" when none is set.
		ResourceLink string `json:"resource_link,omitempty"`
		IDE          string `json:"ide,omitempty"`
		Resources    string `json:"resources,omitempty"`
		Repo         string `json:"repo,omitempty"`
		// Closed marks a template that takes no new students: it is listed only
		// because this student already has a workspace on it.
		Closed bool `json:"closed,omitempty"`
	}
	options := make([]templateOption, 0, len(templates))
	for _, t := range templates {
		// A draft is hidden from every student unconditionally — the ownership
		// escape hatch below deliberately does not apply, because a draft has no
		// legitimate student owner: only an admin trial can have a workspace on
		// one, and that admin reaches it from the lab page.
		if t.Draft {
			continue
		}
		closed := labDisabled || disabledTemplates[t.Name]
		if closed && !owned[t.Name] {
			continue
		}
		ide := t.IDE
		if ide == "" || ide == workspace.IDEOpenVSCode {
			ide = workspace.DefaultIDEKind
		}
		options = append(options, templateOption{
			ID:          t.Name,
			Name:        t.Name,
			Description: t.Description,
			// The built deck's URL when EasyLab made one, else the pasted link —
			// so the tile's "Slides" row works either way.
			ResourceLink: t.EffectiveResourceLink(),
			IDE:          ide,
			Resources:    templateResourceSummary(t),
			Repo:         shortRepoName(t.GitRepo),
			Closed:       closed,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(options)
}

// templateResourceSummary renders a compact "CPU · Memory" string for a template's
// resource requests, omitting whichever field is empty. Returns "" when neither is set.
func templateResourceSummary(t WorkspaceTemplate) string {
	cpu := strings.TrimSpace(t.CPU)
	mem := strings.TrimSpace(t.Memory)
	switch {
	case cpu != "" && mem != "":
		return cpu + " · " + mem
	case cpu != "":
		return cpu
	default:
		return mem
	}
}

// shortRepoName extracts a display name from a git URL — the last path segment with
// any trailing slash and ".git" suffix removed (e.g.
// "https://gitlab.com/group/api-workshop.git" -> "api-workshop"). Returns "" for an
// empty input.
func shortRepoName(gitRepo string) string {
	s := strings.TrimSpace(gitRepo)
	if s == "" {
		return ""
	}
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	if i := strings.LastIndexAny(s, "/:"); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// UploadTemplateToLab appends one or more workspace templates to an existing lab's
// configuration. It accepts the same payload the create-lab wizard sends — the
// "Build with a form" fields (template_N_*), a "Paste YAML" document
// (templates_yaml), or a devcontainer import (which the client turns into YAML) —
// and falls back to the legacy flat template_* fields for older callers. The route
// keeps its historical name for backward compatibility; it no longer uploads
// Terraform files.
func (h *Handler) UploadTemplateToLab(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	// Expect: api/labs/{id}/templates/upload or api/jobs/{id}/templates/upload
	if len(pathParts) < 5 || (pathParts[1] != "labs" && pathParts[1] != "jobs") {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	jobID := pathParts[2]

	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		http.Error(w, "Lab not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	status := job.Status
	autoBake := job.Config != nil && job.Config.AutoBake
	job.mu.RUnlock()

	if status != JobStatusCompleted {
		http.Error(w, "Lab is not ready yet", http.StatusBadRequest)
		return
	}

	// The drawer posts multipart FormData; ErrNotMultipart just means an older
	// urlencoded caller, which ParseForm (called below via getFormValue) handles.
	if err := r.ParseMultipartForm(maxUploadSizeMedium); err != nil && err != http.ErrNotMultipart {
		log.Printf("Failed to parse form for lab %s: %v", jobID, err)
		http.Error(w, "Failed to parse form data", http.StatusBadRequest)
		return
	}

	templates, err := templatesFromUploadRequest(r)
	if err != nil {
		// Resolve/parse failures are user-facing validation messages (bad YAML,
		// bad URL) — safe to return and useful to the admin.
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(templates) == 0 {
		http.Error(w, "template_name is required", http.StatusBadRequest)
		return
	}
	if err := validateWorkspaceTemplates(templates); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Form path only, as in the wizard: the drawer's git-credential picker posts an
	// empty value for "Auto", so resolve it against the credentials this lab has.
	// The YAML path names git_auth_secret itself and is authoritative.
	if getFormValue(r, "templates_mode") != "yaml" {
		h.autolinkLabGitCredential(r.Context(), jobID, templates)
	}

	// Append to the lab config, rejecting a name that clashes with an existing
	// template or another in the same batch, then persist.
	var dupName string
	h.updateJobConfig(jobID, func(config *LabConfig) {
		existing := make(map[string]bool, len(config.WorkspaceTemplates))
		for _, t := range config.WorkspaceTemplates {
			existing[t.Name] = true
		}
		for _, t := range templates {
			if existing[t.Name] {
				dupName = t.Name
				return
			}
			existing[t.Name] = true
		}
		config.WorkspaceTemplates = append(config.WorkspaceTemplates, templates...)
	})
	if dupName != "" {
		http.Error(w, fmt.Sprintf("A template named %q already exists", dupName), http.StatusConflict)
		return
	}
	// Persisting is off the response's critical path: SaveJob re-reads the job's
	// current state at execution time and serializes concurrent saves via
	// job.saveMu, so firing it async is safe and avoids blocking this request on
	// an O(job history size) disk write.
	go func() {
		if err := h.jobManager.SaveJob(jobID); err != nil {
			log.Printf("Failed to persist templates for lab %s: %v", jobID, err)
		}
	}()
	// Start pulling the new template's images onto the nodes now, not at the next
	// cleanup tick.
	go h.reconcilePrepull(jobID)
	// And build its deck now for the same reason: the lab detail page shows the
	// Slides row the moment the template is added, so waiting for the ticker would
	// leave it polling an empty build for minutes.
	go h.reconcileSlides(jobID)

	names := make([]string, len(templates))
	for i, t := range templates {
		names[i] = t.Name
	}
	h.recordAudit(adminActor(r), "admin", "lab.template_upload", jobID, strings.Join(names, ", "))

	// Bake the new devcontainer templates right away when asked to. The drawer
	// always sends auto_bake; a caller that leaves it out gets the lab's own setting.
	if _, sent := r.Form["auto_bake"]; sent {
		autoBake = getFormValue(r, "auto_bake") == "true"
	}
	var baking []string
	if autoBake {
		baking = devcontainerTemplateNames(templates)
	}

	w.Header().Set("Content-Type", "application/json")
	// "template" (first name) is kept for backward compatibility with older clients.
	resp := map[string]interface{}{"status": "ok", "template": names[0], "templates": names}
	// "baking" only appears when a bake was started, so a plain addition answers
	// exactly as it always has.
	if len(baking) > 0 {
		resp["baking"] = baking
		// Before the response, not in the goroutine: the drawer reloads the page as
		// soon as it has its answer.
		h.markBakesStarting(jobID, baking)
		go h.autoBakeTemplates(jobID, baking, adminActor(r), "admin")
	}
	json.NewEncoder(w).Encode(resp)
}

// RemoveTemplateFromLab handles POST /api/labs/{id}/templates/{name}/remove.
// It takes the template off the lab and deletes every student workspace that
// was created from it. A lab's last template can't be removed: an empty list
// would make GetWorkspaceTemplates fall back to an implicit "default" template.
//
// The template leaves the config before any workspace is deleted, so a student
// request racing the removal is rejected by RequestWorkspace rather than
// recreating a workspace behind it. It also leaves the config when the cluster
// can't be reached — the response then reports the workspaces as not cleaned up.
func (h *Handler) RemoveTemplateFromLab(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	jobID, templateName, ok := bakePathParts(w, r)
	if !ok {
		return
	}

	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		http.Error(w, "Lab not found", http.StatusNotFound)
		return
	}
	job.mu.RLock()
	status := job.Status
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	job.mu.RUnlock()
	if status != JobStatusCompleted {
		http.Error(w, "Lab is not ready yet", http.StatusConflict)
		return
	}

	found, isLast := false, false
	h.updateJobConfig(jobID, func(config *LabConfig) {
		kept := make([]WorkspaceTemplate, 0, len(config.WorkspaceTemplates))
		for _, t := range config.WorkspaceTemplates {
			if t.Name == templateName {
				found = true
				continue
			}
			kept = append(kept, t)
		}
		if !found {
			return
		}
		if len(kept) == 0 {
			isLast = true
			return
		}
		config.WorkspaceTemplates = kept
		config.BakedImages = withoutBakedImage(config.BakedImages, templateName)
		config.DisabledTemplates = withTemplateDisabled(config.DisabledTemplates, templateName, false)
	})
	if !found {
		http.Error(w, "Template not found", http.StatusNotFound)
		return
	}
	if isLast {
		http.Error(w, "A lab needs at least one template — add another before removing this one", http.StatusConflict)
		return
	}
	// Off the response's critical path — see the comment on the SaveJob call in
	// UploadTemplateToLab for why this is safe to run async.
	go func() {
		if err := h.jobManager.SaveJob(jobID); err != nil {
			log.Printf("Failed to persist template removal for lab %s: %v", jobID, err)
		}
	}()
	// Stop pre-pulling the removed template's images onto the nodes.
	go h.reconcilePrepull(jobID)
	// And take down its deck, which the reconcile's prune does from the template
	// list the lab now has.
	go h.reconcileSlides(jobID)
	h.recordAudit(adminActor(r), "admin", "lab.template_remove", jobID, templateName)

	deletedNames, failed, cleanupErr := h.deleteTemplateWorkspaces(r, jobID, kubeconfig, namespace, templateName)
	if cleanupErr != nil {
		log.Printf("RemoveTemplateFromLab: template %q removed from lab %s but its workspaces were not cleaned up: %v", templateName, jobID, cleanupErr)
	}
	if len(deletedNames) > 0 {
		h.recordAudit(adminActor(r), "admin", "workspace.delete", jobID, fmt.Sprintf("template removal: %s", strings.Join(deletedNames, ", ")))
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":         "ok",
		"template":       templateName,
		"deleted":        len(deletedNames),
		"failed":         failed,
		"cleanup_failed": cleanupErr != nil,
	})
}

// deleteTemplateWorkspaces deletes the lab's workspaces created from
// templateName. It returns the deleted names, the number of deletes that
// failed, and an error when the workspaces couldn't be listed at all.
func (h *Handler) deleteTemplateWorkspaces(r *http.Request, labID, kubeconfig, namespace, templateName string) (deletedNames []string, failed int, err error) {
	backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to build workspace backend: %w", err)
	}
	all, err := backend.ListWorkspaces(r.Context(), labID)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list workspaces: %w", err)
	}
	var matching []workspace.Workspace
	for _, ws := range all {
		if ws.Template == templateName {
			matching = append(matching, ws)
		}
	}
	if len(matching) == 0 {
		return nil, 0, nil
	}
	deletedNames, delErrors := h.deleteWorkspacesConcurrently(r.Context(), backend, labID, matching)
	for _, e := range delErrors {
		log.Printf("RemoveTemplateFromLab: lab %s: %s", labID, e)
	}
	go func() {
		if serr := h.jobManager.SaveJob(labID); serr != nil {
			log.Printf("Failed to persist workspace deletion events for lab %s: %v", labID, serr)
		}
	}()
	return deletedNames, len(delErrors), nil
}

// templatesFromUploadRequest resolves the workspace templates to append to a lab.
// It prefers the create-lab wizard's payload (templates_mode + template_N_* fields,
// or templates_yaml) so the "Add Template" drawer matches lab creation, and falls
// back to the legacy flat template_* fields so older callers keep working.
func templatesFromUploadRequest(r *http.Request) ([]WorkspaceTemplate, error) {
	if getFormValue(r, "template_0_name") != "" ||
		getFormValue(r, "templates_mode") != "" ||
		getFormValue(r, "templates_yaml") != "" {
		return workspaceTemplatesFromRequest(r)
	}

	// Legacy: a single template described by flat template_* fields.
	name := strings.TrimSpace(r.FormValue("template_name"))
	if name == "" {
		return nil, nil
	}
	tmpl := WorkspaceTemplate{
		Name:          name,
		IDE:           strings.TrimSpace(r.FormValue("template_ide")),
		Image:         strings.TrimSpace(r.FormValue("template_image")),
		GitRepo:       strings.TrimSpace(r.FormValue("template_git_repo")),
		GitBranch:     strings.TrimSpace(r.FormValue("template_git_branch")),
		GitFolder:     strings.TrimSpace(r.FormValue("template_git_folder")),
		GitShallow:    strings.TrimSpace(r.FormValue("template_git_shallow")) != "",
		CPU:           strings.TrimSpace(r.FormValue("template_cpu")),
		Memory:        strings.TrimSpace(r.FormValue("template_memory")),
		CPULimit:      strings.TrimSpace(r.FormValue("template_cpu_limit")),
		MemoryLimit:   strings.TrimSpace(r.FormValue("template_memory_limit")),
		DiskSize:      strings.TrimSpace(r.FormValue("template_disk_size")),
		Draft:         strings.TrimSpace(r.FormValue("template_draft")) != "",
		Ephemeral:     strings.TrimSpace(r.FormValue("template_ephemeral")) != "",
		StorageClass:  strings.TrimSpace(r.FormValue("template_storage_class")),
		StartupScript: r.FormValue("template_startup_script"),
		DotfilesRepo:  strings.TrimSpace(r.FormValue("template_dotfiles_repo")),
		Extensions:    splitList(r.FormValue("template_extensions")),
	}
	if tmpl.GitRepo != "" && !validateURL(tmpl.GitRepo) {
		return nil, fmt.Errorf("Invalid git repository URL")
	}
	return []WorkspaceTemplate{tmpl}, nil
}

// ListLabs returns a list of completed jobs (labs) available for workspace requests
func (h *Handler) ListLabs(w http.ResponseWriter, r *http.Request) {
	// closedLab carries what the ownership lookup below needs for a lab that has
	// nothing left to offer a new student — closed, or with every template back
	// to a draft; it never leaves the server.
	type closedLab struct {
		id         string
		kubeconfig string
		namespace  string
	}
	type candidate struct {
		job    *Job
		closed *closedLab
	}

	// Redact credentials and kubeconfigs before this leaves the server — the raw
	// job carries provider secrets and cluster-admin kubeconfigs that must not be
	// exposed to students. Mirrors GetJobStatusJSON's use of sanitizedCopy.
	h.jobManager.mu.RLock()
	var candidates []candidate
	for _, job := range h.jobManager.jobs {
		job.mu.RLock()
		status := job.Status
		if status != JobStatusCompleted {
			job.mu.RUnlock()
			continue
		}
		sanitized, err := job.sanitizedCopy(false)
		c := candidate{job: sanitized}
		allDrafts := false
		if err == nil && sanitized.Config != nil {
			// Drafts are stripped here, not only from the template picker: this
			// response carries every lab's full template definitions — image, git
			// repo, env, startup script — so hiding a draft in the picker alone
			// would publish it to every student right here instead.
			//
			// sanitizedCopy gave us our own LabConfig, so replacing the slice
			// cannot touch the live job.
			defined := len(sanitized.Config.WorkspaceTemplates)
			sanitized.Config.WorkspaceTemplates = studentVisibleTemplates(sanitized.Config.WorkspaceTemplates)
			// A lab that defines no template of its own is served a synthesized
			// "default" and stays listed (see GetWorkspaceTemplates); only a lab
			// that defined some, all of them drafts, has nothing to offer.
			allDrafts = defined > 0 && len(sanitized.Config.WorkspaceTemplates) == 0
		}
		// A lab whose templates are all drafts again is gated exactly like a
		// closed one rather than dropped outright: unpublishing the last template
		// of a running workshop must not make the lab vanish from under the
		// students already in it, who still reach it to give feedback and to ask
		// for help. Neither can be requested from a lab they cannot see.
		if job.Config.IsClosed() || allDrafts {
			c.closed = &closedLab{
				id:         job.ID,
				kubeconfig: extractStringFromConfigValue(job.Kubeconfig),
				namespace:  job.workspaceNamespace(),
			}
		}
		job.mu.RUnlock()
		if err != nil {
			h.jobManager.mu.RUnlock()
			log.Printf("Failed to sanitize job %s for labs list response: %v", job.ID, err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		candidates = append(candidates, c)
	}
	h.jobManager.mu.RUnlock()

	// A lab that takes no new students — closed, or every template a draft — is
	// only listed for students who already have a workspace on it. That takes a
	// cluster call, so it runs after the locks are released and only for those
	// labs; a failed lookup hides the lab rather than exposing it.
	email := studentEmailFromContext(r)
	var completedLabs []*Job
	for _, c := range candidates {
		if c.closed != nil {
			owned, err := h.ownedTemplates(r.Context(), c.closed.id, c.closed.kubeconfig, c.closed.namespace, email)
			if err != nil {
				log.Printf("Failed to look up workspaces on closed lab %s: %v", c.closed.id, err)
				continue
			}
			if len(owned) == 0 {
				continue
			}
		}
		completedLabs = append(completedLabs, c.job)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(completedLabs)
}

// workspaceDeletionTime returns the moment a workspace will be automatically
// deleted, or nil when nothing is scheduled. A workspace disappears at the
// earliest of two independent cleanup triggers (see internal/server/cleanup.go):
// its own lifetime (createdAt + lifetimeHours, only when lifetimeHours > 0) and
// the lab-wide deletion date (which already carries an hour). When both apply,
// whichever comes first wins.
func workspaceDeletionTime(createdAt time.Time, lifetimeHours int, labDeletionDate *time.Time) *time.Time {
	var deletion *time.Time
	if lifetimeHours > 0 {
		t := createdAt.Add(time.Duration(lifetimeHours) * time.Hour)
		deletion = &t
	}
	if labDeletionDate != nil {
		if deletion == nil || labDeletionDate.Before(*deletion) {
			deletion = labDeletionDate
		}
	}
	return deletion
}

// RequestWorkspace handles workspace request from students
func (h *Handler) RequestWorkspace(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse form data - handle both application/x-www-form-urlencoded and multipart/form-data
	if err := h.parseForm(w, r, maxUploadSizeMedium); err != nil {
		return
	}

	// Get form values using helper
	labID := getFormValue(r, "lab_id")
	templateIDStr := getFormValue(r, "template_id")

	// Email comes from the authenticated session
	email := studentEmailFromContext(r)
	if email == "" {
		http.Error(w, "Session email not found, please log in again", http.StatusUnauthorized)
		return
	}

	// Validate lab ID
	if labID == "" {
		http.Error(w, "Lab ID is required", http.StatusBadRequest)
		return
	}

	// Get the job
	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		http.Error(w, "Lab not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	status := job.Status
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	domain := ""
	dnsProvider := ""
	clusterIssuerName := ""
	ingressClassName := ""
	ingressNamespace := ""
	ingressService := ""
	var templates []WorkspaceTemplate
	var bakedImages map[string]BakedImage
	labDisabled := false
	var disabledTemplates map[string]bool
	if job.Config != nil {
		domain = job.Config.Domain
		dnsProvider = job.Config.DNSProvider
		clusterIssuerName = job.Config.ClusterIssuerName
		ingressClassName = job.Config.IngressClassName
		ingressNamespace = job.Config.NginxIngressNamespace
		ingressService = job.Config.NginxIngressServiceName
		templates = job.Config.GetWorkspaceTemplates()
		bakedImages = job.Config.BakedImages
		labDisabled = job.Config.IsClosed()
		disabledTemplates = job.Config.DisabledTemplates
	}
	job.mu.RUnlock()
	if clusterIssuerName == "" {
		clusterIssuerName = utils.DefaultClusterIssuerName
	}

	if status != JobStatusCompleted {
		http.Error(w, "Lab is not ready yet", http.StatusBadRequest)
		return
	}

	if kubeconfig == "" {
		http.Error(w, "Lab cluster configuration not available", http.StatusInternalServerError)
		return
	}

	// Generate the IDE password shown to the student. It stays within
	// [0-9a-zA-Z-] (see GenerateWorkspaceToken) — plenty of entropy, and safe to
	// carry through the shell-quoted container bootstrap.
	password, err := GenerateWorkspaceToken()
	if err != nil {
		log.Printf("Failed to generate workspace token: %v", err)
		http.Error(w, "Failed to generate workspace token", http.StatusInternalServerError)
		return
	}

	// Get sanitized username from email (before @) for use in resource names.
	username := usernameFromEmail(email)

	// Drop the drafts before anything resolves a template, so neither the name a
	// student submitted nor the fallback below can land on one. A lab whose every
	// template is still a draft is indistinguishable from a lab with none, which
	// is exactly right: there is nothing here for a student yet.
	templates = studentVisibleTemplates(templates)

	if len(templates) == 0 {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<div class="error-message">No templates available in this lab</div>`)
		return
	}

	// Resolve the selected template by name (template_id is the template name);
	// fall back to the first template still open to new students.
	selected := templates[0]
	for _, t := range templates {
		if !disabledTemplates[t.Name] {
			selected = t
			break
		}
	}
	if templateIDStr != "" {
		found := false
		for _, t := range templates {
			if t.Name == templateIDStr {
				selected = t
				found = true
				break
			}
		}
		if !found {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<div class="error-message">Selected template is not available in this lab</div>`)
			return
		}
	}

	backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
	if err != nil {
		log.Printf("Failed to build workspace backend for lab %s: %v", labID, err)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<div class="error-message">Unable to reach the lab cluster. Please contact the lab administrator.</div>`)
		return
	}

	// A closed lab or template takes no new students, but a student who already
	// has a workspace on it can still come back for it: EnsureWorkspace below
	// then returns that workspace instead of creating one.
	if labDisabled || disabledTemplates[selected.Name] {
		owned, err := h.ownedTemplates(r.Context(), labID, kubeconfig, namespace, email)
		if err != nil {
			log.Printf("Failed to look up %s's workspaces on closed lab/template %s/%s: %v", email, labID, selected.Name, err)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<div class="error-message">Unable to reach the lab cluster. Please contact the lab administrator.</div>`)
			return
		}
		if !owned[selected.Name] {
			message := "This template is closed to new students."
			if labDisabled {
				message = "This lab is closed to new students."
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<div class="error-message">%s</div>`, message)
			return
		}
	}

	ws, err := h.ensureWorkspaceFromTemplate(r.Context(), backend, workspaceRequest{
		lab: labWorkspaceSettings{
			labID:             labID,
			domain:            domain,
			dnsProvider:       dnsProvider,
			clusterIssuerName: clusterIssuerName,
			ingressClassName:  ingressClassName,
			ingressNamespace:  ingressNamespace,
			ingressService:    ingressService,
			bakedImages:       bakedImages,
		},
		template: selected,
		owner:    username,
		email:    email,
		token:    password,
	})
	if err != nil {
		// The cause is for the admin, not the student: it can name the lab's
		// credential Secrets, its namespace and its cluster, and there is nothing in
		// it a student could act on anyway. It goes to the log; they get the same
		// "ask your administrator" they get when the cluster is unreachable.
		log.Printf("Failed to ensure workspace for %s in lab %s: %v", email, labID, err)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<div class="error-message">Could not create your workspace. Please contact the lab administrator.</div>`)
		return
	}

	if ws.Created {
		if rerr := h.jobManager.RecordWorkspaceEvent(labID, WorkspaceEventCreated, ws.ID, ws.Name, ownerDisplayName(ws), selected.Name); rerr != nil {
			log.Printf("Failed to record workspace creation event for %s: %v", ws.Name, rerr)
		} else {
			// Off the response's critical path — see the comment on the SaveJob
			// call in UploadTemplateToLab for why this is safe to run async.
			go func() {
				if serr := h.jobManager.SaveJob(labID); serr != nil {
					log.Printf("Failed to persist workspace creation event for %s: %v", ws.Name, serr)
				}
			}()
		}
		h.recordAudit(email, "student", "workspace.create", labID, ws.Name)
	}

	// Asking for a workspace that was paused for inactivity brings it back: the
	// response below already tells the student it is starting.
	if resumed, rerr := resumeIfStopped(r.Context(), backend, ws); rerr != nil {
		log.Printf("Failed to resume paused workspace %s in lab %s: %v", ws.Name, labID, rerr)
	} else if resumed {
		h.recordAudit(email, "student", "workspace.resume", labID, ws.Name)
	}

	workspaceURL := ws.URL
	workspaceName := ws.Name
	// For a workspace that already existed, the freshly generated password above
	// was never applied: the running pod keeps the token it was created with, and
	// that is the one the backend reports.
	if ws.Token != "" {
		password = ws.Token
	}

	title := "✅ Workspace Created Successfully!"
	if ws.Ready {
		title = "✅ Workspace Ready!"
	}

	w.Header().Set("Content-Type", "text/html")
	var response strings.Builder
	response.WriteString(`<div class="success-message">`)
	response.WriteString(fmt.Sprintf(`<h3>%s</h3>`, title))
	pollURL := fmt.Sprintf("/api/student/workspace/status?lab_id=%s&workspace_name=%s",
		url.QueryEscape(labID), url.QueryEscape(workspaceName))
	response.WriteString(fmt.Sprintf(`<div class="workspace-ready-status workspace-ready-status--starting" data-poll-url="%s"><span class="workspace-status-spinner"></span><span>Workspace is starting, this may take a moment...</span></div>`,
		template.HTMLEscapeString(pollURL)))
	response.WriteString(`<details class="credentials-box">`)
	response.WriteString(`<summary>Your Workspace Credentials</summary>`)
	if workspaceURL != "" {
		response.WriteString(fmt.Sprintf(`<div class="credential-item"><label>Workspace URL:</label><div class="value"><a href="%s" target="_blank">%s</a></div></div>`, workspaceURL, workspaceURL))
	}
	response.WriteString(fmt.Sprintf(`<div class="credential-item"><label>Email:</label><div class="value">%s</div></div>`, template.HTMLEscapeString(email)))
	response.WriteString(fmt.Sprintf(`<div class="credential-item"><label>Connection token:</label><div class="value">%s</div></div>`, template.HTMLEscapeString(password)))
	response.WriteString(`<p><strong>Important:</strong> Keep this token if you plan to open the workspace URL directly. Otherwise, open your workspace from the My Workspaces page: it signs you in for you, on any device you log in on.</p>`)
	response.WriteString(`</details>`)
	response.WriteString(`<a href="/student/workspaces" class="btn workspace-view-all-link">View my workspaces →</a>`)
	response.WriteString(`</div>`)

	fmt.Fprint(w, response.String())
}

// WorkspaceStatus returns the current readiness status of a student workspace as an HTML partial.
// It is polled by HTMX after a workspace is created; polling stops once the workspace is running.
func (h *Handler) WorkspaceStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	labID := r.URL.Query().Get("lab_id")
	workspaceName := r.URL.Query().Get("workspace_name")
	// The identity is always the authenticated student — never trusted from the client.
	email := studentEmailFromContext(r)

	if labID == "" || workspaceName == "" || email == "" {
		http.Error(w, "lab_id and workspace_name are required and you must be logged in", http.StatusBadRequest)
		return
	}

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, buildWorkspaceStatusHTML(labID, workspaceName, "unknown", "", ""))
		return
	}

	job.mu.RLock()
	status := job.Status
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	job.mu.RUnlock()

	if status != JobStatusCompleted || kubeconfig == "" {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, buildWorkspaceStatusHTML(labID, workspaceName, "checking", "", ""))
		return
	}

	backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
	if err != nil {
		log.Printf("WorkspaceStatus: failed to build backend for lab %s: %v", labID, err)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, buildWorkspaceStatusHTML(labID, workspaceName, "checking", "", ""))
		return
	}

	ws, err := backend.GetWorkspace(r.Context(), workspaceName)
	// Authorization: a student may only see their own workspace.
	if err != nil || !workspaceOwnedBy(ws, email) {
		log.Printf("[debug] WorkspaceStatus: lookup/authz failed workspace=%s owner=%s error=%v", workspaceName, email, err)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, buildWorkspaceStatusHTML(labID, workspaceName, "checking", "", ""))
		return
	}

	readiness := ws.Phase
	wsURL := ""
	if ws.Ready {
		if workspaceDNSReady(r.Context(), ws) {
			readiness = "running"
			// Route through the OpenWorkspace redirect endpoint so the connection token
			// is appended at click time.
			wsURL = fmt.Sprintf("/api/student/workspace/open?lab_id=%s&workspace_name=%s",
				url.QueryEscape(labID), url.QueryEscape(ws.Name))
		} else {
			// The pod is up but the workspace hostname does not resolve yet — the DNS
			// record created during provisioning is still propagating. Keep polling
			// instead of handing the student a URL that would NXDOMAIN (which the
			// browser then negatively caches, making the workspace look broken).
			readiness = "dns_propagating"
		}
	}
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, buildWorkspaceStatusHTML(labID, ws.Name, readiness, wsURL, ws.IDE))
}

// dnsPropagationGrace bounds how long the student UI holds the "ready" signal back
// while a freshly-created workspace hostname propagates through DNS. Past this
// window we fail open and show the workspace as ready anyway, so a lab whose DNS
// is managed manually (no provider automation) is never trapped in "propagating".
const dnsPropagationGrace = 3 * time.Minute

// dnsLookupTimeout caps a single reachability lookup so a slow resolver never
// stalls the status poll.
const dnsLookupTimeout = 2 * time.Second

// hostResolver is the subset of *net.Resolver used to probe workspace DNS. It is a
// package var so tests can substitute a deterministic resolver.
type hostResolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}

var workspaceDNSResolver hostResolver = net.DefaultResolver

// workspaceDNSReady reports whether a pod-ready workspace's public hostname
// resolves yet. A Deployment can report Ready seconds before the DNS A record
// created during provisioning has propagated; opening the URL then yields
// DNS_PROBE_FINISHED_NXDOMAIN. Gating the green "ready" state on resolution keeps
// students from clicking too early. It fails open once dnsPropagationGrace has
// elapsed so manually-managed DNS is never blocked forever, and returns true
// immediately when there is no public host to resolve (in-cluster workspaces).
func workspaceDNSReady(ctx context.Context, ws workspace.Workspace) bool {
	host := hostFromWorkspaceURL(ws.URL)
	if host == "" {
		return true
	}
	if time.Since(ws.UpdatedAt) > dnsPropagationGrace {
		return true
	}
	lctx, cancel := context.WithTimeout(ctx, dnsLookupTimeout)
	defer cancel()
	addrs, err := workspaceDNSResolver.LookupHost(lctx, host)
	return err == nil && len(addrs) > 0
}

// hostFromWorkspaceURL extracts the hostname from a workspace base URL, returning
// "" when there is no domain configured or the URL cannot be parsed.
func hostFromWorkspaceURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// usernameInvalidChars matches characters not allowed in a DNS-1123 label.
var usernameInvalidChars = regexp.MustCompile(`[^a-z0-9-]`)

// usernameFromEmail derives the sanitized, DNS-1123-safe workspace username from
// a student email. It matches the sanitization the kube backend applies to the
// owner label.
//
// It is not an identity: the domain is dropped and every character a DNS label
// cannot carry becomes "-", so john.doe@corp.com, john-doe@other.org and
// John_Doe@x.io all reduce to "john-doe". Authorization compares the full login
// email instead — see workspaceOwnedBy. This value is for resource and label
// names only.
func usernameFromEmail(email string) string {
	if email == "" {
		return ""
	}
	local := strings.ToLower(strings.Split(email, "@")[0])
	return strings.Trim(usernameInvalidChars.ReplaceAllString(local, "-"), "-")
}

// normalizeEmail is how login identities are compared: trimmed and lowercased,
// so two sign-ins differing only in case or surrounding space are one person.
func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// workspaceOwnedBy reports whether ws belongs to the student signed in as email.
// It is the single authorization check behind every per-student workspace route.
//
// The comparison is on the full login email, recorded on the workspace when it
// was created, because the sanitized username is not unique across identities
// (see usernameFromEmail). A workspace created before the email was recorded has
// none, and falls back to comparing that sanitized username — the best such a
// workspace can offer, and no weaker than the check it had before.
//
// OwnerEmail reaches this function from an annotation on the workspace's
// Deployment, so the guarantee is only as strong as write access to the lab's
// workspace namespace.
func workspaceOwnedBy(ws workspace.Workspace, email string) bool {
	if email == "" {
		return false
	}
	if ws.OwnerEmail != "" {
		return normalizeEmail(ws.OwnerEmail) == normalizeEmail(email)
	}
	return ws.Owner != "" && ws.Owner == usernameFromEmail(email)
}

// workspaceOwnerKey is how a workspace's owner is recorded in the lab history
// that is later compared against a signed-in student (WorkspaceAccess): the
// login email when the workspace carries one, else the sanitized username.
func workspaceOwnerKey(ws workspace.Workspace) string {
	if ws.OwnerEmail != "" {
		return normalizeEmail(ws.OwnerEmail)
	}
	return ws.Owner
}

// workspaceAccessBelongsTo reports whether a recorded teacher access is on the
// workspace of the student signed in as email. Records written before ownership
// moved to the login email hold the sanitized username, so both are accepted.
func workspaceAccessBelongsTo(access WorkspaceAccess, email string) bool {
	if email == "" || access.Owner == "" {
		return false
	}
	if normalizeEmail(access.Owner) == normalizeEmail(email) {
		return true
	}
	return access.Owner == usernameFromEmail(email)
}

// ownerDisplayName returns the identity to show an admin for a workspace:
// the student's email when known, falling back to the sanitized Owner username
// for workspaces created before email tracking (or by a backend that doesn't
// support it). Never use this for authorization — that must compare
// Workspace.Owner directly.
func ownerDisplayName(ws workspace.Workspace) string {
	if ws.OwnerEmail != "" {
		return ws.OwnerEmail
	}
	return ws.Owner
}

// autoLoginPage is a self-submitting form that logs a student into their
// code-server workspace. code-server has no password-in-URL support, so instead
// of dropping the student on its login screen we POST the workspace token to
// /login on their behalf; code-server sets its session cookie and lands them
// straight in the IDE. The token only ever travels in a POST body, never a URL.
var autoLoginPage = template.Must(template.New("workspaceAutoLogin").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Opening your workspace…</title>
</head>
<body onload="document.getElementById('login').submit()">
<p>Opening your workspace…</p>
<form id="login" method="POST" action="{{.LoginURL}}">
<input type="hidden" name="password" value="{{.Token}}">
<noscript><button type="submit">Continue to your workspace</button></noscript>
</form>
</body>
</html>`))

// workspaceHandoffPage hands the student their workspace password and a link
// into it, for a workspace EasyLab cannot sign them into on their behalf.
//
// It is the fallback for OpenChamber, which is signed into by planting its
// session cookie (see plantOpenChamberSession) rather than by posting a password
// the way code-server is. That needs a cookie domain covering both EasyLab and
// the workspace, which an admin UI on an unrelated host does not have, and a
// session secret, which a workspace created before EasyLab recorded one does not
// have. Either way the password still works: OpenChamber signs in once and then
// remembers the device, so this is a once-per-lab step.
var workspaceHandoffPage = template.Must(template.New("workspaceHandoff").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Your workspace is ready</title>
<link rel="stylesheet" href="{{.StyleURL}}">
</head>
<body>
<main class="workspace-handoff">
<h1>Your workspace is ready</h1>
<p>{{.IDEName}} will ask for a password once. Copy it, then continue — it remembers this browser afterwards.</p>
<p><label for="token">Workspace password</label>
<input id="token" type="text" value="{{.Token}}" readonly class="workspace-handoff-token"></p>
<div class="workspace-handoff-actions">
<button type="button" id="copy" class="btn">Copy password</button>
<a class="btn" href="{{.OpenURL}}" rel="noopener noreferrer">Continue to your workspace</a>
</div>
</main>
<script>
document.getElementById('copy').addEventListener('click', function () {
  var field = document.getElementById('token');
  field.select();
  navigator.clipboard.writeText(field.value).then(function () {
    document.getElementById('copy').textContent = 'Copied';
  }).catch(function () {
    document.getElementById('copy').textContent = 'Press Ctrl+C to copy';
  });
});
</script>
</body>
</html>`))

// serveWorkspaceEntry lands a caller in a workspace the way its IDE allows:
// a password posted to code-server's login endpoint, a session cookie planted
// for OpenChamber, and the password handed over only where neither is possible.
// No secret ever travels in a URL — they go in a response body or a cookie, both
// served only to the student who owns the workspace (or to an audited admin).
func (h *Handler) serveWorkspaceEntry(w http.ResponseWriter, r *http.Request, ws workspace.Workspace, logPrefix, labID string) {
	if ws.IDE == workspace.IDEOpenChamber {
		if h.plantOpenChamberSession(w, r, ws, logPrefix, labID) {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := workspaceHandoffPage.Execute(w, struct {
			OpenURL  string
			Token    string
			IDEName  string
			StyleURL string
		}{OpenURL: ws.OpenURL, Token: ws.Token, IDEName: ideDisplayName(ws.IDE), StyleURL: assetURL("/static/style.css")}); err != nil {
			log.Printf("%s: failed to render workspace handoff page for lab %s: %v", logPrefix, labID, err)
		}
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	// ws.OpenURL is the workspace base URL (ending in "/"); code-server's login
	// endpoint lives at /login. Serve the self-submitting form there so the token
	// is posted on the student's behalf instead of asked for on the login page.
	loginURL := strings.TrimRight(ws.OpenURL, "/") + "/login"
	if err := autoLoginPage.Execute(w, struct {
		LoginURL string
		Token    string
	}{LoginURL: loginURL, Token: ws.Token}); err != nil {
		log.Printf("%s: failed to render auto-login page for lab %s: %v", logPrefix, labID, err)
	}
}

// plantOpenChamberSession signs the caller into an OpenChamber workspace by
// setting the session cookie here and redirecting them into it, so they never
// meet its password prompt. It reports whether it responded: false leaves the
// caller to fall back to workspaceHandoffPage, for a workspace with no recorded
// session secret or a request host the cookie's domain could not be set from.
//
// See internal/server/openchamber_session.go for why minting the session here
// is equivalent to signing in, and for the cookie's domain scoping.
func (h *Handler) plantOpenChamberSession(w http.ResponseWriter, r *http.Request, ws workspace.Workspace, logPrefix, labID string) bool {
	// Each of these falls back to handing the password over, which looks to the
	// student exactly like the seamless path never shipped — so say which gate
	// closed, or there is no way to tell the two apart from the outside.
	if ws.SessionSecret == "" {
		log.Printf("%s: workspace %s in lab %s has no recorded session secret, serving the password handoff instead "+
			"(created before EasyLab recorded one, so recreate it to sign students in automatically)", logPrefix, ws.Name, labID)
		return false
	}

	target, err := url.Parse(ws.OpenURL)
	if err != nil || target.Host == "" {
		log.Printf("%s: unusable workspace URL for lab %s: %v", logPrefix, labID, err)
		return false
	}

	domain, ok := openChamberCookieDomain(r.Host, target.Host)
	if !ok {
		log.Printf("%s: cannot plant a session for workspace %s in lab %s: this server is reached at %q, which is not under "+
			"the workspace's own domain (%s), so a cookie set here would never be sent there — serving the password handoff "+
			"instead. Signing students in automatically needs EasyLab served from the lab's domain, as the in-lab student "+
			"portal is", logPrefix, ws.Name, labID, r.Host, target.Host)
		return false
	}

	token, err := openChamberSessionToken(ws.SessionSecret, time.Now(), openChamberSessionTTL)
	if err != nil {
		log.Printf("%s: %v (lab %s)", logPrefix, err, labID)
		return false
	}

	http.SetCookie(w, &http.Cookie{
		Name:  openChamberSessionCookie,
		Value: token,
		Path:  "/",
		// Scoped to the lab domain, not this host, so the workspace is sent it.
		Domain: domain,
		MaxAge: int(openChamberSessionTTL.Seconds()),
		// The session is the IDE's to read, never a script's.
		HttpOnly: true,
		// Follows the workspace's own scheme: a lab without TLS (the nip.io
		// fallback) is served over plain HTTP, where a Secure cookie would never
		// be sent and the student would land on the password prompt instead.
		Secure: target.Scheme == "https",
		// Lax, not Strict: the student arrives by a top-level redirect from
		// EasyLab's host, and the cookie has to be sent on it.
		SameSite: http.SameSiteLaxMode,
	})
	// See Other, so an admin's POST to the open endpoint is followed with a GET.
	http.Redirect(w, r, ws.OpenURL, http.StatusSeeOther)
	return true
}

// ideDisplayName is the IDE's name as a student should read it.
func ideDisplayName(ide string) string {
	if ide == workspace.IDEOpenChamber {
		return "OpenChamber"
	}
	return "code-server"
}

// OpenWorkspace lands the student in their workspace. For code-server it serves
// a self-submitting form that POSTs the workspace token to /login, so the
// student does not retype the password shown in the portal; for an IDE with no
// login endpoint it hands over the password instead (see serveWorkspaceEntry).
func (h *Handler) OpenWorkspace(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	labID := r.URL.Query().Get("lab_id")
	workspaceName := r.URL.Query().Get("workspace_name")
	// The identity is always the authenticated student — never trusted from the client.
	email := studentEmailFromContext(r)

	if labID == "" || workspaceName == "" || email == "" {
		http.Error(w, "lab_id and workspace_name are required and you must be logged in", http.StatusBadRequest)
		return
	}

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		http.Error(w, "lab not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	job.mu.RUnlock()

	if kubeconfig == "" {
		http.Error(w, "lab is not ready", http.StatusServiceUnavailable)
		return
	}

	backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
	if err != nil {
		log.Printf("OpenWorkspace: failed to build backend for lab %s: %v", labID, err)
		http.Error(w, "lab is not ready", http.StatusServiceUnavailable)
		return
	}

	ws, err := backend.GetWorkspace(r.Context(), workspaceName)
	// Authorization: a student may only open their own workspace.
	if err != nil || !workspaceOwnedBy(ws, email) || ws.OpenURL == "" {
		log.Printf("OpenWorkspace: lookup/authz failed workspace=%s owner=%s in lab %s: %v", workspaceName, email, labID, err)
		http.Error(w, "workspace not available", http.StatusServiceUnavailable)
		return
	}

	h.serveWorkspaceEntry(w, r, ws, "OpenWorkspace", labID)
}

// OpenWorkspaceAsAdmin handles POST /api/labs/{id}/workspaces/{workspace_id}/open:
// it logs an admin (teacher) into a student's code-server workspace, to check
// their work or help them debug. It serves the same self-submitting login form as
// OpenWorkspace, without the owner check — any admin may open any workspace of a
// lab. Each open is audited and recorded on the lab so the owner is told about it
// in the student portal (see WorkspaceTeacherAccess).
func (h *Handler) OpenWorkspaceAsAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// /api/labs/{lab_id}/workspaces/{workspace_id}/open
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) != 6 || pathParts[3] != "workspaces" || pathParts[5] != "open" {
		http.Error(w, "lab and workspace are required", http.StatusBadRequest)
		return
	}
	labID, workspaceID := pathParts[2], pathParts[4]

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		http.Error(w, "lab not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	job.mu.RUnlock()

	if kubeconfig == "" {
		http.Error(w, "lab is not ready", http.StatusServiceUnavailable)
		return
	}

	backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
	if err != nil {
		log.Printf("OpenWorkspaceAsAdmin: failed to build backend for lab %s: %v", labID, err)
		http.Error(w, "lab is not ready", http.StatusServiceUnavailable)
		return
	}

	ws, err := backend.GetWorkspace(r.Context(), workspaceID)
	if err != nil || ws.OpenURL == "" {
		log.Printf("OpenWorkspaceAsAdmin: workspace=%s not available in lab %s: %v", workspaceID, labID, err)
		http.Error(w, "workspace not available", http.StatusServiceUnavailable)
		return
	}

	if rerr := h.jobManager.RecordWorkspaceAccess(labID, workspaceID, workspaceOwnerKey(ws)); rerr != nil {
		log.Printf("Failed to record admin access to workspace %s: %v", workspaceID, rerr)
	} else {
		// Off the response's critical path — see the comment on the SaveJob call
		// in UploadTemplateToLab for why this is safe to run async.
		go func() {
			if serr := h.jobManager.SaveJob(labID); serr != nil {
				log.Printf("Failed to persist admin access to workspace %s: %v", workspaceID, serr)
			}
		}()
		// The owner is told about it in their portal, which may be the lab's own.
		go h.syncPortalState(labID)
	}
	wsName := ws.Name
	if wsName == "" {
		wsName = workspaceID
	}
	// Opening a student's workspace is the answer to their help request, so it
	// counts as taking it on — the admin does not have to say so twice. A no-op
	// for a workspace with nothing open, which is every other caller of this
	// handler (see help.go).
	if hr, acked := h.jobManager.AckHelpRequestForWorkspace(labID, wsName, adminActor(r)); acked {
		h.persistHelpChange(labID)
		h.recordAudit(adminActor(r), "admin", "lab.help_ack", labID, hr.Student)
	}
	h.recordAudit(adminActor(r), "admin", "workspace.open", labID, wsName)

	h.serveWorkspaceEntry(w, r, ws, "OpenWorkspaceAsAdmin", labID)
}

// WorkspaceTeacherAccess handles GET /api/student/workspace/access: it tells the
// authenticated student when an admin (teacher) last opened their workspace, so
// the My Workspaces page can show it. teacher_accessed_at is an RFC 3339
// timestamp, or "" when the workspace was never opened by an admin — which is
// also the answer for a workspace the student does not own.
func (h *Handler) WorkspaceTeacherAccess(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	labID := r.URL.Query().Get("lab_id")
	workspaceName := r.URL.Query().Get("workspace_name")
	// The identity is always the authenticated student — never trusted from the client.
	email := studentEmailFromContext(r)

	if labID == "" || workspaceName == "" || email == "" {
		writeJSONError(w, http.StatusBadRequest, "lab_id and workspace_name are required and you must be logged in")
		return
	}

	accessedAt := ""
	// Authorization: a student may only learn about accesses to their own workspace.
	if access, ok := h.jobManager.GetWorkspaceAccess(labID, workspaceName); ok && workspaceAccessBelongsTo(access, email) {
		accessedAt = access.At.Format(time.RFC3339)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"teacher_accessed_at": accessedAt})
}

// writeStudentWorkspaceDeleted writes the JSON success response for
// DeleteStudentWorkspace. deleted is false when there was nothing left on the
// cluster to remove, which the student UI treats the same as a real deletion.
func writeStudentWorkspaceDeleted(w http.ResponseWriter, deleted bool) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"deleted": deleted,
	})
}

// DeleteStudentWorkspace handles POST /api/student/workspace/delete: it removes
// the authenticated student's own workspace (Deployment, Service, Ingress, PVC)
// from the lab's cluster. It backs the "Clear" / "Clear all" actions of the My
// Workspaces page, which would otherwise only forget the workspace locally and
// leave its pod running.
//
// A workspace that is already gone (deleted by an admin, by the cleanup job, or
// along with its lab) is reported as a success so the student can still clear
// the saved entry.
func (h *Handler) DeleteStudentWorkspace(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	labID := r.FormValue("lab_id")
	workspaceName := r.FormValue("workspace_name")
	// The identity is always the authenticated student — never trusted from the client.
	email := studentEmailFromContext(r)

	if labID == "" || workspaceName == "" || email == "" {
		writeJSONError(w, http.StatusBadRequest, "lab_id and workspace_name are required and you must be logged in")
		return
	}

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		writeStudentWorkspaceDeleted(w, false)
		return
	}

	job.mu.RLock()
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	job.mu.RUnlock()

	// No kubeconfig means the lab has no cluster (not provisioned yet, or
	// destroyed), so no workspace can be running on it.
	if kubeconfig == "" {
		writeStudentWorkspaceDeleted(w, false)
		return
	}

	backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
	if err != nil {
		log.Printf("DeleteStudentWorkspace: failed to build backend for lab %s: %v", labID, err)
		writeJSONError(w, http.StatusInternalServerError, "Failed to reach lab cluster")
		return
	}

	// Listing (rather than GetWorkspace) tells "already gone" apart from a
	// cluster error, which GetWorkspace reports the same way.
	workspaces, err := backend.ListWorkspaces(r.Context(), labID)
	if err != nil {
		log.Printf("DeleteStudentWorkspace: failed to list workspaces for lab %s: %v", labID, err)
		writeJSONError(w, http.StatusInternalServerError, "Failed to reach lab cluster")
		return
	}

	var target *workspace.Workspace
	for i := range workspaces {
		if workspaces[i].Name == workspaceName {
			target = &workspaces[i]
			break
		}
	}
	if target == nil {
		writeStudentWorkspaceDeleted(w, false)
		return
	}

	// Authorization: a student may only delete their own workspace.
	if !workspaceOwnedBy(*target, email) {
		log.Printf("DeleteStudentWorkspace: authz failed workspace=%s owner=%s in lab %s", workspaceName, email, labID)
		writeJSONError(w, http.StatusForbidden, "You can only delete your own workspace")
		return
	}

	deletedNames, delErrors := h.deleteWorkspacesConcurrently(r.Context(), backend, labID, []workspace.Workspace{*target})
	if len(delErrors) > 0 || len(deletedNames) == 0 {
		log.Printf("DeleteStudentWorkspace: failed to delete workspace %s in lab %s: %v", workspaceName, labID, delErrors)
		writeJSONError(w, http.StatusInternalServerError, "Failed to delete workspace")
		return
	}

	// Off the response's critical path — see the comment on the SaveJob call
	// in UploadTemplateToLab for why this is safe to run async.
	go func() {
		if serr := h.jobManager.SaveJob(labID); serr != nil {
			log.Printf("Failed to persist workspace deletion event for %s: %v", workspaceName, serr)
		}
	}()
	h.recordAudit(email, "student", "workspace.delete", labID, target.Name)

	writeStudentWorkspaceDeleted(w, true)
}

// buildWorkspaceStatusHTML returns an HTML partial for the workspace readiness indicator.
// When the workspace is running, the returned HTML has no HTMX polling attributes so polling stops.
//
// ide names the IDE on the open button. It is only read on the running branch,
// which is the only one that has a workspace to name: callers that run before
// the lookup pass "", which reads as the default IDE.
func buildWorkspaceStatusHTML(labID, workspaceName, status, workspaceURL, ide string) string {
	switch status {
	case "running":
		if workspaceURL != "" {
			return fmt.Sprintf(`<div class="workspace-ready-status workspace-ready-status--ready"><span>✅ Workspace is ready!</span><a href="%s" target="_blank" class="btn-workspace-connect">Open in %s</a></div>`,
				template.HTMLEscapeString(workspaceURL), template.HTMLEscapeString(ideDisplayName(ide)))
		}
		return `<div class="workspace-ready-status workspace-ready-status--ready"><span>✅ Workspace is ready!</span></div>`
	case "failed", "agents_failed":
		return `<div class="workspace-ready-status workspace-ready-status--error"><span>❌ Workspace failed to start. Please contact the lab administrator.</span></div>`
	case "canceled", "canceling":
		return `<div class="workspace-ready-status workspace-ready-status--error"><span>⚠ Workspace startup was canceled.</span></div>`
	case workspace.PhaseStopped:
		// No polling attribute: a paused workspace stays paused until its owner
		// resumes it, which the page does by POSTing to data-resume-url.
		resumeURL := fmt.Sprintf("/api/student/workspace/resume?lab_id=%s&workspace_name=%s",
			url.QueryEscape(labID), url.QueryEscape(workspaceName))
		return fmt.Sprintf(`<div class="workspace-ready-status workspace-ready-status--paused" data-resume-url="%s"><span>⏸ Workspace paused after inactivity. Your files are kept.</span><button type="button" class="btn-workspace-connect btn-workspace-resume">Resume</button></div>`,
			template.HTMLEscapeString(resumeURL))
	default:
		pollURL := fmt.Sprintf("/api/student/workspace/status?lab_id=%s&workspace_name=%s",
			url.QueryEscape(labID), url.QueryEscape(workspaceName))
		var message string
		switch status {
		case "checking", "":
			message = "Checking workspace status..."
		case "agents_starting":
			message = "Workspace is provisioned, waiting for agent to be ready..."
		case "dns_propagating":
			message = "Workspace is up — waiting for DNS to propagate (this can take a minute)..."
		default:
			message = fmt.Sprintf("Workspace is %s, this may take a moment...", status)
		}
		return fmt.Sprintf(`<div class="workspace-ready-status workspace-ready-status--starting" data-poll-url="%s"><span class="workspace-status-spinner"></span><span>%s</span></div>`,
			template.HTMLEscapeString(pollURL), template.HTMLEscapeString(message))
	}
}

// getFormKeys returns all keys from both PostForm and Form
func getFormKeys(r *http.Request) []string {
	keys := make(map[string]bool)
	for k := range r.PostForm {
		keys[k] = true
	}
	for k := range r.Form {
		keys[k] = true
	}
	result := make([]string, 0, len(keys))
	for k := range keys {
		result = append(result, k)
	}
	return result
}

// getPostFormKeys returns all keys from PostForm only
func getPostFormKeys(r *http.Request) []string {
	keys := make([]string, 0, len(r.PostForm))
	for k := range r.PostForm {
		keys = append(keys, k)
	}
	return keys
}

// extractStringFromConfigValue extracts a string value from a Pulumi ConfigValue JSON string
// If the input is already a plain string, it returns it as-is
// If it's a JSON object like {"Value":"...","Secret":false}, it extracts the Value field
func extractStringFromConfigValue(val string) string {
	if val == "" {
		return ""
	}
	// Check if it looks like a JSON object (starts with {)
	if !strings.HasPrefix(strings.TrimSpace(val), "{") {
		return val // Already a plain string
	}
	// Try to unmarshal as ConfigValue structure
	var configVal struct {
		Value  interface{} `json:"Value"`
		Secret bool        `json:"Secret"`
	}
	if err := json.Unmarshal([]byte(val), &configVal); err == nil {
		if strVal, ok := configVal.Value.(string); ok {
			return strVal
		}
	}
	// If unmarshaling failed or Value is not a string, return original value
	return val
}

// ServeCredentials serves the provider credentials configuration page
func (h *Handler) ServeCredentials(w http.ResponseWriter, r *http.Request) {
	// Get provider from query parameter (default to "ovh" for backward compatibility)
	provider := r.URL.Query().Get("provider")
	if provider == "" {
		provider = "ovh"
	}

	// Get current credentials status (without exposing secrets)
	var currentCreds map[string]interface{}
	creds, err := h.credentialsManager.GetCredentials(provider)
	if err == nil {
		switch c := creds.(type) {
		case *OVHCredentials:
			currentCreds = map[string]interface{}{
				"configured":   true,
				"provider":     provider,
				"service_name": c.ServiceName,
				"endpoint":     c.Endpoint,
			}
		case *AzureCredentials:
			currentCreds = map[string]interface{}{
				"configured":      true,
				"provider":        provider,
				"subscription_id": c.SubscriptionID,
				"tenant_id":       c.TenantID,
			}
		default:
			currentCreds = map[string]interface{}{"configured": true, "provider": provider}
		}
	} else {
		currentCreds = map[string]interface{}{
			"configured": false,
			"provider":   provider,
		}
	}

	data := map[string]interface{}{
		"CurrentCreds": currentCreds,
		"Provider":     provider,
		"Storage":      h.credentialStorageView(),
	}

	h.serveTemplate(w, "credentials.html", data)
}

// ServeOVHCredentials serves the OVH credentials configuration page (backward compatibility)
func (h *Handler) ServeOVHCredentials(w http.ResponseWriter, r *http.Request) {
	// Redirect to new credentials page with OVH provider
	http.Redirect(w, r, "/credentials?provider=ovh", http.StatusMovedPermanently)
}

// SetCredentials handles setting provider credentials
func (h *Handler) SetCredentials(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusMethodNotAllowed)
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Method Not Allowed</h3>
				<p>Only POST requests are accepted.</p>
			</div>`)
		return
	}

	// Parse form data - handle both multipart and urlencoded
	if err := h.parseForm(w, r, maxUploadSizeSmall); err != nil {
		// Return HTML error for HTMX compatibility
		log.Printf("SetCredentials - Failed to parse form: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		h.renderHTMLError(w, "Failed to Parse Form", "Failed to parse form data, please try again.")
		return
	}

	// Get provider from form data
	provider := getFormValue(r, "provider")
	if provider == "" {
		provider = "ovh" // Default to OVH for backward compatibility
	}

	// Handle provider-specific credential creation
	switch provider {
	case "ovh":
		h.setOVHCredentialsFromForm(w, r)
	case "azure":
		h.setAzureCredentialsFromForm(w, r)
	default:
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Unsupported Provider</h3>
				<p>Provider "%s" is not yet supported.</p>
			</div>`, template.HTMLEscapeString(provider))
	}
}

// setOVHCredentialsFromForm handles OVH-specific credential setting
func (h *Handler) setOVHCredentialsFromForm(w http.ResponseWriter, r *http.Request) {
	// Get form values using helper
	applicationKey := getFormValue(r, "ovh_application_key")
	applicationSecret := getFormValue(r, "ovh_application_secret")
	consumerKey := getFormValue(r, "ovh_consumer_key")
	serviceName := getFormValue(r, "ovh_service_name")
	endpoint := getFormValue(r, "ovh_endpoint")

	creds := &OVHCredentials{
		ApplicationKey:    applicationKey,
		ApplicationSecret: applicationSecret,
		ConsumerKey:       consumerKey,
		ServiceName:       serviceName,
		Endpoint:          endpoint,
	}

	if err := h.credentialsManager.SetCredentials(creds); err != nil {
		log.Printf("Failed to set OVH credentials: %v", err)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Failed to Save Credentials</h3>
				<p>%s</p>
				<p><small>Please ensure all fields are filled correctly.</small></p>
			</div>`, template.HTMLEscapeString(err.Error()))
		return
	}

	log.Printf("OVH credentials saved successfully")
	h.recordAudit(adminActor(r), "admin", "credentials.set", "", "provider: ovh")
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `
		<div class="success-message">
			<p>✅ OVH credentials saved successfully</p>
		</div>`)
}

// SetOVHCredentials handles setting OVH credentials (backward compatibility)
func (h *Handler) SetOVHCredentials(w http.ResponseWriter, r *http.Request) {
	h.SetCredentials(w, r)
}

// setAzureCredentialsFromForm handles Azure-specific credential setting
func (h *Handler) setAzureCredentialsFromForm(w http.ResponseWriter, r *http.Request) {
	creds := &AzureCredentials{
		ClientID:       getFormValue(r, "azure_client_id"),
		ClientSecret:   getFormValue(r, "azure_client_secret"),
		TenantID:       getFormValue(r, "azure_tenant_id"),
		SubscriptionID: getFormValue(r, "azure_subscription_id"),
	}

	if err := h.credentialsManager.SetCredentials(creds); err != nil {
		log.Printf("Failed to set Azure credentials: %v", err)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Failed to Save Credentials</h3>
				<p>%s</p>
				<p><small>Please ensure all fields are filled correctly.</small></p>
			</div>`, template.HTMLEscapeString(err.Error()))
		return
	}

	log.Printf("Azure credentials saved successfully")
	h.recordAudit(adminActor(r), "admin", "credentials.set", "", "provider: azure")
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `
		<div class="success-message">
			<p>✅ Azure credentials saved successfully</p>
		</div>`)
}

// GetCredentials handles getting provider credentials status
func (h *Handler) GetCredentials(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Get provider from query parameter
	provider := r.URL.Query().Get("provider")
	if provider == "" {
		provider = "ovh" // Default to OVH for backward compatibility
	}

	creds, err := h.credentialsManager.GetCredentials(provider)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"configured": false,
			"provider":   provider,
		})
		return
	}

	// Handle provider-specific response (return non-secret info only)
	w.Header().Set("Content-Type", "application/json")
	switch provider {
	case "ovh":
		ovhCreds, ok := creds.(*OVHCredentials)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": "Invalid credentials type"})
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"configured":          true,
			"provider":            provider,
			"service_name":        ovhCreds.ServiceName,
			"endpoint":            ovhCreds.Endpoint,
			"has_application_key": ovhCreds.ApplicationKey != "",
			"has_consumer_key":    ovhCreds.ConsumerKey != "",
		})
	case "azure":
		azCreds, ok := creds.(*AzureCredentials)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": "Invalid credentials type"})
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{
			"configured":        true,
			"provider":          provider,
			"subscription_id":   azCreds.SubscriptionID,
			"tenant_id":         azCreds.TenantID,
			"has_client_id":     azCreds.ClientID != "",
			"has_client_secret": azCreds.ClientSecret != "",
		})
	default:
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"configured": false,
			"provider":   provider,
			"error":      "Provider not supported",
		})
	}
}

// ServeOVHOptions serves the OVH options admin page
func (h *Handler) ServeOVHOptions(w http.ResponseWriter, r *http.Request) {
	cfg := h.ovhOptionsManager.GetConfig()
	regions := h.ovhOptionsManager.GetCachedRegions()
	hasCache := h.ovhOptionsManager.HasCache()

	type flavorData struct {
		Name  string
		VCPUs int
		RAM   int
	}
	type regionData struct {
		Name    string
		Enabled bool
		Default bool
		Flavors []struct {
			Name    string
			VCPUs   int
			RAM     int
			Enabled bool
			Default bool
		}
	}

	enabledRegionSet := toSet(cfg.Regions.Enabled)
	showAll := len(enabledRegionSet) == 0

	var regionsData []regionData
	for _, r := range regions {
		rd := regionData{
			Name:    r,
			Enabled: showAll || enabledRegionSet[r],
			Default: r == cfg.Regions.Default,
		}
		cachedFlavors := h.ovhOptionsManager.GetCachedFlavors(r)
		cachedFlavors = filterFlavorsByCPURAM(cachedFlavors, cfg.FlavorMinVCPUs, cfg.FlavorMaxVCPUs, cfg.FlavorMinRAM, cfg.FlavorMaxRAM)
		flavorCfg := cfg.Flavors[r]
		enabledFlavorSet := toSet(flavorCfg.Enabled)
		showAllFlavors := len(enabledFlavorSet) == 0
		for _, f := range cachedFlavors {
			rd.Flavors = append(rd.Flavors, struct {
				Name    string
				VCPUs   int
				RAM     int
				Enabled bool
				Default bool
			}{
				Name:    f.Name,
				VCPUs:   f.VCPUs,
				RAM:     f.RAM,
				Enabled: showAllFlavors || enabledFlavorSet[f.Name],
				Default: f.Name == flavorCfg.Default,
			})
		}
		regionsData = append(regionsData, rd)
	}

	data := map[string]interface{}{
		"HasCache": hasCache,
		"Regions":  regionsData,
		"Config":   cfg,
	}
	h.serveTemplate(w, "ovh-options.html", data)
}

// SaveOVHOptions handles saving the OVH options admin preferences
func (h *Handler) SaveOVHOptions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := r.ParseForm(); err != nil {
		log.Printf("SaveOVHOptions: failed to parse form: %v", err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="error-message"><p>Failed to parse form</p></div>`)
		return
	}

	cfg := OVHOptionsConfig{
		Regions: OVHItemConfig{
			Enabled: r.Form["region_enabled"],
			Default: r.FormValue("region_default"),
		},
		Flavors:        make(map[string]OVHItemConfig),
		FlavorMinVCPUs: atoiForm(r.FormValue("flavor_filter_min_vcpus")),
		FlavorMaxVCPUs: atoiForm(r.FormValue("flavor_filter_max_vcpus")),
		FlavorMinRAM:   atoiForm(r.FormValue("flavor_filter_min_ram")),
		FlavorMaxRAM:   atoiForm(r.FormValue("flavor_filter_max_ram")),
	}

	regions := h.ovhOptionsManager.GetCachedRegions()
	for _, region := range regions {
		enabledKey := fmt.Sprintf("flavor_enabled_%s", region)
		defaultKey := fmt.Sprintf("flavor_default_%s", region)
		enabled := r.Form[enabledKey]
		defaultVal := r.FormValue(defaultKey)
		if len(enabled) > 0 || defaultVal != "" {
			cfg.Flavors[region] = OVHItemConfig{
				Enabled: enabled,
				Default: defaultVal,
			}
		}
	}

	h.ovhOptionsManager.SetConfig(cfg)
	if err := h.ovhOptionsManager.SaveConfig(); err != nil {
		log.Printf("SaveOVHOptions: failed to save config: %v", err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="error-message"><p>Failed to save configuration. Check the server logs for details.</p></div>`)
		return
	}

	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/admin/ovh-options")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="success-message"><p>OVH options saved successfully</p></div>`)
	} else {
		http.Redirect(w, r, "/admin/ovh-options", http.StatusSeeOther)
	}
}

// RefreshOVHOptions triggers a cache refresh from the OVH API
func (h *Handler) RefreshOVHOptions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := h.ovhOptionsManager.RefreshFromAPI(); err != nil {
		log.Printf("RefreshOVHOptions: %v", err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="error-message"><p>Failed to refresh from the OVH API. Check your credentials and the server logs for details.</p></div>`)
		return
	}

	w.Header().Set("HX-Redirect", "/admin/ovh-options")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, `<div class="success-message"><p>Cache refreshed successfully. Reloading...</p></div>`)
}

// ServeAzureOptions serves the Azure options admin page.
func (h *Handler) ServeAzureOptions(w http.ResponseWriter, r *http.Request) {
	if h.azureOptionsManager == nil {
		http.Error(w, "Azure options not available", http.StatusServiceUnavailable)
		return
	}

	cfg := h.azureOptionsManager.GetConfig()
	regions := h.azureOptionsManager.GetCachedRegions()
	hasCache := h.azureOptionsManager.HasCache()

	enabledRegionSet := toSet(cfg.Regions.Enabled)
	showAllRegions := len(enabledRegionSet) == 0

	type azureRegionRow struct {
		Name        string
		DisplayName string
		Enabled     bool
		Default     bool
	}

	var regionsData []azureRegionRow
	for _, name := range regions {
		regionsData = append(regionsData, azureRegionRow{
			Name:        name,
			DisplayName: h.azureOptionsManager.RegionDisplayName(name),
			Enabled:     showAllRegions || enabledRegionSet[name],
			Default:     name == cfg.Regions.Default,
		})
	}

	data := map[string]interface{}{
		"HasCache": hasCache,
		"Regions":  regionsData,
		"Config":   cfg,
	}
	h.serveTemplate(w, "azure-options.html", data)
}

// ServeAzureProvider serves the unified Azure provider page (credentials + options tabs).
func (h *Handler) ServeAzureProvider(w http.ResponseWriter, r *http.Request) {
	data := map[string]interface{}{
		"HasCache": false,
		"Regions":  nil,
		"Config":   nil,
	}
	if h.azureOptionsManager != nil {
		cfg := h.azureOptionsManager.GetConfig()
		regions := h.azureOptionsManager.GetCachedRegions()
		hasCache := h.azureOptionsManager.HasCache()
		enabledRegionSet := toSet(cfg.Regions.Enabled)
		showAllRegions := len(enabledRegionSet) == 0
		type azureRegionRow struct {
			Name        string
			DisplayName string
			Enabled     bool
			Default     bool
		}
		var regionsData []azureRegionRow
		for _, name := range regions {
			regionsData = append(regionsData, azureRegionRow{
				Name:        name,
				DisplayName: h.azureOptionsManager.RegionDisplayName(name),
				Enabled:     showAllRegions || enabledRegionSet[name],
				Default:     name == cfg.Regions.Default,
			})
		}
		data["HasCache"] = hasCache
		data["Regions"] = regionsData
		data["Config"] = cfg
	}
	h.serveTemplate(w, "azure-provider.html", data)
}

// ServeAzureAD serves the Azure AD OAuth configuration admin page.
func (h *Handler) ServeAzureAD(w http.ResponseWriter, r *http.Request) {
	if h.azureOptionsManager == nil {
		http.Error(w, "Azure options not available", http.StatusServiceUnavailable)
		return
	}
	azureAD := h.azureOptionsManager.GetAzureADConfig()
	h.serveTemplate(w, "azure-ad.html", azureAD)
}

// GetStudentPortalPassword returns the password students use to sign in to
// *this instance's own* student area: the one saved on the Student portals page,
// else LAB_STUDENT_PASSWORD. This lets an admin without shell/deployment access
// hand it out without tracking down whoever set the environment variable.
//
// It is not the password of every lab. A lab with a student portal of its own
// has its own, shown on that lab's page — see GetLabPortalPassword. And it is
// unrelated to a student's own per-workspace code-server password, which is
// personal and is never exposed through the admin UI.
func (h *Handler) GetStudentPortalPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	password := h.effectiveStudentPassword()
	h.recordAudit(adminActor(r), "admin", "student_portal_password.view", "", "")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"password": password,
		"set":      password != "",
	})
}

// SaveAzureADConfig handles saving Azure AD OAuth configuration from the admin page.
func (h *Handler) SaveAzureADConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := r.ParseForm(); err != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="error-message"><p>Failed to parse form</p></div>`)
		return
	}

	clientID := strings.TrimSpace(r.FormValue("azure_ad_client_id"))
	clientSecret := strings.TrimSpace(r.FormValue("azure_ad_client_secret"))
	tenantID := strings.TrimSpace(r.FormValue("azure_ad_tenant_id"))
	adminGroupID := strings.TrimSpace(r.FormValue("azure_ad_admin_group_id"))
	disableClassic := r.FormValue("azure_ad_disable_classic_login") == "on"
	disableClassicAdmin := r.FormValue("azure_ad_disable_classic_admin_login") == "on"

	// Preserve existing secret when the field is left blank (password fields submit empty on re-display)
	if clientSecret == "" && h.azureOptionsManager != nil && clientID != "" {
		existing := h.azureOptionsManager.GetAzureADConfig()
		clientSecret = existing.ClientSecret
	}

	// Classic login flags can only be active when their prerequisites are met
	if clientID == "" {
		disableClassic = false
		adminGroupID = ""
		disableClassicAdmin = false
	}
	if adminGroupID == "" {
		disableClassicAdmin = false
	}

	cfg := AzureADConfig{
		ClientID:                 clientID,
		ClientSecret:             clientSecret,
		TenantID:                 tenantID,
		DisableClassicLogin:      disableClassic,
		AdminGroupID:             adminGroupID,
		DisableClassicAdminLogin: disableClassicAdmin,
	}

	if h.azureOptionsManager != nil {
		if err := h.azureOptionsManager.SetAzureADConfig(cfg); err != nil {
			log.Printf("SaveAzureADConfig: failed to persist: %v", err)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<div class="error-message"><p>Failed to save Azure AD config. Check the server logs for details.</p></div>`)
			return
		}
	}

	if h.azureADConfigurer != nil {
		h.azureADConfigurer(clientID, clientSecret, tenantID)
	}
	if h.classicLoginConfigurer != nil {
		h.classicLoginConfigurer(disableClassic)
	}
	if h.adminGroupIDConfigurer != nil {
		h.adminGroupIDConfigurer(adminGroupID)
	}
	if h.classicAdminLoginConfigurer != nil {
		h.classicAdminLoginConfigurer(disableClassicAdmin)
	}
	// In-lab student portals mirror these settings.
	go h.syncAllPortals()

	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/admin/azure-ad")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="success-message"><p>Azure AD configuration saved</p></div>`)
	} else {
		http.Redirect(w, r, "/admin/azure-ad", http.StatusSeeOther)
	}
}

// SaveAzureOptions handles saving Azure options admin preferences.
func (h *Handler) SaveAzureOptions(w http.ResponseWriter, r *http.Request) {
	if h.azureOptionsManager == nil {
		http.Error(w, "Azure options not available", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := r.ParseForm(); err != nil {
		log.Printf("SaveAzureOptions: failed to parse form: %v", err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="error-message"><p>Failed to parse form</p></div>`)
		return
	}

	cfg := AzureOptionsConfig{
		Regions: AzureItemConfig{
			Enabled: r.Form["region_enabled"],
			Default: r.FormValue("region_default"),
		},
		VMSizes: make(map[string]AzureItemConfig),
	}

	for _, region := range h.azureOptionsManager.GetCachedRegions() {
		enabledKey := fmt.Sprintf("vmsize_enabled_%s", region)
		defaultKey := fmt.Sprintf("vmsize_default_%s", region)
		enabled := r.Form[enabledKey]
		defaultVal := r.FormValue(defaultKey)
		if len(enabled) > 0 || defaultVal != "" {
			cfg.VMSizes[region] = AzureItemConfig{
				Enabled: enabled,
				Default: defaultVal,
			}
		}
	}

	h.azureOptionsManager.SetConfig(cfg)
	if err := h.azureOptionsManager.SaveConfig(); err != nil {
		log.Printf("SaveAzureOptions: failed to save config: %v", err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="error-message"><p>Failed to save configuration. Check the server logs for details.</p></div>`)
		return
	}

	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/admin/azure-options")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="success-message"><p>Azure options saved successfully</p></div>`)
	} else {
		http.Redirect(w, r, "/admin/azure-options", http.StatusSeeOther)
	}
}

// RefreshAzureOptions triggers a cache refresh from the Azure API.
func (h *Handler) RefreshAzureOptions(w http.ResponseWriter, r *http.Request) {
	if h.azureOptionsManager == nil {
		http.Error(w, "Azure options not available", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := h.azureOptionsManager.RefreshFromAPI(); err != nil {
		log.Printf("RefreshAzureOptions: %v", err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div class="error-message"><p>Failed to refresh from the Azure API. Check your credentials and the server logs for details.</p></div>`)
		return
	}

	w.Header().Set("HX-Redirect", "/admin/azure-options")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, `<div class="success-message"><p>Cache refreshed successfully. Reloading...</p></div>`)
}

// GetOVHCredentials handles getting OVH credentials status (backward compatibility)
func (h *Handler) GetOVHCredentials(w http.ResponseWriter, r *http.Request) {
	// Add provider=ovh to query and delegate to GetCredentials
	q := r.URL.Query()
	q.Set("provider", "ovh")
	r.URL.RawQuery = q.Encode()
	h.GetCredentials(w, r)
}

// ListProviders returns the list of available providers
func (h *Handler) ListProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Define available providers with their configuration
	providers := []map[string]interface{}{
		{
			"id":      "ovh",
			"name":    "OVHcloud",
			"enabled": true,
			"fields": []map[string]interface{}{
				{"name": "ovh_application_key", "label": "Application Key", "type": "password", "required": true},
				{"name": "ovh_application_secret", "label": "Application Secret", "type": "password", "required": true},
				{"name": "ovh_consumer_key", "label": "Consumer Key", "type": "password", "required": true},
				{"name": "ovh_service_name", "label": "Service Name (Project ID)", "type": "text", "required": true},
				{"name": "ovh_endpoint", "label": "OVH Endpoint", "type": "select", "required": true, "options": []string{"ovh-eu", "ovh-us", "ovh-ca"}},
			},
		},
		{
			"id":      "azure",
			"name":    "Microsoft Azure",
			"enabled": true,
			"fields": []map[string]interface{}{
				{"name": "azure_client_id", "label": "Client ID (Application ID)", "type": "password", "required": true},
				{"name": "azure_client_secret", "label": "Client Secret", "type": "password", "required": true},
				{"name": "azure_tenant_id", "label": "Tenant ID (Directory ID)", "type": "password", "required": true},
				{"name": "azure_subscription_id", "label": "Subscription ID", "type": "text", "required": true},
			},
		},
		{
			"id":      "aws",
			"name":    "Amazon Web Services",
			"enabled": false,
			"fields": []map[string]interface{}{
				{"name": "aws_access_key_id", "label": "Access Key ID", "type": "password", "required": true},
				{"name": "aws_secret_access_key", "label": "Secret Access Key", "type": "password", "required": true},
				{"name": "aws_region", "label": "Region", "type": "select", "required": true, "options": []string{"us-east-1", "us-west-2", "eu-west-1", "eu-central-1"}},
			},
		},
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(providers)
}

// ServeLabsList serves the labs list page
// labsPageSize is the fixed number of labs shown per page on the admin Labs
// list. Not user-configurable — nothing else in the app needs a page-size
// query param yet, so a simple constant is enough.
const labsPageSize = 25

// labsPagination computes pagination bounds for the Labs list: requestedPage
// is clamped into [1, totalPages], and start/end are ready-to-use slice
// bounds into a newest-first-sorted job slice of length totalCount.
func labsPagination(totalCount, requestedPage int) (page, totalPages, start, end int) {
	totalPages = (totalCount + labsPageSize - 1) / labsPageSize
	if totalPages < 1 {
		totalPages = 1
	}
	page = requestedPage
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}
	start = (page - 1) * labsPageSize
	if start > totalCount {
		start = totalCount
	}
	end = start + labsPageSize
	if end > totalCount {
		end = totalCount
	}
	return page, totalPages, start, end
}

func (h *Handler) ServeLabsList(w http.ResponseWriter, r *http.Request) {
	// Get all jobs (labs)
	allJobs := h.jobManager.GetAllJobs()
	totalCount := len(allJobs)
	page, totalPages, start, end := labsPagination(totalCount, atoiForm(r.URL.Query().Get("page")))
	allJobs = allJobs[start:end]

	labsDisplay := make([]LabSummary, 0, len(allJobs))
	for _, job := range allJobs {
		labsDisplay = append(labsDisplay, buildLabSummary(job))
	}

	data := map[string]interface{}{
		"Labs":       labsDisplay,
		"Count":      totalCount,
		"Page":       page,
		"TotalPages": totalPages,
		"HasPrev":    page > 1,
		"HasNext":    page < totalPages,
		"PrevPage":   page - 1,
		"NextPage":   page + 1,
	}

	h.serveTemplate(w, "labs-list.html", data)
}

// shortenLabID shortens a job ID for compact display (e.g. table rows),
// keeping enough of the prefix/suffix to stay identifiable.
func shortenLabID(id string) string {
	if len(id) <= 16 {
		return id
	}
	return id[:8] + "..." + id[len(id)-4:]
}

// LabSummary is the display-safe summary of a lab (job), shared by the labs
// list and the lab detail page.
type LabSummary struct {
	ID                       string
	IDShort                  string
	Status                   string
	CreatedAt                string
	UpdatedAt                string
	StackName                string
	Description              string
	Provider                 string
	Domain                   string
	K8sClusterName           string
	NodePoolFlavor           string
	NodePoolDesiredNodeCount int
	DNSProvider              string
	UseExistingCluster       bool
	IsDryRun                 bool
	HasError                 bool
	ErrorMsg                 string
	HasKubeconfig            bool
	IsDestroyed              bool
	WorkspaceLifetimeHours   int
	WorkspaceIdleTimeout     int // minutes; 0 = idle workspaces are never paused
	LabDeletionDate          string
	LabDeletionDateValue     string
	LabDeletionTimeValue     string
	HasDeletionDate          bool
	// LabCloseDate and friends are the lab's scheduled close to new students
	// (LabConfig.LabCloseDate), in the same three shapes as the deletion date
	// above: one for display, two for the date and time inputs of the lifecycle
	// form. A schedule already materialized by the cleanup pass is gone from the
	// config, so HasCloseDate is false and Disabled below is true instead.
	LabCloseDate              string
	LabCloseDateValue         string
	LabCloseTimeValue         string
	HasCloseDate              bool
	WorkspaceTemplateNamesCSV string
	// Disabled reports a lab closed to new students (LabConfig.IsClosed, so a
	// scheduled close whose date has passed already counts, even before the
	// cleanup pass writes it into the config).
	Disabled bool
	// AutoBake reports LabConfig.AutoBake — the "Add Template" drawer's default for
	// baking a new devcontainer template as it is added.
	AutoBake bool
}

// buildLabSummary builds the display-safe summary for a single lab (job),
// reading its fields under a read lock.
func buildLabSummary(job *Job) LabSummary {
	job.mu.RLock()
	defer job.mu.RUnlock()

	stackName := ""
	description := ""
	provider := ""
	domain := ""
	k8sClusterName := ""
	nodePoolFlavor := ""
	nodePoolDesiredNodeCount := 0
	dnsProvider := ""
	useExistingCluster := false
	workspaceLifetimeHours := 0
	workspaceIdleTimeout := 0
	labDeletionDate := ""
	labDeletionDateValue := ""
	labDeletionTimeValue := ""
	hasLabDeletionDate := false
	labCloseDate := ""
	labCloseDateValue := ""
	labCloseTimeValue := ""
	hasLabCloseDate := false
	var templateNames []string
	disabled := false
	autoBake := false
	if job.Config != nil {
		disabled = job.Config.IsClosed()
		autoBake = job.Config.AutoBake
		stackName = job.Config.StackName
		description = job.Config.Description
		provider = job.Config.Provider
		domain = job.Config.Domain
		k8sClusterName = job.Config.K8sClusterName
		nodePoolFlavor = job.Config.NodePoolFlavor
		nodePoolDesiredNodeCount = job.Config.NodePoolDesiredNodeCount
		dnsProvider = job.Config.DNSProvider
		useExistingCluster = job.Config.UseExistingCluster
		workspaceLifetimeHours = job.Config.WorkspaceLifetimeHours
		workspaceIdleTimeout = job.Config.WorkspaceIdleTimeoutMinutes
		if job.Config.LabDeletionDate != nil {
			labDeletionDate = job.Config.LabDeletionDate.Format("Jan 02, 2006 at 15:04")
			labDeletionDateValue = job.Config.LabDeletionDate.Format("2006-01-02")
			labDeletionTimeValue = job.Config.LabDeletionDate.Format("15:04")
			hasLabDeletionDate = true
		}
		if job.Config.LabCloseDate != nil {
			labCloseDate = job.Config.LabCloseDate.Format("Jan 02, 2006 at 15:04")
			labCloseDateValue = job.Config.LabCloseDate.Format("2006-01-02")
			labCloseTimeValue = job.Config.LabCloseDate.Format("15:04")
			hasLabCloseDate = true
		}
		for _, t := range job.Config.WorkspaceTemplates {
			templateNames = append(templateNames, t.Name)
		}
	}

	return LabSummary{
		ID:                        job.ID,
		IDShort:                   shortenLabID(job.ID),
		Status:                    string(job.Status),
		CreatedAt:                 job.CreatedAt.Format("2006-01-02 15:04:05"),
		UpdatedAt:                 job.UpdatedAt.Format("2006-01-02 15:04:05"),
		StackName:                 stackName,
		Description:               description,
		Provider:                  provider,
		Domain:                    domain,
		K8sClusterName:            k8sClusterName,
		NodePoolFlavor:            nodePoolFlavor,
		NodePoolDesiredNodeCount:  nodePoolDesiredNodeCount,
		DNSProvider:               dnsProvider,
		UseExistingCluster:        useExistingCluster,
		IsDryRun:                  job.Status == JobStatusDryRunCompleted,
		HasError:                  job.Error != "",
		ErrorMsg:                  job.Error,
		HasKubeconfig:             job.Kubeconfig != "",
		IsDestroyed:               job.Status == JobStatusDestroyed,
		WorkspaceLifetimeHours:    workspaceLifetimeHours,
		WorkspaceIdleTimeout:      workspaceIdleTimeout,
		LabDeletionDate:           labDeletionDate,
		LabDeletionDateValue:      labDeletionDateValue,
		LabDeletionTimeValue:      labDeletionTimeValue,
		HasDeletionDate:           hasLabDeletionDate,
		LabCloseDate:              labCloseDate,
		LabCloseDateValue:         labCloseDateValue,
		LabCloseTimeValue:         labCloseTimeValue,
		HasCloseDate:              hasLabCloseDate,
		WorkspaceTemplateNamesCSV: strings.Join(templateNames, ", "),
		Disabled:                  disabled,
		AutoBake:                  autoBake,
	}
}

// TemplateStatus summarizes a configured workspace template and how many live
// student workspaces on the lab were created from it.
type TemplateStatus struct {
	Name        string
	Description string
	IDE         string
	Image       string
	// CPU, Memory, CPULimit and MemoryLimit are the template's stored sizes,
	// verbatim, to pre-fill the resize form. Blank means unset.
	CPU          string
	Memory       string
	CPULimit     string
	MemoryLimit  string
	RunningCount int
	HasRunning   bool
	// IsDevcontainer gates the "Bake image"/"Rebuild" controls — only devcontainer
	// templates can be baked.
	IsDevcontainer bool
	// BakedImage/BakedAt reflect the template's most recent successful pre-bake
	// (LabConfig.BakedImages), if any. BakedImage empty means never baked.
	BakedImage string
	BakedAt    string
	// Owners lists who owns the running workspaces created from this template,
	// for the remove confirmation — removing a template deletes them.
	Owners []string
	// Removable is false for a lab's only template: a lab needs at least one.
	Removable bool
	// Disabled reports a template closed to new students
	// (LabConfig.DisabledTemplates). Its running workspaces are unaffected.
	Disabled bool
	// Draft reports a template no student can see yet
	// (WorkspaceTemplate.Draft), pending an admin trialling and publishing it.
	Draft bool
	// HasSlides gates the deck's status row — only a template that names a slides
	// repository has one. The state itself is polled, not rendered here: it lives
	// in the cluster, and reading it would put a cluster call in this page's path.
	HasSlides bool
	// SlidesRepo is shown beside the status so the admin can see which repository
	// a deck is built from without opening the template editor.
	SlidesRepo string
}

// buildTemplateStatus correlates a lab's configured templates with the live
// workspaces on its cluster. For each template it reports how many running
// workspaces were created from it (matched via Workspace.Template). Workspaces
// whose Template is empty or does not match a configured template — for example
// ones created before template attribution was added — are counted in
// unattributed rather than dropped.
func buildTemplateStatus(templates []WorkspaceTemplate, workspaces []workspace.Workspace, bakedImages map[string]BakedImage) (statuses []TemplateStatus, unattributed int) {
	known := make(map[string]bool, len(templates))
	for _, t := range templates {
		known[t.Name] = true
	}

	counts := make(map[string]int, len(templates))
	owners := make(map[string][]string, len(templates))
	for _, ws := range workspaces {
		if ws.Template != "" && known[ws.Template] {
			counts[ws.Template]++
			owners[ws.Template] = append(owners[ws.Template], ownerDisplayName(ws))
			continue
		}
		unattributed++
	}

	statuses = make([]TemplateStatus, 0, len(templates))
	for _, t := range templates {
		ide := t.IDE
		if ide == "" || ide == workspace.IDEOpenVSCode {
			ide = workspace.DefaultIDEKind
		}
		image := t.Image
		if image == "" && t.Devcontainer != nil {
			image = "devcontainer"
		}
		n := counts[t.Name]
		status := TemplateStatus{
			Name:           t.Name,
			Description:    t.Description,
			IDE:            ide,
			Image:          image,
			CPU:            t.CPU,
			Memory:         t.Memory,
			CPULimit:       t.CPULimit,
			MemoryLimit:    t.MemoryLimit,
			RunningCount:   n,
			HasRunning:     n > 0,
			IsDevcontainer: t.Devcontainer != nil && t.Devcontainer.Enabled,
			Owners:         owners[t.Name],
			Removable:      len(templates) > 1,
			Draft:          t.Draft,
			HasSlides:      t.HasSlides(),
		}
		if status.HasSlides {
			status.SlidesRepo = strings.TrimSpace(t.Slides.Repo)
		}
		if baked, ok := bakedImages[t.Name]; ok {
			status.BakedImage = baked.Image
			status.BakedAt = baked.At.Format("2006-01-02 15:04:05")
		}
		statuses = append(statuses, status)
	}
	return statuses, unattributed
}

// ServeLabWorkspaces used to serve a standalone workspaces page for a lab.
// That content now lives in the Workspaces & Templates section of the lab
// detail page (see ServeLabDetail) — this route is kept only for
// backward compatibility with bookmarked/scripted links.
func (h *Handler) ServeLabWorkspaces(w http.ResponseWriter, r *http.Request) {
	// Extract lab ID from path like /labs/{id}/workspaces
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 3 || pathParts[0] != "labs" || pathParts[2] != "workspaces" {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	labID := pathParts[1]
	http.Redirect(w, r, "/labs/"+labID+"#workspaces", http.StatusMovedPermanently)
}

// WorkspaceDisplay is a live workspace's display-safe summary, shown in the
// lab detail page's Workspaces & Templates section.
type WorkspaceDisplay struct {
	ID        string
	Name      string
	Owner     string
	Status    string
	Template  string
	CreatedAt string
	UpdatedAt string
	// CanOpen reports a workspace that is up and has a URL, so an admin can be
	// logged into it (see OpenWorkspaceAsAdmin).
	CanOpen bool
}

// WorkspaceHistoryDisplay is one workspace creation/deletion event, shown in
// the lab detail page's workspace history, newest first.
type WorkspaceHistoryDisplay struct {
	Action   string
	Name     string
	Owner    string
	Template string
	At       string
}

// WorkspacesViewModel is the data needed to render a lab's Workspaces &
// Templates section: live workspaces, configured templates with bake
// status, and workspace history.
type WorkspacesViewModel struct {
	LabID        string
	StackName    string
	Workspaces   []WorkspaceDisplay
	Count        int
	Templates    []TemplateStatus
	Unattributed int
	History      []WorkspaceHistoryDisplay
	// Statuses lists the distinct statuses among Workspaces, sorted, so the
	// status filter only offers values that match at least one row.
	Statuses []string
	// LabDisabled reports a lab closed to new students; ClosedCount is how many
	// of Templates are individually closed.
	LabDisabled bool
	ClosedCount int
	// DraftCount is how many of Templates are still drafts, hidden from students
	// until an admin publishes them.
	DraftCount int
	// PromoteTargets lists the existing labs a template can be promoted to; empty
	// leaves only the "promote to a new lab" path (see promote_new_lab.go), which
	// needs no target lab and is therefore always offered.
	PromoteTargets []PromoteTarget
}

// buildWorkspacesViewModel assembles the Workspaces & Templates view for a
// lab. It returns (nil, nil) when the lab isn't completed or has no
// kubeconfig yet — callers should treat that as "nothing to show" rather
// than an error. A non-nil error means the lab is completed but its cluster
// could not be reached, which callers can surface inline without failing
// the rest of the page.
func (h *Handler) buildWorkspacesViewModel(ctx context.Context, job *Job) (*WorkspacesViewModel, error) {
	job.mu.RLock()
	status := job.Status
	labID := job.ID
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	stackName := ""
	var templates []WorkspaceTemplate
	var bakedImages map[string]BakedImage
	labDisabled := false
	var disabledTemplates map[string]bool
	if job.Config != nil {
		stackName = job.Config.StackName
		templates = job.Config.GetWorkspaceTemplates()
		bakedImages = job.Config.BakedImages
		labDisabled = job.Config.IsClosed()
		disabledTemplates = job.Config.DisabledTemplates
	}
	events := append([]WorkspaceEvent(nil), job.WorkspaceEvents...)
	job.mu.RUnlock()

	if status != JobStatusCompleted || kubeconfig == "" {
		return nil, nil
	}

	backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
	if err != nil {
		return nil, fmt.Errorf("failed to reach lab cluster: %w", err)
	}

	workspaces, err := backend.ListWorkspaces(ctx, labID)
	if err != nil {
		return nil, fmt.Errorf("failed to list workspaces: %w", err)
	}

	workspacesDisplay := make([]WorkspaceDisplay, 0, len(workspaces))
	seenStatuses := make(map[string]bool)
	statuses := []string{}
	for _, ws := range workspaces {
		if ws.Phase != "" && !seenStatuses[ws.Phase] {
			seenStatuses[ws.Phase] = true
			statuses = append(statuses, ws.Phase)
		}
		createdAt := ""
		if !ws.CreatedAt.IsZero() {
			createdAt = ws.CreatedAt.Format("2006-01-02 15:04:05")
		}
		updatedAt := ""
		if !ws.UpdatedAt.IsZero() {
			updatedAt = ws.UpdatedAt.Format("2006-01-02 15:04:05")
		}
		workspacesDisplay = append(workspacesDisplay, WorkspaceDisplay{
			ID:        ws.ID,
			Name:      ws.Name,
			Owner:     ownerDisplayName(ws),
			Status:    ws.Phase,
			Template:  ws.Template,
			CreatedAt: createdAt,
			UpdatedAt: updatedAt,
			CanOpen:   ws.Ready && ws.OpenURL != "",
		})
	}

	sort.Strings(statuses)

	templateStatuses, unattributed := buildTemplateStatus(templates, workspaces, bakedImages)
	closedCount := 0
	draftCount := 0
	for i := range templateStatuses {
		if disabledTemplates[templateStatuses[i].Name] {
			templateStatuses[i].Disabled = true
			closedCount++
		}
		if templateStatuses[i].Draft {
			draftCount++
		}
	}

	// Newest first, independent of whether the workspace it names is still running.
	history := make([]WorkspaceHistoryDisplay, 0, len(events))
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		history = append(history, WorkspaceHistoryDisplay{
			Action:   e.Action,
			Name:     e.WorkspaceName,
			Owner:    e.Owner,
			Template: e.Template,
			At:       e.At.Format("2006-01-02 15:04:05"),
		})
	}

	return &WorkspacesViewModel{
		LabID:        labID,
		StackName:    stackName,
		Workspaces:   workspacesDisplay,
		Count:        len(workspacesDisplay),
		Statuses:     statuses,
		Templates:    templateStatuses,
		Unattributed: unattributed,
		History:      history,
		LabDisabled:  labDisabled,
		ClosedCount:  closedCount,
		DraftCount:   draftCount,

		PromoteTargets: h.promoteTargets(labID),
	}, nil
}

// ServeLabDetail serves the single consolidated per-lab admin page: overview,
// deployment progress, workspaces & templates, feedback, lifecycle & cleanup,
// activity, and the danger zone (retry/recreate/destroy/remove). It replaces
// the dozen inline actions the labs list used to show per row.
func (h *Handler) ServeLabDetail(w http.ResponseWriter, r *http.Request) {
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) != 2 || pathParts[0] != "labs" {
		http.NotFound(w, r)
		return
	}
	labID := pathParts[1]

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		http.Error(w, "Lab not found", http.StatusNotFound)
		return
	}

	lab := buildLabSummary(job)

	// What happened in the lab's own student portal (workspaces created there,
	// feedback, activity) is collected before any of it is read below.
	h.drainPortalOutboxForPage(r, labID)
	portal := h.portalDisplayFor(r.Context(), job)

	job.mu.RLock()
	cleanupEvents := append([]CleanupEvent(nil), job.CleanupEvents...)
	createdAtRaw := job.CreatedAt
	updatedAtRaw := job.UpdatedAt
	job.mu.RUnlock()

	type CleanupEventDisplay struct {
		At    string
		Count int
	}
	cleanupDisplay := make([]CleanupEventDisplay, 0, len(cleanupEvents))
	for _, e := range cleanupEvents {
		cleanupDisplay = append(cleanupDisplay, CleanupEventDisplay{
			At:    e.At.Format("2006-01-02 15:04:05"),
			Count: e.Count,
		})
	}
	// The lifecycle strip is a compact visual summary, not a full history —
	// cap it to the most recent few sweeps so a long-lived lab doesn't turn
	// the timeline into an unreadable wall of dots.
	stripCleanupEvents := cleanupDisplay
	const maxStripCleanupEvents = 3
	if len(stripCleanupEvents) > maxStripCleanupEvents {
		stripCleanupEvents = stripCleanupEvents[len(stripCleanupEvents)-maxStripCleanupEvents:]
	}

	workspacesVM, err := h.buildWorkspacesViewModel(r.Context(), job)
	if err != nil {
		log.Printf("ServeLabDetail: failed to build workspaces view for lab %s: %v", labID, err)
	}

	var feedback FeedbackSummary
	if h.feedbackStore != nil {
		entries, err := h.feedbackStore.GetByLab(labID)
		if err != nil {
			log.Printf("ServeLabDetail: failed to load feedback for lab %s: %v", labID, err)
		} else {
			feedback = buildFeedbackSummary(entries)
			// The detail page shows a compact, most-recent-first preview — Count
			// and AvgRating above still reflect every entry; the full list lives
			// on the dedicated feedback page linked from this section.
			const maxDetailFeedbackEntries = 5
			if len(feedback.Entries) > maxDetailFeedbackEntries {
				feedback.Entries = feedback.Entries[len(feedback.Entries)-maxDetailFeedbackEntries:]
			}
			for i, j := 0, len(feedback.Entries)-1; i < j; i, j = i+1, j-1 {
				feedback.Entries[i], feedback.Entries[j] = feedback.Entries[j], feedback.Entries[i]
			}
		}
	}

	var activity []AuditDisplay
	if h.auditStore != nil {
		entries, err := h.auditStore.RecentForLab(labID, 50)
		if err != nil {
			log.Printf("ServeLabDetail: failed to load activity for lab %s: %v", labID, err)
		} else {
			for _, e := range entries {
				activity = append(activity, AuditDisplay{
					At:     e.At.Format("2006-01-02 15:04:05"),
					Actor:  e.Actor,
					Role:   e.Role,
					Action: e.Action,
					LabID:  e.LabID,
					Detail: e.Detail,
				})
			}
		}
	}

	data := map[string]interface{}{
		"Lab":              lab,
		"Portal":           portal,
		"Workspaces":       workspacesVM,
		"WorkspacesFailed": err != nil,
		"Feedback":         feedback,
		"Activity":         activity,
		// Who the Notify tab can address a single message to: the students with a
		// workspace here now, not everyone the lab's history remembers.
		"Students":           notifyRecipients(job, workspacesVM),
		"CleanupEvents":      cleanupDisplay,
		"StripCleanupEvents": stripCleanupEvents,
		"CreatedAtRaw":       createdAtRaw.Format("2006-01-02 15:04"),
		"UpdatedAtRaw":       updatedAtRaw.Format("2006-01-02 15:04"),
		// The Add Template drawer renders the same editor as the wizard, presets
		// included.
		"WorkspacePresets": workspacePresets(),
		"ShowProgress":     job.Status == JobStatusPending || job.Status == JobStatusRunning || job.Status == JobStatusFailed || job.Status == JobStatusDryRunCompleted,
	}

	h.serveTemplate(w, "lab-detail.html", data)
}

// ListLabWorkspaces returns JSON list of workspaces for a lab
func (h *Handler) ListLabWorkspaces(w http.ResponseWriter, r *http.Request) {
	// Extract lab ID from path like /api/labs/{id}/workspaces
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 4 || pathParts[0] != "api" || pathParts[1] != "labs" || pathParts[3] != "workspaces" {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}

	labID := pathParts[2]

	// Get the lab (job)
	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		http.Error(w, "Lab not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	status := job.Status
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	job.mu.RUnlock()

	if status != JobStatusCompleted {
		http.Error(w, "Lab is not ready yet", http.StatusBadRequest)
		return
	}

	if kubeconfig == "" {
		http.Error(w, "Lab cluster configuration not available", http.StatusInternalServerError)
		return
	}

	backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
	if err != nil {
		log.Printf("ListLabWorkspaces: failed to build backend for lab %s: %v", labID, err)
		http.Error(w, "Failed to reach lab cluster", http.StatusInternalServerError)
		return
	}

	workspaces, err := backend.ListWorkspaces(r.Context(), labID)
	if err != nil {
		log.Printf("Failed to list workspaces: %v", err)
		http.Error(w, "Failed to list workspaces", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(workspaces)
}

// writeJSONError writes a JSON error response for DeleteWorkspace
func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success": false,
		"message": message,
	})
}

// deleteWorkspacesConcurrently deletes the given workspaces from a lab's cluster
// and records a WorkspaceEventDeleted for each one that goes. It returns the
// display names of the deleted workspaces and one message per failure (the
// failure messages carry backend detail — log them, don't send them to clients).
//
// A workspace with only its ID set is looked up first, best-effort, so the
// history can still show who owned it once it is gone; a lookup failure leaves
// the owner/template blank rather than blocking the delete.
//
// Deletes are bounded and parallel: sequential deletes made a bulk request as
// slow as N sequential Kubernetes API round trips. It reuses workspaceCreateSem,
// the same budget that already protects the cluster's API server from a burst
// of concurrent create requests.
func (h *Handler) deleteWorkspacesConcurrently(ctx context.Context, backend workspace.Backend, labID string, workspaces []workspace.Workspace) (deletedNames, delErrors []string) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ws := range workspaces {
		wg.Add(1)
		h.workspaceCreateSem <- struct{}{}
		go func(wsInfo workspace.Workspace) {
			defer wg.Done()
			defer func() { <-h.workspaceCreateSem }()

			wsID := wsInfo.ID
			if wsInfo.Name == "" {
				if got, err := backend.GetWorkspace(ctx, wsID); err == nil {
					wsInfo = got
				}
			}
			if err := backend.DeleteWorkspace(ctx, labID, wsID); err != nil {
				mu.Lock()
				delErrors = append(delErrors, fmt.Sprintf("Failed to delete workspace %s: %v", wsID, err))
				mu.Unlock()
				return
			}
			wsName := wsInfo.Name
			if wsName == "" {
				wsName = wsID
			}
			mu.Lock()
			deletedNames = append(deletedNames, wsName)
			mu.Unlock()
			if rerr := h.jobManager.RecordWorkspaceEvent(labID, WorkspaceEventDeleted, wsID, wsName, ownerDisplayName(wsInfo), wsInfo.Template); rerr != nil {
				log.Printf("Failed to record workspace deletion event for %s: %v", wsID, rerr)
			}
		}(ws)
	}
	wg.Wait()
	return deletedNames, delErrors
}

// DeleteWorkspace handles workspace deletion requests
func (h *Handler) DeleteWorkspace(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	// Parse form data
	if err := r.ParseForm(); err != nil {
		log.Printf("Failed to parse form: %v", err)
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Failed to parse form: %v", err))
		return
	}

	// Check if this is a bulk delete request
	workspaceIDsStr := r.FormValue("workspace_ids")
	if workspaceIDsStr != "" {
		// Bulk delete
		var workspaceIDs []string
		if err := json.Unmarshal([]byte(workspaceIDsStr), &workspaceIDs); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid workspace_ids format")
			return
		}

		labID := r.FormValue("lab_id")
		if labID == "" {
			writeJSONError(w, http.StatusBadRequest, "lab_id is required")
			return
		}

		// Get the lab (job)
		job, exists := h.jobManager.GetJob(labID)
		if !exists {
			writeJSONError(w, http.StatusNotFound, "Lab not found")
			return
		}

		job.mu.RLock()
		kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
		namespace := job.workspaceNamespace()
		job.mu.RUnlock()

		backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
		if err != nil {
			log.Printf("DeleteWorkspace: failed to build backend for lab %s: %v", labID, err)
			writeJSONError(w, http.StatusInternalServerError, "Failed to reach lab cluster")
			return
		}

		toDelete := make([]workspace.Workspace, len(workspaceIDs))
		for i, wsID := range workspaceIDs {
			toDelete[i] = workspace.Workspace{ID: wsID}
		}
		deletedNames, delErrors := h.deleteWorkspacesConcurrently(r.Context(), backend, labID, toDelete)
		// Off the response's critical path — see the comment on the SaveJob call
		// in UploadTemplateToLab for why this is safe to run async.
		go func() {
			if serr := h.jobManager.SaveJob(labID); serr != nil {
				log.Printf("Failed to persist workspace deletion events for lab %s: %v", labID, serr)
			}
		}()
		if len(deletedNames) > 0 {
			h.recordAudit(adminActor(r), "admin", "workspace.delete", labID, fmt.Sprintf("bulk delete: %s", strings.Join(deletedNames, ", ")))
		}

		if len(delErrors) > 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusPartialContent)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"success": false,
				"errors":  delErrors,
			})
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"success": true,
			"message": fmt.Sprintf("Successfully deleted %d workspace(s)", len(workspaceIDs)),
		})
		return
	}

	// Single workspace delete
	workspaceIDStr := r.FormValue("workspace_id")
	if workspaceIDStr == "" {
		// Try to extract from URL path: /api/labs/{lab_id}/workspaces/{workspace_id}/delete
		pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(pathParts) >= 6 && pathParts[5] == "delete" {
			workspaceIDStr = pathParts[4]
		} else {
			writeJSONError(w, http.StatusBadRequest, "workspace_id is required")
			return
		}
	}

	labID := r.FormValue("lab_id")
	if labID == "" {
		// Try to extract from URL path
		pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(pathParts) >= 3 {
			labID = pathParts[2]
		} else {
			writeJSONError(w, http.StatusBadRequest, "lab_id is required")
			return
		}
	}

	// Get the lab (job)
	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		writeJSONError(w, http.StatusNotFound, "Lab not found")
		return
	}

	job.mu.RLock()
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	job.mu.RUnlock()

	backend, err := h.workspaceBackendFor(labID, kubeconfig, namespace)
	if err != nil {
		log.Printf("DeleteWorkspace: failed to build backend for lab %s: %v", labID, err)
		writeJSONError(w, http.StatusInternalServerError, "Failed to reach lab cluster")
		return
	}

	// Best-effort: captured before deletion so the history can still show who
	// owned the workspace once it is gone.
	wsInfo, _ := backend.GetWorkspace(r.Context(), workspaceIDStr)

	if err := backend.DeleteWorkspace(r.Context(), labID, workspaceIDStr); err != nil {
		log.Printf("Failed to delete workspace: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "Failed to delete workspace")
		return
	}

	wsName := wsInfo.Name
	if wsName == "" {
		wsName = workspaceIDStr
	}
	if rerr := h.jobManager.RecordWorkspaceEvent(labID, WorkspaceEventDeleted, workspaceIDStr, wsName, ownerDisplayName(wsInfo), wsInfo.Template); rerr != nil {
		log.Printf("Failed to record workspace deletion event for %s: %v", workspaceIDStr, rerr)
	} else {
		// Off the response's critical path — see the comment on the SaveJob call
		// in UploadTemplateToLab for why this is safe to run async.
		go func() {
			if serr := h.jobManager.SaveJob(labID); serr != nil {
				log.Printf("Failed to persist workspace deletion event for %s: %v", workspaceIDStr, serr)
			}
		}()
	}
	h.recordAudit(adminActor(r), "admin", "workspace.delete", labID, wsName)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"message": "Workspace deleted successfully",
	})
}

// DestroyStack handles stack destruction requests
func (h *Handler) DestroyStack(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse form data
	if err := r.ParseForm(); err != nil {
		log.Printf("Failed to parse form: %v", err)
		http.Error(w, "Failed to parse form data", http.StatusBadRequest)
		return
	}

	jobID := r.FormValue("job_id")
	if jobID == "" {
		http.Error(w, "job_id is required", http.StatusBadRequest)
		return
	}

	// Get the job
	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	// Check if job has a stack name
	job.mu.RLock()
	stackName := ""
	if job.Config != nil {
		stackName = job.Config.StackName
	}
	job.mu.RUnlock()

	if stackName == "" {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>No Stack Associated</h3>
				<p>This job does not have an associated stack to destroy.</p>
			</div>`)
		return
	}

	// Provider credentials are not persisted with the job — repopulate them from
	// the in-memory credential store so the destroy has cloud API access. A no-op
	// for BYO-Kubernetes labs.
	job.mu.RLock()
	config := job.Config
	job.mu.RUnlock()
	if err := h.rehydrateProviderCredentials(config); err != nil {
		log.Printf("Failed to load provider credentials to destroy job %s: %v", jobID, err)
		h.renderHTMLError(w, "Credentials Not Configured", "Please configure your cloud provider credentials before destroying this lab.", `<a href="/credentials" class="btn btn-primary">Configure Credentials</a>`)
		return
	}

	h.recordAudit(adminActor(r), "admin", "lab.destroy", jobID, stackName)

	// Start destruction in a goroutine
	go func() {
		h.pulumiExecSem <- struct{}{}
		defer func() { <-h.pulumiExecSem }()
		log.Printf("Starting stack destruction for job: %s, stack: %s", jobID, stackName)
		// Best-effort: on a BYO cluster, which outlives the lab, nothing else would
		// remove the lab's image pre-pull.
		h.removePrepull(jobID)
		// Same for the lab's student portal, after collecting what it still holds.
		h.removePortal(jobID)
		// And for its templates' SliDesk decks, which would otherwise keep serving
		// on a BYO cluster long after the lab they belong to is gone.
		h.removeSlides(jobID)
		if err := h.pulumiExec.Destroy(jobID); err != nil {
			log.Printf("Stack destruction failed for job %s: %v", jobID, err)
			h.jobManager.SetError(jobID, fmt.Errorf("destroy failed: %w", err))
			// Persist failed job to disk
			if saveErr := h.jobManager.SaveJob(jobID); saveErr != nil {
				log.Printf("Warning: failed to persist failed job %s: %v", jobID, saveErr)
				// Don't fail the job if persistence fails
			}
			return
		}
		log.Printf("Stack destruction completed for job: %s", jobID)

		// Mark job as destroyed instead of removing it
		if err := h.jobManager.UpdateJobStatus(jobID, JobStatusDestroyed); err != nil {
			log.Printf("Warning: failed to mark job %s as destroyed: %v", jobID, err)
		} else {
			// Persist the destroyed job
			if err := h.jobManager.SaveJob(jobID); err != nil {
				log.Printf("Warning: failed to persist destroyed job %s: %v", jobID, err)
			}
		}
	}()

	// Redirect to admin page to view destroy progress (like CreateLab)
	http.Redirect(w, r, fmt.Sprintf("/admin?job=%s", jobID), http.StatusSeeOther)
}

// UpdateLabLifecycle handles editing a completed lab's workspace lifetime and
// scheduled lab deletion date from the labs-list "Edit Lifecycle" modal. Field
// names mirror the creation wizard's Lifecycle step (workspace_lifetime_hours /
// workspace_lifetime_unit / lab_deletion_date / lab_deletion_time) so the same
// deletion-date parsing/validation as the recreate prompt applies here too.
func (h *Handler) UpdateLabLifecycle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}

	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	// Expect: api/labs/{id}/lifecycle or api/jobs/{id}/lifecycle
	if len(pathParts) < 4 || (pathParts[1] != "labs" && pathParts[1] != "jobs") {
		writeJSONError(w, http.StatusBadRequest, "Invalid path")
		return
	}
	jobID := pathParts[2]

	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		writeJSONError(w, http.StatusNotFound, "Lab not found")
		return
	}

	job.mu.RLock()
	status := job.Status
	job.mu.RUnlock()

	if status != JobStatusCompleted {
		writeJSONError(w, http.StatusBadRequest, "Lab is not ready yet")
		return
	}

	if err := r.ParseForm(); err != nil {
		log.Printf("Failed to parse form for lab %s: %v", jobID, err)
		writeJSONError(w, http.StatusBadRequest, "Failed to parse form data")
		return
	}

	lifetimeStr := strings.TrimSpace(r.FormValue("workspace_lifetime_hours"))
	lifetime := 0
	if lifetimeStr != "" {
		var err error
		lifetime, err = strconv.Atoi(lifetimeStr)
		if err != nil || lifetime < 0 {
			writeJSONError(w, http.StatusBadRequest, "Workspace lifetime must be a non-negative number")
			return
		}
	}
	if r.FormValue("workspace_lifetime_unit") == "days" {
		lifetime *= 24
	}

	deletionDate, err := parseRecreateDeletionDate(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	closeDate, err := parseLabCloseDate(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	idleTimeout, err := parseIdleTimeout(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	h.updateJobConfig(jobID, func(config *LabConfig) {
		config.WorkspaceLifetimeHours = lifetime
		config.LabDeletionDate = deletionDate
		config.LabCloseDate = closeDate
		config.WorkspaceIdleTimeoutMinutes = idleTimeout
	})
	// Off the response's critical path — see the comment on the SaveJob call in
	// UploadTemplateToLab for why this is safe to run async.
	go func() {
		if err := h.jobManager.SaveJob(jobID); err != nil {
			log.Printf("Failed to persist lifecycle update for lab %s: %v", jobID, err)
		}
	}()
	closeDetail := "none"
	if closeDate != nil {
		closeDetail = closeDate.Format("2006-01-02 15:04")
	}
	h.recordAudit(adminActor(r), "admin", "lab.lifecycle_update", jobID, fmt.Sprintf("workspace_lifetime_hours=%d workspace_idle_timeout_minutes=%d lab_close_date=%s", lifetime, idleTimeout, closeDetail))

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"success": true})
}

// parseRecreateDeletionDate reads the deletion schedule the admin entered in the
// recreate prompt. A blank date means "no automatic deletion" and returns
// (nil, nil). A date is rejected unless it is in the future: the destroyed lab's
// original date is already in the past, and reusing any past date would make the
// recreated lab vanish on the very next cleanup tick — the bug this prompt exists
// to prevent. Field names mirror the creation wizard (lab_deletion_date /
// lab_deletion_time).
func parseRecreateDeletionDate(r *http.Request) (*time.Time, error) {
	dateStr := strings.TrimSpace(r.FormValue("lab_deletion_date"))
	if dateStr == "" {
		return nil, nil
	}
	d, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return nil, fmt.Errorf("the deletion date is not a valid date")
	}
	hour, minute := 23, 59
	if timeStr := strings.TrimSpace(r.FormValue("lab_deletion_time")); timeStr != "" {
		t, err := time.Parse("15:04", timeStr)
		if err != nil {
			return nil, fmt.Errorf("the deletion time is not a valid time")
		}
		hour, minute = t.Hour(), t.Minute()
	}
	deletion := time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, time.Local)
	if !deletion.After(time.Now()) {
		return nil, fmt.Errorf("the deletion date must be in the future")
	}
	return &deletion, nil
}

// parseLabCloseDate reads the date and time a lab is to close itself to new
// students (fields lab_close_date / lab_close_time, mirroring the deletion pair).
// A blank date means "no scheduled close" and returns (nil, nil); the time
// defaults to the end of the day, as the deletion time does.
//
// A date in the past is rejected rather than accepted as "close it now": the
// "Close lab to new students" button already does that immediately, and a past
// date here would be indistinguishable from a typo (2025 for 2026) that closes
// a workshop's lab on the very next cleanup tick.
func parseLabCloseDate(r *http.Request) (*time.Time, error) {
	dateStr := strings.TrimSpace(r.FormValue("lab_close_date"))
	if dateStr == "" {
		return nil, nil
	}
	d, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return nil, fmt.Errorf("the close date is not a valid date")
	}
	hour, minute := 23, 59
	if timeStr := strings.TrimSpace(r.FormValue("lab_close_time")); timeStr != "" {
		t, err := time.Parse("15:04", timeStr)
		if err != nil {
			return nil, fmt.Errorf("the close time is not a valid time")
		}
		hour, minute = t.Hour(), t.Minute()
	}
	closeAt := time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, time.Local)
	if !closeAt.After(time.Now()) {
		return nil, fmt.Errorf("the close date must be in the future")
	}
	return &closeAt, nil
}

// RecreateLab handles recreating a lab from a destroyed job
func (h *Handler) RecreateLab(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse form data
	if err := r.ParseForm(); err != nil {
		log.Printf("Failed to parse form: %v", err)
		http.Error(w, "Failed to parse form data", http.StatusBadRequest)
		return
	}

	jobID := r.FormValue("job_id")
	if jobID == "" {
		http.Error(w, "job_id is required", http.StatusBadRequest)
		return
	}

	// Get the destroyed job
	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	// Check if job is destroyed
	job.mu.RLock()
	status := job.Status
	config := job.Config
	job.mu.RUnlock()

	if status != JobStatusDestroyed {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Invalid Job Status</h3>
				<p>This job is not destroyed. Current status: %s</p>
				<p>Only destroyed jobs can be recreated.</p>
			</div>`, status)
		return
	}

	if config == nil {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>No Configuration Available</h3>
				<p>This job does not have configuration data available for recreation.</p>
			</div>`)
		return
	}

	// A lab with a scheduled deletion date was destroyed with that date now in the
	// past. Reusing it would delete the recreated lab on the very next cleanup tick,
	// so the admin re-enters a fresh date in the recreate prompt. A blank date
	// disables automatic deletion; a past date is rejected.
	if config.LabDeletionDate != nil {
		newDeletion, err := parseRecreateDeletionDate(r)
		if err != nil {
			log.Printf("Invalid recreate deletion date for job %s: %v", jobID, err)
			h.renderHTMLError(w, "Invalid Deletion Date", err.Error())
			return
		}
		config.LabDeletionDate = newDeletion
	}

	// A scheduled close is the same trap one step smaller: the destroyed lab's
	// close date is in the past now, so keeping it would close the recreated lab
	// to new students on the next cleanup tick. There is no prompt for it — a lab
	// is recreated to be used — so a spent schedule is simply dropped, and the
	// admin can set a new one from the lab's Lifecycle & Cleanup section.
	if config.LabCloseDate != nil && !config.LabCloseDate.After(time.Now()) {
		config.LabCloseDate = nil
	}

	// Provider credentials are not persisted with the job — repopulate them from
	// the in-memory credential store before provisioning (covers OVH and Azure).
	// A no-op for BYO-Kubernetes labs.
	if err := h.rehydrateProviderCredentials(config); err != nil {
		log.Printf("Failed to load provider credentials for job %s: %v", jobID, err)
		h.renderHTMLError(w, "Credentials Not Configured", "Please configure your cloud provider credentials before continuing.", `<a href="/credentials" class="btn btn-primary">Configure Credentials</a>`)
		return
	}

	// Tokens the admin re-entered in the recreate prompt. The old cluster's
	// Secrets went with it, so recreation is the one moment they must be supplied
	// again. Parsed before the job exists so a mistake does not leave a half-made
	// lab behind.
	recreateSecrets, err := parseWizardSecrets(r)
	if err != nil {
		log.Printf("Invalid recreate credentials: %v", err)
		h.renderHTMLError(w, "Invalid Credentials", err.Error())
		return
	}

	// Create new job with the same configuration
	newJobID := h.jobManager.CreateJob(config)
	h.pendingSecrets.Put(newJobID, recreateSecrets)
	log.Printf("Recreating lab from destroyed job %s as new job: %s", jobID, newJobID)

	// Prepare the new job directory. Workspace templates are pure configuration,
	// so there are no template files to copy over.
	newJobDir := filepath.Join(h.pulumiExec.GetWorkDir(), newJobID)
	if err := os.MkdirAll(newJobDir, 0755); err != nil {
		log.Printf("Failed to create new job directory for %s: %v", newJobID, err)
		http.Error(w, "Failed to prepare job directory", http.StatusInternalServerError)
		return
	}

	h.recordAudit(adminActor(r), "admin", "lab.recreate", newJobID, fmt.Sprintf("recreated from %s", jobID))

	// Start Pulumi execution in a goroutine
	go func() {
		h.pulumiExecSem <- struct{}{}
		defer func() { <-h.pulumiExecSem }()
		log.Printf("Starting Pulumi execution for recreated job: %s", newJobID)
		if err := h.pulumiExec.Execute(newJobID); err != nil {
			log.Printf("Pulumi execution failed for recreated job %s: %v", newJobID, err)
			return
		}
		log.Printf("Pulumi execution completed for recreated job: %s", newJobID)
	}()

	// Redirect to admin page to view recreation progress (like CreateLab)
	http.Redirect(w, r, fmt.Sprintf("/admin?job=%s", newJobID), http.StatusSeeOther)
}

// RetryJob handles retrying a failed job
func (h *Handler) RetryJob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Extract job ID from path like /api/jobs/{id}/retry or /api/labs/{id}/retry
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 4 || pathParts[0] != "api" || (pathParts[1] != "jobs" && pathParts[1] != "labs") || pathParts[3] != "retry" {
		log.Printf("Invalid path for job retry: %s", r.URL.Path)
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	jobID := pathParts[2]
	log.Printf("RetryJob called for job: %s", jobID)

	// Get the job
	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		log.Printf("Job not found: %s", jobID)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	// Check if job is failed
	job.mu.RLock()
	status := job.Status
	config := job.Config
	job.mu.RUnlock()

	if status != JobStatusFailed {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Invalid Job Status</h3>
				<p>This job is not in failed status. Current status: %s</p>
				<p>Only failed jobs can be retried.</p>
			</div>`, status)
		return
	}

	if config == nil {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>No Configuration Available</h3>
				<p>This job does not have configuration data available for retry.</p>
			</div>`)
		return
	}

	// Provider credentials are not persisted with the job — repopulate them from
	// the in-memory credential store before provisioning (covers OVH and Azure).
	// A no-op for BYO-Kubernetes labs.
	if err := h.rehydrateProviderCredentials(config); err != nil {
		log.Printf("Failed to load provider credentials for job %s: %v", jobID, err)
		h.renderHTMLError(w, "Credentials Not Configured", "Please configure your cloud provider credentials before continuing.", `<a href="/credentials" class="btn btn-primary">Configure Credentials</a>`)
		return
	}

	// Reset job for retry
	if err := h.jobManager.ResetJobForRetry(jobID); err != nil {
		log.Printf("Failed to reset job for retry: %v", err)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Failed to Reset Job</h3>
				<p>%s</p>
			</div>`, template.HTMLEscapeString(err.Error()))
		return
	}

	// Update job config with current credentials
	job.mu.Lock()
	job.Config = config
	job.mu.Unlock()

	// Add retry message to output
	h.jobManager.AppendOutput(jobID, fmt.Sprintf("Retrying job at %s", time.Now().Format(time.RFC3339)))
	h.recordAudit(adminActor(r), "admin", "lab.retry", jobID, "")

	// Start Pulumi execution in a goroutine using retry-optimized path
	go func() {
		h.pulumiExecSem <- struct{}{}
		defer func() { <-h.pulumiExecSem }()
		log.Printf("Starting Pulumi execution for retried job: %s", jobID)
		if err := h.pulumiExec.ExecuteRetry(jobID); err != nil {
			log.Printf("Pulumi execution failed for retried job %s: %v", jobID, err)
			return
		}
		log.Printf("Pulumi execution completed for retried job: %s", jobID)
	}()

	// Return job status div for HTMX to display with proper polling
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `
		<div class="job-created">
			<h3>Job Retried: %s</h3>
			<div id="job-status" hx-get="/api/jobs/%s/status" hx-trigger="load" hx-swap="innerHTML">
				<p>Loading status...</p>
			</div>
		</div>`, jobID, jobID)
}

// RetryJobWithConfig handles retrying a failed job with an edited configuration,
// submitted through the lab creation wizard pre-filled from the job's current
// config. It mirrors RetryJob plus the relevant parts of processLabRequest/
// CreateLab rather than refactoring either, per this project's guardrails
// against touching existing working handlers.
func (h *Handler) RetryJobWithConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Extract job ID from path like /api/jobs/{id}/retry-with-config or /api/labs/{id}/retry-with-config
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 4 || pathParts[0] != "api" || (pathParts[1] != "jobs" && pathParts[1] != "labs") || pathParts[3] != "retry-with-config" {
		log.Printf("Invalid path for job retry with config: %s", r.URL.Path)
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	jobID := pathParts[2]
	log.Printf("RetryJobWithConfig called for job: %s", jobID)

	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		log.Printf("Job not found: %s", jobID)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	status := job.Status
	originalConfig := job.Config
	job.mu.RUnlock()

	if status != JobStatusFailed {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Invalid Job Status</h3>
				<p>This job is not in failed status. Current status: %s</p>
				<p>Only failed jobs can be retried.</p>
			</div>`, status)
		return
	}

	if originalConfig == nil {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>No Configuration Available</h3>
				<p>This job does not have configuration data available for retry.</p>
			</div>`)
		return
	}

	// Parse form data - handle both multipart and urlencoded (50MB for template files)
	if err := h.parseForm(w, r, maxUploadSizeLarge); err != nil {
		log.Printf("Failed to parse form: %v", err)
		h.renderHTMLError(w, "Form Parse Error", "Failed to parse form data, please try again.")
		return
	}

	// Resolve the workspace templates up front: a mistake in the YAML editor must
	// fail here, before the job is mutated.
	templates, err := workspaceTemplatesFromRequest(r)
	if err != nil {
		log.Printf("Invalid workspace templates YAML: %v", err)
		h.renderHTMLError(w, "Invalid Workspace Templates YAML", err.Error())
		return
	}

	wizardSecrets, err := parseWizardSecrets(r)
	if err != nil {
		log.Printf("Invalid wizard credentials: %v", err)
		h.renderHTMLError(w, "Invalid Credentials", err.Error())
		return
	}
	if getFormValue(r, "templates_mode") != "yaml" {
		autolinkGitCredential(templates, wizardSecrets)
	}

	// Provider credentials are never prefilled into the edit form (they're
	// stripped from the sanitized job JSON the wizard is seeded from), so build
	// the config with no credentials here and rehydrate them from the in-memory
	// store below, exactly as RetryJob already does.
	editedConfig := h.createLabConfigFromForm(r, nil)
	// Where each template's deck is already served survives the edit: the form
	// cannot carry it back, so taking the form's word for it would blank the link
	// students follow until the next reconcile re-recorded the same address.
	carryForwardSlidesURLs(templates, originalConfig.WorkspaceTemplates)
	editedConfig.WorkspaceTemplates = templates

	// Retry must stay on the same Pulumi stack the job already (possibly
	// partially) provisioned — getOrCreateStackInline selects the stack by this
	// value, so it cannot be changed here regardless of what the form submitted.
	editedConfig.StackName = originalConfig.StackName

	// The sanitized config the wizard was seeded from never carries the BYOK
	// kubeconfig or DNS credentials (they're blanked/stripped from the API
	// response). Leaving those fields blank in the edit form must not wipe them
	// out — fall back to the job's current values when nothing new was supplied.
	if editedConfig.UseExistingCluster {
		submittedKubeconfig, clusterProfile, err := h.kubeconfigFromFormOrProfile(r)
		if err != nil {
			log.Printf("Failed to read kubeconfig: %v", err)
			h.renderHTMLError(w, "Kubeconfig Error", clusterProfileErrorMessage(err))
			return
		}
		if submittedKubeconfig != "" {
			editedConfig.ExternalKubeconfig = submittedKubeconfig
			editedConfig.ClusterProfile = clusterProfile
		} else {
			editedConfig.ExternalKubeconfig = originalConfig.ExternalKubeconfig
			editedConfig.ClusterProfile = originalConfig.ClusterProfile
		}
		if editedConfig.ExternalKubeconfig == "" {
			h.renderHTMLError(w, "Kubeconfig Required", "Please provide a kubeconfig file, paste its content, or pick a saved cluster")
			return
		}
	}
	// A saved DNS profile picked in the edit form wins over both.
	if err := h.applyDNSProfile(r, editedConfig); err != nil {
		log.Printf("Failed to apply DNS profile: %v", err)
		h.renderHTMLError(w, "DNS Profile Error", dnsProfileErrorMessage(err), `<a href="/admin/dns" class="btn btn-primary">Open DNS profiles</a>`)
		return
	}
	if editedConfig.DNSProvider != "" && editedConfig.DNSProvider == originalConfig.DNSProvider &&
		len(originalConfig.DNSCredentials) > 0 && allValuesEmpty(editedConfig.DNSCredentials) {
		editedConfig.DNSCredentials = originalConfig.DNSCredentials
		editedConfig.DNSProfile = originalConfig.DNSProfile
	}

	// A lab that joined a shared cluster with its own ClusterIssuer and DNS
	// credential secret keeps them. These two are decided by EasyLab at deploy
	// time, not by the admin, so the edit form has no field to round-trip them —
	// and losing them is not a cosmetic reset. The lab would fall back to the
	// cluster-wide secret name and apply its own credentials over the one a
	// sibling lab owns, reinstall the fixed-name solver webhook over the existing
	// one, and on destroy leave its own credentials behind on the cluster.
	editedConfig.DNSOwnIssuer = originalConfig.DNSOwnIssuer
	editedConfig.DNSCredentialSecretName = originalConfig.DNSCredentialSecretName
	// Same for the issuer scope: it is fixed at creation. Re-deriving it from the
	// edit form would switch a ClusterIssuer lab over to a namespaced Issuer and
	// delete the ClusterIssuer other labs on the cluster may still request
	// certificates from — or the reverse, stranding the lab's own Issuer.
	editedConfig.DNSIssuerScope = originalConfig.DNSIssuerScope

	// A DNS-provider selection with no (or a mismatched) zone can only fail deep
	// inside pulumi up, after minutes of provisioning. Reject it here.
	if err := validateDNSConfig(editedConfig); err != nil {
		log.Printf("Invalid DNS configuration: %v", err)
		h.renderHTMLError(w, "DNS Configuration Error", err.Error())
		return
	}

	// Provider credentials are not persisted with the job — repopulate them from
	// the in-memory credential store before provisioning (covers OVH and Azure).
	// A no-op for BYO-Kubernetes labs.
	if err := h.rehydrateProviderCredentials(editedConfig); err != nil {
		log.Printf("Failed to load provider credentials for job %s: %v", jobID, err)
		h.renderHTMLError(w, "Credentials Not Configured", "Please configure your cloud provider credentials before continuing.", `<a href="/credentials" class="btn btn-primary">Configure Credentials</a>`)
		return
	}

	// Reset job for retry
	if err := h.jobManager.ResetJobForRetry(jobID); err != nil {
		log.Printf("Failed to reset job for retry: %v", err)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `
			<div class="error-message">
				<h3>Failed to Reset Job</h3>
				<p>%s</p>
			</div>`, template.HTMLEscapeString(err.Error()))
		return
	}

	// Store the edited config on the job
	job.mu.Lock()
	job.Config = editedConfig
	job.mu.Unlock()

	// A dry run provisions no cluster, so its credentials would never be
	// applied; retry always runs a real deployment, so keep them.
	h.pendingSecrets.Put(jobID, wizardSecrets)

	// Add retry message to output
	h.jobManager.AppendOutput(jobID, fmt.Sprintf("Retrying job with edited configuration at %s", time.Now().Format(time.RFC3339)))
	h.recordAudit(adminActor(r), "admin", "lab.retry", jobID, "with edited configuration")

	// Start Pulumi execution in a goroutine using retry-optimized path. This
	// reads job.Config fresh at call time and re-applies it via setStackConfig
	// before stack.Up() runs, so the edited config above takes effect.
	go func() {
		h.pulumiExecSem <- struct{}{}
		defer func() { <-h.pulumiExecSem }()
		log.Printf("Starting Pulumi execution for retried job: %s", jobID)
		if err := h.pulumiExec.ExecuteRetry(jobID); err != nil {
			log.Printf("Pulumi execution failed for retried job %s: %v", jobID, err)
			return
		}
		log.Printf("Pulumi execution completed for retried job: %s", jobID)
	}()

	// Return job status div for HTMX to display with proper polling, preceded by
	// any warning about a configuration that deploys but will not work.
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, renderConfigWarnings(labConfigWarnings(editedConfig)))
	fmt.Fprintf(w, `
		<div class="job-created">
			<h3>Job Retried: %s</h3>
			<div id="job-status" hx-get="/api/jobs/%s/status" hx-trigger="load" hx-swap="innerHTML">
				<p>Loading status...</p>
			</div>
		</div>`, jobID, jobID)
}

// allValuesEmpty reports whether every value in a map of form-submitted
// credential fields is blank, used to detect an untouched (not resupplied)
// DNS credentials block during an edited retry.
func allValuesEmpty(m map[string]string) bool {
	for _, v := range m {
		if strings.TrimSpace(v) != "" {
			return false
		}
	}
	return true
}

// buildWorkspaceName creates a valid workspace name from lab name, labID, and
// template name, within a maximum of 32 characters and the pattern
// ^[a-zA-Z0-9]([a-zA-Z0-9-]{0,30}[a-zA-Z0-9])?$.
//
// The resulting format is: {labName}-{templateName}-{shortLabID}
// where shortLabID is the last 10 characters of labID for uniqueness.
// If the full name exceeds 32 chars the lab name is truncated first, then the
// template name, so the unique suffix is always preserved.
func buildWorkspaceName(labName, labID string, templateName string) string {
	const maxLen = 32

	// sanitizeForName lowercases and replaces non-alphanumeric chars with hyphens.
	sanitize := func(s string) string {
		sanitized := strings.ToLower(s)
		var sb strings.Builder
		prevHyphen := false
		for _, r := range sanitized {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				sb.WriteRune(r)
				prevHyphen = false
			} else if !prevHyphen && sb.Len() > 0 {
				sb.WriteRune('-')
				prevHyphen = true
			}
		}
		return strings.TrimRight(sb.String(), "-")
	}

	labName = sanitize(labName)
	if labName == "" {
		labName = "lab"
	}

	templatePart := sanitize(templateName)
	if templatePart == "" {
		templatePart = "default"
	}

	// Preserve the last 10 chars of labID for uniqueness (nanosecond timestamp suffix).
	shortLabID := labID
	if len(shortLabID) > 10 {
		shortLabID = shortLabID[len(shortLabID)-10:]
	}

	// Fixed overhead: two hyphens + shortLabID
	overhead := 2 + len(shortLabID)
	budget := maxLen - overhead
	if budget < 2 {
		budget = 2
	}

	// Split budget between lab name and template name
	half := budget / 2
	trimmedLabName := labName
	trimmedTemplate := templatePart

	if len(trimmedLabName) > half {
		trimmedLabName = strings.TrimRight(trimmedLabName[:half], "-")
	}
	remaining := budget - len(trimmedLabName)
	if len(trimmedTemplate) > remaining {
		trimmedTemplate = strings.TrimRight(trimmedTemplate[:remaining], "-")
	}
	if trimmedTemplate == "" {
		trimmedTemplate = "t"
	}

	name := trimmedLabName + "-" + trimmedTemplate + "-" + shortLabID
	if len(name) > maxLen {
		name = name[:maxLen]
		name = strings.TrimRight(name, "-")
	}
	return name
}

// DeleteLab removes a destroyed or failed lab from the list and its persisted file.
func (h *Handler) DeleteLab(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Extract lab ID from path: /api/labs/{id}/delete or /api/jobs/{id}/delete
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 4 || pathParts[0] != "api" || (pathParts[1] != "labs" && pathParts[1] != "jobs") || pathParts[3] != "delete" {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}
	labID := pathParts[2]

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		http.Error(w, "Lab not found", http.StatusNotFound)
		return
	}

	job.mu.RLock()
	status := job.Status
	job.mu.RUnlock()

	if status != JobStatusDestroyed && status != JobStatusFailed {
		http.Error(w, "Lab can only be removed when destroyed or failed", http.StatusBadRequest)
		return
	}

	if err := h.jobManager.RemoveJob(labID); err != nil {
		log.Printf("Failed to remove lab %s: %v", labID, err)
		http.Error(w, fmt.Sprintf("Failed to remove lab: %v", err), http.StatusInternalServerError)
		return
	}
	// Drop any credentials still waiting for a cluster that will now never exist.
	h.pendingSecrets.Discard(labID)
	h.evictWorkspaceBackend(labID)
	h.forgetSlides(labID)
	h.recordAudit(adminActor(r), "admin", "lab.delete", labID, "")

	http.Redirect(w, r, "/labs", http.StatusSeeOther)
}

// DetectTemplateVariables parses uploaded .tf/.zip files or clones a Git repo
// to extract Terraform variable blocks from template source files.
func (h *Handler) DetectTemplateVariables(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	source := r.FormValue("source")

	var variables []tfparse.TFVariable
	var err error

	switch source {
	case "upload":
		variables, err = h.detectVariablesFromUpload(r)
	case "git":
		variables, err = h.detectVariablesFromGit(r)
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid source: must be 'upload' or 'git'")
		return
	}

	if err != nil {
		log.Printf("Failed to detect template variables: %v", err)
		writeJSONError(w, http.StatusUnprocessableEntity, fmt.Sprintf("failed to detect variables: %v", err))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(variables)
}

func (h *Handler) detectVariablesFromUpload(r *http.Request) ([]tfparse.TFVariable, error) {
	if err := r.ParseMultipartForm(maxUploadSizeLarge); err != nil {
		return nil, fmt.Errorf("failed to parse form: %w", err)
	}

	file, header, err := r.FormFile("template_file")
	if err != nil {
		return nil, fmt.Errorf("no file uploaded: %w", err)
	}
	defer file.Close()

	tmpDir, err := os.MkdirTemp("", "detect-vars-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	tmpPath := filepath.Join(tmpDir, header.Filename)
	out, err := os.Create(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create temp file: %w", err)
	}
	if _, err := io.Copy(out, file); err != nil {
		out.Close()
		return nil, fmt.Errorf("failed to write temp file: %w", err)
	}
	out.Close()

	filename := strings.ToLower(header.Filename)
	if strings.HasSuffix(filename, ".zip") {
		return tfparse.ParseVariablesFromZip(tmpPath)
	}
	if strings.HasSuffix(filename, ".tf") {
		return tfparse.ParseVariablesFromFile(tmpPath)
	}
	return nil, fmt.Errorf("unsupported file type: expected .tf or .zip")
}

func (h *Handler) detectVariablesFromGit(r *http.Request) ([]tfparse.TFVariable, error) {
	repoURL := r.FormValue("git_repo")
	folder := r.FormValue("git_folder")
	branch := r.FormValue("git_branch")

	if repoURL == "" {
		return nil, fmt.Errorf("git_repo is required")
	}
	if !validateServerFetchURL(repoURL) {
		return nil, fmt.Errorf("invalid or disallowed git repository URL")
	}
	if branch == "" {
		branch = "main"
	}

	tmpDir, err := os.MkdirTemp("", "detect-vars-git-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	cloneOpts := &git.CloneOptions{
		URL:           repoURL,
		ReferenceName: plumbing.NewBranchReferenceName(branch),
		SingleBranch:  true,
		Depth:         1,
	}

	if _, err := git.PlainClone(tmpDir, false, cloneOpts); err != nil {
		return nil, fmt.Errorf("failed to clone repository: %w", err)
	}

	targetDir := tmpDir
	if folder != "" {
		targetDir = filepath.Join(tmpDir, folder)
		if _, err := os.Stat(targetDir); err != nil {
			return nil, fmt.Errorf("folder '%s' not found in repository: %w", folder, err)
		}
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read directory: %w", err)
	}

	seen := make(map[string]tfparse.TFVariable)
	var order []string

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".tf") {
			continue
		}
		vars, parseErr := tfparse.ParseVariablesFromFile(filepath.Join(targetDir, entry.Name()))
		if parseErr != nil {
			log.Printf("Warning: failed to parse %s: %v", entry.Name(), parseErr)
			continue
		}
		for _, v := range vars {
			if _, exists := seen[v.Name]; !exists {
				order = append(order, v.Name)
			}
			seen[v.Name] = v
		}
	}

	result := make([]tfparse.TFVariable, 0, len(order))
	for _, name := range order {
		result = append(result, seen[name])
	}
	return result, nil
}

// ServeAdminStats serves the admin statistics page.
// Route: GET /admin/stats
func (h *Handler) ServeAdminStats(w http.ResponseWriter, r *http.Request) {
	jobs := h.jobManager.GetAllJobs()

	seen := make(map[string]struct{})
	var projects []string
	for _, job := range jobs {
		if job.Config != nil && job.Config.StackName != "" {
			if _, ok := seen[job.Config.StackName]; !ok {
				seen[job.Config.StackName] = struct{}{}
				projects = append(projects, job.Config.StackName)
			}
		}
	}

	type StatsPageData struct {
		Projects        []string
		SelectedProject string
		SelectedRange   string
	}

	h.serveTemplate(w, "admin-stats.html", StatsPageData{
		Projects:        projects,
		SelectedProject: r.URL.Query().Get("project"),
		SelectedRange:   r.URL.Query().Get("range"),
	})
}

// statsBucketFormat returns the time.Format layout used to key stats buckets
// for the given time-span selector value. The short spans ("7d", "1m") use
// daily buckets — otherwise "Last 7 days" would collapse to a single monthly
// data point. Longer spans (and "all") stay monthly, matching the archived
// (deleted-lab) history, which is only preserved at month granularity.
func statsBucketFormat(rangeParam string) string {
	switch rangeParam {
	case "7d", "1m":
		return "2006-01-02"
	default:
		return "2006-01"
	}
}

// statsRangeCutoff returns the earliest bucket key (formatted with
// statsBucketFormat) to include for the given time-span selector value, or ""
// if the range is unrecognized or "all" (no cutoff, i.e. full history).
func statsRangeCutoff(rangeParam string) string {
	var cutoff time.Time
	switch rangeParam {
	case "7d":
		cutoff = time.Now().AddDate(0, 0, -7)
	case "1m":
		cutoff = time.Now().AddDate(0, -1, 0)
	case "3m":
		cutoff = time.Now().AddDate(0, -3, 0)
	case "6m":
		cutoff = time.Now().AddDate(0, -6, 0)
	case "1y":
		cutoff = time.Now().AddDate(-1, 0, 0)
	default:
		return ""
	}
	return cutoff.Format(statsBucketFormat(rangeParam))
}

// GetProjectStats returns KPI totals and time-series JSON for deployed labs.
// Accepts project=<stackName> or project=__all__ for aggregated view, plus an
// optional range=7d|1m|3m|6m|1y to restrict to a trailing window (default: all
// time). "7d"/"1m" use daily buckets so the chart doesn't collapse to a single
// point; longer spans use monthly buckets — see statsBucketFormat.
// Route: GET /api/admin/stats?project=<stackName>&range=<span>
// statsCacheTTL bounds how stale the admin stats dashboard can be.
const statsCacheTTL = 30 * time.Second

// statsCacheEntry is one cached, pre-encoded GetProjectStats response.
type statsCacheEntry struct {
	data       []byte
	computedAt time.Time
}

// statsCacheLookup returns a still-fresh cached response for cacheKey, if any.
func (h *Handler) statsCacheLookup(cacheKey string) ([]byte, bool) {
	h.statsCacheMu.Lock()
	defer h.statsCacheMu.Unlock()
	entry, ok := h.statsCache[cacheKey]
	if !ok || time.Since(entry.computedAt) > statsCacheTTL {
		return nil, false
	}
	return entry.data, true
}

// statsCacheStore caches a freshly computed response for cacheKey.
func (h *Handler) statsCacheStore(cacheKey string, data []byte) {
	h.statsCacheMu.Lock()
	defer h.statsCacheMu.Unlock()
	h.statsCache[cacheKey] = statsCacheEntry{data: data, computedAt: time.Now()}
}

// statsLabStatusRemoved is the status shown for labs deleted from the admin
// list, whose history only survives in the stats archive.
const statsLabStatusRemoved = "removed"

// statsLabSummary is one row of the stats page's labs table. Students,
// Workspaces, FeedbackCount and AvgRating are scoped to the selected time
// span; OpenNow is the present-moment count.
type statsLabSummary struct {
	ID            string  `json:"id,omitempty"`
	Name          string  `json:"name"`
	Status        string  `json:"status"`
	CreatedAt     string  `json:"created_at,omitempty"`
	Students      int     `json:"students"`
	Workspaces    int     `json:"workspaces"`
	OpenNow       int     `json:"open_now"`
	FeedbackCount int     `json:"feedback_count"`
	AvgRating     float64 `json:"avg_rating"`
}

// countWorkspaces fills the lab's Workspaces, Students and OpenNow from its
// workspace events and returns the distinct owners who opened a workspace
// within the time span, so the caller can de-duplicate students across labs.
// OpenNow is every workspace created and not deleted since, whatever the span.
func (l *statsLabSummary) countWorkspaces(events []WorkspaceEvent, inRange func(time.Time) bool) map[string]struct{} {
	owners := make(map[string]struct{})
	open := make(map[string]struct{})
	for _, evt := range events {
		switch evt.Action {
		case WorkspaceEventCreated:
			open[evt.WorkspaceID] = struct{}{}
			if !inRange(evt.At) {
				continue
			}
			l.Workspaces++
			if owner := strings.ToLower(strings.TrimSpace(evt.Owner)); owner != "" {
				owners[owner] = struct{}{}
			}
		case WorkspaceEventDeleted:
			delete(open, evt.WorkspaceID)
		}
	}
	l.Students = len(owners)
	l.OpenNow = len(open)
	return owners
}

// statsAverageRating returns the mean rating rounded to one decimal, or 0
// when there is no feedback.
func statsAverageRating(sum, count int) float64 {
	if count == 0 {
		return 0
	}
	return math.Round(float64(sum)/float64(count)*10) / 10
}

// sortStatsLabs orders the labs table: running labs first, then failed ones,
// then destroyed and removed labs, most recently deployed first within each.
func sortStatsLabs(labs []statsLabSummary) {
	rank := func(status string) int {
		switch JobStatus(status) {
		case JobStatusCompleted:
			return 0
		case JobStatusFailed:
			return 1
		case JobStatusDestroyed:
			return 2
		default:
			return 3
		}
	}
	sort.SliceStable(labs, func(i, j int) bool {
		if ri, rj := rank(labs[i].Status), rank(labs[j].Status); ri != rj {
			return ri < rj
		}
		if labs[i].CreatedAt != labs[j].CreatedAt {
			return labs[i].CreatedAt > labs[j].CreatedAt
		}
		return labs[i].Name < labs[j].Name
	})
}

func (h *Handler) GetProjectStats(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	if project == "" {
		http.Error(w, "project query param required", http.StatusBadRequest)
		return
	}
	rangeParam := r.URL.Query().Get("range")
	bucketFormat := statsBucketFormat(rangeParam)
	cutoff := statsRangeCutoff(rangeParam)
	// Cache is keyed per project+range since each combination yields a
	// different filtered response.
	cacheKey := project + "|" + rangeParam

	if cached, ok := h.statsCacheLookup(cacheKey); ok {
		w.Header().Set("Content-Type", "application/json")
		w.Write(cached)
		return
	}

	// bucket tallies activity for one time-series data point — keyed by day or
	// by month depending on bucketFormat (see statsBucketFormat).
	type bucket struct {
		succeeded int
		failed    int
		destroyed int
		created   int
		cleaned   int
	}

	type projectSummary struct {
		Name   string `json:"name"`
		Total  int    `json:"total"`
		Active int    `json:"active"`
		Failed int    `json:"failed"`
	}

	type statsResponse struct {
		TotalWorkspaces int              `json:"total_workspaces"`
		TotalActive     int              `json:"total_active"`
		TotalFailed     int              `json:"total_failed"`
		TotalCleaned    int              `json:"total_cleaned"`
		Labels          []string         `json:"labels"`
		Succeeded       []int            `json:"succeeded"`
		Failed          []int            `json:"failed"`
		Destroyed       []int            `json:"destroyed"`
		Created         []int            `json:"created"`
		Cleaned         []int            `json:"cleaned"`
		Projects        []projectSummary `json:"projects,omitempty"`

		// Granularity ("day" or "month") and Since (the earliest bucket key of
		// the selected time span, "" for all time) let the page fill the gaps
		// between Labels, so a quiet day still shows up as an empty bar.
		Granularity string `json:"granularity"`
		Since       string `json:"since"`
		// RunningLabs/OpenWorkspaces/FailedLabs describe the present moment and
		// ignore the selected time span.
		RunningLabs    int `json:"running_labs"`
		OpenWorkspaces int `json:"open_workspaces"`
		FailedLabs     int `json:"failed_labs"`
		// The remaining figures are scoped to the selected time span.
		Students      int               `json:"students"`
		LabsDeployed  int               `json:"labs_deployed"`
		FeedbackCount int               `json:"feedback_count"`
		AvgRating     float64           `json:"avg_rating"`
		Labs          []statsLabSummary `json:"labs"`
	}

	// isRealDeployment returns true for completed, failed, or destroyed jobs (excludes dry-runs and in-progress).
	isRealDeployment := func(job *Job) bool {
		return job.Status == JobStatusCompleted || job.Status == JobStatusFailed || job.Status == JobStatusDestroyed
	}

	buckets := make(map[string]*bucket)
	var orderedKeys []string
	addBucket := func(key string) {
		if _, ok := buckets[key]; !ok {
			buckets[key] = &bucket{}
			orderedKeys = append(orderedKeys, key)
		}
	}

	// Per-project KPI tallies for the __all__ summary table.
	perProject := make(map[string]*projectSummary)

	var resp statsResponse
	resp.Granularity = "month"
	if bucketFormat == "2006-01-02" {
		resp.Granularity = "day"
	}
	resp.Since = cutoff
	resp.Labs = []statsLabSummary{}
	inRange := func(t time.Time) bool {
		return cutoff == "" || t.Format(bucketFormat) >= cutoff
	}
	students := make(map[string]struct{})
	var ratingSum int

	jobs := h.jobManager.GetAllJobs()
	// GetAllJobs returns newest-first; iterate in reverse for chronological order.
	for i := len(jobs) - 1; i >= 0; i-- {
		job := jobs[i]
		if job.Config == nil {
			continue
		}
		if !isRealDeployment(job) {
			continue
		}

		stackName := job.Config.StackName

		// Per-project summary used for __all__ table.
		if _, ok := perProject[stackName]; !ok {
			perProject[stackName] = &projectSummary{Name: stackName}
		}
		ps := perProject[stackName]
		ps.Total++
		if job.Status == JobStatusCompleted {
			ps.Active++
		}
		if job.Status == JobStatusFailed {
			ps.Failed++
		}

		// KPIs and time-series are scoped to the selected project (or all).
		if project != "__all__" && stackName != project {
			continue
		}

		switch job.Status {
		case JobStatusCompleted:
			key := job.CreatedAt.Format(bucketFormat)
			addBucket(key)
			buckets[key].succeeded++
		case JobStatusFailed:
			key := job.CreatedAt.Format(bucketFormat)
			addBucket(key)
			buckets[key].failed++
		case JobStatusDestroyed:
			// Bucket by UpdatedAt (refreshed on the Destroyed transition), not
			// CreatedAt — a lab is typically destroyed long after it was created.
			key := job.UpdatedAt.Format(bucketFormat)
			addBucket(key)
			buckets[key].destroyed++
		}

		// Workspace creation/deletion events are recorded unconditionally for
		// every workspace (handler.go EnsureWorkspace/DeleteWorkspace, and the
		// automatic cleanup loop) — unlike WorkspaceSnapshots/CleanupEvents,
		// which are only populated when WorkspaceLifetimeHours is set and miss
		// manual deletions, so they're not used for this KPI.
		job.mu.RLock()
		events := append([]WorkspaceEvent(nil), job.WorkspaceEvents...)
		job.mu.RUnlock()
		for _, evt := range events {
			evtKey := evt.At.Format(bucketFormat)
			switch evt.Action {
			case WorkspaceEventCreated:
				addBucket(evtKey)
				buckets[evtKey].created++
			case WorkspaceEventDeleted:
				addBucket(evtKey)
				buckets[evtKey].cleaned++
			}
		}

		lab := statsLabSummary{
			ID:        job.ID,
			Name:      stackName,
			Status:    string(job.Status),
			CreatedAt: job.CreatedAt.Format("2006-01-02"),
		}
		deployedInRange := inRange(job.CreatedAt)
		labStudents := lab.countWorkspaces(events, inRange)
		for owner := range labStudents {
			students[owner] = struct{}{}
		}
		switch job.Status {
		case JobStatusCompleted:
			resp.RunningLabs++
			resp.OpenWorkspaces += lab.OpenNow
		case JobStatusFailed:
			resp.FailedLabs++
			lab.OpenNow = 0
		case JobStatusDestroyed:
			// The cluster is gone, and its workspaces with it — whether or not
			// each one got a deletion event before the lab was destroyed.
			lab.OpenNow = 0
		}
		if deployedInRange && job.Status != JobStatusFailed {
			resp.LabsDeployed++
		}
		if h.feedbackStore != nil {
			entries, err := h.feedbackStore.GetByLab(job.ID)
			if err != nil {
				log.Printf("GetProjectStats: failed to load feedback for lab %s: %v", job.ID, err)
			}
			labRatingSum := 0
			for _, e := range entries {
				if !inRange(e.SubmittedAt) {
					continue
				}
				lab.FeedbackCount++
				labRatingSum += e.Rating
			}
			lab.AvgRating = statsAverageRating(labRatingSum, lab.FeedbackCount)
			resp.FeedbackCount += lab.FeedbackCount
			ratingSum += labRatingSum
		}
		// A lab that is still up (or stuck failed) is always listed; a destroyed
		// one only when it did something within the selected time span.
		if job.Status != JobStatusDestroyed || deployedInRange || lab.Workspaces > 0 || lab.FeedbackCount > 0 {
			resp.Labs = append(resp.Labs, lab)
		}
	}
	resp.Students = len(students)
	resp.AvgRating = statsAverageRating(ratingSum, resp.FeedbackCount)

	// Merge in preserved history from jobs removed via DeleteLab, so deleting
	// an old destroyed/failed lab doesn't erase its contribution to past
	// months. This archive only tracks month-level granularity, so under a
	// daily bucketFormat each archived month is attributed to its 1st day —
	// close enough for a range where such old, deleted-lab activity rarely
	// falls within the (recent) cutoff anyway.
	for month, archived := range h.jobManager.ArchivedMonthlyStats(project) {
		key := month
		if bucketFormat != "2006-01" {
			if t, err := time.Parse("2006-01", month); err == nil {
				key = t.Format(bucketFormat)
			}
		}
		addBucket(key)
		buckets[key].succeeded += archived.Succeeded
		buckets[key].failed += archived.Failed
		buckets[key].destroyed += archived.Destroyed
		buckets[key].created += archived.Created
		buckets[key].cleaned += archived.Cleaned
	}
	// Removed labs keep one row per stack name in the labs table. The archive
	// holds no owners, so their student count is unknown.
	for name := range h.jobManager.ArchivedProjectTotals() {
		if project != "__all__" && name != project {
			continue
		}
		removed := statsLabSummary{Name: name, Status: statsLabStatusRemoved}
		active := false
		for month, archived := range h.jobManager.ArchivedMonthlyStats(name) {
			t, err := time.Parse("2006-01", month)
			if err != nil || !inRange(t) {
				continue
			}
			active = true
			removed.Workspaces += archived.Created
			resp.LabsDeployed += archived.Destroyed
		}
		if active {
			resp.Labs = append(resp.Labs, removed)
		}
	}
	sortStatsLabs(resp.Labs)
	if project == "__all__" {
		for name, totals := range h.jobManager.ArchivedProjectTotals() {
			ps, ok := perProject[name]
			if !ok {
				ps = &projectSummary{Name: name}
				perProject[name] = ps
			}
			ps.Total += totals.Total
			ps.Failed += totals.Failed
		}
	}

	// Build time-series arrays in chronological order, restricted to the
	// selected time span (cutoff == "" means no restriction / all time).
	sort.Strings(orderedKeys)
	var filteredKeys []string
	for _, k := range orderedKeys {
		if cutoff == "" || k >= cutoff {
			filteredKeys = append(filteredKeys, k)
		}
	}
	resp.Labels = filteredKeys
	resp.Succeeded = make([]int, len(filteredKeys))
	resp.Failed = make([]int, len(filteredKeys))
	resp.Destroyed = make([]int, len(filteredKeys))
	resp.Created = make([]int, len(filteredKeys))
	resp.Cleaned = make([]int, len(filteredKeys))
	for i, k := range filteredKeys {
		b := buckets[k]
		resp.Succeeded[i] = b.succeeded
		resp.Failed[i] = b.failed
		resp.Destroyed[i] = b.destroyed
		resp.Created[i] = b.created
		resp.Cleaned[i] = b.cleaned
		// KPI totals are scoped to the same window as the chart: "currently
		// active"/"failed"/"cleaned"/"total workspaces" for the selected span.
		resp.TotalActive += b.succeeded
		resp.TotalFailed += b.failed
		resp.TotalWorkspaces += b.created
		resp.TotalCleaned += b.cleaned
	}

	// Build projects summary slice for __all__ view, sorted by total descending.
	if project == "__all__" {
		for _, ps := range perProject {
			resp.Projects = append(resp.Projects, *ps)
		}
		sort.Slice(resp.Projects, func(i, j int) bool {
			return resp.Projects[i].Total > resp.Projects[j].Total
		})
	}

	data, err := json.Marshal(resp)
	if err != nil {
		log.Printf("failed to encode stats response: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	h.statsCacheStore(cacheKey, data)

	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}
