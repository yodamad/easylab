// Package workspace defines the backend abstraction for provisioning student
// IDE workspaces on a Kubernetes cluster. Each student gets a self-managed set
// of Kubernetes resources (Deployment + Service + Ingress + PVC) running one of
// the IDE bases named by the IDE* constants below.
//
// Backends are registered by name (see registry.go) and instantiated per-lab
// from the lab's kubeconfig, so handlers never hardcode backend selection.
package workspace

import (
	"context"
	"errors"
	"time"
)

// ErrActivityUnsupported is what IdleManager.WorkspaceLastActivity returns for a
// workspace whose IDE publishes no last-activity signal (see IDEOpenChamber).
// It is deliberately distinct from a probe that failed: the idle pass must count
// it as "this IDE does not report activity" and leave the workspace alone,
// rather than treat it as the unknown-activity-means-in-use fallback, which
// would read like a broken probe every pass.
var ErrActivityUnsupported = errors.New("workspace IDE does not report activity")

// Readiness phases. These mirror the strings the student UI already renders in
// buildWorkspaceStatusHTML (internal/server/handler.go), so the polling contract
// is unchanged.
const (
	PhaseProvisioning   = "provisioning"
	PhaseAgentsStarting = "agents_starting"
	PhaseRunning        = "running"
	PhaseFailed         = "agents_failed"
	// PhaseStopped is a workspace paused by StopWorkspace: its pod is gone but its
	// volume, Service and Ingress are kept, so StartWorkspace brings it back as it was.
	PhaseStopped = "stopped"
)

// Workspace is a single student IDE environment running on the cluster.
type Workspace struct {
	// ID uniquely identifies the workspace within its lab. It is also the
	// Kubernetes resource name, so it is safe to use for deletion.
	ID string `json:"id"`
	// Name is the human-facing workspace name (currently equal to ID).
	Name string `json:"name"`
	// Owner is the sanitized student username the workspace belongs to. It is
	// what authorization checks compare against — never overwrite it with the
	// student's email, which is not DNS/label-safe and isn't guaranteed unique
	// after sanitization.
	Owner string `json:"owner"`
	// OwnerEmail is the student's login email, recorded as an annotation at
	// creation time so the admin UI can show a real identity instead of the
	// sanitized username. Empty for workspaces created before this was tracked,
	// or if the backend does not support it.
	OwnerEmail string `json:"owner_email,omitempty"`
	// URL is the base workspace URL (shown to the student; no auth token).
	URL string `json:"url"`
	// OpenURL is the redirect target that lands the student in the IDE. It is the
	// base URL: the student is signed in before they get there, by a token posted
	// to the IDE's login page on code-server or a session cookie planted for them
	// on OpenChamber (see OpenWorkspace in internal/server/handler.go).
	OpenURL string `json:"open_url"`
	// Token is the IDE access secret (the code-server password, OpenChamber's UI
	// password). It is a per-student secret and is never serialized to admin APIs.
	Token string `json:"-"`
	// SessionSecret is the key the IDE signs its own browser sessions with, for an
	// IDE that works that way: OpenChamber's OPENCODE_JWT_SECRET, which EasyLab
	// sets itself. Holding it lets the server mint a session and hand the student a
	// signed-in browser instead of the IDE's password prompt. Empty for an IDE with
	// no such key, and for a workspace created before it was recorded — the caller
	// falls back to handing the password over. Never serialized, like Token.
	SessionSecret string `json:"-"`
	// IDE is the IDE base this workspace runs: one of the IDE* constants below.
	IDE string `json:"ide"`
	// Template is the workspace template this environment was created from. It is
	// empty for workspaces created before template attribution was added.
	Template string `json:"template,omitempty"`
	// CreatedAt is the workspace creation time (used for lifetime cleanup).
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt is the last time the workspace's Deployment changed.
	UpdatedAt time.Time `json:"updated_at"`
	// Ready reports whether the workspace is fully up and serving.
	Ready bool `json:"ready"`
	// Ephemeral reports that the workspace keeps its files in an EmptyDir rather
	// than on a volume of its own (see Spec.Ephemeral), so stopping its pod would
	// lose the student's work. StopWorkspace refuses such a workspace, and the
	// idle pass does not offer it one. False is the safe default: a backend that
	// does not report this gets the same attempt-and-refuse it always did.
	// Not serialized — it describes storage, not state the UI polls for.
	Ephemeral bool `json:"-"`
	// Phase is one of the Phase* constants above.
	Phase string `json:"phase"`
	// Created reports whether this call to EnsureWorkspace actually created the
	// workspace, as opposed to returning an already-existing one. Only
	// meaningful on EnsureWorkspace's return value — GetWorkspace and
	// ListWorkspaces always leave it false. Excluded from JSON since it has no
	// meaning outside that one call.
	Created bool `json:"-"`
}

