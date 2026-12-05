package server

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"

	"easylab/ingress"
	"easylab/internal/providers/workspace"
	"easylab/utils"
)

// slidesDeployTimeout bounds one lab's whole deck reconcile. Each deck is three
// API writes and no build waiting — the build happens in the pod, which this does
// not block on — so this only has to cover a slow API server.
//
// It is deliberately clusterOperationTimeout and not something longer: a reconcile
// runs on the cleanup ticker, once per completed lab in turn, so a lab whose API
// server blackholes packets spends this long before the next lab is looked at. Any
// value much above it lets a handful of unreachable BYO clusters push one tick past
// cleanupInterval and stall workspace expiry altogether. The reachability probe in
// reconcileSlidesAll is what normally keeps us from paying it at all.
const slidesDeployTimeout = clusterOperationTimeout

// slidesTarget is the lab state a deck reconcile needs, read once under the job
// lock so the reconcile itself holds nothing.
type slidesTarget struct {
	completed  bool
	kubeconfig string
	namespace  string
}

func slidesTargetFor(job *Job) slidesTarget {
	job.mu.RLock()
	defer job.mu.RUnlock()
	return slidesTarget{
		completed:  job.Status == JobStatusCompleted,
		kubeconfig: extractStringFromConfigValue(job.Kubeconfig),
		namespace:  job.workspaceNamespace(),
	}
}

// slidesDeployerFor returns the slides side of a lab's backend, or false when the
// lab has no cluster to reach or its backend cannot build decks.
func (h *Handler) slidesDeployerFor(labID string, target slidesTarget) (workspace.SlidesDeployer, bool) {
	if target.kubeconfig == "" {
		return nil, false
	}
	backend, err := h.workspaceBackendFor(labID, target.kubeconfig, target.namespace)
	if err != nil {
		log.Printf("[slides] skipping lab %s: failed to build backend: %v", labID, err)
		return nil, false
	}
	sd, ok := backend.(workspace.SlidesDeployer)
	return sd, ok
}

