package server

import (
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// templateResources is the CPU/memory request and limit of one workspace
// template, as the admin typed them. A blank field means unset.
type templateResources struct {
	CPU         string
	Memory      string
	CPULimit    string
	MemoryLimit string
}

// parseTemplateResourcesForm reads the "cpu", "memory", "cpu_limit" and
// "memory_limit" form fields of a resize request, trimmed. The caller parses the
// form first (h.parseForm); nothing is validated here.
func parseTemplateResourcesForm(r *http.Request) (templateResources, error) {
	if r == nil {
		return templateResources{}, fmt.Errorf("failed to read form: no request")
	}
	return templateResources{
		CPU:         strings.TrimSpace(getFormValue(r, "cpu")),
		Memory:      strings.TrimSpace(getFormValue(r, "memory")),
		CPULimit:    strings.TrimSpace(getFormValue(r, "cpu_limit")),
		MemoryLimit: strings.TrimSpace(getFormValue(r, "memory_limit")),
	}, nil
}

// byteSuffixes are the magnitude suffixes that only make sense on a memory
// value; subUnitSuffixes only make sense on a CPU one. Used to catch the two
// boxes being swapped, which no amount of parsing would otherwise notice.
var (
	byteSuffixes    = []string{"Ki", "Mi", "Gi", "Ti", "Pi", "Ei", "k", "M", "G", "T", "P", "E"}
	subUnitSuffixes = []string{"m", "u", "n"}
)

func hasAnySuffix(v string, suffixes []string) bool {
	for _, s := range suffixes {
		if strings.HasSuffix(v, s) {
			return true
		}
	}
	return false
}

// validate checks the quantities. Its messages describe the admin's own input,
// so they are safe to show. A blank field is valid (unset), including a limit
// with no request: Kubernetes then defaults the request to the limit.
//
// isDevcontainer tightens the CPU/memory pairing rule at the bottom.
//
// It is deliberately not called from validateWorkspaceTemplates, which the
// wizard, YAML import, upload, promote and retry all share.
func (t templateResources) validate(isDevcontainer bool) error {
	fields := []struct {
		label, value string
		isCPU        bool
	}{
		{"CPU", t.CPU, true},
		{"Memory", t.Memory, false},
		{"CPU limit", t.CPULimit, true},
		{"Memory limit", t.MemoryLimit, false},
	}
	parsed := make(map[string]resource.Quantity, len(fields))
	for _, f := range fields {
		if f.value == "" {
			continue
		}
		q, err := resource.ParseQuantity(f.value)
		if err != nil {
			return fmt.Errorf("%s is not a valid quantity: use a value like 500m or 2Gi", f.label)
		}
		// A zero or negative quantity parses but the API server rejects the
		// Deployment, which surfaces as a workspace that never starts.
		if q.Sign() <= 0 {
			return fmt.Errorf("%s must be greater than zero", f.label)
		}
		// The CPU and memory boxes being swapped is the likeliest typo here, and
		// the only clue is the unit: a byte size in a CPU field asks for billions
		// of cores, and a milli value in a memory field asks for a fraction of a
		// byte. Both parse and store happily, then strand the next student's
		// workspace as Pending or OOMKilled with nothing on the page to explain it.
		if f.isCPU && hasAnySuffix(f.value, byteSuffixes) {
			return fmt.Errorf("%s looks like a memory size: give it in cores, like 500m or 2", f.label)
		}
		if !f.isCPU && hasAnySuffix(f.value, subUnitSuffixes) {
			return fmt.Errorf("%s looks like a CPU value: give it as a memory size, like 512Mi or 2Gi", f.label)
		}
		parsed[f.label] = q
	}

	pairs := []struct{ reqLabel, limLabel string }{
		{"CPU", "CPU limit"},
		{"Memory", "Memory limit"},
	}
	for _, p := range pairs {
		req, hasReq := parsed[p.reqLabel]
		lim, hasLim := parsed[p.limLabel]
		if hasReq && hasLim && lim.Cmp(req) < 0 {
			return fmt.Errorf("%s must not be lower than %s", p.limLabel, p.reqLabel)
		}
	}

	// A devcontainer template gets its built-in sizing only while all four fields
	// are blank (see buildResources in internal/providers/workspace/kube). Setting
	// *any* one of them skips that branch entirely, which drops two things at once:
	// the field left blank gets no request, and the 5Gi ephemeral-storage
	// reservation disappears — the one that stops a runaway layer extraction
	// filling a node's disk and evicting unrelated pods. Nothing downstream
	// complains, so requiring CPU and memory together is the only place to catch
	// it. The all-blank restore path stays open.
	if isDevcontainer {
		anySet := t.CPU != "" || t.Memory != "" || t.CPULimit != "" || t.MemoryLimit != ""
		if anySet && (t.CPU == "" || t.Memory == "") {
			return fmt.Errorf("this is a devcontainer template: set CPU and Memory together, or leave all four blank for the built-in 500m CPU / 2Gi memory")
		}
	}
	return nil
}

// withTemplateResources returns a copy of templates with the named one's
// CPU/memory fields set to res, and reports whether that template exists. It
// replaces the slice rather than writing through it for the same reason
// withTemplateDraft does: sanitized job copies alias the slice and are encoded
// outside the job lock, so writing to an element in place is a data race.
func withTemplateResources(templates []WorkspaceTemplate, name string, res templateResources) ([]WorkspaceTemplate, bool) {
	next := make([]WorkspaceTemplate, len(templates))
	copy(next, templates)
	for i := range next {
		if next[i].Name == name {
			next[i].CPU = res.CPU
			next[i].Memory = res.Memory
			next[i].CPULimit = res.CPULimit
			next[i].MemoryLimit = res.MemoryLimit
			return next, true
		}
	}
	return nil, false
}

// auditValue renders a blank resource field so an audit entry reads.
func auditValue(v string) string {
	if v == "" {
		return "(default)"
	}
	return v
}

// SetTemplateResources changes the CPU/memory requests and limits of one template
// of a completed lab (POST api/labs/{id}/templates/{name}/resources, form fields
// cpu, memory, cpu_limit, memory_limit; blank = unset). The new sizes apply to
// workspaces created afterwards and to the next devcontainer bake; running
// workspaces keep their size and are not restarted.
//
// Value errors answer 200 with an error toast, not 400: this form is driven by
// HTMX, which does not swap a non-2xx response, so a 400 would be invisible to
// the admin. Do not "fix" this to a 4xx.
func (h *Handler) SetTemplateResources(w http.ResponseWriter, r *http.Request) {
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
		// A toast, not a 404, for the reason in the doc comment above: this is the
		// one unknown-lab case an admin can actually reach, by leaving the page open
		// while the lab is deleted elsewhere. The 405 and 400 above stay as status
		// codes — neither is reachable from the form.
		writeToast(w, false, "That lab no longer exists. Reload the page.")
		return
	}

	// One read for the status and the template: the devcontainer flag decides a
	// validation rule below, so it has to be known before validating.
	var (
		status         JobStatus
		hasConfig      bool
		templateExists bool
		isDevcontainer bool
	)
	job.mu.RLock()
	status = job.Status
	if job.Config != nil {
		hasConfig = true
		for _, tmpl := range job.Config.WorkspaceTemplates {
			if tmpl.Name == templateName {
				templateExists = true
				isDevcontainer = tmpl.Devcontainer != nil && tmpl.Devcontainer.Enabled
				break
			}
		}
	}
	job.mu.RUnlock()

	// Completed only. SaveJob silently skips any status other than
	// completed/destroyed/failed, so an edit accepted while running would be lost
	// at restart; a failed lab is edited wholesale through RetryJobWithConfig.
	//
	// The gate is advisory, not a guarantee: the lock is released before the write
	// below, so a resize racing a destroy or recreate can still be applied in
	// memory and then dropped by SaveJob. The window is one admin clicking in two
	// tabs at once, and the loss is the resize, not the lab.
	if status != JobStatusCompleted {
		writeToast(w, false, "This lab is not ready yet.")
		return
	}
	if !hasConfig {
		log.Printf("SetTemplateResources: lab %s has no configuration", jobID)
		writeToast(w, false, "This lab has no configuration to change.")
		return
	}
	// Checked before validating so the "no such template" message wins over a
	// quantity complaint, and so a lab whose only template is the synthesized
	// "default" (GetWorkspaceTemplates) says something true rather than telling
	// the admin to reload a page that will look identical.
	if !templateExists {
		writeToast(w, false, fmt.Sprintf("This lab has no stored template called %s to resize.",
			template.HTMLEscapeString(templateName)))
		return
	}

	if err := h.parseForm(w, r, maxUploadSizeSmall); err != nil {
		log.Printf("SetTemplateResources: failed to parse form for lab %s: %v", jobID, err)
		writeToast(w, false, "Could not read the submitted form.")
		return
	}
	res, err := parseTemplateResourcesForm(r)
	if err != nil {
		log.Printf("SetTemplateResources: failed to read form for lab %s: %v", jobID, err)
		writeToast(w, false, "Could not read the submitted form.")
		return
	}
	if err := res.validate(isDevcontainer); err != nil {
		// Describes the admin's own typed value, not server internals.
		writeToast(w, false, template.HTMLEscapeString(err.Error()))
		return
	}

	found := false
	h.updateJobConfig(jobID, func(config *LabConfig) {
		next, ok := withTemplateResources(config.WorkspaceTemplates, templateName, res)
		if !ok {
			return
		}
		config.WorkspaceTemplates = next
		found = true
	})
	// Both were checked above; reaching either here means the lab changed under
	// us between that read and this write.
	if !found {
		writeToast(w, false, "That template is no longer on this lab. Reload the page.")
		return
	}
	// Off the response's critical path — see the comment on the SaveJob call in
	// UploadTemplateToLab for why this is safe to run async.
	go func() {
		if err := h.jobManager.SaveJob(jobID); err != nil {
			log.Printf("SetTemplateResources: failed to persist resources for lab %s: %v", jobID, err)
		}
	}()

	h.recordAudit(adminActor(r), "admin", "lab.template_resources", jobID,
		fmt.Sprintf("%s: cpu=%s memory=%s cpu_limit=%s memory_limit=%s", templateName,
			auditValue(res.CPU), auditValue(res.Memory), auditValue(res.CPULimit), auditValue(res.MemoryLimit)))

	writeToast(w, true, fmt.Sprintf("Saved. New workspaces on %s will use the new size; workspaces already running keep theirs.",
		template.HTMLEscapeString(templateName)))
}
