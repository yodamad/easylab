package server

import (
	"easylab/utils"
	"encoding/json"
	"log"
	"net/http"
	"strings"
)

// trialOwnerDomain gives a trial workspace an address-shaped owner when the
// deployment uses the shared admin password and so has no per-admin identity.
// RFC 2606 reserves .invalid, so this can never collide with a real address.
const trialOwnerDomain = "admin.easylab.invalid"

// trialOwnerEmail is the owner recorded on a trial workspace.
//
// adminActor returns the bare label "admin" for password sign-in, and that bare
// form is the problem: a workspace's owner is remembered in the lab's history,
// where studentInLab matches it against usernameFromEmail(<student's email>) to
// decide which labs a student belongs to. "admin" is exactly what that returns
// for anyone signed in as admin@anything, and student sign-in accepts any
// address with the shared student password — so a bare "admin" owner would hand
// that student every trialled lab's notifications. An address-shaped owner
// cannot equal a usernameFromEmail result, which never contains "@".
//
// What remains is a student who signs in as this exact .invalid address, which
// studentInLab's other arm (owner == email) would match. That needs the address
// below rather than any admin@… one, so it closes the accident; the shared
// student password is what makes the deliberate version possible at all.
func trialOwnerEmail(actor string) string {
	if strings.Contains(actor, "@") {
		return actor
	}
	return actor + "@" + trialOwnerDomain
}

// TryTemplate brings up a workspace on one template owned by the admin asking
// for it (POST api/labs/{id}/templates/{name}/try), so a template can be
// validated on the lab's real cluster before any student sees it.
//
// It is the companion of SetTemplateDraft: a draft template is offered to no
// student, and this is how an admin gets to work in one. The workspace it
// creates is an ordinary workspace — it carries the lab's label, appears in the
// lab's workspace table with the same Open and Delete actions, and is reaped by
// the same WorkspaceLifetimeHours cleanup. Clicking again is harmless:
// EnsureWorkspace returns the existing workspace, and brings it back if the
// idle pass had paused it.
//
// A published template can be trialled too. Nothing about the flow depends on
// the template being a draft, and reaching for the real thing to reproduce what
// a student reports is worth more than the restriction would be.
func (h *Handler) TryTemplate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	jobID, templateName, ok := bakePathParts(w, r)
	if !ok {
		return
	}

	job, exists := h.jobManager.GetJob(jobID)
	if !exists {
		writeJSONError(w, http.StatusNotFound, "Lab not found")
		return
	}

	// One critical section for everything the spec needs, so the trial cannot be
	// built from a half-updated config.
	job.mu.RLock()
	status := job.Status
	kubeconfig := extractStringFromConfigValue(job.Kubeconfig)
	namespace := job.workspaceNamespace()
	lab := labWorkspaceSettings{labID: jobID}
	var templates []WorkspaceTemplate
	if job.Config != nil {
		lab.domain = job.Config.Domain
		lab.dnsProvider = job.Config.DNSProvider
		lab.clusterIssuerName = job.Config.ClusterIssuerName
		lab.ingressClassName = job.Config.IngressClassName
		lab.ingressNamespace = job.Config.NginxIngressNamespace
		lab.ingressService = job.Config.NginxIngressServiceName
		lab.bakedImages = job.Config.BakedImages
		templates = job.Config.GetWorkspaceTemplates()
	}
	job.mu.RUnlock()
	if lab.clusterIssuerName == "" {
		lab.clusterIssuerName = utils.DefaultClusterIssuerName
	}

	if status != JobStatusCompleted {
		writeJSONError(w, http.StatusConflict, "Lab is not ready yet")
		return
	}
	if kubeconfig == "" {
		writeJSONError(w, http.StatusConflict, "Lab cluster configuration not available")
		return
	}

	selected, found := WorkspaceTemplate{}, false
	for _, t := range templates {
		if t.Name == templateName {
			selected, found = t, true
			break
		}
	}
	if !found {
		writeJSONError(w, http.StatusNotFound, "Template not found")
		return
	}

	backend, err := h.workspaceBackendFor(jobID, kubeconfig, namespace)
	if err != nil {
		log.Printf("TryTemplate: failed to build workspace backend for lab %s: %v", jobID, err)
		writeJSONError(w, http.StatusBadGateway, "Unable to reach the lab cluster")
		return
	}

	// The IDE password for this workspace, generated the same way a student's is.
	token, err := GenerateWorkspaceToken()
	if err != nil {
		log.Printf("TryTemplate: failed to generate workspace token for lab %s: %v", jobID, err)
		writeJSONError(w, http.StatusInternalServerError, "Failed to generate workspace token")
		return
	}

	// The admin owns this one. workspaceName hashes the lab, the template and the
	// lowercased email together, so a trial never collides with a student's
	// workspace on the same template.
	actor := adminActor(r)
	ws, err := h.ensureWorkspaceFromTemplate(r.Context(), backend, workspaceRequest{
		lab:      lab,
		template: selected,
		owner:    usernameFromEmail(trialOwnerEmail(actor)),
		email:    trialOwnerEmail(actor),
		token:    token,
	})
	if err != nil {
		// The cause names the lab's Secrets, namespace and cluster, so it goes to
		// the log rather than the response — same split as RequestWorkspace.
		log.Printf("TryTemplate: failed to ensure trial workspace on %s/%s for %s: %v", jobID, templateName, actor, err)
		writeJSONError(w, http.StatusBadGateway, "Could not create the trial workspace. Check the lab's cluster and the template's image.")
		return
	}

	if ws.Created {
		if rerr := h.jobManager.RecordWorkspaceEvent(jobID, WorkspaceEventCreated, ws.ID, ws.Name, ownerDisplayName(ws), selected.Name); rerr != nil {
			log.Printf("Failed to record trial workspace creation event for %s: %v", ws.Name, rerr)
		} else {
			// Off the response's critical path — see the comment on the SaveJob
			// call in UploadTemplateToLab for why this is safe to run async.
			go func() {
				if serr := h.jobManager.SaveJob(jobID); serr != nil {
					log.Printf("Failed to persist trial workspace creation event for %s: %v", ws.Name, serr)
				}
			}()
		}
		// Audited like any other workspace creation, as well as the
		// lab.template_try below. Without this the audit log would show the
		// admin deleting a trial workspace (DeleteWorkspace records
		// workspace.delete) that it never recorded anyone creating.
		h.recordAudit(actor, "admin", "workspace.create", jobID, ws.Name)
	}

	// A trial left alone long enough to be paused for inactivity comes back when
	// the admin asks for it again.
	if resumed, rerr := resumeIfStopped(r.Context(), backend, ws); rerr != nil {
		log.Printf("Failed to resume paused trial workspace %s in lab %s: %v", ws.Name, jobID, rerr)
	} else if resumed {
		h.recordAudit(actor, "admin", "workspace.resume", jobID, ws.Name)
	}

	h.recordAudit(actor, "admin", "lab.template_try", jobID, templateName)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":   true,
		"workspace": ws.Name,
		"created":   ws.Created,
		"ready":     ws.Ready,
	})
}