// lockSlides serializes deck writes for one lab and returns the unlock func.
func (h *Handler) lockSlides(labID string) func() {
	v, _ := h.slidesLocks.LoadOrStore(labID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// carryForwardSlidesURLs copies each template's recorded deck address from the
// lab's current templates onto the ones replacing them, matched by template name.
//
// Slides.URL is output: no admin write path can supply it — the form never reads
// it, the YAML validator refuses it and the export strips it — so a replacement
// built from a form or a pasted document always arrives with it empty. Without
// this, editing any unrelated field on a lab would blank the URL, which is what
// EffectiveResourceLink returns, and the students' "Open slides" button would
// vanish until the next reconcile recorded the identical address again.
//
// Matching on the name alone is enough because the address is derived from the
// template name and the lab's domain, not from the repo: pointing a template at a
// different deck does not move it.
func carryForwardSlidesURLs(next, previous []WorkspaceTemplate) {
	if len(next) == 0 || len(previous) == 0 {
		return
	}
	known := make(map[string]string, len(previous))
	for _, prev := range previous {
		if prev.Slides == nil {
			continue
		}
		if url := strings.TrimSpace(prev.Slides.URL); url != "" {
			known[prev.Name] = url
		}
	}
	for i := range next {
		if next[i].Slides == nil || strings.TrimSpace(next[i].Slides.URL) != "" {
			continue
		}
		if url, ok := known[next[i].Name]; ok {
			next[i].Slides.URL = url
		}
	}
}

// suppressSlides marks a lab as one no reconcile may deploy into, and is how a
// destroy stops the cleanup ticker putting back the decks it has just removed.
// The mark is cleared by allowSlides when the lab is provisioned again, so a
// recreated lab gets its decks back.
func (h *Handler) suppressSlides(labID string) { h.slidesSuppress.Store(labID, true) }

// allowSlides lifts that mark. Called on the provisioning path, which is the only
// thing that means "this lab is coming up, not going down".
func (h *Handler) allowSlides(labID string) { h.slidesSuppress.Delete(labID) }

func (h *Handler) slidesSuppressed(labID string) bool {
	_, suppressed := h.slidesSuppress.Load(labID)
	return suppressed
}

// forgetSlides drops everything this lab left in memory. Called when a lab is
// permanently removed, for the same reason evictWorkspaceBackend is: a destroyed
// lab leaves a suppression mark and possibly an error behind, and deleting labs
// over the server's lifetime would otherwise grow both without bound.
func (h *Handler) forgetSlides(labID string) {
	h.slidesSuppress.Delete(labID)
	h.slidesLocks.Delete(labID)

	prefix := labID + "/"
	h.slidesErrorsMu.Lock()
	defer h.slidesErrorsMu.Unlock()
	for key := range h.slidesErrors {
		if strings.HasPrefix(key, prefix) {
			delete(h.slidesErrors, key)
		}
	}
}

// slidesErrorKey keys slidesErrors by the pair a deck belongs to.
func slidesErrorKey(labID, template string) string { return labID + "/" + template }

func (h *Handler) setSlidesError(labID, template, message string) {
	key := slidesErrorKey(labID, template)
	h.slidesErrorsMu.Lock()
	defer h.slidesErrorsMu.Unlock()
	if message == "" {
		delete(h.slidesErrors, key)
		return
	}
	h.slidesErrors[key] = message
}

func (h *Handler) slidesError(labID, template string) string {
	h.slidesErrorsMu.RLock()
	defer h.slidesErrorsMu.RUnlock()
	return h.slidesErrors[slidesErrorKey(labID, template)]
}

// slidesSpecsFor builds one spec per template that asks for a deck, plus the names
// of every template in the lab — which PruneSlides needs to tell "this template
// dropped its deck" from "this template was deleted".
//
// The routing block is filled exactly as deployPortal and RequestWorkspace fill
// theirs, so a deck is served by the lab's own controller and certificate.
func slidesSpecsFor(job *Job) (specs []workspace.SlidesSpec, allTemplates []string) {
	job.mu.RLock()
	defer job.mu.RUnlock()
	if job.Config == nil {
		return nil, nil
	}

	domain := job.Config.Domain
	clusterIssuer := job.Config.ClusterIssuerName
	if clusterIssuer == "" {
		clusterIssuer = utils.DefaultClusterIssuerName
	}
	wildcard := ""
	// Same rule as a workspace and the portal: a lab with a DNS provider got a
	// wildcard certificate at provisioning, and "*.{domain}" covers the single
	// label a deck's host adds.
	if job.Config.DNSProvider != "" {
		wildcard = ingress.WildcardTLSSecretName
	}

	for _, t := range job.Config.WorkspaceTemplates {
		allTemplates = append(allTemplates, t.Name)
		if !t.HasSlides() {
			continue
		}
		authSecret := strings.TrimSpace(t.Slides.AuthSecret)
		if authSecret == "" {
			// The template's own git credential is the sensible default: a deck
			// usually lives beside the workshop content it belongs to.
			authSecret = strings.TrimSpace(t.GitAuthSecret)
		}
		specs = append(specs, workspace.SlidesSpec{
			LabID:             job.ID,
			Template:          t.Name,
			Repo:              strings.TrimSpace(t.Slides.Repo),
			Branch:            strings.TrimSpace(t.Slides.Branch),
			Folder:            strings.TrimSpace(t.Slides.Folder),
			AuthSecret:        authSecret,
			Domain:            domain,
			WildcardTLSSecret: wildcard,
			ClusterIssuer:     clusterIssuer,
			IngressClass:      job.Config.IngressClassName,
			IngressNamespace:  job.Config.NginxIngressNamespace,
			IngressService:    job.Config.NginxIngressServiceName,
		})
	}
	return specs, allTemplates
}

// reconcileSlides brings a lab's decks in line with its templates: one deck per
// template that names a slides repo, and none for any that does not.
//
// Best-effort and idempotent, like reconcilePortal — it runs after provisioning,
// on the cleanup ticker and whenever an admin edits the lab's templates. A failure
// is kept per template for the lab detail page, because unlike a missed pre-pull a
// deck that is not there is something a student notices.
func (h *Handler) reconcileSlides(labID string) {
	h.reconcileSlidesWith(labID, true)
}

// reconcileSlidesProvisioned is the reconcile for the one caller that knows the
// cluster is up without the lab saying so: the executor's afterProvision callback
// runs *before* the status flips to completed. Gating on the status there would
// make the eager build a no-op that always loses the race, and the lab's first
// deck would not appear until the cleanup tick minutes later — on the one page the
// admin is watching. The kubeconfig has been extracted by this point, and a lab
// without one is still refused by slidesDeployerFor.
func (h *Handler) reconcileSlidesProvisioned(labID string) {
	h.reconcileSlidesWith(labID, false)
}

func (h *Handler) reconcileSlidesWith(labID string, requireCompleted bool) {
	// The lock is taken before the lab is read, not after: deciding what to deploy
	// and then deploying it has to be one atomic act. Reading first would let a
	// reconcile that has already decided run after a destroy removed the decks, and
	// put them back — on a BYO cluster, whose namespace outlives the lab, they would
	// then serve the lab's content with nothing left to ever prune them.
	unlock := h.lockSlides(labID)
	defer unlock()

	// A destroy is not visible in the lab's status: DestroyStack removes the decks
	// and only marks the lab Destroyed minutes later, once Pulumi returns, so the
	// lab reads as Completed throughout. This is what tells us not to deploy into
	// one on the way out.
	if h.slidesSuppressed(labID) {
		return
	}

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		return
	}
	target := slidesTargetFor(job)
	if requireCompleted && !target.completed {
		return
	}
	specs, allTemplates := slidesSpecsFor(job)
	if len(specs) == 0 && len(allTemplates) == 0 {
		return
	}
	sd, ok := h.slidesDeployerFor(labID, target)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), slidesDeployTimeout)
	defer cancel()

	// Prune first: a template renamed in place would otherwise have its old deck
	// hold the host its new one wants, and EnsureSlides would refuse the collision
	// it is about to stop existing.
	keep := make([]string, 0, len(specs))
	for _, spec := range specs {
		keep = append(keep, spec.Template)
	}
	if err := sd.PruneSlides(ctx, labID, keep); err != nil {
		log.Printf("[slides] failed to prune decks for lab %s: %v", labID, err)
	}

	for _, spec := range specs {
		url, err := sd.EnsureSlides(ctx, spec)
		if err != nil {
			log.Printf("[slides] failed to deploy the deck of template %q in lab %s: %v", spec.Template, labID, err)
			h.setSlidesError(labID, spec.Template, err.Error())
			continue
		}
		h.setSlidesError(labID, spec.Template, "")
		h.recordSlidesURL(labID, spec.Template, url)
	}
}

