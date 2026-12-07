package server

import (
	"context"
	"easylab/ingress"
	"easylab/internal/providers/workspace"
	"easylab/utils"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// bakeStatus tracks an in-flight or last-failed bake, keyed by "<labID>/<template>"
// on Handler.bakeStatuses. Deliberately not persisted — a restart mid-bake just
// leaves the admin needing to click "Rebuild" again, matching how in-flight Pulumi
// job state isn't durably tracked either. A successful bake is recorded on
// LabConfig.BakedImages instead (which is persisted); this only ever holds
// "building" or "failed".
type bakeStatus struct {
	State   string // "building" | "failed"
	Error   string
	Started time.Time
}

// withBakedImage returns a copy of images with name's bake recorded, and
// withoutBakedImage a copy with name's entry removed. Neither mutates its
// argument, and withoutBakedImage returns nil rather than an empty map so the
// field stays out of the persisted JSON — the same contract
// withTemplateDisabled follows for LabConfig.DisabledTemplates.
//
// Replacing the map rather than writing into it is a correctness requirement,
// not tidiness. Several readers take a reference to LabConfig.BakedImages under
// the job's RLock and then read through it after releasing the lock: the spec
// build in RequestWorkspace, the lab page's view model, and a lab portal's
// state before it is encoded. A bake completing concurrently writes into that
// same map, and a Go map read racing a map write is a `concurrent map read and
// map write` fatal — unrecoverable, so it takes the whole server down with it,
// every lab and every student session included. Handing readers a map that is
// never written again makes each one a snapshot instead.
func withBakedImage(images map[string]BakedImage, name string, img BakedImage) map[string]BakedImage {
	next := make(map[string]BakedImage, len(images)+1)
	for k, v := range images {
		next[k] = v
	}
	next[name] = img
	return next
}

func withoutBakedImage(images map[string]BakedImage, name string) map[string]BakedImage {
	if len(images) == 0 {
		return nil
	}
	next := make(map[string]BakedImage, len(images))
	for k, v := range images {
		if k != name {
			next[k] = v
		}
	}
	if len(next) == 0 {
		return nil
	}
	return next
}

// bakeExecutionConcurrency returns the maximum number of pre-bake builds allowed to
// run at once, configurable via BAKE_EXECUTION_CONCURRENCY env var. Admin-triggered
// and rare, unlike workspace creates or Pulumi executions, so a small default is
// plenty of headroom.
func bakeExecutionConcurrency() int {
	if v := os.Getenv("BAKE_EXECUTION_CONCURRENCY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 3
}

// bakeTimeout bounds how long a bake is allowed to run before it is reported as
// failed, configurable via BAKE_TIMEOUT_MINUTES env var. Generous enough for a slow
// first build (large base image, many features) without leaving a stuck Job's
// status polling forever if something goes permanently wrong (e.g. the pod can
// never schedule).
func bakeTimeout() time.Duration {
	if v := os.Getenv("BAKE_TIMEOUT_MINUTES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Minute
		}
	}
	return 30 * time.Minute
}

// bakeRegistryReadyAttempts bounds how many times awaitBake retries verifying a
// baked image is actually pullable before giving up, configurable via
// BAKE_REGISTRY_READY_ATTEMPTS env var. Paired with bakeRegistryReadyInterval, the
// default (18 * 10s = 3 minutes) is generous for a freshly-issued TLS certificate
// (in-cluster case, HTTP-01) to finish propagating without waiting so long that a
// genuinely broken pull path looks like a hang rather than a failure.
func bakeRegistryReadyAttempts() int {
	if v := os.Getenv("BAKE_REGISTRY_READY_ATTEMPTS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 18
}

// bakeRegistryReadyInterval is the delay between bakeRegistryReadyAttempts retries,
// configurable via BAKE_REGISTRY_READY_INTERVAL_SECONDS env var.
func bakeRegistryReadyInterval() time.Duration {
	if v := os.Getenv("BAKE_REGISTRY_READY_INTERVAL_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 10 * time.Second
}

// bakeRegistryWaitTimeout bounds how long a bake waits for the in-cluster registry to
// come up before giving up, configurable via BAKE_REGISTRY_WAIT_MINUTES env var. The
// default covers a cold start — the registry's volume being provisioned and its pod
// pulling its image on a brand-new cluster — without leaving a bake "building" for the
// whole bakeTimeout when the registry can never start at all (no default StorageClass,
// unschedulable pod).
func bakeRegistryWaitTimeout() time.Duration {
	if v := os.Getenv("BAKE_REGISTRY_WAIT_MINUTES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Minute
		}
	}
	return 5 * time.Minute
}

// autoBakeStartTimeout bounds how long an automatic bake may take to *start*
// (provisioning and exposing the in-cluster registry) — there is no admin request
// whose context would otherwise bound it. Waiting for that registry and creating the
// Job are bounded separately (bakeRegistryWaitTimeout, bakeJobCreateTimeout), since
// they run off the caller's context; the build itself by bakeTimeout.
const autoBakeStartTimeout = 2 * time.Minute

// bakeJobCreateTimeout bounds the API calls that create the bake Job, which no longer
// run on the caller's context — see launchBake.
const bakeJobCreateTimeout = 2 * time.Minute

var repoSegmentInvalid = regexp.MustCompile(`[^a-z0-9-]`)

// sanitizeRepoSegment makes template into a safe registry path segment for an
// external bake destination — lowercased, non [a-z0-9-] replaced with "-".
func sanitizeRepoSegment(s string) string {
	s = repoSegmentInvalid.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-")
	return strings.Trim(s, "-")
}

// bakePathParts parses "api/labs/{id}/templates/{name}/{bake,bake-status,remove,availability,draft,resources,try,slides-status}" and returns
// the job ID and (URL-decoded) template name, or ok=false with the response already
// written on failure.
func bakePathParts(w http.ResponseWriter, r *http.Request) (jobID, templateName string, ok bool) {
	pathParts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(pathParts) < 6 || (pathParts[1] != "labs" && pathParts[1] != "jobs") {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return "", "", false
	}
	name, err := url.PathUnescape(pathParts[4])
	if err != nil {
		http.Error(w, "Invalid template name", http.StatusBadRequest)
		return "", "", false
	}
	return pathParts[2], name, true
}

// BakeTemplate starts (or restarts) a pre-bake of a devcontainer template: build it
// once into a normal image, push it, and record it so every subsequent student
// workspace for that template just pulls the image directly instead of running
// envbuilder. See docs/templates.md's "Hosting the cache registry in the cluster"
// / pre-baking section for the admin-facing explanation of the tradeoffs.
func (h *Handler) BakeTemplate(w http.ResponseWriter, r *http.Request) {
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
	job.mu.RUnlock()

	if status != JobStatusCompleted {
		http.Error(w, "Lab is not ready yet", http.StatusBadRequest)
		return
	}
	if kubeconfig == "" {
		http.Error(w, "Lab cluster configuration not available", http.StatusInternalServerError)
		return
	}

	if err := h.startBake(r.Context(), jobID, templateName); err != nil {
		h.renderHTMLError(w, "Cannot Bake", err.Error())
		return
	}

	h.recordAudit(adminActor(r), "admin", "lab.template_bake", jobID, templateName)

	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, h.renderBakeStatus(jobID, templateName))
}

// startBake validates that a template can be baked, launches its bake Job and hands
// the wait to awaitBake. It is what BakeTemplate (an admin's click) and the automatic
// bakes (autoBakeTemplates) share. It deliberately does not look at the lab's status:
// the bake that follows a lab's creation runs just before the lab is marked completed.
//
// The returned error's message is written for the admin and safe to display — the
// underlying cause is logged here, not returned.
func (h *Handler) startBake(ctx context.Context, jobID, templateName string) error {
	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		return errors.New("Lab not found.")
	}

	job.mu.RLock()
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	domain := ""
	dnsProvider := ""
	clusterIssuerName := ""
	ingressClassName := ""
	var templates []WorkspaceTemplate
	if job.Config != nil {
		domain = job.Config.Domain
		dnsProvider = job.Config.DNSProvider
		clusterIssuerName = job.Config.ClusterIssuerName
		ingressClassName = job.Config.IngressClassName
		templates = job.Config.GetWorkspaceTemplates()
	}
	job.mu.RUnlock()
	if clusterIssuerName == "" {
		clusterIssuerName = utils.DefaultClusterIssuerName
	}
	if kubeconfig == "" {
		return errors.New("Lab cluster configuration not available.")
	}

	var tmpl *WorkspaceTemplate
	for i := range templates {
		if templates[i].Name == templateName {
			tmpl = &templates[i]
			break
		}
	}
	if tmpl == nil || tmpl.Devcontainer == nil || !tmpl.Devcontainer.Enabled {
		return errors.New("Only enabled devcontainer templates can be pre-baked.")
	}

	externalCacheRepo := strings.TrimSpace(tmpl.Devcontainer.CacheRepo)
	useInCluster := externalCacheRepo == "" && tmpl.Devcontainer.UseInClusterCache
	if externalCacheRepo == "" && !useInCluster {
		return errors.New("This template has no cache registry configured — set an external cache registry, or host it in-cluster, before baking.")
	}
	if useInCluster && domain == "" {
		return errors.New("Baking to the in-cluster registry requires the lab to have a domain configured — a student workspace pulls the baked image over trusted HTTPS, which needs a certificate. Set an external cache registry instead, or configure a domain for this lab.")
	}

	backend, err := h.workspaceBackendFor(jobID, kubeconfig, namespace)
	if err != nil {
		log.Printf("startBake: failed to build backend for lab %s: %v", jobID, err)
		return errors.New("Could not reach the lab cluster.")
	}
	bp, ok := backend.(workspace.BakeProvider)
	if !ok {
		return errors.New("This lab's backend does not support pre-baking.")
	}

	var destRepo, pullRepo string
	var pushInsecure, pullInsecure bool
	var pullRegistryAuthSecret string
	// Set only when the push goes to the in-cluster registry: what launchBake must
	// wait for before the bake Job can push anything.
	var registry workspace.RegistryCacheProvider
	if useInCluster {
		rc, ok := backend.(workspace.RegistryCacheProvider)
		if !ok {
			return errors.New("This lab's backend does not support the in-cluster registry.")
		}
		// EnsureBuildCache provisions the registry itself (Deployment/Service/PVC);
		// the Ingress in front of it needs that Service to already exist.
		if _, err := rc.EnsureBuildCache(ctx); err != nil {
			log.Printf("startBake: failed to provision registry for lab %s: %v", jobID, err)
			return errors.New("Could not provision the in-cluster registry.")
		}
		wildcardTLSSecret := ""
		if dnsProvider != "" {
			wildcardTLSSecret = ingress.WildcardTLSSecretName
		}
		if _, err := rc.EnsureRegistryIngress(ctx, domain, wildcardTLSSecret, clusterIssuerName, ingressClassName); err != nil {
			log.Printf("startBake: failed to expose registry for lab %s: %v", jobID, err)
			return errors.New("Could not expose the in-cluster registry over HTTPS.")
		}
		registry = rc
		destRepo, pullRepo = rc.BakedImageRepo(jobID, templateName, domain)
		// envbuilder pushes over the registry's internal, plain-HTTP address — it is
		// a userspace HTTP client, unaffected by the missing TLS there. The kubelet's
		// later pull, by contrast, goes through the Ingress over real HTTPS and must
		// be verified like any other trusted registry — pushInsecure and pullInsecure
		// are deliberately different, not the same flag reused for both paths.
		pushInsecure = true
		pullInsecure = false
	} else {
		// A dedicated sub-path per lab and template: cache_repo is often shared
		// across every devcontainer template in a lab (and potentially across labs,
		// e.g. a shared org registry) — baking under the bare cache_repo:latest
		// would let two templates, or the same template name in two labs, silently
		// overwrite each other's baked image.
		destRepo = fmt.Sprintf("%s/baked-%s-%s", strings.TrimSuffix(externalCacheRepo, "/"), sanitizeRepoSegment(jobID), sanitizeRepoSegment(templateName))
		pullRepo = destRepo
		pushInsecure = tmpl.Devcontainer.Insecure
		pullInsecure = tmpl.Devcontainer.Insecure
		// The destination registry may require auth for reads too, not just the
		// push — verifying pullability must authenticate the same way the push did.
		pullRegistryAuthSecret = tmpl.Devcontainer.RegistryAuthSecret
	}

	dc := toWorkspaceDevcontainer(tmpl.Devcontainer)
	dc.CacheRepo = destRepo
	dc.Insecure = pushInsecure

	// The repo is snapshotted into the image too, so a student's workspace starts
	// without cloning it. Private repos included: the in-cluster registry requires
	// authentication, and an external one is the admin's own to secure.
	repoBaked := strings.TrimSpace(tmpl.GitRepo) != ""

	req := workspace.BakeRequest{
		LabID:         jobID,
		Template:      templateName,
		GitRepo:       tmpl.GitRepo,
		GitBranch:     tmpl.GitBranch,
		GitAuthSecret: tmpl.GitAuthSecret,
		CPU:           tmpl.CPU,
		Memory:        tmpl.Memory,
		CPULimit:      tmpl.CPULimit,
		MemoryLimit:   tmpl.MemoryLimit,
		Devcontainer:  dc,
		BakeRepo:      repoBaked,
	}
	key := jobID + "/" + templateName
	h.bakeStatusesMu.Lock()
	h.bakeStatuses[key] = &bakeStatus{State: "building", Started: time.Now()}
	h.bakeStatusesMu.Unlock()

	go func() {
		if err := h.launchBake(jobID, templateName, bp, registry, req); err != nil {
			h.bakeStatusesMu.Lock()
			h.bakeStatuses[key] = &bakeStatus{State: "failed", Error: err.Error()}
			h.bakeStatusesMu.Unlock()
			return
		}
		h.bakeExecSem <- struct{}{}
		defer func() { <-h.bakeExecSem }()
		h.awaitBake(jobID, templateName, bp, pullRepo, pullInsecure, pullRegistryAuthSecret, repoBaked)
	}()

	return nil
}