// IDE base identifiers.
const (
	// IDEOpenVSCode is a legacy value kept for backward compatibility only.
	// OpenVSCode Server support was removed; labs and saved YAML carrying this
	// value are normalized to IDECodeServer rather than rejected.
	IDEOpenVSCode = "openvscode"
	IDECodeServer = "code-server"
	// IDEOpenChamber runs OpenChamber, a web UI around the OpenCode AI coding
	// agent, for labs about working with agents. It is not a VS Code derivative:
	// extensions, user settings and devcontainer builds do not apply to it, and
	// it publishes no activity signal, so such workspaces are never auto-paused
	// (see ErrActivityUnsupported). A template choosing it must set its own image
	// — OpenChamber publishes no official one — and, when that image is not built
	// from upstream's Dockerfile, its own Spec.HomeDir to match it.
	IDEOpenChamber = "openchamber"
	DefaultIDEKind = IDECodeServer
)

// Sidecar is an additional container co-located in the workspace pod.
type Sidecar struct {
	Name         string
	Image        string
	Ports        []int
	Env          map[string]string
	Privileged   bool     // run privileged (required by docker-in-docker)
	Capabilities []string // added Linux capabilities (e.g. "SYS_ADMIN")
}

// Mount mounts an existing ConfigMap or Secret into the workspace container.
type Mount struct {
	Type string // "configmap" | "secret"
	Name string
	Path string
}

// DevcontainerSpec builds the workspace image from a devcontainer.json rather
// than running Spec.Image directly. The build happens inside the student's own
// pod on first start, which is what lets a workshop's Dockerfile and features
// work without EasyLab having to understand them.
//
// The content repo to build comes from Spec.GitRepo/GitBranch — a devcontainer
// workspace is always repo-backed. When ConfigRepo is empty, devcontainer.json
// is also read from that same clone (at Dir). When ConfigRepo is set, it names a
// second repo cloned separately, and Dir is resolved inside that clone instead —
// this is what lets a shared/standardized devcontainer config live apart from
// the workshop content it builds.
type DevcontainerSpec struct {
	// Dir is the folder containing devcontainer.json: relative to the content
	// repo root when ConfigRepo is empty, or relative to ConfigRepo's root when
	// it is set (empty means the builder's own default).
	Dir string
	// CacheRepo is the registry image layers are cached in. Without it every
	// workspace rebuilds the devcontainer from scratch, so callers are expected to
	// require it.
	CacheRepo string
	// RegistryAuthSecret names a kubernetes.io/dockerconfigjson Secret in the
	// workspace namespace granting access to CacheRepo.
	RegistryAuthSecret string
	// FallbackImage is used when the devcontainer names neither an image nor a
	// Dockerfile. A failed build is not fallen back to — it fails the workspace.
	FallbackImage string
	// Insecure bypasses TLS verification when cloning and pulling from registries.
	Insecure bool
	// ConfigRepo, when set, names a git repo cloned separately from the content
	// repo and is where devcontainer.json (and any Dockerfile/build context it
	// references) is read from instead of the content repo.
	ConfigRepo string
	// ConfigBranch is the branch to clone from ConfigRepo (default branch when
	// empty). Ignored when ConfigRepo is empty.
	ConfigBranch string
	// ConfigAuthSecret names a kubernetes.io/basic-auth Secret in the workspace
	// namespace used to clone a private ConfigRepo. Injected by reference into
	// the clone step only, like GitAuthSecret. Ignored when ConfigRepo is empty.
	ConfigAuthSecret string
	// PrebuiltImage, when set, skips the envbuilder build entirely: the workspace
	// runs this already-built image directly (a prior admin-triggered bake of this
	// same devcontainer), with only the IDE-injection and git-clone steps a plain
	// build would otherwise skip. CacheRepo/RegistryAuthSecret/FallbackImage/Insecure
	// are unused in this mode — there is no build to configure.
	PrebuiltImage string
	// RemoteUser is the devcontainer's declared remoteUser, recorded at bake time from
	// the pushed image's devcontainer.metadata label. envbuilder normally drops to this
	// user itself before running the init script; PrebuiltImage bypasses envbuilder, so
	// this is how that privilege drop is replicated. Empty means run as the image's own
	// default user (often root for a devcontainer base image).
	RemoteUser string
	// PrebuiltRepo reports that PrebuiltImage also carries a snapshot of the workshop
	// repo (see BakeRequest.BakeRepo), so the workspace is seeded from the image
	// instead of cloning GitRepo at start. False for a bake recorded before repos were
	// baked, which keeps the ordinary clone. Ignored when PrebuiltImage is empty.
	PrebuiltRepo bool
}