// recordSlidesURL persists where a template's deck is served, which is what makes
// EffectiveResourceLink return it — including inside the in-lab student portal,
// which is handed the lab's templates verbatim and so receives this with them.
//
// The current value is read before writing, and an unchanged URL writes nothing.
// That is not just an optimisation: updateJobConfig pushes the lab's config to its
// portal on every call, so recording the same URL on every reconcile tick would
// re-sync every portal in the installation every few minutes.
func (h *Handler) recordSlidesURL(labID, template, url string) {
	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		return
	}

	job.mu.RLock()
	current, present := "", false
	if job.Config != nil {
		for _, t := range job.Config.WorkspaceTemplates {
			if t.Name == template && t.Slides != nil {
				current, present = t.Slides.URL, true
				break
			}
		}
	}
	job.mu.RUnlock()
	if !present || current == url {
		return
	}

	h.updateJobConfig(labID, func(config *LabConfig) {
		for i := range config.WorkspaceTemplates {
			t := &config.WorkspaceTemplates[i]
			if t.Name == template && t.Slides != nil {
				t.Slides.URL = url
				return
			}
		}
	})
	go func() {
		if err := h.jobManager.SaveJob(labID); err != nil {
			log.Printf("[slides] failed to persist the deck address of template %q in lab %s: %v", template, labID, err)
		}
	}()
	log.Printf("[slides] template %q of lab %s is served at %s", template, labID, url)
}

