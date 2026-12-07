package server

import (
	"context"
	"easylab/ingress"
	"easylab/internal/providers/workspace"
	"log"
)

// labWorkspaceSettings carries the lab-level values a workspace needs alongside
// its template: the cluster's domain and issuer, the ingress it is published
// through, and the lab's baked images. Everything here comes from LabConfig
// rather than from the template, and callers read it under the job's lock.
type labWorkspaceSettings struct {
	labID             string
	domain            string
	dnsProvider       string
	clusterIssuerName string
	ingressClassName  string
	ingressNamespace  string
	ingressService    string
	bakedImages       map[string]BakedImage
}

// workspaceRequest is one workspace to bring up: which lab, which template, and
// who it belongs to.
type workspaceRequest struct {
	lab      labWorkspaceSettings
	template WorkspaceTemplate
	// owner is the sanitized name used in Kubernetes resource names, email the
	// address shown to an admin, and token the IDE password.
	owner string
	email string
	token string
}

// specFromTemplate flattens a template, plus the lab-level settings around it,
// into a workspace.Spec.
//
// Both the student request path (RequestWorkspace) and the admin trial path
// (TryTemplate) build their spec here, and that is the point: a template an
// admin trials has to produce the very workspace a student would get, so adding
// a field to WorkspaceTemplate must not be something one of the two paths can
// forget.
func specFromTemplate(req workspaceRequest) workspace.Spec {
	t := req.template
	lab := req.lab

	spec := workspace.Spec{
		LabID:       lab.labID,
		Owner:       req.owner,
		OwnerEmail:  req.email,
		Template:    t.Name,
		IDE:         t.IDE,
		Image:       t.Image,
		HomeDir:     t.HomeDir,
		GitRepo:     t.GitRepo,
		GitBranch:   t.GitBranch,
		GitFolder:   t.GitFolder,
		GitShallow:  t.GitShallow,
		CPU:         t.CPU,
		Memory:      t.Memory,
		CPULimit:    t.CPULimit,
		MemoryLimit: t.MemoryLimit,
		// DiskSize is passed through as-is: it sizes the volume but no longer
		// decides whether there is one. The backend provisions a PVC of its
		// default size when this is empty, and only an Ephemeral template opts
		// out — see workspaceDisk in the kube backend.
		DiskSize:         t.DiskSize,
		Ephemeral:        t.Ephemeral,
		StorageClass:     t.StorageClass,
		Env:              t.Env,
		NodeSelector:     t.NodeSelector,
		StartupScript:    t.StartupScript,
		DotfilesRepo:     t.DotfilesRepo,
		Extensions:       t.Extensions,
		VSCodeSettings:   t.VSCodeSettings,
		AutoRunTasks:     t.AutoRunTasks,
		Sidecars:         toWorkspaceSidecars(t.Sidecars),
		Mounts:           toWorkspaceMounts(t.Mounts),
		ImagePullSecrets: t.ImagePullSecrets,
		GitAuthSecret:    t.GitAuthSecret,
		Devcontainer:     toWorkspaceDevcontainer(t.Devcontainer),
		Domain:           lab.domain,
		ClusterIssuer:    lab.clusterIssuerName,
		Token:            req.token,
		IngressClass:     lab.ingressClassName,
		IngressNamespace: lab.ingressNamespace,
		IngressService:   lab.ingressService,
	}

	// A lab with a DNS provider got a wildcard certificate at provisioning: serve
	// every workspace from it rather than having each request its own. That keeps a
	// workshop clear of Let's Encrypt's 50-certificates-per-registered-domain weekly
	// limit and skips the ACME round trip, so workspaces are reachable over HTTPS as
	// soon as the pod is up. Without a DNS provider there is no wildcard certificate
	// (it needs a DNS-01 challenge), and ClusterIssuer above stays the fallback.
	if lab.dnsProvider != "" {
		spec.WildcardTLSSecret = ingress.WildcardTLSSecretName
	}

	return spec
}

// ensureWorkspaceFromTemplate builds the spec for one workspace and brings it
// up, resolving the template's devcontainer build the same way for every caller.
// It bounds how many of these run at once, and is idempotent through
// EnsureWorkspace: asking again for a workspace that exists returns that one.
func (h *Handler) ensureWorkspaceFromTemplate(ctx context.Context, backend workspace.Backend, req workspaceRequest) (workspace.Workspace, error) {
	spec := specFromTemplate(req)
	labID := req.lab.labID

	// Let the IDE show whoever works in this workspace the messages their admin
	// sends the lab, in the tab they actually work in. Best-effort: a workspace
	// that has nowhere to poll is created exactly as before, and a student still
	// sees the messages on the portal pages.
	if notifyURL, notifyToken := h.workspaceNotifyAccess(labID, req.email); notifyURL != "" {
		spec.NotifyURL = notifyURL
		spec.NotifyToken = notifyToken
	}

	if baked, ok := req.lab.bakedImages[req.template.Name]; spec.Devcontainer != nil && ok {
		// A template with a successful pre-bake skips the build entirely — every
		// workspace just pulls the baked image, no envbuilder, no in-cluster-cache
		// auto-provisioning below.
		spec.Devcontainer.PrebuiltImage = baked.Image
		spec.Devcontainer.RemoteUser = baked.RemoteUser
		spec.Devcontainer.PrebuiltRepo = baked.RepoBaked
	} else if spec.Devcontainer != nil && req.template.Devcontainer.UseInClusterCache && spec.Devcontainer.CacheRepo == "" {
		// An in-cluster registry can stand in for the external one a devcontainer
		// template's cache_repo would otherwise have to name — only when the
		// template opted in and left cache_repo blank; an explicit cache_repo
		// always wins. Best-effort: on failure, fall through and let
		// EnsureWorkspace fail with today's clear "cache repo empty" outcome
		// rather than silently starting the build without a cache.
		if rc, ok := backend.(workspace.RegistryCacheProvider); ok {
			if repo, err := rc.EnsureBuildCache(ctx); err != nil {
				log.Printf("Failed to provision in-cluster registry cache for lab %s: %v", labID, err)
			} else {
				spec.Devcontainer.CacheRepo = repo
				spec.Devcontainer.Insecure = true
			}
		}
	}

	// Bound concurrent workspace-creation calls: EnsureWorkspace makes several
	// sequential Kubernetes API calls, so an unbounded burst of students starting
	// workspaces at once could otherwise hit the cluster's API server all
	// simultaneously. This smooths it into a steady rate instead.
	h.workspaceCreateSem <- struct{}{}
	ws, err := backend.EnsureWorkspace(ctx, spec)
	<-h.workspaceCreateSem
	return ws, err
}