// launchBake creates the bake Job, but not before whatever it pushes to can accept
// the push. For the in-cluster registry that is not a given the moment startBake has
// asked for it: EnsureBuildCache is a write to the API server, and the registry it
// describes still has to have its volume provisioned and its pod started — or, when
// its credentials were just reconciled, restarted. A push into that window fails
// without failing envbuilder's build, so the Job exits 0 having pushed nothing and
// the repo-layer append that follows dies on a base image that was never there
// ("Error: pulling <repo>:latest: GET http://easylab-registry-cache…").
//
// This is what the automatic bakes need most: a lab created with "Bake devcontainer
// images automatically" provisions the registry and bakes back to back, with no admin
// in between to absorb the delay the way a manual click does.
//
// It deliberately runs off the caller's context — an admin's HTTP request is long over
// by the time a cold registry is up, and autoBakeStartTimeout bounds only the start.
// The returned error is shown on the template's card, so it is written for an admin.
func (h *Handler) launchBake(jobID, templateName string, bp workspace.BakeProvider, registry workspace.RegistryCacheProvider, req workspace.BakeRequest) error {
	if registry != nil {
		ctx, cancel := context.WithTimeout(context.Background(), bakeRegistryWaitTimeout())
		err := registry.WaitForBuildCache(ctx)
		cancel()
		if err != nil {
			log.Printf("launchBake: in-cluster registry never became ready for lab %s template %s: %v", jobID, templateName, err)
			return errors.New("the in-cluster registry never became ready, so the bake was not started")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), bakeJobCreateTimeout)
	defer cancel()
	if err := bp.EnsureBakeJob(ctx, req); err != nil {
		log.Printf("launchBake: failed to start bake for lab %s template %s: %v", jobID, templateName, err)
		return errors.New("could not start the bake job")
	}
	return nil
}