// reconcileSlidesAll runs the deck reconcile for every lab, on the cleanup ticker.
// It mirrors reconcilePortals: a cluster that was unreachable when a lab came up,
// or a deck someone deleted by hand, is repaired on the next pass.
//
// Each lab is probed for reachability first, exactly as the rest of the cleanup
// tick does. This runs one lab after another on the cleanup goroutine, so without
// the probe a few labs whose API server blackholes packets — a BYO cluster taken
// off the network, or deleted out of band — would each cost slidesDeployTimeout and
// push the tick past cleanupInterval, which would stop workspace expiry running at
// all. The probe is the difference between a slow lab and a stalled installation.
func (h *Handler) reconcileSlidesAll() {
	for _, job := range h.jobManager.GetAllJobs() {
		target := slidesTargetFor(job)
		if !target.completed {
			continue
		}
		if h.slidesSuppressed(job.ID) {
			continue
		}
		backend, err := h.workspaceBackendFor(job.ID, target.kubeconfig, target.namespace)
		if err != nil {
			continue
		}
		if _, ok := backend.(workspace.SlidesDeployer); !ok {
			continue
		}
		reachCtx, cancel := context.WithTimeout(context.Background(), clusterReachabilityTimeout)
		reachable := backend.Reachable(reachCtx)
		cancel()
		if !reachable {
			continue
		}
		h.reconcileSlides(job.ID)
	}
}

// removeSlides takes down every deck of a lab. Called when a lab is destroyed, so
// a BYO cluster that outlives the lab is not left serving its decks — on a cluster
// EasyLab provisioned the namespace goes with it anyway.
func (h *Handler) removeSlides(labID string) {
	unlock := h.lockSlides(labID)
	defer unlock()

	// Marked before anything is removed, and under the lock, so no reconcile can
	// slip between the removal and the mark and deploy the decks again.
	h.suppressSlides(labID)

	job, exists := h.jobManager.GetJob(labID)
	if !exists {
		return
	}
	target := slidesTargetFor(job)
	sd, ok := h.slidesDeployerFor(labID, target)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), slidesDeployTimeout)
	defer cancel()

	// Keeping nothing removes everything this lab has.
	if err := sd.PruneSlides(ctx, labID, nil); err != nil {
		log.Printf("[slides] failed to remove the decks of lab %s: %v", labID, err)
	}
}

// SlidesDisplay is one template's deck as the lab detail page shows it. It mirrors
// PortalDisplay, including Supported: a backend that cannot build decks must say
// so rather than render a row that will never fill in.
type SlidesDisplay struct {
	Supported bool   `json:"supported"`
	Template  string `json:"template"`
	Repo      string `json:"repo,omitempty"`
	Folder    string `json:"folder,omitempty"`
	State     string `json:"state"`
	URL       string `json:"url,omitempty"`
	Error     string `json:"error,omitempty"`
}

// slidesDisplaysFor collects every deck of a lab for the detail page. Live from
// the cluster, so a build that has failed since the last reconcile shows as failed
// without anything having to have cached it.
func (h *Handler) slidesDisplaysFor(ctx context.Context, job *Job) []SlidesDisplay {
	specs, _ := slidesSpecsFor(job)
	if len(specs) == 0 {
		return nil
	}

	target := slidesTargetFor(job)
	sd, ok := h.slidesDeployerFor(job.ID, target)

	out := make([]SlidesDisplay, 0, len(specs))
	for _, spec := range specs {
		d := SlidesDisplay{
			Supported: ok,
			Template:  spec.Template,
			Repo:      spec.Repo,
			Folder:    spec.Folder,
			State:     string(workspace.SlidesStateNone),
			Error:     h.slidesError(job.ID, spec.Template),
		}
		if ok {
			status, err := sd.SlidesStatus(ctx, job.ID, spec.Template)
			if err != nil {
				log.Printf("[slides] failed to read the status of template %q in lab %s: %v", spec.Template, job.ID, err)
			} else {
				d.State = string(status.State)
				d.URL = status.URL
				if d.Error == "" {
					d.Error = status.Error
				}
			}
		}
		out = append(out, d)
	}
	return out
}

