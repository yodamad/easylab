package server

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// JobStatus represents the current status of a Pulumi job
type JobStatus string

const (
	JobStatusPending         JobStatus = "pending"
	JobStatusRunning         JobStatus = "running"
	JobStatusCompleted       JobStatus = "completed"
	JobStatusFailed          JobStatus = "failed"
	JobStatusDryRunCompleted JobStatus = "dry-run-completed"
	JobStatusDestroyed       JobStatus = "destroyed"
)

// CleanupEvent records a single automatic workspace cleanup run.
type CleanupEvent struct {
	At    time.Time `json:"at"`
	Count int       `json:"count"`
}

// WorkspaceDeletionRetry tracks failed auto-deletion attempts for a single workspace.
type WorkspaceDeletionRetry struct {
	WorkspaceID   string    `json:"workspace_id"`
	WorkspaceName string    `json:"workspace_name"`
	Attempts      int       `json:"attempts"`
	LastAttempt   time.Time `json:"last_attempt"`
	GiveUp        bool      `json:"give_up"`
}

// WorkspaceSnapshot records the total workspace count observed at a point in time.
type WorkspaceSnapshot struct {
	At    time.Time `json:"at"`
	Count int       `json:"count"`
}

// Workspace event actions recorded on a job's WorkspaceEvents history.
const (
	WorkspaceEventCreated = "created"
	WorkspaceEventDeleted = "deleted"
)

// WorkspaceEvent records a workspace being created or deleted, so the admin UI
// can show who owned a workspace and when — even after it disappears from the
// live cluster list. Workspaces are not soft-deleted: once removed from
// Kubernetes there is nothing left for ListWorkspaces to report.
type WorkspaceEvent struct {
	At            time.Time `json:"at"`
	Action        string    `json:"action"` // WorkspaceEventCreated | WorkspaceEventDeleted
	WorkspaceID   string    `json:"workspace_id"`
	WorkspaceName string    `json:"workspace_name"`
	Owner         string    `json:"owner"`
	Template      string    `json:"template,omitempty"`
}

// WorkspaceAccess records the latest time an admin (teacher) opened a student's
// workspace, so the student portal can tell the owner about it. Owner is the
// workspace's sanitized owner username, kept so the student endpoint can
// authorize the lookup without a round-trip to the cluster.
type WorkspaceAccess struct {
	At    time.Time `json:"at"`
	Owner string    `json:"owner"`
}