// devcontainerTemplateNames returns the names of the templates a bake applies to:
// the enabled devcontainer ones. Whether each can actually be baked (cache registry,
// domain) is startBake's call, so that a template that cannot reports why.
func devcontainerTemplateNames(templates []WorkspaceTemplate) []string {
	var names []string
	for _, t := range templates {
		if t.Devcontainer != nil && t.Devcontainer.Enabled {
			names = append(names, t.Name)
		}
	}
	return names
}

// autoBakeTemplates starts a bake of each named template without an admin clicking
// "Bake image" — after a lab is created with LabConfig.AutoBake, or when a template
// is added with the option on. Best-effort: a bake that cannot start is recorded as
// that template's failed bake, so the reason shows on its card where "Rebuild"
// retries it, rather than failing the lab or the template addition.
func (h *Handler) autoBakeTemplates(jobID string, templateNames []string, actor, role string) {
	for _, name := range templateNames {
		ctx, cancel := context.WithTimeout(context.Background(), autoBakeStartTimeout)
		err := h.startBake(ctx, jobID, name)
		cancel()
		if err != nil {
			log.Printf("Automatic bake not started for lab %s template %s: %v", jobID, name, err)
			h.bakeStatusesMu.Lock()
			h.bakeStatuses[jobID+"/"+name] = &bakeStatus{State: "failed", Error: err.Error()}
			h.bakeStatusesMu.Unlock()
			continue
		}
		h.recordAudit(actor, role, "lab.template_bake", jobID, name+" (automatic)")
	}
}