// SlidesStatus handles GET /api/labs/{id}/templates/{template}/slides-status: the
// HTMX fragment the lab detail page polls while a deck builds.
//
// Like renderBakeStatus, the poll attributes are emitted here and dropped once the
// deck has settled, so a built deck stops costing a request every ten seconds.
func (h *Handler) SlidesStatus(w http.ResponseWriter, r *http.Request) {
	jobID, templateName, ok := bakePathParts(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, h.renderSlidesStatus(jobID, templateName))
}

// renderSlidesStatus builds the status fragment for one template's deck.
func (h *Handler) renderSlidesStatus(jobID, templateName string) string {
	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		return `<span class="status-badge status-idle">unknown lab</span>`
	}

	ctx, cancel := context.WithTimeout(context.Background(), clusterReachabilityTimeout)
	defer cancel()

	var found *SlidesDisplay
	for _, d := range h.slidesDisplaysFor(ctx, job) {
		if d.Template == templateName {
			display := d
			found = &display
			break
		}
	}
	if found == nil {
		return `<span class="status-badge status-idle">no slides</span>`
	}

	var b strings.Builder
	switch {
	// A deck that is actually serving wins over a remembered failure. The cached
	// error is from the last reconcile, so a single unlucky API call would otherwise
	// label a healthy deck "build failed" until the next tick — and it is cleared
	// here so it does not come back on the next poll either.
	case found.State == string(workspace.SlidesStateReady):
		h.setSlidesError(jobID, templateName, "")
		b.WriteString(`<span class="status-badge status-completed">built</span>`)
		if found.URL != "" {
			fmt.Fprintf(&b, ` <a href="%s" target="_blank" rel="noopener">%s</a>`, escapeHTML(found.URL), escapeHTML(found.URL))
		}
	case found.Error != "":
		b.WriteString(`<span class="status-badge status-failed">build failed</span>`)
		fmt.Fprintf(&b, `<div class="error-message">%s</div>`, escapeHTML(found.Error))
	case !found.Supported:
		b.WriteString(`<span class="status-badge status-idle">not supported on this cluster</span>`)
	case found.State == string(workspace.SlidesStateNone):
		b.WriteString(`<span class="status-badge status-idle">not deployed yet</span>`)
	default:
		b.WriteString(`<span class="status-badge status-running">building</span>`)
	}

	// Only an unsettled deck keeps polling — the same contract as renderBakeStatus,
	// and for the same reason: a settled one would otherwise poll for the life of
	// the page. The attributes go on a child div so the swap cannot duplicate them.
	//
	// A recorded error does *not* settle it, unlike a bake: a bake is one shot, but
	// the deck reconcile retries every cleanup tick, so a deck that failed for a
	// reason since fixed — a host freed, a cluster back — turns itself into a built
	// one with no reload. Stopping here would be how an admin sees a failure the
	// installation has already recovered from.
	building := found.Supported &&
		(found.State == string(workspace.SlidesStateBuilding) || found.State == string(workspace.SlidesStateNone))
	if building {
		escapedJobID := escapeHTML(jobID)
		escapedName := escapeHTML(templateName)
		fmt.Fprintf(&b,
			`<div hx-get="/api/labs/%s/templates/%s/slides-status" hx-trigger="every 10s" hx-target="#slides-status-%s" hx-swap="innerHTML"></div>`,
			escapedJobID, escapedName, escapedName)
	}
	return b.String()
}