// Spec describes the workspace to create for a student.
type Spec struct {
	LabID      string // owning lab/job ID, stored as a label for selection
	Owner      string // sanitized student username
	OwnerEmail string // student's login email, stored as an annotation for display only
	Template   string // template name — part of the workspace identity (one workspace per template)

	IDE   string // IDE base; one of the IDE* constants (empty = DefaultIDEKind)
	Image string // container image override (empty = the IDE's default, where it has one)
	// HomeDir names the home directory inside Image, for an IDE that has no
	// official image and whose home therefore depends on whichever one the lab
	// brings (see IDEOpenChamber). It decides where the persistent volume is
	// mounted and where GitRepo is cloned, so a value that does not match the
	// image leaves the IDE's own state on an ephemeral filesystem. Empty means
	// the IDE's default home, which is the only accepted value for an IDE whose
	// image EasyLab controls.
	HomeDir     string
	GitRepo     string            // optional git repo cloned into the workspace on first start
	GitBranch   string            // optional branch to clone (default branch when empty)
	GitFolder   string            // optional subfolder the IDE opens (repo root when empty)
	GitShallow  bool              // clone GitRepo with --depth 1: faster for big repos, but no history
	CPU         string            // optional CPU request (e.g. "500m"); also the limit when CPULimit is empty
	Memory      string            // optional memory request (e.g. "1Gi"); also the limit when MemoryLimit is empty
	CPULimit    string            // optional CPU limit override; empty means limit == CPU
	MemoryLimit string            // optional memory limit override; empty means limit == Memory
	DiskSize    string            // PVC size (e.g. "5Gi"); empty means the default size
	Env         map[string]string // extra environment variables for the IDE container

	// Ephemeral opts out of the persistent volume entirely: the student's files
	// live in an EmptyDir and are lost when the pod is rescheduled. Persistence
	// is the default, so DiskSize only sizes the volume — it no longer decides
	// whether there is one.
	Ephemeral bool
	// StorageClass overrides the cluster's default StorageClass for the PVC.
	// Empty leaves the field unset, i.e. the cluster default.
	StorageClass string

	StartupScript string   // best-effort setup run before the IDE starts
	DotfilesRepo  string   // dotfiles repo cloned + install script run
	Extensions    []string // VS Code extensions installed on start
	Sidecars      []Sidecar
	Mounts        []Mount

	// VSCodeSettings are written to the IDE's user settings.json on first start,
	// when that file does not exist yet.
	VSCodeSettings map[string]any

	// AutoRunTasks lets the workspace's repo run its own folder-open tasks on
	// start, which takes two things the IDE layer owns: the trust feature turned
	// off, and task.allowAutomaticTasks set to "on" (see codeServerStartArgs and
	// effectiveUserSettings in the kube backend). Both follow from this one field
	// because VS Code runs no automatic task in an untrusted workspace, so neither
	// half is any use alone.
	AutoRunTasks bool

	// ImagePullSecrets name dockerconfigjson Secrets in the workspace namespace the
	// kubelet pulls this workspace's images with (workspace image, sidecars, init
	// containers). The devcontainer build pulls from inside the pod instead, so its
	// images are covered by DevcontainerSpec.RegistryAuthSecret rather than this.
	ImagePullSecrets []string
	// GitAuthSecret names a kubernetes.io/basic-auth Secret in the workspace
	// namespace used to clone a private GitRepo. It is injected by reference into
	// the clone step only — never into the IDE container, where the student has a
	// shell.
	GitAuthSecret string

	// Devcontainer, when set, builds the workspace image from GitRepo's
	// devcontainer.json instead of using Image.
	Devcontainer *DevcontainerSpec

	Domain            string // base domain; the workspace host is "{ID}.{Domain}"
	WildcardTLSSecret string // pre-provisioned wildcard TLS secret; when empty a per-host cert is requested
	ClusterIssuer     string // cert-manager ClusterIssuer used for per-host certs
	Token             string // IDE access secret (connection token / password)

	// IngressClass names the IngressClass this workspace's Ingress is served by.
	// Empty means Traefik, which is what EasyLab installs on a cluster it creates
	// itself — so only a lab reusing a controller on its own cluster ever sets it,
	// and there the class can be anything (nginx, haproxy, a cloud ALB). Getting it
	// wrong is silent: the controller simply ignores an Ingress that names another
	// class, and nothing routes.
	IngressClass string
	// IngressNamespace and IngressService locate the ingress controller's Service,
	// read for its external address when the lab has no domain of its own (the
	// nip.io fallback). Empty means Traefik's own conventional location.
	IngressNamespace string
	IngressService   string

	// NodeSelector constrains this workspace's pod to nodes matching these labels
	// (e.g. a dedicated workspace node pool, separate from where EasyLab itself runs).
	NodeSelector map[string]string

	// NotifyURL and NotifyToken let the IDE show the student the messages an admin
	// sends their lab, in the tab they actually work in. The IDE polls NotifyURL
	// carrying NotifyToken, which authorizes reading this one owner's messages in
	// this one lab and nothing else. Empty NotifyURL — no portal and no public
	// address for the workspace to reach — leaves the IDE without the feature;
	// the student still gets the messages on the portal pages.
	NotifyURL   string
	NotifyToken string
}