// markBakesStarting records each named template's bake as building before
// autoBakeTemplates gets to it. Starting a bake takes seconds (the registry, its
// Ingress, the Job) and templates are started one after the other, while a template's
// card asks for its status once, on page load, and only keeps polling a bake it sees
// building — without this, the reload that follows a template's addition lands before
// the bake has started and the card stays on "not baked" for a bake that is running.
// startBake then overwrites the entry, with the real start or the reason it failed.
func (h *Handler) markBakesStarting(jobID string, templateNames []string) {
	h.bakeStatusesMu.Lock()
	defer h.bakeStatusesMu.Unlock()
	for _, name := range templateNames {
		h.bakeStatuses[jobID+"/"+name] = &bakeStatus{State: "building", Started: time.Now()}
	}
}

// autoBakeLab bakes every devcontainer template of a lab created with
// LabConfig.AutoBake. Called once the lab's cluster is up (afterProvision).
func (h *Handler) autoBakeLab(jobID string) {
	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		return
	}
	job.mu.RLock()
	var names []string
	if job.Config != nil && job.Config.AutoBake {
		names = devcontainerTemplateNames(job.Config.WorkspaceTemplates)
	}
	job.mu.RUnlock()
	h.markBakesStarting(jobID, names)
	h.autoBakeTemplates(jobID, names, "system", "system")
}