// Job represents a Pulumi execution job
type Job struct {
	ID         string     `json:"id"`
	Status     JobStatus  `json:"status"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	Output     []string   `json:"output"`
	Error      string     `json:"error,omitempty"`
	Config     *LabConfig `json:"config,omitempty"`
	Kubeconfig string     `json:"kubeconfig,omitempty"`
	// CleanupEvents/WorkspaceSnapshots/DeletionRetries/WorkspaceEvents feed the
	// stats dashboard and the background workspace cleanup loop.
	CleanupEvents      []CleanupEvent                     `json:"cleanup_events,omitempty"`
	WorkspaceSnapshots []WorkspaceSnapshot                `json:"workspace_snapshots,omitempty"`
	DeletionRetries    map[string]*WorkspaceDeletionRetry `json:"deletion_retries,omitempty"`
	WorkspaceEvents    []WorkspaceEvent                   `json:"workspace_events,omitempty"`
	// WorkspaceAccesses holds the latest admin open of each live workspace, keyed
	// by workspace ID. Kept apart from WorkspaceEvents, whose consumers (history,
	// stats) only know creations and deletions.
	WorkspaceAccesses map[string]WorkspaceAccess `json:"workspace_accesses,omitempty"`
	// Notifications holds the messages an admin sent this lab's students that have
	// not expired yet (see notifications.go). Short-lived by design: entries are
	// pruned on every write rather than kept as history.
	Notifications []StudentNotification `json:"notifications,omitempty"`
	// HelpRequests holds this lab's students who are currently waiting for help
	// (see help.go). Like Notifications it is a queue and not a history: a request
	// is removed once it is dealt with, and entries are pruned on every write.
	HelpRequests []HelpRequest `json:"help_requests,omitempty"`
	// NotifySecret signs the tokens a student's workspace uses to read its own
	// notifications from inside the IDE, where there is no session cookie (see
	// notifyToken). Generated the first time a workspace needs one; encrypted at
	// rest and never exposed, like PortalBrokerSecret.
	NotifySecret string `json:"notify_secret,omitempty"`
	// PortalBrokerSecret signs the sign-in assertions this instance hands the lab's
	// in-lab student portal (see broker.go). Generated the first time the portal is
	// deployed; encrypted at rest and never exposed, like Kubeconfig.
	PortalBrokerSecret string       `json:"portal_broker_secret,omitempty"`
	mu                 sync.RWMutex `json:"-"`
	// saveMu serializes SaveJob's disk writes for this job. Without it, many
	// students creating workspaces in the same lab at once can call SaveJob
	// concurrently, all racing on the same tmp/final file path — whichever write
	// lands last silently discards the others' persisted WorkspaceEvents.
	saveMu sync.Mutex `json:"-"`
}

// WorkspaceTemplate defines a selectable workspace flavor for a lab: the IDE
// base, container image, an optional git repo cloned on first start, resource
// sizing, and environment provisioning (startup script, dotfiles, extensions,
// sidecars, and ConfigMap/Secret mounts) applied to the student's pod.
type WorkspaceTemplate struct {
	Name string `json:"name"`
	// Description is a free-text, human-readable summary of what the template provides.
	Description string `json:"description,omitempty"`
	// ResourceLink is an optional http(s) URL to the template's slides or
	// website, shown to students on the portal next to the template.
	ResourceLink string `json:"resource_link,omitempty"`
	// Slides builds a SliDesk deck from a git repo and serves it in the lab's own
	// cluster, instead of the workshop author hosting it themselves and pasting
	// the address into ResourceLink. When it is set and the deck is up, the
	// template's effective resource link is that URL — see EffectiveResourceLink.
	Slides    *SlidesConfig `json:"slides,omitempty"`
	Image     string        `json:"image,omitempty"`
	GitRepo   string        `json:"git_repo,omitempty"`
	GitBranch string        `json:"git_branch,omitempty"`
	GitFolder string        `json:"git_folder,omitempty"`
	// GitShallow clones GitRepo with --depth 1: only the tip commit, so a large
	// workshop repo is ready much sooner, at the cost of the student having no git
	// history (no log, blame or checkout of older commits). Opt-in for that reason.
	GitShallow bool   `json:"git_shallow,omitempty"`
	CPU        string `json:"cpu,omitempty"`
	Memory     string `json:"memory,omitempty"`
	// CPULimit/MemoryLimit override the pod's resource limit independently of
	// CPU/Memory (the request); left blank, the limit equals the request, same
	// as before these fields existed.
	CPULimit    string            `json:"cpu_limit,omitempty"`
	MemoryLimit string            `json:"memory_limit,omitempty"`
	DiskSize    string            `json:"disk_size,omitempty"`
	Env         map[string]string `json:"env,omitempty"`

	// Draft hides the template from students: it is not offered in the student
	// portal and no student can request a workspace on it. An admin can still
	// launch a trial workspace on it from the lab page to validate it, and
	// publishes it once satisfied.
	//
	// Unlike LabConfig.DisabledTemplates this lives on the template itself. That
	// is deliberate and the distinction is the point: "closed to new students" is
	// operational state belonging to one lab, whereas "not yet validated" is a
	// property of the definition — so it travels with a YAML export and with a
	// promoted copy, and a template promoted into another lab arrives
	// unvalidated there too.
	Draft bool `json:"draft,omitempty"`

	// Ephemeral opts the workspace out of its persistent volume: the student's
	// files live in an EmptyDir and are lost whenever the pod is rescheduled.
	// Persistence is the default, so this is the only way to get the old
	// throwaway behaviour — worth it for demo labs, or where a cloud's per-node
	// volume attach limit matters more than the data does.
	Ephemeral bool `json:"ephemeral,omitempty"`
	// StorageClass overrides the cluster's default StorageClass for the workspace
	// PVC. Left empty the default is used, which is right on OVHcloud (Cinder) and
	// AKS (Azure Disk) — both network-attached. Set it on a BYO cluster whose
	// default provisioner is node-local (local-path, hostPath), where the volume
	// would otherwise be pinned to one node and lost on a reschedule anyway.
	StorageClass string `json:"storage_class,omitempty"`

	// IDE selects the workspace IDE base: "code-server" (the default, so this is
	// normally left empty) or "openchamber" for an AI-agent lab, which requires
	// Image and rejects the VS Code-specific keys below. The retired "openvscode"
	// value is still accepted from older labs and normalized away.
	IDE string `json:"ide,omitempty"`
	// HomeDir names the home directory inside Image. It only applies to an IDE
	// with no official image, where the home is a property of whichever image the
	// lab brings rather than of EasyLab: "openchamber" defaults to upstream's
	// /home/openchamber, and an image built on another base (the node image keeps
	// /home/node) needs this set to match, or the IDE's own state lands outside
	// the persistent volume. The workshop repo is cloned to <home_dir>/project.
	HomeDir string `json:"home_dir,omitempty"`
	// StartupScript runs (best-effort) in the workspace container before the IDE
	// starts — install tools, configure the shell, run a bootstrap.
	StartupScript string `json:"startup_script,omitempty"`
	// DotfilesRepo is cloned into ~/.dotfiles and its install script (if any) run.
	DotfilesRepo string `json:"dotfiles_repo,omitempty"`
	// Extensions are VS Code extension IDs (or .vsix URLs) installed on start.
	Extensions []string `json:"extensions,omitempty"`
	// VSCodeSettings are VS Code settings.json entries written to the IDE's user
	// settings on the workspace's first start (skipped once the file exists, so a
	// student's own changes are kept). Filled from a devcontainer's
	// customizations.vscode.settings at import, or set in the template YAML.
	VSCodeSettings map[string]any `json:"vscode_settings,omitempty"`
	// AutoRunTasks makes the workshop repo's folder-open tasks (.vscode/tasks.json
	// with "runOn": "folderOpen") run as soon as the student's IDE opens. It takes
	// both of the steps VS Code requires for that, which is why it is one option
	// rather than two: the IDE is started with --disable-workspace-trust, and
	// task.allowAutomaticTasks is seeded to "on". Automatic tasks never run in an
	// untrusted workspace whatever that setting says, so the setting alone would do
	// nothing. The consequence of the pair is worth stating: the flag turns trust
	// off for the whole IDE session, so every folder in that workspace — including
	// one the student clones later — runs its own tasks without anyone being asked
	// to trust its authors. Opt-in for that reason, and VS Code-only (see
	// validateIDEFeatures).
	AutoRunTasks bool `json:"auto_run_tasks,omitempty"`
	// Sidecars are additional containers in the workspace pod (e.g. a database),
	// reachable from the IDE at localhost:<port>.
	Sidecars []WorkspaceSidecar `json:"sidecars,omitempty"`
	// Mounts mount existing ConfigMaps/Secrets (in the workspace namespace) into
	// the workspace container.
	Mounts []WorkspaceMount `json:"mounts,omitempty"`
	// ImagePullSecrets name existing kubernetes.io/dockerconfigjson Secrets in the
	// workspace namespace that the kubelet uses to pull this template's images —
	// the workspace image, the sidecars and the init containers alike. References
	// rather than inline credentials, so no secret material is stored in the lab
	// config or leaves through the templates export.
	//
	// The devcontainer build pulls its base and fallback images from inside the pod
	// rather than through the kubelet, so those are covered by
	// devcontainer.registry_auth_secret, not by this.
	ImagePullSecrets []string `json:"image_pull_secrets,omitempty"`
	// GitAuthSecret names an existing kubernetes.io/basic-auth Secret (username +
	// password keys) in the workspace namespace, used to clone a private GitRepo
	// over HTTPS. The credentials are injected by reference, so the token reaches
	// git without ever appearing in the Deployment.
	//
	// It is read by the clone step only, never by the IDE container: the student
	// has a shell there, and the workshop author's token must not be in it.
	GitAuthSecret string `json:"git_auth_secret,omitempty"`
	// Devcontainer builds the workspace image from the workshop repo's
	// devcontainer.json instead of using Image. Requires GitRepo; conflicts with
	// Image.
	Devcontainer *DevcontainerConfig `json:"devcontainer,omitempty"`
	// NodeSelector constrains this template's workspace pods to nodes matching
	// these labels (e.g. a dedicated workspace node pool, separate from where
	// EasyLab itself runs). Only meaningful when the target cluster's nodes carry
	// matching labels.
	NodeSelector map[string]string `json:"node_selector,omitempty"`
}

// DevcontainerConfig builds a workspace from a devcontainer.json (image or
// Dockerfile, plus features) rather than a fixed image. The build runs inside
// the student's pod on first start, so the layer cache is what keeps that start
// bearable — hence CacheRepo being required rather than optional.
//
// Note the division of labour: envbuilder reads image/build/features/containerEnv
// and the lifecycle commands straight from the repo, so none of those appear
// here. The surrounding WorkspaceTemplate covers what envbuilder ignores
// (Extensions, VSCodeSettings, CPU/Memory/DiskSize, GitFolder).
//
// By default devcontainer.json is read from the workshop repo
// (WorkspaceTemplate.GitRepo). ConfigRepo, when set, moves that read to a
// second, separately-cloned repo — for a devcontainer config shared or
// standardized across workshops, kept apart from the workshop content it builds.
type DevcontainerConfig struct {
	Enabled bool `json:"enabled,omitempty"`
	// Dir is the folder containing devcontainer.json: relative to the workshop
	// repo root when ConfigRepo is empty (default ".devcontainer"), or relative
	// to ConfigRepo's root when it is set.
	Dir string `json:"dir,omitempty"`
	// CacheRepo is the container registry image layers are cached in. Required
	// unless UseInClusterCache is set: without one every student's pod rebuilds
	// the devcontainer from scratch.
	CacheRepo string `json:"cache_repo,omitempty"`
	// UseInClusterCache, when true and CacheRepo is empty, provisions an
	// in-cluster registry as the devcontainer build cache instead of requiring
	// an external one. An explicit CacheRepo always takes priority over this.
	UseInClusterCache bool `json:"use_in_cluster_cache,omitempty"`
	// RegistryAuthSecret names an existing kubernetes.io/dockerconfigjson Secret
	// in the workspace namespace, used to authenticate every registry operation the
	// build makes from inside the pod: pulling the devcontainer's base image and
	// FallbackImage, and pulling and pushing CacheRepo. It is a reference rather
	// than inline credentials so no secret material is stored in the lab config or
	// leaves through the templates export.
	//
	// Distinct from the template's ImagePullSecrets, which cover the images the
	// kubelet pulls (the workspace image, sidecars, init containers). The two are
	// not interchangeable: the build pulls with its own credentials, not the
	// kubelet's.
	RegistryAuthSecret string `json:"registry_auth_secret,omitempty"`
	// FallbackImage is used when the devcontainer declares neither an image nor a
	// Dockerfile (features-only). A failed build is not fallen back to: it fails
	// the workspace rather than handing the student an environment missing its tools.
	FallbackImage string `json:"fallback_image,omitempty"`
	// Insecure bypasses TLS verification when cloning and pulling from registries.
	Insecure bool `json:"insecure,omitempty"`
	// ConfigRepo, when set, names a git repo cloned separately from GitRepo and is
	// where devcontainer.json (and any Dockerfile/build context it references) is
	// read from instead of GitRepo.
	ConfigRepo string `json:"config_repo,omitempty"`
	// ConfigBranch is the branch to clone from ConfigRepo (default branch when
	// empty). Ignored when ConfigRepo is empty.
	ConfigBranch string `json:"config_branch,omitempty"`
	// ConfigAuthSecret names an existing kubernetes.io/basic-auth Secret in the
	// workspace namespace, used to clone a private ConfigRepo over HTTPS — like
	// GitAuthSecret, but for ConfigRepo. Ignored when ConfigRepo is empty.
	ConfigAuthSecret string `json:"config_auth_secret,omitempty"`
}

// SlidesConfig points a workspace template at a git repository holding a SliDesk
// deck (https://slidesk.dev). EasyLab clones it in the lab's cluster, exports it
// with `slidesk save`, and serves the static result at slides-<template>.<domain>.
//
// It is deliberately separate from ResourceLink rather than overwriting it: the
// admin's own pasted link stays exactly what they typed, so the templates YAML
// still round-trips, and URL is output the admin cannot set.
type SlidesConfig struct {
	// Repo is cloned inside the lab's cluster, not by the EasyLab server, so it
	// follows the same rules as GitRepo — ssh:// included — and is validated with
	// validateURL rather than the hardened validateServerFetchURL.
	Repo string `json:"repo,omitempty"`
	// Branch clones a single branch. Default branch when unset.
	Branch string `json:"branch,omitempty"`
	// Folder is the talk directory inside the repo: the one holding main.sdf or
	// main.md. Repo root when empty.
	Folder string `json:"folder,omitempty"`
	// AuthSecret names an existing kubernetes.io/basic-auth Secret in the
	// workspace namespace, used to clone a private Repo over HTTPS — like
	// GitAuthSecret, which it falls back to when empty.
	AuthSecret string `json:"auth_secret,omitempty"`
	// URL is where the built deck is served, filled in by EasyLab once it is up.
	// Output, not input: the templates YAML rejects an admin-supplied value.
	URL string `json:"url,omitempty"`
}

// EffectiveResourceLink returns the link students should be shown for this
// template: the admin's own pasted ResourceLink when there is one, else the URL of
// the deck EasyLab built for it. Precedence runs that way round because a pasted
// link is an explicit override of whatever EasyLab would have worked out.
//
// Every student-facing surface reads this rather than ResourceLink directly, which
// is what lets a built deck light up the existing "Slides" row, "Open slides"
// button and in-IDE item with no UI of its own.
func (t WorkspaceTemplate) EffectiveResourceLink() string {
	if link := strings.TrimSpace(t.ResourceLink); link != "" {
		return link
	}
	if t.Slides != nil {
		return strings.TrimSpace(t.Slides.URL)
	}
	return ""
}

// HasSlides reports whether this template asks EasyLab to build a deck for it.
func (t WorkspaceTemplate) HasSlides() bool {
	return t.Slides != nil && strings.TrimSpace(t.Slides.Repo) != ""
}

// BakedImage is a devcontainer template's most recent successful pre-bake — see
// LabConfig.BakedImages for why this lives there rather than on DevcontainerConfig.
type BakedImage struct {
	// Image is the pull ref a student workspace's kubelet-level pull uses: the
	// Ingress-exposed in-cluster registry host, or the template's external cache_repo
	// host when the bake destination was external.
	Image string `json:"image"`
	// RemoteUser is the devcontainer's declared remoteUser, read from the pushed
	// image's devcontainer.metadata label at bake time. envbuilder normally drops to
	// this user itself before running the init script; a baked workspace bypasses
	// envbuilder, so this is how that privilege drop is replicated. Empty means run
	// as the image's own default user (often root for a devcontainer base image).
	RemoteUser string `json:"remote_user,omitempty"`
	// RepoBaked reports that Image also carries a snapshot of the template's git repo,
	// so a workspace seeds its files from the image instead of cloning at start.
	// False for a bake recorded before repos were baked, which keeps the clone.
	RepoBaked bool      `json:"repo_baked,omitempty"`
	At        time.Time `json:"at"`
}

// WorkspaceSidecar is an additional container co-located in the workspace pod.
type WorkspaceSidecar struct {
	Name  string            `json:"name"`
	Image string            `json:"image"`
	Ports []int             `json:"ports,omitempty"`
	Env   map[string]string `json:"env,omitempty"`
	// Privileged runs the sidecar as a privileged container (required by
	// docker-in-docker). Use with care — a privileged container can escalate to
	// the node.
	Privileged bool `json:"privileged,omitempty"`
	// Capabilities are Linux capabilities added to the sidecar (e.g. "SYS_ADMIN"),
	// for less-than-privileged setups such as rootless docker-in-docker.
	Capabilities []string `json:"capabilities,omitempty"`
}

// WorkspaceMount mounts a ConfigMap or Secret into the workspace container.
type WorkspaceMount struct {
	Type string `json:"type"` // "configmap" | "secret"
	Name string `json:"name"` // ConfigMap/Secret name (must exist in the namespace)
	Path string `json:"path"` // mount path in the workspace container
}

// LabConfig holds all configuration values for a lab
type LabConfig struct {
	// Pulumi Stack Name
	StackName string `json:"stack_name"`

	// Description is a free-text, human-readable summary of the lab's purpose.
	Description string `json:"description,omitempty"`

	// Cloud Provider
	Provider string `json:"provider"` // "ovh", "aws", "azure", etc.

	// Bring Your Own Kubernetes cluster
	UseExistingCluster bool   `json:"use_existing_cluster"`
	ExternalKubeconfig string `json:"external_kubeconfig,omitempty"`
	// ClusterProfile is the name of the saved cluster profile ExternalKubeconfig
	// was copied from, when one was picked in the wizard. Informational: the lab
	// never reads the profile again.
	ClusterProfile string `json:"cluster_profile,omitempty"`

	// OVH Environment Variables (kept for backward compatibility)
	OvhApplicationKey    string `json:"ovh_application_key"`
	OvhApplicationSecret string `json:"ovh_application_secret"`
	OvhConsumerKey       string `json:"ovh_consumer_key"`
	OvhServiceName       string `json:"ovh_service_name"`

	// Network Configuration
	NetworkGatewayName        string `json:"network_gateway_name"`
	NetworkGatewayModel       string `json:"network_gateway_model"`
	NetworkPrivateNetworkName string `json:"network_private_network_name"`
	NetworkRegion             string `json:"network_region"`
	NetworkMask               string `json:"network_mask"`
	NetworkStartIP            string `json:"network_start_ip"`
	NetworkEndIP              string `json:"network_end_ip"`
	NetworkID                 string `json:"network_id,omitempty"`

	// Kubernetes Configuration
	K8sClusterName string `json:"k8s_cluster_name"`

	// Node Pool Configuration
	NodePoolName             string `json:"nodepool_name"`
	NodePoolFlavor           string `json:"nodepool_flavor"`
	NodePoolDesiredNodeCount int    `json:"nodepool_desired_node_count"`
	NodePoolMinNodeCount     int    `json:"nodepool_min_node_count"`
	NodePoolMaxNodeCount     int    `json:"nodepool_max_node_count"`

	// Workspace Configuration
	// WorkspaceNamespace is the Kubernetes namespace student workspaces are created in.
	WorkspaceNamespace     string              `json:"workspace_namespace,omitempty"`
	WorkspaceTemplates     []WorkspaceTemplate `json:"workspace_templates,omitempty"`
	WorkspaceLifetimeHours int                 `json:"workspace_lifetime_hours,omitempty"`
	LabDeletionDate        *time.Time          `json:"lab_deletion_date,omitempty"`
	// LabCloseDate closes the lab to new students at this date and time — the
	// scheduled form of Disabled below, and deliberately not a deletion: nothing
	// is destroyed, existing workspaces keep running and their owners keep access.
	// The cleanup pass that reaches it (closeScheduledLabs) sets Disabled and
	// clears this, so a spent schedule cannot undo a later reopen.
	LabCloseDate *time.Time `json:"lab_close_date,omitempty"`
	// WorkspaceIdleTimeoutMinutes pauses a workspace nobody has used for this long
	// (its files are kept and its owner resumes it from the student pages). 0
	// disables it; see minWorkspaceIdleTimeoutMinutes for the lower bound.
	WorkspaceIdleTimeoutMinutes int `json:"workspace_idle_timeout_minutes,omitempty"`

	// BakedImages records each devcontainer template's most recent successful
	// pre-bake, keyed by template name. Deliberately NOT part of WorkspaceTemplate/
	// DevcontainerConfig: those bridge through the YAML template editor and its
	// export/clone flow (workspace_yaml.go), and a baked image reference is derived,
	// lab-scoped runtime state (its registry path embeds this lab's ID) — carrying it
	// into a YAML export used to clone a *different* lab would point the clone at an
	// unreachable or wrong image.
	BakedImages map[string]BakedImage `json:"baked_images,omitempty"`

	// AutoBake pre-bakes every devcontainer template as soon as it can be: all of
	// them once the lab's cluster is up, and it is the default for a template added
	// later (which the "Add Template" drawer can override per addition). Off, a
	// template is only baked when an admin clicks "Bake image".
	AutoBake bool `json:"auto_bake,omitempty"`

	// Disabled closes the whole lab to new students: it is no longer offered in the
	// student portal and no new workspace can be requested on it. Students who
	// already own a workspace keep seeing the lab and keep using that workspace.
	Disabled bool `json:"disabled,omitempty"`
	// DisabledTemplates closes individual templates the same way, keyed by template
	// name. Like BakedImages above it is lab-scoped state and deliberately NOT part
	// of WorkspaceTemplate, so it never leaks into a YAML export or a cloned lab.
	// Writers replace the map rather than mutating it: sanitized job copies alias
	// it and are encoded outside the job lock.
	DisabledTemplates map[string]bool `json:"disabled_templates,omitempty"`

	// StudentPortal deploys a student portal dedicated to this lab inside the lab's
	// own cluster (see portal.go), next to the workspaces it hands out.
	StudentPortal bool `json:"student_portal,omitempty"`

	// StudentPortalPassword is the password students type on *this lab's* portal,
	// and StudentPortalPasswordHash is the form that portal compares against
	// (HashStudentPassword). One password per portal is the point: a password
	// leaked from one lab opens that lab and no other.
	//
	// Both are kept because neither alone does the job. The plaintext is what an
	// admin hands out, so the admin UI has to be able to show it again — the hash
	// cannot be reversed. The hash is stored rather than derived on demand because
	// bcrypt is salted: hashing afresh on each portal sync would produce a
	// different value every time, so portalConfigEqual would never match and
	// reconcilePortals would rewrite the lab's portal Secret on every five-minute
	// cleanup tick.
	//
	// Lab-scoped, like BakedImages and DisabledTemplates above, and deliberately
	// not part of WorkspaceTemplate: a password must never ride along into a YAML
	// template export or a cloned lab.
	//
	// Both are encrypted at rest by sanitizedCopy and blanked out of API
	// responses — a student must never read either from the labs list, and a
	// bcrypt hash is worth cracking offline.
	StudentPortalPassword     string `json:"student_portal_password,omitempty"`
	StudentPortalPasswordHash string `json:"student_portal_password_hash,omitempty"`

	// OVH Endpoint
	OvhEndpoint string `json:"ovh_endpoint"`

	// Azure credentials (for AKS provisioning)
	AzureClientID       string `json:"azure_client_id,omitempty"`
	AzureClientSecret   string `json:"azure_client_secret,omitempty"`
	AzureTenantID       string `json:"azure_tenant_id,omitempty"`
	AzureSubscriptionID string `json:"azure_subscription_id,omitempty"`
	AzureLocation       string `json:"azure_location,omitempty"`

	// HTTPS / ingress configuration. Domain is the lab's public domain, wired into
	// cert-manager + the Traefik ingress controller and used to build per-student
	// workspace URLs ("{workspace}.{Domain}"). WildcardDomain drives the wildcard
	// DNS A-record so per-student subdomains resolve.
	Domain         string `json:"domain,omitempty"`
	AcmeEmail      string `json:"acme_email,omitempty"`
	WildcardDomain string `json:"wildcard_domain,omitempty"`

	// Controls whether the ingress controller (Traefik) / cert-manager are
	// installed as part of the lab. Field/JSON-tag names predate the switch from
	// nginx to Traefik and are kept for backward compat with persisted jobs and
	// Pulumi stack config — they now gate the ingress controller generically.
	// nil means "install" (default, preserves backward compat for persisted jobs).
	// &false means "skip" (cluster already has it installed).
	InstallNginxIngress     *bool  `json:"install_nginx_ingress,omitempty"`
	NginxIngressNamespace   string `json:"nginx_ingress_namespace,omitempty"`
	NginxIngressServiceName string `json:"nginx_ingress_service_name,omitempty"`
	InstallCertManager      *bool  `json:"install_cert_manager,omitempty"`
	CertManagerNamespace    string `json:"cert_manager_namespace,omitempty"`

	// IngressClassName is the IngressClass workspace, portal and registry Ingresses
	// are served by. Empty means "traefik", which is what EasyLab installs on a
	// cluster it provisions itself — so this only matters when reusing an ingress
	// controller on an existing cluster, where the class can be anything (nginx,
	// haproxy, a cloud ALB) and an Ingress naming the wrong one is silently ignored.
	//
	// Read only by the client-go path (the workspace backend), deliberately not
	// emitted as Pulumi stack config: on the provisioning path EasyLab installs
	// Traefik itself, so the class is "traefik" by construction there.
	IngressClassName string `json:"ingress_class_name,omitempty"`

	// ClusterIssuerName overrides the cert-manager ClusterIssuer name EasyLab
	// creates and requests certificates from (default "letsencrypt-prod", see
	// utils.DefaultClusterIssuerName). Only meaningful when reusing an existing
	// cert-manager whose ClusterIssuer was already created under a different name
	// — most commonly alongside DNSAlreadyConfigured below, since in that case
	// EasyLab never creates its own ClusterIssuer and must match the existing one
	// exactly, or certificate requests stall forever with no issuer to fulfill them.
	ClusterIssuerName string `json:"cluster_issuer_name,omitempty"`

	// TraefikNodeSelector/CertManagerNodeSelector pin the Traefik and
	// cert-manager controller pods to nodes carrying these labels. Only
	// meaningful when the respective component is installed (not reused from
	// an existing cluster install).
	TraefikNodeSelector     map[string]string `json:"traefik_node_selector,omitempty"`
	CertManagerNodeSelector map[string]string `json:"cert_manager_node_selector,omitempty"`

	// DNS provider for automated A-record creation and DNS-01 cert issuance
	DNSProvider    string            `json:"dns_provider,omitempty"`
	DNSZone        string            `json:"dns_zone,omitempty"`
	DNSCredentials map[string]string `json:"dns_credentials,omitempty"`
	// DNSProfile is the name of the saved DNS profile DNSCredentials were copied
	// from, when one was picked in the wizard. Informational: the lab never reads
	// the profile again.
	DNSProfile string `json:"dns_profile,omitempty"`

	// UseExternalDNS swaps the wildcard A record for ExternalDNS, which watches the
	// workspace ingresses and maintains one record per workspace. For zones where a
	// wildcard record is not available. Requires DNSProvider.
	UseExternalDNS bool `json:"use_external_dns,omitempty"`

	// DNSAlreadyConfigured skips creating the ClusterIssuer, DNS-01 webhook, and
	// DNS credential secret, reusing the ones an earlier lab already created on
	// this same cert-manager. This lab's own A-records are still created. Only
	// meaningful with DNSProvider set and cert-manager not being freshly installed.
	//
	// Reusing the ClusterIssuer reuses the credentials behind it, since one issuer
	// carries one solver with one secret reference. Where those credentials cannot
	// write this lab's zone, use DNSOwnIssuer instead.
	DNSAlreadyConfigured bool `json:"dns_already_configured,omitempty"`

	// DNSOwnIssuer gives this lab its own DNS credential secret and its own
	// ClusterIssuer, while reusing the DNS-01 solver webhook already installed on
	// the cluster. It is what lets two labs whose zones need different provider
	// credentials share one cluster. Mutually exclusive with
	// DNSAlreadyConfigured, which reuses the existing issuer wholesale.
	DNSOwnIssuer bool `json:"dns_own_issuer,omitempty"`

	// DNSCredentialSecretName names this lab's own DNS credential secret, set
	// alongside DNSOwnIssuer. Empty means the shared, provider-wide default,
	// which is what every lab predating per-lab issuers uses.
	DNSCredentialSecretName string `json:"dns_credential_secret_name,omitempty"`

	// DNSIssuerScope is utils.DNSIssuerScopeNamespace for a lab whose DNS-01
	// Issuer, credential Secret and webhook grant live in its own workspace
	// namespace. Set once, at creation, for labs that picked "Set it up for me";
	// never derived from the edit form, because switching an existing lab over
	// would delete the ClusterIssuer other labs may request certificates from.
	DNSIssuerScope string `json:"dns_issuer_scope,omitempty"`
}

// GetWorkspaceTemplates returns the lab's workspace templates. When none are
// configured it returns a single default code-server template so every lab is
// usable out of the box.
func (c *LabConfig) GetWorkspaceTemplates() []WorkspaceTemplate {
	if len(c.WorkspaceTemplates) > 0 {
		return c.WorkspaceTemplates
	}
	return []WorkspaceTemplate{{Name: "default"}}
}

// IsTemplateDisabled reports whether the named template is closed to new
// students. It does not account for the lab-wide Disabled flag.
func (c *LabConfig) IsTemplateDisabled(name string) bool {
	if c == nil {
		return false
	}
	return c.DisabledTemplates[name]
}

// IsClosed reports whether the lab is closed to new students, either because an
// admin closed it (Disabled) or because its scheduled close date has passed
// (LabCloseDate). Everything that turns a student away reads this rather than
// Disabled alone: the pass that materializes a scheduled close only runs every
// few minutes (closeScheduledLabs), and no student should be handed a workspace
// in that gap.
func (c *LabConfig) IsClosed() bool {
	if c == nil {
		return false
	}
	return c.Disabled || c.isCloseDue(time.Now())
}

// isCloseDue reports whether the lab has a scheduled close date that now has
// reached. It ignores Disabled: callers that need "closed either way" use
// IsClosed.
func (c *LabConfig) isCloseDue(now time.Time) bool {
	if c == nil || c.LabCloseDate == nil {
		return false
	}
	return !now.Before(*c.LabCloseDate)
}

// JobManager manages Pulumi execution jobs
type JobManager struct {
	jobs    map[string]*Job
	dataDir string
	mu      sync.RWMutex
	archive *StatsArchive
	// workspaceEventSink, when set, receives workspace events instead of the job's
	// own history. An in-lab student portal sets it: its jobs are a read-only
	// mirror of the admin's, so what happens there is reported back rather than
	// kept (see portal_runtime.go).
	workspaceEventSink func(labID string, event WorkspaceEvent)
}

// NewJobManager creates a new job manager with optional data directory for persistence
func NewJobManager(dataDir string) *JobManager {
	jm := &JobManager{
		jobs:    make(map[string]*Job),
		dataDir: dataDir,
		archive: NewStatsArchive(dataDir),
	}

	// Job loading is now done asynchronously after server starts
	// See cmd/server/main.go for the async LoadJobs() call

	return jm
}

// CreateJob creates a new job and returns its ID
func (jm *JobManager) CreateJob(config *LabConfig) string {
	if jm == nil {
		return ""
	}
	jm.mu.Lock()
	defer jm.mu.Unlock()

	now := time.Now()
	jobID := "job-" + uuid.New().String()
	job := &Job{
		ID:              jobID,
		Status:          JobStatusPending,
		CreatedAt:       now,
		UpdatedAt:       now,
		Output:          []string{},
		Config:          config,
		DeletionRetries: make(map[string]*WorkspaceDeletionRetry),
	}

	jm.jobs[jobID] = job
	return jobID
}

// GetJob retrieves a job by ID
func (jm *JobManager) GetJob(id string) (*Job, bool) {
	if jm == nil {
		return nil, false
	}
	jm.mu.RLock()
	defer jm.mu.RUnlock()

	job, exists := jm.jobs[id]
	return job, exists
}

// UpdateJobStatus updates the status of a job
func (jm *JobManager) UpdateJobStatus(id string, status JobStatus) error {
	if jm == nil {
		return fmt.Errorf("job manager is nil")
	}
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("job %s not found", id)
	}

	job.mu.Lock()
	defer job.mu.Unlock()

	job.Status = status
	job.UpdatedAt = time.Now()
	return nil
}

// AppendOutput appends output to a job
func (jm *JobManager) AppendOutput(id string, line string) error {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("job %s not found", id)
	}

	job.mu.Lock()
	defer job.mu.Unlock()

	job.Output = append(job.Output, line)
	job.UpdatedAt = time.Now()
	return nil
}

// SetError sets an error message on a job
func (jm *JobManager) SetError(id string, err error) error {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("job %s not found", id)
	}

	job.mu.Lock()
	defer job.mu.Unlock()

	job.Error = err.Error()
	job.Status = JobStatusFailed
	job.UpdatedAt = time.Now()
	return nil
}

// SetKubeconfig sets the kubeconfig for a job
func (jm *JobManager) SetKubeconfig(id string, kubeconfig string) error {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("job %s not found", id)
	}

	job.mu.Lock()
	defer job.mu.Unlock()

	job.Kubeconfig = kubeconfig
	job.UpdatedAt = time.Now()
	return nil
}

// defaultWorkspaceNamespace is the namespace student workspaces live in when a
// lab does not specify one. It matches kube.DefaultNamespace.
const defaultWorkspaceNamespace = "workshops"

// workspaceNamespace returns the effective Kubernetes namespace student
// workspaces live in for this job, falling back to the default when unset.
// Must be called with the job at least read-locked (or on a detached copy).
func (j *Job) workspaceNamespace() string {
	if j.Config != nil && j.Config.WorkspaceNamespace != "" {
		return j.Config.WorkspaceNamespace
	}
	return defaultWorkspaceNamespace
}

// RecordCleanupEvent appends an auto-cleanup event to a job.
func (jm *JobManager) RecordCleanupEvent(id string, count int) error {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()
	if !exists {
		return fmt.Errorf("job %s not found", id)
	}
	job.mu.Lock()
	job.CleanupEvents = append(job.CleanupEvents, CleanupEvent{At: time.Now(), Count: count})
	job.UpdatedAt = time.Now()
	job.mu.Unlock()
	return nil
}

// RecordWorkspaceSnapshot appends the observed workspace count for a job.
func (jm *JobManager) RecordWorkspaceSnapshot(id string, count int) error {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()
	if !exists {
		return fmt.Errorf("job %s not found", id)
	}
	job.mu.Lock()
	job.WorkspaceSnapshots = append(job.WorkspaceSnapshots, WorkspaceSnapshot{At: time.Now(), Count: count})
	job.mu.Unlock()
	return nil
}

// RecordWorkspaceEvent appends a workspace creation/deletion event to a job's
// history, so the admin UI can show who owned a workspace after it disappears
// from the live cluster list.
func (jm *JobManager) RecordWorkspaceEvent(id, action, workspaceID, workspaceName, owner, template string) error {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()
	if !exists {
		return fmt.Errorf("job %s not found", id)
	}
	event := WorkspaceEvent{
		At:            time.Now(),
		Action:        action,
		WorkspaceID:   workspaceID,
		WorkspaceName: workspaceName,
		Owner:         owner,
		Template:      template,
	}
	job.mu.Lock()
	if jm.workspaceEventSink != nil {
		jm.workspaceEventSink(id, event)
	} else {
		job.WorkspaceEvents = append(job.WorkspaceEvents, event)
	}
	// Workspace names are deterministic, so a workspace recreated after this
	// deletion would otherwise inherit the previous one's access record.
	if action == WorkspaceEventDeleted {
		delete(job.WorkspaceAccesses, workspaceID)
	}
	job.UpdatedAt = time.Now()
	job.mu.Unlock()
	return nil
}

// ImportWorkspaceEvent adds an event that happened elsewhere — in the lab's own
// student portal — to the job's history, keeping the time it happened at. It
// reports false, without adding anything, for an event already in the history:
// the portal's outbox is delivered at least once.
func (jm *JobManager) ImportWorkspaceEvent(id string, event WorkspaceEvent) (bool, error) {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()
	if !exists {
		return false, fmt.Errorf("job %s not found", id)
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	for _, e := range job.WorkspaceEvents {
		if e.At.Equal(event.At) && e.Action == event.Action && e.WorkspaceID == event.WorkspaceID {
			return false, nil
		}
	}
	job.WorkspaceEvents = append(job.WorkspaceEvents, event)
	if event.Action == WorkspaceEventDeleted {
		delete(job.WorkspaceAccesses, event.WorkspaceID)
	}
	job.UpdatedAt = time.Now()
	return true, nil
}

// RecordWorkspaceAccess stores the time an admin opened a workspace, replacing
// any earlier access recorded for it.
func (jm *JobManager) RecordWorkspaceAccess(id, workspaceID, owner string) error {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()
	if !exists {
		return fmt.Errorf("job %s not found", id)
	}
	job.mu.Lock()
	if job.WorkspaceAccesses == nil {
		job.WorkspaceAccesses = make(map[string]WorkspaceAccess)
	}
	job.WorkspaceAccesses[workspaceID] = WorkspaceAccess{At: time.Now(), Owner: owner}
	job.mu.Unlock()
	return nil
}

// GetWorkspaceAccess returns the latest admin open recorded for a workspace, and
// whether there is one.
func (jm *JobManager) GetWorkspaceAccess(id, workspaceID string) (WorkspaceAccess, bool) {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()
	if !exists {
		return WorkspaceAccess{}, false
	}
	job.mu.RLock()
	access, ok := job.WorkspaceAccesses[workspaceID]
	job.mu.RUnlock()
	return access, ok
}

// ResetJobForRetry resets a failed job to pending status for retry
func (jm *JobManager) ResetJobForRetry(id string) error {
	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("job %s not found", id)
	}

	job.mu.Lock()
	defer job.mu.Unlock()

	// Only allow retry for failed jobs
	if job.Status != JobStatusFailed {
		return fmt.Errorf("job %s is not in failed status (current status: %s)", id, job.Status)
	}

	// Reset job state
	job.Status = JobStatusPending
	job.Error = ""
	job.Output = []string{} // Clear previous output
	job.UpdatedAt = time.Now()

	return nil
}

// sanitizedCopy returns a copy of the job safe to persist or expose outside the
// running process. Provider API credentials (OVH/Azure) are always stripped —
// they are re-fetched from the in-memory CredentialsManager when a Pulumi
// operation needs them. The remaining secrets that must survive a restart
// (kubeconfigs and DNS credentials) are encrypted when encryptSecrets is true
// (on-disk persistence) and blanked when false (API responses). The receiver and
// its config are not mutated.
//
// Callers must hold j.mu (a read lock is sufficient); slices/maps are shared by
// reference and only read, so the copy must be marshalled before the lock is
// released.
func (j *Job) sanitizedCopy(encryptSecrets bool) (*Job, error) {
	// Build field-by-field rather than dereferencing j so the embedded mutex is
	// not copied (go vet copylocks).
	cp := &Job{
		ID:                 j.ID,
		Status:             j.Status,
		CreatedAt:          j.CreatedAt,
		UpdatedAt:          j.UpdatedAt,
		Output:             j.Output,
		Error:              j.Error,
		CleanupEvents:      j.CleanupEvents,
		WorkspaceSnapshots: j.WorkspaceSnapshots,
		DeletionRetries:    j.DeletionRetries,
		WorkspaceEvents:    j.WorkspaceEvents,
	}
	// Persisted, but left out of API responses: a student only learns about
	// accesses to their own workspace, through WorkspaceTeacherAccess, and about
	// the notifications addressed to them, through StudentNotifications.
	if encryptSecrets {
		cp.WorkspaceAccesses = j.WorkspaceAccesses
		cp.Notifications = j.Notifications
		cp.HelpRequests = j.HelpRequests
	}

	// atRest encrypts when persisting and blanks when exposing via the API.
	atRest := func(s string) (string, error) {
		if !encryptSecrets {
			return "", nil
		}
		return encryptSecret(s)
	}

	kc, err := atRest(j.Kubeconfig)
	if err != nil {
		return nil, err
	}
	cp.Kubeconfig = kc

	bs, err := atRest(j.PortalBrokerSecret)
	if err != nil {
		return nil, err
	}
	cp.PortalBrokerSecret = bs

	ns, err := atRest(j.NotifySecret)
	if err != nil {
		return nil, err
	}
	cp.NotifySecret = ns

	if j.Config != nil {
		cfg := *j.Config
		// Provider credentials are never persisted or exposed.
		cfg.OvhApplicationKey = ""
		cfg.OvhApplicationSecret = ""
		cfg.OvhConsumerKey = ""
		cfg.OvhServiceName = ""
		cfg.OvhEndpoint = ""
		cfg.AzureClientID = ""
		cfg.AzureClientSecret = ""
		cfg.AzureTenantID = ""
		cfg.AzureSubscriptionID = ""

		ek, err := atRest(cfg.ExternalKubeconfig)
		if err != nil {
			return nil, err
		}
		cfg.ExternalKubeconfig = ek

		// The lab portal's password and its hash are both secrets: students read
		// this copy through ListLabs, and a bcrypt hash would be cracked offline.
		pp, err := atRest(cfg.StudentPortalPassword)
		if err != nil {
			return nil, err
		}
		cfg.StudentPortalPassword = pp

		ph, err := atRest(cfg.StudentPortalPasswordHash)
		if err != nil {
			return nil, err
		}
		cfg.StudentPortalPasswordHash = ph

		if len(j.Config.DNSCredentials) > 0 {
			if encryptSecrets {
				dns := make(map[string]string, len(j.Config.DNSCredentials))
				for k, v := range j.Config.DNSCredentials {
					ev, encErr := encryptSecret(v)
					if encErr != nil {
						return nil, encErr
					}
					dns[k] = ev
				}
				cfg.DNSCredentials = dns
			} else {
				cfg.DNSCredentials = nil
			}
		}
		cp.Config = &cfg
	}

	return cp, nil
}

// SaveJob persists a completed job to disk
func (jm *JobManager) SaveJob(id string) error {
	if jm.dataDir == "" {
		return nil // Persistence disabled
	}

	jm.mu.RLock()
	job, exists := jm.jobs[id]
	jm.mu.RUnlock()

	if !exists {
		return fmt.Errorf("job %s not found", id)
	}

	// Serialize the whole read-marshal-write-rename sequence below per job: it is
	// called synchronously on every workspace creation, so concurrent callers for
	// the same job must not race on the same tmp/final file path.
	job.saveMu.Lock()
	defer job.saveMu.Unlock()

	job.mu.RLock()
	status := job.Status
	job.mu.RUnlock()

	// Persist completed, destroyed, and failed jobs
	if status != JobStatusCompleted && status != JobStatusDestroyed && status != JobStatusFailed {
		return nil
	}

	// Create jobs directory if it doesn't exist. 0700: job files carry
	// (encrypted) kubeconfigs, so the directory is not world-traversable.
	jobsDir := filepath.Join(jm.dataDir, "jobs")
	if err := os.MkdirAll(jobsDir, 0700); err != nil {
		return fmt.Errorf("failed to create jobs directory: %w", err)
	}

	// Marshal a sanitized copy: provider credentials are stripped and the
	// kubeconfigs / DNS credentials are encrypted at rest. Done under the read
	// lock because the copy shares slices with the live job.
	job.mu.RLock()
	sanitized, err := job.sanitizedCopy(true)
	var jobData []byte
	if err == nil {
		jobData, err = json.MarshalIndent(sanitized, "", "  ")
	}
	job.mu.RUnlock()
	if err != nil {
		return fmt.Errorf("failed to marshal job: %w", err)
	}

	// Write atomically: write to temp file, then rename. 0600: the file contains
	// encrypted secret material and must not be world-readable.
	jobFile := filepath.Join(jobsDir, fmt.Sprintf("%s.json", id))
	tmpFile := jobFile + ".tmp"

	if err := os.WriteFile(tmpFile, jobData, 0600); err != nil {
		return fmt.Errorf("failed to write job file: %w", err)
	}

	if err := os.Rename(tmpFile, jobFile); err != nil {
		os.Remove(tmpFile) // Clean up temp file on error
		return fmt.Errorf("failed to rename temp file: %w", err)
	}

	return nil
}

// LoadJobs loads all persisted completed jobs from disk
func (jm *JobManager) LoadJobs() error {
	if jm.dataDir == "" {
		return nil // Persistence disabled
	}

	jobsDir := filepath.Join(jm.dataDir, "jobs")

	// Check if jobs directory exists
	if _, err := os.Stat(jobsDir); os.IsNotExist(err) {
		return nil // No jobs directory, nothing to load
	}

	// Read all JSON files in jobs directory
	entries, err := os.ReadDir(jobsDir)
	if err != nil {
		return fmt.Errorf("failed to read jobs directory: %w", err)
	}

	loadedCount := 0
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}

		jobFile := filepath.Join(jobsDir, entry.Name())
		data, err := os.ReadFile(jobFile)
		if err != nil {
			log.Printf("Warning: failed to read job file %s: %v", jobFile, err)
			continue
		}

		var job Job
		if err := json.Unmarshal(data, &job); err != nil {
			log.Printf("Warning: failed to unmarshal job file %s: %v", jobFile, err)
			continue
		}

		// Load completed, destroyed, and failed jobs
		if job.Status != JobStatusCompleted && job.Status != JobStatusDestroyed && job.Status != JobStatusFailed {
			continue
		}

		// Initialise maps that may be absent in jobs persisted before this field was added.
		if job.DeletionRetries == nil {
			job.DeletionRetries = make(map[string]*WorkspaceDeletionRetry)
		}

		// Decrypt secrets encrypted at rest back to plaintext for in-memory use.
		// Values persisted before encryption (no enc: prefix) pass through
		// unchanged. A decryption failure means the file is unreadable with the
		// current key — skip the job rather than load corrupt state.
		if kc, decErr := decryptSecret(job.Kubeconfig); decErr != nil {
			log.Printf("Warning: failed to decrypt kubeconfig in job file %s: %v", jobFile, decErr)
			continue
		} else {
			job.Kubeconfig = kc
		}
		if bs, decErr := decryptSecret(job.PortalBrokerSecret); decErr != nil {
			log.Printf("Warning: failed to decrypt portal broker secret in job file %s: %v", jobFile, decErr)
			continue
		} else {
			job.PortalBrokerSecret = bs
		}
		if ns, decErr := decryptSecret(job.NotifySecret); decErr != nil {
			log.Printf("Warning: failed to decrypt notification secret in job file %s: %v", jobFile, decErr)
			continue
		} else {
			job.NotifySecret = ns
		}
		if job.Config != nil {
			if ek, decErr := decryptSecret(job.Config.ExternalKubeconfig); decErr != nil {
				log.Printf("Warning: failed to decrypt external kubeconfig in job file %s: %v", jobFile, decErr)
				continue
			} else {
				job.Config.ExternalKubeconfig = ek
			}
			if pp, decErr := decryptSecret(job.Config.StudentPortalPassword); decErr != nil {
				log.Printf("Warning: failed to decrypt student portal password in job file %s: %v", jobFile, decErr)
				continue
			} else {
				job.Config.StudentPortalPassword = pp
			}
			if ph, decErr := decryptSecret(job.Config.StudentPortalPasswordHash); decErr != nil {
				log.Printf("Warning: failed to decrypt student portal password hash in job file %s: %v", jobFile, decErr)
				continue
			} else {
				job.Config.StudentPortalPasswordHash = ph
			}
			for k, v := range job.Config.DNSCredentials {
				dv, decErr := decryptSecret(v)
				if decErr != nil {
					log.Printf("Warning: failed to decrypt DNS credential %q in job file %s: %v", k, jobFile, decErr)
					continue
				}
				job.Config.DNSCredentials[k] = dv
			}
		}

		// Add to jobs map
		jm.mu.Lock()
		jm.jobs[job.ID] = &job
		jm.mu.Unlock()
		loadedCount++
	}

	if loadedCount > 0 {
		log.Printf("Loaded %d persisted job(s) from %s", loadedCount, jobsDir)
	}

	return nil
}

// GetAllJobs returns all jobs sorted by creation time (newest first)
func (jm *JobManager) GetAllJobs() []*Job {
	if jm == nil {
		return nil
	}
	jm.mu.RLock()
	defer jm.mu.RUnlock()

	jobs := make([]*Job, 0, len(jm.jobs))
	for _, job := range jm.jobs {
		jobs = append(jobs, job)
	}

	// Sort by CreatedAt descending (newest first)
	sort.Slice(jobs, func(i, j int) bool {
		return jobs[i].CreatedAt.Before(jobs[j].CreatedAt)
	})
	// Reverse to get newest first
	for i, j := 0, len(jobs)-1; i < j; i, j = i+1, j-1 {
		jobs[i], jobs[j] = jobs[j], jobs[i]
	}

	return jobs
}

// RecordDeletionFailure increments the failed deletion attempt count for a workspace.
// When attempts reach maxRetries, GiveUp is set to true and no further attempts will be made.
func (jm *JobManager) RecordDeletionFailure(jobID, wsID, wsName string, maxRetries int) error {
	jm.mu.RLock()
	job, exists := jm.jobs[jobID]
	jm.mu.RUnlock()
	if !exists {
		return fmt.Errorf("job %s not found", jobID)
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	if job.DeletionRetries == nil {
		job.DeletionRetries = make(map[string]*WorkspaceDeletionRetry)
	}
	r := job.DeletionRetries[wsID]
	if r == nil {
		r = &WorkspaceDeletionRetry{WorkspaceID: wsID, WorkspaceName: wsName}
		job.DeletionRetries[wsID] = r
	}
	r.Attempts++
	r.LastAttempt = time.Now()
	if r.Attempts >= maxRetries {
		r.GiveUp = true
	}
	job.UpdatedAt = time.Now()
	return nil
}

// ClearDeletionRetry removes the retry record for a workspace (called on successful deletion).
func (jm *JobManager) ClearDeletionRetry(jobID, wsID string) error {
	jm.mu.RLock()
	job, exists := jm.jobs[jobID]
	jm.mu.RUnlock()
	if !exists {
		return fmt.Errorf("job %s not found", jobID)
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	delete(job.DeletionRetries, wsID)
	return nil
}

// RemoveJob removes a job from the manager and optionally deletes its persisted file
func (jm *JobManager) RemoveJob(id string) error {
	jm.mu.Lock()
	job, exists := jm.jobs[id]
	if !exists {
		jm.mu.Unlock()
		return fmt.Errorf("job %s not found", id)
	}
	// Remove from memory
	delete(jm.jobs, id)
	jm.mu.Unlock()

	// Fold this job's historical contribution into the stats archive before its
	// record disappears, so removing an old destroyed/failed lab doesn't erase
	// its months from the admin stats dashboard.
	if jm.archive != nil {
		jm.archive.recordJob(job)
	}

	// Remove persisted file if it exists
	if jm.dataDir != "" {
		jobsDir := filepath.Join(jm.dataDir, "jobs")
		jobFile := filepath.Join(jobsDir, fmt.Sprintf("%s.json", id))
		if err := os.Remove(jobFile); err != nil && !os.IsNotExist(err) {
			log.Printf("Warning: failed to remove job file %s: %v", jobFile, err)
			// Don't fail the operation if file removal fails
		}
	}

	return nil
}

// ArchivedMonthlyStats returns preserved monthly stats contributed by jobs
// that have since been removed via RemoveJob, scoped to project (or merged
// across all projects for "__all__"). Used by GetProjectStats so deleting an
// old destroyed/failed lab doesn't erase its history from the dashboard.
func (jm *JobManager) ArchivedMonthlyStats(project string) map[string]archivedMonthBucket {
	if jm == nil || jm.archive == nil {
		return nil
	}
	return jm.archive.forProject(project)
}

// ArchivedProjectTotals returns, per project, the archived Total and Failed
// lab counts contributed by removed jobs — used to keep the __all__
// per-project summary table consistent after those jobs are gone.
func (jm *JobManager) ArchivedProjectTotals() map[string]archivedProjectTotal {
	if jm == nil || jm.archive == nil {
		return nil
	}
	return jm.archive.projectTotals()
}