// Backend manages the lifecycle of student workspaces on a single cluster.
// Implementations are scoped to one kubeconfig + namespace.
type Backend interface {
	// EnsureWorkspace creates the workspace if it does not exist and returns it.
	// It is idempotent: calling it for an existing workspace returns the current
	// state without recreating resources.
	EnsureWorkspace(ctx context.Context, spec Spec) (Workspace, error)
	// GetWorkspace returns the workspace with the given resource name. Callers
	// must verify Workspace.Owner against the requesting student.
	GetWorkspace(ctx context.Context, name string) (Workspace, error)
	// ListWorkspaces returns all workspaces belonging to a lab.
	ListWorkspaces(ctx context.Context, labID string) ([]Workspace, error)
	// DeleteWorkspace removes all Kubernetes resources for the workspace with the given ID.
	DeleteWorkspace(ctx context.Context, labID, id string) error
	// Reachable reports whether the cluster API is currently reachable.
	Reachable(ctx context.Context) bool
	// Routing reports the base domain and URL scheme workspaces are exposed under
	// for a lab whose configured domain is labDomain (empty when the lab has none,
	// in which case the backend resolves its fallback). An empty returned domain
	// means workspaces are reachable only from inside the cluster.
	Routing(ctx context.Context, labDomain string) (domain, scheme string)
}

// IdleManager is implemented by backends that can pause a workspace nobody is
// using and bring it back on demand. Optional and deliberately separate from
// Backend, like ImagePrepuller below — callers type-assert for it.
type IdleManager interface {
	// WorkspaceLastActivity reports when the workspace's IDE was last in use. A
	// zero time with a nil error means it has not been used since it (re)started.
	// An error means activity is unknown: callers must treat that as "in use" and
	// never pause a workspace on it. ErrActivityUnsupported is that same
	// never-pause answer for an IDE that has no activity signal at all, reported
	// separately so the caller can say so instead of logging a probe failure.
	WorkspaceLastActivity(ctx context.Context, name string) (time.Time, error)
	// StopWorkspace pauses the workspace: its pod is removed while its volume,
	// Service and Ingress are kept. It refuses a workspace without a persistent
	// volume, whose files would not survive. Stopping a stopped workspace is not
	// an error.
	StopWorkspace(ctx context.Context, name string) error
	// StartWorkspace resumes a workspace paused by StopWorkspace. Starting a
	// running workspace is not an error.
	StartWorkspace(ctx context.Context, name string) error
}

// Secret types reported by ListAuthSecrets.
const (
	AuthSecretRegistry = "registry"
	AuthSecretGit      = "git"
)