// awaitBake polls the bake Job to completion (or failure/timeout), then records the
// result: LabConfig.BakedImages on success, bakeStatuses on failure. Runs in its own
// goroutine, bounded by bakeExecSem. repoBaked is whether the bake was asked to
// snapshot the template's repo (BakeRequest.BakeRepo), recorded so workspaces know
// to seed from the image rather than clone.
func (h *Handler) awaitBake(jobID, templateName string, bp workspace.BakeProvider, pullRepo string, pullInsecure bool, pullRegistryAuthSecret string, repoBaked bool) {
	key := jobID + "/" + templateName
	ctx, cancel := context.WithTimeout(context.Background(), bakeTimeout())
	defer cancel()

	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	var final workspace.BakeState
	var timedOut bool
poll:
	for {
		select {
		case <-ctx.Done():
			timedOut = true
			break poll
		case <-ticker.C:
			state, err := bp.BakeJobStatus(ctx, jobID, templateName)
			if err != nil {
				log.Printf("Failed to poll bake status for lab %s template %s: %v", jobID, templateName, err)
				continue
			}
			if state == workspace.BakeStateBuilding || state == workspace.BakeStateNone {
				continue
			}
			final = state
			break poll
		}
	}

	if timedOut || final != workspace.BakeStateComplete {
		msg := "bake failed"
		if timedOut {
			msg = "bake timed out"
		}
		h.bakeStatusesMu.Lock()
		h.bakeStatuses[key] = &bakeStatus{State: "failed", Error: msg}
		h.bakeStatusesMu.Unlock()
		return
	}

	// The image is built and pushed, but that alone doesn't prove a student's pod
	// can actually pull it: BakeRemoteUser fetches the manifest over the exact same
	// path (host, scheme, TLS trust) a kubelet pull would use, so a failure here is
	// a direct, faithful signal that the pull would fail too — most commonly a
	// freshly-issued TLS certificate (in-cluster case) that hasn't finished
	// propagating yet, which is why this retries for a while rather than failing on
	// the first attempt. A persistent failure means the pull path is broken (e.g. a
	// stalled cert-manager Certificate/ClusterIssuer mismatch) — that must be
	// reported as a failed bake, not a false "baked" success handed to students.
	var remoteUser string
	var verifyErr error
	for attempt := 1; attempt <= bakeRegistryReadyAttempts(); attempt++ {
		remoteUser, verifyErr = bp.BakeRemoteUser(context.Background(), pullRepo, pullInsecure, pullRegistryAuthSecret)
		if verifyErr == nil {
			break
		}
		log.Printf("Baked image not yet pullable for lab %s template %s (attempt %d/%d): %v", jobID, templateName, attempt, bakeRegistryReadyAttempts(), verifyErr)
		time.Sleep(bakeRegistryReadyInterval())
	}
	if verifyErr != nil {
		h.bakeStatusesMu.Lock()
		h.bakeStatuses[key] = &bakeStatus{State: "failed", Error: fmt.Sprintf("image was built, but never became pullable: %v", verifyErr)}
		h.bakeStatusesMu.Unlock()
		// A confirmed-broken pull path invalidates any previously-recorded bake at
		// this same reference too — RequestWorkspace reads LabConfig.BakedImages
		// directly and has no visibility into this in-memory failure, so a stale
		// entry here would otherwise keep being handed to students indefinitely
		// (including one recorded before this verification step existed at all).
		// Falling back to no entry means RequestWorkspace uses the normal build
		// path again instead of a reference just proven unreachable.
		h.updateJobConfig(jobID, func(config *LabConfig) {
			config.BakedImages = withoutBakedImage(config.BakedImages, templateName)
		})
		go func() {
			if err := h.jobManager.SaveJob(jobID); err != nil {
				log.Printf("Failed to persist bake invalidation for lab %s template %s: %v", jobID, templateName, err)
			}
		}()
		return
	}

	// Record the image by digest rather than by the :latest tag it was pushed under.
	// Workspace pods run ImagePullPolicy: PullIfNotPresent, so a node that already
	// cached the previous :latest would go on serving the pre-rebuild image; a digest
	// is a different reference every time the content changes, which is what makes a
	// Rebuild actually reach students. A registry that will not report the digest is
	// not a reason to fail an otherwise-good bake — fall back to the tag.
	pinnedRepo := pullRepo
	if digestRef, digestErr := bp.BakedImageDigest(context.Background(), pullRepo, pullInsecure, pullRegistryAuthSecret); digestErr != nil {
		log.Printf("Could not pin baked image by digest for lab %s template %s, falling back to %s: %v", jobID, templateName, pullRepo, digestErr)
	} else {
		pinnedRepo = digestRef
	}

	h.updateJobConfig(jobID, func(config *LabConfig) {
		config.BakedImages = withBakedImage(config.BakedImages, templateName,
			BakedImage{Image: pinnedRepo, RemoteUser: remoteUser, RepoBaked: repoBaked, At: time.Now()})
	})
	go func() {
		if err := h.jobManager.SaveJob(jobID); err != nil {
			log.Printf("Failed to persist bake result for lab %s template %s: %v", jobID, templateName, err)
		}
	}()
	// The baked image replaces envbuilder for this template — get it onto the nodes
	// before students start pulling it.
	go h.reconcilePrepull(jobID)

	h.bakeStatusesMu.Lock()
	delete(h.bakeStatuses, key)
	h.bakeStatusesMu.Unlock()
}

// BakeTemplateStatus renders the current bake state for a template as an HTML
// fragment, self-polling like GetJobStatus while a build is in flight.
func (h *Handler) BakeTemplateStatus(w http.ResponseWriter, r *http.Request) {
	jobID, templateName, ok := bakePathParts(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprint(w, h.renderBakeStatus(jobID, templateName))
}

func (h *Handler) renderBakeStatus(jobID, templateName string) string {
	key := jobID + "/" + templateName
	h.bakeStatusesMu.RLock()
	st, inFlight := h.bakeStatuses[key]
	h.bakeStatusesMu.RUnlock()

	escapedJobID := template.HTMLEscapeString(jobID)
	escapedName := url.PathEscape(templateName)

	var b strings.Builder
	if inFlight && st.State == "building" {
		b.WriteString(`<span class="status-badge status-running">building</span>`)
		// Targets the stable outer container (#bake-status-<name>) and replaces its
		// whole content, not just this div (hx-swap="outerHTML" on itself would only
		// swap itself, leaving the badge above as a stale sibling — duplicating it
		// on every poll instead of replacing it).
		fmt.Fprintf(&b, `<div hx-get="/api/labs/%s/templates/%s/bake-status" hx-trigger="every 10s" hx-target="#bake-status-%s" hx-swap="innerHTML"></div>`, escapedJobID, escapedName, escapedName)
		return b.String()
	}
	if inFlight && st.State == "failed" {
		b.WriteString(`<span class="status-badge status-failed">failed</span>`)
		fmt.Fprintf(&b, `<div class="error-message">%s</div>`, template.HTMLEscapeString(st.Error))
		return b.String()
	}

	job, exists := h.jobManager.GetJob(jobID)
	if !exists || job.Config == nil {
		return ""
	}
	job.mu.RLock()
	baked, ok := job.Config.BakedImages[templateName]
	job.mu.RUnlock()
	if !ok {
		return `<span class="status-badge status-idle">not baked</span>`
	}
	fmt.Fprintf(&b, `<span class="status-badge status-completed">baked %s</span>`, template.HTMLEscapeString(baked.At.Format("2006-01-02 15:04")))
	return b.String()
}