// AuthSecret describes a credential Secret in the workspace namespace as reported
// to the admin: enough to know which one it is and what a template must name to
// reference it. It never carries secret material — no password, and no
// dockerconfigjson "auth" blob, which is only base64 and would hand over the token.
type AuthSecret struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`              // AuthSecretRegistry | AuthSecretGit
	Servers  []string `json:"servers,omitempty"` // registry hosts (registry secrets only)
	Username string   `json:"username,omitempty"`
}

// RegistryCacheProvider is implemented by backends that can host an in-cluster
// registry for the devcontainer build cache. Optional and deliberately
// separate from Backend, like SecretManager below — a backend that cannot host
// one simply does not implement it, and callers type-assert for it.
type RegistryCacheProvider interface {
	// EnsureBuildCache provisions (idempotently) an in-cluster registry for
	// envbuilder's devcontainer layer cache and returns its repo address. The
	// registry has no TLS, so callers must also set DevcontainerSpec.Insecure. It
	// does require authentication, but the backend supplies its own credentials
	// wherever its registry is used (a build's cache, a baked image pull), so callers
	// never name a Secret for it.
	EnsureBuildCache(ctx context.Context) (repo string, err error)
	// WaitForBuildCache blocks until the registry EnsureBuildCache asked for is
	// actually serving. Provisioning it is a write to the API server, not a running
	// registry: the first bake of a lab creates its volume and pod from scratch, and
	// a credentials change restarts it, either of which takes anywhere from seconds
	// to minutes. Anything that pushes to it must wait first — envbuilder's push
	// failing does not fail its build, so a bake started into that window exits 0
	// having pushed nothing. Returns ctx's error if it expires first; bounding the
	// wait is the caller's job.
	WaitForBuildCache(ctx context.Context) error
	// EnsureRegistryIngress provisions (idempotently) an Ingress exposing the
	// in-cluster registry under domain, using the same TLS material a workspace
	// Ingress would (WildcardTLSSecret when set, else a per-host cert via
	// clusterIssuer), so the kubelet can pull a baked image over trusted HTTPS
	// rather than the plain-HTTP path envbuilder uses. Returns the external host.
	// ingressClass names the IngressClass serving it, and must match the one the
	// lab's workspaces use: an Ingress naming a class no controller on the cluster
	// serves is ignored, and the kubelet's pull of a baked image then fails with no
	// error on the bake itself. Empty means Traefik.
	EnsureRegistryIngress(ctx context.Context, domain, wildcardTLSSecret, clusterIssuer, ingressClass string) (host string, err error)
	// BakedImageRepo returns the internal (push, used by a bake Job) and external
	// (pull, handed to student pods) repository references for a template's baked
	// image. Pure string building — does not provision anything, and does not
	// require EnsureRegistryIngress to have run yet. external is "" when domain is
	// empty (no Ingress is possible without one).
	BakedImageRepo(labID, template, domain string) (internalRepo, externalRepo string)
}

// PrepullRequest lists the images a lab's workspaces start from, so they can be
// pulled onto every node ahead of the first student instead of during their wait.
type PrepullRequest struct {
	Images       []string          // every image a workspace pod of this lab can run
	PullSecrets  []string          // dockerconfigjson Secrets needed to pull them
	NodeSelector map[string]string // nodes workspaces can land on (empty = all)

	// ExcludeNodeSelector names nodes that must not pull, even though workspaces
	// are free to land anywhere else: the pool the EasyLab server itself is
	// pinned to, which runs the admin UI and no workspaces, so a lab's images
	// would only fill its disk. Ignored when NodeSelector is set, which already
	// says where pulls happen.
	ExcludeNodeSelector map[string]string
}

// ImagePrepuller is implemented by backends that can warm the nodes' image cache
// for a lab. Optional and deliberately separate from Backend, like
// RegistryCacheProvider above — callers type-assert for it.
type ImagePrepuller interface {
	// EnsurePrepull creates or updates (idempotently) the lab's pre-pull workload so
	// every matching node holds req.Images. An empty image list removes it.
	EnsurePrepull(ctx context.Context, labID string, req PrepullRequest) error
	// RemovePrepull deletes the lab's pre-pull workload; absent is not an error.
	RemovePrepull(ctx context.Context, labID string) error
}

// BakeState reports the outcome of a template's most recent bake attempt.
type BakeState string

const (
	BakeStateBuilding BakeState = "building"
	BakeStateComplete BakeState = "complete"
	BakeStateFailed   BakeState = "failed"
	// BakeStateNone means no bake Job exists for this template.
	BakeStateNone BakeState = ""
)

// BakeRequest describes a one-time devcontainer build to push as a normal image.
type BakeRequest struct {
	LabID, Template    string
	GitRepo, GitBranch string
	GitAuthSecret      string
	// CPU/Memory/CPULimit/MemoryLimit size the bake Job's pod, same fields and
	// defaulting as a live devcontainer build (see buildResources) — layer
	// extraction during the build is just as CPU/disk-heavy here as it is per-student.
	CPU, Memory, CPULimit, MemoryLimit string
	// Devcontainer carries Dir/ConfigRepo/ConfigBranch/ConfigAuthSecret/FallbackImage/
	// Insecure from the template as-is. CacheRepo/RegistryAuthSecret here name the
	// *destination* the built image is pushed to, not a cache to pull from.
	Devcontainer *DevcontainerSpec
	// BakeRepo also snapshots GitRepo/GitBranch into the pushed image, so a workspace
	// running it (DevcontainerSpec.PrebuiltRepo) starts without cloning. Ignored when
	// GitRepo is empty.
	BakeRepo bool
}

// BakeProvider is implemented by backends that can pre-bake a devcontainer template
// into a normal image, once, outside any student's pod. Optional and deliberately
// separate from Backend, like SecretManager below — callers type-assert for it.
type BakeProvider interface {
	// EnsureBakeJob (re)starts a bake for req.LabID/req.Template. A Job's pod
	// template is immutable, so a rebuild is delete-then-create rather than the
	// idempotent Create-and-swallow-IsAlreadyExists idiom used elsewhere in this
	// package.
	EnsureBakeJob(ctx context.Context, req BakeRequest) error
	// BakeJobStatus reports the current state of the most recent bake Job for
	// labID/template. BakeStateNone means no Job (or an already-cleaned-up one) exists.
	BakeJobStatus(ctx context.Context, labID, template string) (BakeState, error)
	// BakeRemoteUser reads the devcontainer's declared remoteUser from a completed
	// bake's pushed image (its devcontainer.metadata label), fetched via repoRef —
	// the EXTERNAL reference from BakedImageRepo, or an external cache_repo. This
	// deliberately does not use the internal in-cluster address: it runs from the
	// EasyLab server, which is not necessarily inside the lab's own cluster network.
	// registryAuthSecret names the same kubernetes.io/dockerconfigjson Secret used to
	// push (DevcontainerSpec.RegistryAuthSecret) — many registries require auth for
	// reads too, not just writes, so verifying the pull path anonymously would report
	// a correctly-pushed image as unpullable. Empty means an anonymous request. Only
	// meaningful once BakeJobStatus reports BakeStateComplete. "" with a nil error
	// means the devcontainer declared no remoteUser.
	BakeRemoteUser(ctx context.Context, repoRef string, insecure bool, registryAuthSecret string) (string, error)
	// BakedImageDigest resolves repoRef to an immutable "repo@sha256:..." reference.
	// Baked images are pushed under a fixed :latest tag while workspace pods run with
	// ImagePullPolicy: PullIfNotPresent, so a node that cached the previous :latest
	// would keep serving it after a rebuild. Handing pods the digest instead makes a
	// rebuild a genuinely different reference. Same reachability and auth contract as
	// BakeRemoteUser above.
	BakedImageDigest(ctx context.Context, repoRef string, insecure bool, registryAuthSecret string) (string, error)
}

// SecretManager materializes the credential Secrets that templates reference by
// name, so an admin can add a registry or git token without kubectl access to the
// lab's cluster.
//
// It is optional and deliberately separate from Backend: a backend that cannot
// manage secrets simply does not implement it, and the admin creates the Secrets
// out of band instead. Callers type-assert for it.
//
// The Secret lives in the cluster rather than in EasyLab, which is what keeps the
// token out of the lab config and makes it survive a server restart. Callers hold
// the token only for the lifetime of the request that writes it.
type SecretManager interface {
	// EnsureRegistrySecret writes a kubernetes.io/dockerconfigjson Secret granting
	// access to server. It overwrites an existing Secret of the same name, so it
	// doubles as token rotation.
	EnsureRegistrySecret(ctx context.Context, name, server, username, token string) error
	// EnsureGitAuthSecret writes a kubernetes.io/basic-auth Secret. It overwrites an
	// existing Secret of the same name, so it doubles as token rotation.
	EnsureGitAuthSecret(ctx context.Context, name, username, token string) error
	// ListAuthSecrets reports the credential Secrets a template can reference,
	// whoever created them — including ones made out of band with kubectl.
	ListAuthSecrets(ctx context.Context) ([]AuthSecret, error)
	// ReadGitAuth returns a git credential's username and token, for a clone
	// EasyLab performs itself: reading a private workshop repo's devcontainer.json
	// during an import, where this process is the git client.
	//
	// It is the one place secret material is read back out. A student's workspace
	// never goes through here — there the kubelet resolves the Secret through a
	// secretKeyRef and this process never handles the token at all. Callers hold
	// the result for the lifetime of the request and must not persist it or return
	// it to a client.
	ReadGitAuth(ctx context.Context, name string) (username, token string, err error)
	// DeleteAuthSecret removes a credential Secret. Deleting one that is not there
	// is not an error.
	DeleteAuthSecret(ctx context.Context, name string) error
}

// PortalSpec describes the student portal the admin deploys into a lab's own
// cluster: the same EasyLab image, started in student mode, serving that one lab.
type PortalSpec struct {
	LabID string
	// Image is the EasyLab image the portal runs.
	Image string
	// Domain, WildcardTLSSecret and ClusterIssuer expose the portal the same way a
	// workspace is exposed (see Spec): on "{Domain}" itself, with the lab's
	// wildcard certificate when it has one, else a per-host certificate. An empty
	// Domain falls back to the backend's own routing (nip.io over plain HTTP).
	Domain            string
	WildcardTLSSecret string
	ClusterIssuer     string
	// IngressClass, IngressNamespace and IngressService mean the same as on Spec:
	// which controller serves the portal's Ingress, and where that controller lives
	// — the latter because the portal reads the controller's Service from its own
	// namespace, which needs a Role over there.
	IngressClass     string
	IngressNamespace string
	IngressService   string
	// Config is the portal's whole view of its lab (see PortalRuntime): everything
	// it serves students from, since it has no connection back to the admin.
	Config map[string][]byte
	// SecretNames lists the credential Secrets the lab's templates reference by
	// name (git and registry auth). They are the only Secrets, besides its own
	// config, the portal is allowed to read: it validates them when a student
	// requests a workspace. Anything not listed — another lab's portal config, a
	// TLS key, an unrelated credential in a shared namespace — stays out of reach.
	SecretNames []string
}

// PortalStatus reports what is deployed for a lab's student portal.
type PortalStatus struct {
	Deployed bool   `json:"deployed"`
	Ready    bool   `json:"ready"`
	URL      string `json:"url,omitempty"`
	Image    string `json:"image,omitempty"`
}

// NotifyReconciler is implemented by backends that can point an already-running
// workspace at the lab's notification endpoint. Optional and separate from
// Backend for the same reason as PortalDeployer below — callers type-assert for
// it.
//
// It exists because a workspace's endpoint is fixed when it is created, so one
// created before its lab had an address to poll would never show the admin's
// messages inside the IDE. Implementations must leave a workspace that already
// carries the right endpoint completely alone: applying it restarts the
// student's IDE, so a reconcile that is not a no-op has a visible cost.
type NotifyReconciler interface {
	// ReconcileNotify brings one workspace's notification endpoint in line with
	// spec, reading only its NotifyURL and NotifyToken. An empty NotifyURL means
	// "no address right now" and must change nothing.
	ReconcileNotify(ctx context.Context, workspaceID string, spec Spec) error
}

// PortalDeployer is implemented by backends that can host a lab's student portal
// inside the lab's cluster. Optional and deliberately separate from Backend, like
// ImagePrepuller above — callers type-assert for it. This is the admin's side.
type PortalDeployer interface {
	// EnsurePortal creates or updates (idempotently) everything the portal runs
	// from — its identity and permissions, config, outbox, workload and Ingress —
	// and returns its public URL ("" when it is reachable only in-cluster).
	EnsurePortal(ctx context.Context, spec PortalSpec) (url string, err error)
	// SyncPortalConfig replaces the config of an already deployed portal. It is the
	// cheap path taken on every change an admin makes to the lab; a portal that is
	// not deployed is not an error.
	SyncPortalConfig(ctx context.Context, labID string, config map[string][]byte) error
	// DrainPortalOutbox hands every record the portal queued to apply, then removes
	// the ones apply accepted. A record apply fails on stays queued for the next
	// drain, so delivery is at-least-once: apply must tolerate seeing one twice.
	DrainPortalOutbox(ctx context.Context, labID string, apply func(id, record string) error) error
	// RemovePortal deletes everything EnsurePortal created; absent is not an error.
	RemovePortal(ctx context.Context, labID string) error
	// PortalStatus reports what is currently deployed for the lab's portal.
	PortalStatus(ctx context.Context, labID string) (PortalStatus, error)
}

// PortalRuntime is the portal's own side of the same resources: it reads the
// config the admin syncs and queues what it has to report back. It is what a
// backend built from the portal's in-cluster identity is used through.
type PortalRuntime interface {
	// ReadPortalConfig returns the config last written by EnsurePortal or
	// SyncPortalConfig.
	ReadPortalConfig(ctx context.Context, labID string) (map[string][]byte, error)
	// AppendPortalOutbox queues records for the admin's next DrainPortalOutbox,
	// keyed by record ID.
	AppendPortalOutbox(ctx context.Context, labID string, records map[string]string) error
}

// SlidesSpec describes one workspace template's SliDesk deck: the repo it is
// built from, and how the built site is exposed. The routing block means exactly
// what it does on Spec and PortalSpec.
//
// Unlike a bake, this is not a build whose product is pushed somewhere: the clone
// and the build are init containers of the very pod that serves the result, so the
// spec carries no destination at all.
type SlidesSpec struct {
	LabID string
	// Template is the WorkspaceTemplate this deck belongs to. It is part of the
	// host, so two templates in one lab get two separate decks.
	Template string
	// Repo is cloned in-cluster, so an ssh:// remote is legitimate here — the
	// hardened server-fetch validator deliberately does not apply to it.
	Repo, Branch string
	// Folder is the talk directory inside the repo: the one holding main.sdf or
	// main.md. Repo root when empty.
	Folder string
	// AuthSecret names a kubernetes.io/basic-auth Secret used to clone a private
	// Repo over HTTPS, exactly like Spec.GitAuthSecret. It is read by the clone
	// init container only, never by a container a student has a shell in.
	AuthSecret string
	// Domain, WildcardTLSSecret and ClusterIssuer expose the deck the same way a
	// workspace is exposed: on "slides-{Template}.{Domain}" with the lab's
	// wildcard certificate when it has one, else a per-host certificate. An empty
	// Domain falls back to the backend's own routing (nip.io over plain HTTP).
	Domain            string
	WildcardTLSSecret string
	ClusterIssuer     string
	// IngressClass, IngressNamespace and IngressService mean the same as on Spec:
	// which controller serves the deck's Ingress, and where that controller lives.
	IngressClass     string
	IngressNamespace string
	IngressService   string
}

// SlidesState reports where a deck's build has got to. It mirrors BakeState, and
// for the same reason: the admin UI has to tell "still building" apart from
// "built" and "broken" while it polls.
type SlidesState string

const (
	// SlidesStateNone means nothing is deployed for this template.
	SlidesStateNone SlidesState = ""
	// SlidesStateBuilding means the pod exists but its clone/build init
	// containers have not finished, so nothing is served yet.
	SlidesStateBuilding SlidesState = "building"
	// SlidesStateReady means the deck is built and served.
	SlidesStateReady SlidesState = "ready"
	// SlidesStateFailed means the clone or the build failed.
	SlidesStateFailed SlidesState = "failed"
)

// SlidesStatus reports what is deployed for one template's deck.
type SlidesStatus struct {
	State SlidesState `json:"state"`
	URL   string      `json:"url,omitempty"`
	// Error carries the build's own failure reason when State is
	// SlidesStateFailed — a container's termination message or waiting reason,
	// which is what tells an admin their repo has no main.sdf in it.
	Error string `json:"error,omitempty"`
}

// SlidesDeployer is implemented by backends that can build a workspace
// template's SliDesk deck from git and serve it inside the lab's own cluster.
// Optional and deliberately separate from Backend, like PortalDeployer above —
// callers type-assert for it.
type SlidesDeployer interface {
	// EnsureSlides creates or updates (idempotently) the Deployment, Service and
	// Ingress that build and serve spec's deck, and returns its public URL ("" when
	// it is reachable only in-cluster). Changing the repo, branch or folder rolls
	// the pod, which is what rebuilds the deck.
	EnsureSlides(ctx context.Context, spec SlidesSpec) (url string, err error)
	// RemoveSlides deletes everything EnsureSlides created for labID/template;
	// absent is not an error.
	RemoveSlides(ctx context.Context, labID, template string) error
	// PruneSlides removes every deck of labID whose template is not in keep. It is
	// what takes a deck down when its template stops declaring one or is deleted
	// from the lab outright — neither of which the caller can express through
	// RemoveSlides, since it no longer has the template to name.
	PruneSlides(ctx context.Context, labID string, keep []string) error
	// SlidesStatus reports the current state of labID/template's deck.
	SlidesStatus(ctx context.Context, labID, template string) (SlidesStatus, error)
}
