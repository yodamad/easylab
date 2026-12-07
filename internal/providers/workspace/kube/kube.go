// Package kube implements the workspace.Backend interface by provisioning one
// IDE workspace per student directly on a Kubernetes cluster using client-go.
// Each workspace is a Deployment + Service + Ingress (+ optional PVC), labeled
// so it can be listed and cleaned up per lab. Which IDE a workspace runs, and
// which template features that IDE honours, is an ideProfile.
package kube

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"path"
	"regexp"
	"strings"
	"time"

	"easylab/internal/providers/workspace"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

func init() {
	// Register the kube backend so callers can select it via workspace.New.
	_ = workspace.Register(workspace.DefaultBackend, func(kubeconfig, namespace string) (workspace.Backend, error) {
		return New(kubeconfig, namespace)
	})
}

const (
	// clientQPS/clientBurst bound how fast this Backend's Kubernetes client sends
	// requests to the cluster's API server. client-go's own default (QPS 5, burst
	// 10) is sized for a short-lived, single-purpose client; the server now builds
	// and caches one Backend per lab (see Handler.workspaceBackendFor) and reuses
	// it for every student's requests, so it needs enough headroom to serve a
	// whole workshop's traffic without self-throttling into failures during a
	// burst of near-simultaneous workspace requests.
	clientQPS   = 50
	clientBurst = 100
)

const (
	// DefaultNamespace is where student workspaces are created when the lab does
	// not specify one.
	DefaultNamespace = "workshops"
	// DefaultImage is the code-server image used when a lab does not set one.
	DefaultImage = "codercom/code-server:latest"

	// workspaceContainerName is the reserved name of the IDE container (sidecars
	// may not reuse it).
	workspaceContainerName = "workspace"

	// openChamberSessionSecretEnv names the key OpenChamber signs its browser
	// session tokens with. EasyLab sets it (see openChamberEnv) and reads it back
	// (see sessionSecretFromDeployment) so the server can mint a session of its
	// own and spare the student OpenChamber's password prompt.
	openChamberSessionSecretEnv = "OPENCODE_JWT_SECRET"

	labelManagedBy       = "app.kubernetes.io/managed-by"
	labelLabID           = "easylab.io/lab-id"
	labelOwner           = "easylab.io/owner"
	labelName            = "app.kubernetes.io/name"
	annotationIDE        = "easylab.io/ide"
	annotationToken      = "easylab.io/token"
	annotationDomain     = "easylab.io/domain"
	annotationScheme     = "easylab.io/scheme"
	annotationTemplate   = "easylab.io/template"
	annotationOwnerEmail = "easylab.io/owner-email"

	managedByValue = "easylab"

	// nipDomainSuffix is the wildcard-DNS service used to expose workspaces when a
	// lab has no domain: "{ip}.nip.io" resolves to {ip}, so student workspaces are
	// reachable through the ingress controller without any DNS setup.
	nipDomainSuffix = "nip.io"

	// Well-known Traefik ingress controller location. These mirror the defaults
	// ingress.SetupHTTPS installs into; a lab that pre-installs the controller
	// elsewhere simply gets no nip.io fallback (workspace stays in-cluster).
	ingressControllerNamespace = "traefik"
	ingressControllerService   = "traefik"

	schemeHTTPS = "https"
	schemeHTTP  = "http"

	// workspaceIngressClass is the ingress controller workspaces are routed through.
	// Labs provisioned before the move off ingress-nginx still carry the old class
	// on their Ingress; reconcileIngressTLS corrects that.
	workspaceIngressClass = "traefik"

	// clusterIssuerAnnotation asks cert-manager for a per-host certificate. Absent
	// when the lab has a shared wildcard secret to use instead.
	clusterIssuerAnnotation = "cert-manager.io/cluster-issuer"

	// envbuilderImage builds a devcontainer inside the student's own pod: it
	// clones the repo, builds devcontainer.json (image, Dockerfile, features) and
	// then execs the init script in the result.
	envbuilderImage = "ghcr.io/coder/envbuilder:latest"
	// EnvbuilderImage exports envbuilderImage so the server can list it among the
	// images a lab's nodes should pre-pull.
	EnvbuilderImage = envbuilderImage
	// GitCloneImage runs a workspace's git-clone init container (see gitCloneInit).
	GitCloneImage = "alpine/git:latest"

	// ideMountPath is where the IDE bundle is injected in devcontainer mode. The
	// image envbuilder builds is the workshop's own and contains no IDE, so the
	// bundle is copied onto a volume by an init container and started from here.
	ideMountPath  = "/ide"
	ideVolumeName = "ide"

	// workspaceVolumeName holds the student's files: a PVC unless the template
	// opts out with Ephemeral, in which case an EmptyDir of the same size (see
	// createDeployment and workspaceDisk).
	workspaceVolumeName = "workspace"
	// defaultWorkspaceDiskSize is the volume size when a template names none. As
	// a PVC it is what the student's work survives on; as the Ephemeral opt-out's
	// EmptyDir it also bounds the pod so a runaway clone/build can't consume
	// unbounded node ephemeral storage.
	defaultWorkspaceDiskSize = "5Gi"

	// homeSeedMountPath is where the pristine-home seeding init container mounts
	// the workspace volume. It deliberately is not the home directory: the
	// container's own /home/coder must stay the image's copy, since that is what
	// gets copied onto an empty volume. See homeSeedInit.
	homeSeedMountPath = "/mnt/home"

	// A persistent devcontainer workspace cannot mount its volume over the home
	// directory (see createDeployment), so the volume is split in two instead:
	// workspaceProjectSubPath is mounted at the project folder, and
	// workspaceIDEStateSubPath at ideStateMountPath, where the IDE's settings and
	// extensions are kept (see ideStateStep). workspaceRootMountPath is where the
	// init containers mount the volume whole to prepare and fill those two.
	workspaceProjectSubPath  = "project"
	workspaceIDEStateSubPath = "ide-state"
	ideStateMountPath        = "/ide-state"
	workspaceRootMountPath   = "/mnt/workspace"

	// defaultDevcontainerCPURequest/Limit, Memory, and EphemeralStorage are
	// applied (see buildResources) when a devcontainer-enabled template leaves
	// CPU/Memory blank, so its workspace pods aren't BestEffort during
	// envbuilder's CPU/disk-heavy layer-extraction step. An explicit template
	// CPU/Memory always overrides these.
	//
	// CPU request and limit are deliberately different: the request is what the
	// scheduler/cluster-autoscaler size nodes against (a burst of many pods each
	// requesting a full core inflates node count for demand that mostly never
	// materializes), while the limit only bounds worst-case use and is enforced
	// by CFS throttling, which slows a pod rather than crashing it — so a higher
	// limit than request lets extraction burst into a node's actual spare
	// capacity instead of being capped at exactly what was requested. Memory and
	// ephemeral-storage keep request == limit: memory isn't compressible like
	// CPU (a spike can pressure the whole node, not just the offending pod), and
	// ephemeral-storage headroom protects against one runaway build exhausting a
	// node's disk and evicting unrelated pods.
	defaultDevcontainerCPURequest       = "500m"
	defaultDevcontainerCPULimit         = "2"
	defaultDevcontainerMemory           = "2Gi"
	defaultDevcontainerEphemeralStorage = "5Gi"

	// devcontainerConfigMountPath is where a separately-cloned devcontainer config
	// repo (Devcontainer.ConfigRepo) lands, outside the content repo's clone —
	// envbuilder is pointed at it with an absolute ENVBUILDER_DEVCONTAINER_DIR.
	devcontainerConfigMountPath  = "/devcontainer-config"
	devcontainerConfigVolumeName = "devcontainer-config"

	// defaultDevcontainerDirName is where the Dev Container spec puts
	// devcontainer.json, applied when Devcontainer.Dir is empty and ConfigRepo is
	// set — otherwise envbuilder's own default (the same value) applies instead.
	defaultDevcontainerDirName = ".devcontainer"
)

var dns1123Invalid = regexp.MustCompile(`[^a-z0-9-]`)

// ideProfile captures the image/port/paths/binaries the IDE is started from, and
// which of a template's features that IDE can honour. It stays a struct rather
// than a set of constants because devcontainerProfile returns a copy with
// serverBin retargeted at the injected /ide bundle.
type ideProfile struct {
	kind         string
	defaultImage string // "" means the template must set its own image
	port         int32
	workspaceDir string // folder the IDE opens / git repo clones into
	homeDir      string // the IDE user's home; workspaceDir lives under it
	serverBin    string // path to the IDE binary (for exec + extension install)

	// authEnv is the environment variable the IDE reads its access secret
	// (Spec.Token) from.
	authEnv string

	// activityPath is the IDE's last-activity endpoint, fetched through the API
	// server's Service proxy by WorkspaceLastActivity. Empty means the IDE
	// publishes no activity signal, so its workspaces are never auto-paused.
	activityPath string

	// bundleRoot is the self-contained IDE install inside defaultImage, written as
	// a shell expression evaluated in that image; bundleBin is the launcher's path
	// relative to it. Devcontainer mode copies bundleRoot onto the /ide volume and
	// starts bundleBin from there. Both launchers resolve their install root from
	// their own path at startup, so a relocated bundle finds its runtime only if
	// the tree is copied whole and these two stay consistent.
	bundleRoot string
	bundleBin  string

	// Feature support. Templates are validated against these before they are
	// saved (see validateIDEFeatures in internal/server/workspace_yaml.go), so a
	// false here is a backstop rather than the error message an admin sees.
	supportsDevcontainer bool // the IDE ships a relocatable bundle ideInjectInit can copy
	supportsExtensions   bool // serverBin --install-extension means something
	supportsUserSettings bool // the IDE reads a VS Code-style settings.json

	// homeOverridable marks an IDE whose image EasyLab does not control, so homeDir
	// above is only the most likely value and a template may name the one its own
	// image actually uses (see Spec.HomeDir and profileForSpec).
	homeOverridable bool

	// homeCarriesRuntime marks an IDE whose own installation lives inside homeDir,
	// i.e. under the persistent volume. Such a home must be re-seeded when the
	// template's image changes, or the student keeps running the old install
	// forever (see homeSeedInit).
	homeCarriesRuntime bool

	// startArgs returns the arguments that start the IDE server. A profile
	// without one starts under the image's entrypoint with no arguments, and is
	// exec'd as bare serverBin when setup steps wrap the start (see
	// buildBootstrap).
	startArgs func(spec workspace.Spec, p ideProfile) []string
	// profileEnv returns environment the IDE needs beyond authEnv. It is applied
	// before Spec.Env, so a template can still override it.
	profileEnv func(spec workspace.Spec, p ideProfile) ([]corev1.EnvVar, error)
}

// codeServerProfile is the default IDE base.
var codeServerProfile = ideProfile{
	kind:         workspace.IDECodeServer,
	defaultImage: DefaultImage,
	port:         13337,
	workspaceDir: "/home/coder/project",
	homeDir:      "/home/coder",
	serverBin:    "code-server",
	authEnv:      "PASSWORD",
	activityPath: healthzPath,
	// The .deb installs the self-contained bundle here; /usr/bin/code-server is
	// a small wrapper around bin/code-server inside it, which is what serverBin
	// reaches through PATH in plain mode.
	bundleRoot:           "/usr/lib/code-server",
	bundleBin:            "bin/code-server",
	supportsDevcontainer: true,
	supportsExtensions:   true,
	supportsUserSettings: true,
	startArgs:            codeServerStartArgs,
}

// openChamberProfile runs OpenChamber, a web UI around the OpenCode AI coding
// agent, for labs about driving agents rather than editing by hand.
//
// It differs from code-server in four ways that matter here: it has no official
// image (so defaultImage is empty and a template must name one), it reads its
// password and bind address from the environment rather than flags, it publishes
// no activity endpoint, and its own install — including the opencode CLI under
// NPM_CONFIG_PREFIX — lives inside the home directory the volume mounts over.
// The workshop repo is cloned to a direct child of the home rather than into
// OpenChamber's own workspaces/ directory: gitCloneInit creates the clone
// directory as root and chowns only that directory, so a nested path would leave
// the parent root-owned and the student unable to create a sibling worktree in
// it — which is exactly what OpenChamber's multi-run does.
//
// homeDir is upstream's (its Dockerfile creates uid 1000 "openchamber" with that
// home), but it is only a default: having no official image means the home comes
// with whichever image the lab brings, so homeOverridable lets a template say
// otherwise — an image built on the node base, for one, keeps its home at
// /home/node.
//
// serverBin is likewise the image's to provide, and is only reached in wrapped
// mode (a startup script or dotfiles repo), where the setup shell execs it in
// place of the image's own entrypoint. Upstream's image starts OpenChamber from
// its entrypoint script and installs no "openchamber" command, so a lab using
// those keys has to add one — documented in docs/templates.md rather than
// guessed at here, since only the image's author knows how it starts.
var openChamberProfile = ideProfile{
	kind:               workspace.IDEOpenChamber,
	defaultImage:       "",
	port:               3000,
	workspaceDir:       "/home/openchamber/project",
	homeDir:            "/home/openchamber",
	serverBin:          "openchamber",
	authEnv:            "OPENCHAMBER_UI_PASSWORD",
	activityPath:       "",
	homeOverridable:    true,
	homeCarriesRuntime: true,
	startArgs:          func(workspace.Spec, ideProfile) []string { return nil },
	profileEnv:         openChamberEnv,
}

// profileFor returns the IDE profile for a kind. Anything unrecognized — the
// retired "openvscode" value, an empty string, a kind written by a newer build —
// resolves to code-server, which is what those workspaces are actually running.
func profileFor(kind string) ideProfile {
	switch kind {
	case workspace.IDEOpenChamber:
		return openChamberProfile
	default:
		return codeServerProfile
	}
}

// profileForSpec resolves the IDE profile a workspace is built from: the kind's
// profile, with the template's own home directory applied where that IDE allows
// one. It is what createResources uses; profileFor stays the lookup for the
// paths that only need the kind (toWorkspace, the idle probe), which read the
// IDE back from an annotation and have no Spec to hand.
//
// The project directory follows the home rather than staying put, so the clone
// lands inside the volume and under the student's own uid wherever the home is.
func profileForSpec(spec workspace.Spec) ideProfile {
	p := profileFor(spec.IDE)
	home := strings.TrimRight(strings.TrimSpace(spec.HomeDir), "/")
	if home == "" || !p.homeOverridable {
		return p
	}
	p.workspaceDir = path.Join(home, path.Base(p.workspaceDir))
	p.homeDir = home
	return p
}

// DefaultImageForIDE returns the image an IDE's workspaces run when a template
// names none, or "" when that IDE has no default and the template must. It lets
// the server enumerate a lab's images (see internal/server/prepull.go) without
// reaching for code-server's default on a template that never runs it.
func DefaultImageForIDE(ide string) string {
	return profileFor(ide).defaultImage
}

// Backend is a client-go backed workspace.Backend scoped to one cluster + namespace.
type Backend struct {
	client    kubernetes.Interface
	namespace string
	// healthz overrides how a workspace's /healthz is fetched (see
	// WorkspaceLastActivity). Nil outside tests: the fake clientset cannot serve
	// the API server's Service proxy.
	healthz func(ctx context.Context, name string) ([]byte, error)
}

// New builds a kube Backend from a kubeconfig file's contents.
func New(kubeconfig, namespace string) (workspace.Backend, error) {
	if strings.TrimSpace(kubeconfig) == "" {
		return nil, fmt.Errorf("kubeconfig is empty")
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig([]byte(kubeconfig))
	if err != nil {
		return nil, fmt.Errorf("failed to parse kubeconfig: %w", err)
	}
	cfg.QPS = clientQPS
	cfg.Burst = clientBurst
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to build kubernetes client: %w", err)
	}
	return newBackend(cs, namespace), nil
}

// newBackend is the injectable constructor used by tests (with a fake clientset).
func newBackend(client kubernetes.Interface, namespace string) *Backend {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	return &Backend{client: client, namespace: namespace}
}

// workspaceName derives a deterministic, DNS-1123-safe resource name unique per
// (lab, owner identity, template). The lab+template are folded in via a short
// hash so a student can hold one workspace per template, and the same student in
// two labs does not collide within a shared namespace.
//
// identity is the owner's full login email. It is hashed in because the owner
// string alone is not unique: it is a DNS-safe reduction of the local part of an
// email, so john.doe@corp.com and john-doe@other.org reduce to the same owner
// (see usernameFromEmail in internal/server). Without the identity in the hash
// they would resolve to one resource name, and because this function is the
// identity of the workspace, the second student would be handed the first
// student's running workspace and its IDE token. The owner still leads the name
// so it stays recognisable in kubectl output.
//
// Workspaces created before the identity was included carry the name
// legacyWorkspaceName returns; EnsureWorkspace adopts those rather than building
// a second workspace beside a running one.
func workspaceName(labID, owner, identity, template string) string {
	return buildWorkspaceName(owner, labID+"\x00"+template+"\x00"+normalizeIdentity(identity))
}

// legacyWorkspaceName is the name workspaces got before the owner's identity was
// part of the hash. It exists only so an existing workspace can still be found.
func legacyWorkspaceName(labID, owner, template string) string {
	return buildWorkspaceName(owner, labID+"\x00"+template)
}

// normalizeIdentity matches how the server compares login identities: trimmed
// and lowercased, so the same person always hashes to the same workspace.
func normalizeIdentity(identity string) string {
	return strings.ToLower(strings.TrimSpace(identity))
}

func buildWorkspaceName(owner, hashInput string) string {
	owner = sanitizeDNS(owner)
	if owner == "" {
		owner = "student"
	}
	sum := sha1.Sum([]byte(hashInput))
	hash := hex.EncodeToString(sum[:])[:8]
	// Reserve room for "ws-", "-", and the 8-char hash (<=63 total).
	const maxOwner = 63 - len("ws-") - 1 - 8
	if len(owner) > maxOwner {
		owner = owner[:maxOwner]
	}
	return fmt.Sprintf("ws-%s-%s", owner, hash)
}

// ownsDeployment reports whether an existing workspace Deployment may be handed
// to the identity asking for one. A workspace that recorded its owner's email is
// adopted only by that identity. One created before the email was recorded has
// no identity to check and keeps the behaviour it has always had: it belongs to
// the sanitized owner already baked into its name, which is how the server's own
// authorization check treats it too.
func ownsDeployment(dep *appsv1.Deployment, identity string) bool {
	recorded := strings.TrimSpace(dep.Annotations[annotationOwnerEmail])
	if recorded == "" {
		return true
	}
	return normalizeIdentity(recorded) == normalizeIdentity(identity)
}

// deploymentRecordsIdentity reports whether dep names an owner and that owner is
// identity. It is ownsDeployment's fail-closed twin: where that one reads "no
// recorded owner" as "may be handed over", this one reads it as "we do not know
// whose this is", because it gates writing a credential minted over identity.
//
// The difference matters on the adoption path above: a Deployment created before
// the owner's email was recorded is adopted by whoever's sanitized username
// matches its name, and two different emails can sanitize to the same username.
// Stamping a notify token minted over the requester onto such a workspace would
// point its IDE — possibly still in use by the student who created it — at the
// requester's messages.
func deploymentRecordsIdentity(dep *appsv1.Deployment, identity string) bool {
	recorded := strings.TrimSpace(dep.Annotations[annotationOwnerEmail])
	if recorded == "" || strings.TrimSpace(identity) == "" {
		return false
	}
	return normalizeIdentity(recorded) == normalizeIdentity(identity)
}

// sanitizeDNS lowercases and strips characters not allowed in DNS-1123 labels.
func sanitizeDNS(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = dns1123Invalid.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	return s
}

// ingressClassFor returns the IngressClass a spec's Ingress should name, falling
// back to the class EasyLab installs itself. Keeping the fallback here is what
// makes a lab that sets nothing behave exactly as it did before the class became
// configurable.
func ingressClassFor(spec workspace.Spec) string {
	if class := strings.TrimSpace(spec.IngressClass); class != "" {
		return class
	}
	return workspaceIngressClass
}

// ingressLocationFor returns where to find the ingress controller's Service,
// falling back to Traefik's conventional location.
func ingressLocationFor(spec workspace.Spec) (namespace, service string) {
	namespace, service = ingressControllerNamespace, ingressControllerService
	if ns := strings.TrimSpace(spec.IngressNamespace); ns != "" {
		namespace = ns
	}
	if svc := strings.TrimSpace(spec.IngressService); svc != "" {
		service = svc
	}
	return namespace, service
}

// ingressIP returns the external IP assigned to the ingress controller Service,
// or "" when the controller is absent or has no IP yet. Only an IP is usable:
// nip.io encodes an address, so a hostname-only LoadBalancer yields "".
func (b *Backend) ingressIP(ctx context.Context, spec workspace.Spec) string {
	namespace, service := ingressLocationFor(spec)
	svc, err := b.client.CoreV1().Services(namespace).Get(ctx, service, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	for _, ing := range svc.Status.LoadBalancer.Ingress {
		if ing.IP != "" {
			return ing.IP
		}
	}
	return ""
}

// resolveRouting decides how a workspace is exposed and returns the spec to build
// from plus the URL scheme.
//
// A lab with a domain gets "{name}.{domain}" over HTTPS, with certificates issued
// by cert-manager. Without a domain we fall back to nip.io over the ingress-nginx
// LoadBalancer IP, served on plain HTTP: that mode provisions no cert-manager
// ClusterIssuer, so there is nothing to issue a certificate with. When no ingress
// IP is available either, Domain stays empty and the workspace is in-cluster only.
func (b *Backend) resolveRouting(ctx context.Context, spec workspace.Spec) (workspace.Spec, string) {
	if strings.TrimSpace(spec.Domain) != "" {
		return spec, schemeHTTPS
	}
	ip := b.ingressIP(ctx, spec)
	if ip == "" {
		return spec, schemeHTTPS
	}
	spec.Domain = ip + "." + nipDomainSuffix
	spec.ClusterIssuer = ""
	spec.WildcardTLSSecret = ""
	return spec, schemeHTTP
}

// Routing reports the base domain and scheme workspaces are served under, so
// callers can show a lab's public base URL without creating a workspace.
//
// It knows only the lab's domain, so the nip.io fallback looks for the controller
// in Traefik's conventional location. A lab reusing a controller elsewhere and
// running without a domain therefore reports no base URL — which is what it did
// before the location became configurable, and the detect panel now says as much
// rather than leaving the admin to wonder.
func (b *Backend) Routing(ctx context.Context, labDomain string) (string, string) {
	spec, scheme := b.resolveRouting(ctx, workspace.Spec{Domain: labDomain})
	return spec.Domain, scheme
}

func (b *Backend) labels(labID, owner, name string) map[string]string {
	return map[string]string{
		labelManagedBy: managedByValue,
		labelLabID:     sanitizeDNS(labID),
		labelOwner:     sanitizeDNS(owner),
		labelName:      name,
	}
}

// EnsureWorkspace creates the workspace resources if absent and returns the
// current workspace state. It is idempotent.
func (b *Backend) EnsureWorkspace(ctx context.Context, spec workspace.Spec) (workspace.Workspace, error) {
	name := workspaceName(spec.LabID, spec.Owner, spec.OwnerEmail, spec.Template)

	existing, err := b.client.AppsV1().Deployments(b.namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		// A workspace created before the owner's identity was part of the name is
		// still that student's workspace, running under its own hostname and TLS
		// certificate. Keep using it instead of building a second one beside it.
		if legacy := legacyWorkspaceName(spec.LabID, spec.Owner, spec.Template); legacy != name {
			if adopted, legacyErr := b.client.AppsV1().Deployments(b.namespace).Get(ctx, legacy, metav1.GetOptions{}); legacyErr == nil {
				if ownsDeployment(adopted, spec.OwnerEmail) {
					name, existing, err = legacy, adopted, nil
				} else {
					log.Printf("Workspace %s exists but belongs to another identity; creating %s instead", legacy, name)
				}
			}
		}
	}
	if err == nil {
		// The workspace's Ingress was created once and never revisited, so its
		// certificate configuration can be stale (see reconcileIngressTLS). Fix it
		// on the way past — best-effort: a student must still reach their IDE even
		// if the cluster refuses the update.
		if reconcileErr := b.reconcileIngressTLS(ctx, name, spec); reconcileErr != nil {
			log.Printf("Failed to reconcile TLS for workspace %s: %v", name, reconcileErr)
		}
		// Same for where its IDE reads the lab's notifications: a workspace created
		// before the lab had an address to poll, or before this build, carries no
		// endpoint at all and would stay deaf for its whole life otherwise.
		//
		// Only when this Deployment says it is this student's, though. The token is
		// minted over the requester, and the adoption path above accepts a
		// Deployment that records no owner at all, so writing it here on that path
		// could hand one student's IDE another student's messages. A workspace
		// skipped here is not left behind: the background pass in internal/server
		// mints over the Deployment's own recorded owner, so it is reconciled
		// correctly within one cleanup tick.
		if deploymentRecordsIdentity(existing, spec.OwnerEmail) {
			if reconcileErr := b.reconcileNotifyEnv(ctx, name, spec); reconcileErr != nil {
				log.Printf("Failed to reconcile notifications for workspace %s: %v", name, reconcileErr)
			}
		}
		// Workspace already exists — return its actual access token (a freshly
		// generated spec.Token would not match the running pod, which keeps its
		// original token/password) and the routing recorded at create time, which
		// is the only place a nip.io fallback domain is stored.
		return b.toWorkspace(existing, domainFromDeployment(existing), tokenFromDeployment(existing)), nil
	}
	if !apierrors.IsNotFound(err) {
		return workspace.Workspace{}, fmt.Errorf("failed to look up workspace %s: %w", name, err)
	}

	spec, scheme := b.resolveRouting(ctx, spec)
	if err := b.createResources(ctx, name, spec, scheme); err != nil {
		return workspace.Workspace{}, err
	}

	dep, err := b.client.AppsV1().Deployments(b.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return workspace.Workspace{}, fmt.Errorf("failed to read created workspace %s: %w", name, err)
	}
	ws := b.toWorkspace(dep, spec.Domain, spec.Token)
	ws.Created = true
	return ws, nil
}

// GetWorkspace returns the workspace with the given resource name.
func (b *Backend) GetWorkspace(ctx context.Context, name string) (workspace.Workspace, error) {
	dep, err := b.client.AppsV1().Deployments(b.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return workspace.Workspace{}, fmt.Errorf("workspace not found: %s", name)
		}
		return workspace.Workspace{}, fmt.Errorf("failed to get workspace %s: %w", name, err)
	}
	return b.toWorkspace(dep, domainFromDeployment(dep), tokenFromDeployment(dep)), nil
}

// ListWorkspaces returns all workspaces belonging to a lab.
func (b *Backend) ListWorkspaces(ctx context.Context, labID string) ([]workspace.Workspace, error) {
	selector := fmt.Sprintf("%s=%s,%s=%s", labelManagedBy, managedByValue, labelLabID, sanitizeDNS(labID))
	list, err := b.client.AppsV1().Deployments(b.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("failed to list workspaces for lab %s: %w", labID, err)
	}
	out := make([]workspace.Workspace, 0, len(list.Items))
	for i := range list.Items {
		dep := &list.Items[i]
		out = append(out, b.toWorkspace(dep, domainFromDeployment(dep), tokenFromDeployment(dep)))
	}
	return out, nil
}

// DeleteWorkspace removes every resource that makes up a workspace.
func (b *Backend) DeleteWorkspace(ctx context.Context, labID, id string) error {
	// id is the resource name shared by every object in the workspace.
	var firstErr error
	del := func(kind string, err error) {
		if err != nil && !apierrors.IsNotFound(err) && firstErr == nil {
			firstErr = fmt.Errorf("failed to delete %s %s: %w", kind, id, err)
		}
	}
	del("ingress", b.client.NetworkingV1().Ingresses(b.namespace).Delete(ctx, id, metav1.DeleteOptions{}))
	del("service", b.client.CoreV1().Services(b.namespace).Delete(ctx, id, metav1.DeleteOptions{}))
	del("deployment", b.client.AppsV1().Deployments(b.namespace).Delete(ctx, id, metav1.DeleteOptions{}))
	del("pvc", b.client.CoreV1().PersistentVolumeClaims(b.namespace).Delete(ctx, id, metav1.DeleteOptions{}))
	return firstErr
}

// Reachable reports whether the cluster API answers.
func (b *Backend) Reachable(ctx context.Context) bool {
	_, err := b.client.Discovery().ServerVersion()
	return err == nil
}

// createResources creates the PVC (optional), Deployment, Service and Ingress.
func (b *Backend) createResources(ctx context.Context, name string, spec workspace.Spec, scheme string) error {
	labels := b.labels(spec.LabID, spec.Owner, name)
	p := profileForSpec(spec)
	size, hasPVC := workspaceDisk(spec)

	// Devcontainer mode injects the IDE from a relocatable bundle in its own
	// image (see ideInjectInit); an IDE that ships no such bundle cannot be built
	// this way. Validation rejects the combination when the template is saved —
	// refuse here too rather than building a pod that CrashLoops for every
	// student on the template at once.
	if spec.Devcontainer != nil && !p.supportsDevcontainer {
		return fmt.Errorf("the %s IDE does not support devcontainer workspaces", p.kind)
	}

	if hasPVC {
		if err := b.createPVC(ctx, name, labels, size, spec.StorageClass); err != nil {
			return err
		}
	}
	if err := b.createDeployment(ctx, name, labels, spec, p, hasPVC, scheme); err != nil {
		return err
	}
	if err := b.createService(ctx, name, labels, p.port); err != nil {
		return err
	}
	// Only expose the workspace externally when a domain is configured; otherwise
	// an ingress with an empty host would match every request on the controller.
	if workspaceHost(name, spec.Domain) != "" {
		if err := b.createIngress(ctx, name, labels, spec); err != nil {
			return err
		}
	}
	return nil
}

// workspaceDisk reports the volume size for a workspace and whether it is backed
// by a PVC. Persistence is the default — a template opts out with Ephemeral —
// so DiskSize only sizes the volume rather than deciding whether there is one.
func workspaceDisk(spec workspace.Spec) (size string, persistent bool) {
	if s := strings.TrimSpace(spec.DiskSize); s != "" {
		return s, !spec.Ephemeral
	}
	return defaultWorkspaceDiskSize, !spec.Ephemeral
}

func (b *Backend) createPVC(ctx context.Context, name string, labels map[string]string, size, storageClass string) error {
	qty, err := resource.ParseQuantity(size)
	if err != nil {
		return fmt.Errorf("invalid disk size %q: %w", size, err)
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: b.namespace, Labels: labels},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: qty},
			},
		},
	}
	// Left unset the cluster's default StorageClass applies, which is what every
	// EasyLab-provisioned cluster wants; an explicit class is for BYO clusters
	// whose default would pin the volume to a single node.
	if sc := strings.TrimSpace(storageClass); sc != "" {
		pvc.Spec.StorageClassName = &sc
	}
	if _, err := b.client.CoreV1().PersistentVolumeClaims(b.namespace).Create(ctx, pvc, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("failed to create PVC %s: %w", name, err)
	}
	return nil
}

func (b *Backend) createDeployment(ctx context.Context, name string, labels map[string]string, spec workspace.Spec, p ideProfile, hasPVC bool, scheme string) error {
	image := spec.Image
	if image == "" {
		image = p.defaultImage
	}
	// An IDE with no default image (OpenChamber publishes none) is unusable
	// without one. Templates are validated for this before they are saved, so
	// reaching here means a lab persisted by an older build: fail with something
	// an admin can act on rather than creating a Deployment with no image.
	if strings.TrimSpace(image) == "" {
		return fmt.Errorf("workspace template has no image and the %s IDE has no default: set an image on the template", p.kind)
	}

	// Both clone modes below reference the secret rather than reading it, so a bad
	// reference would otherwise surface only as a stuck pod.
	if strings.TrimSpace(spec.GitRepo) != "" {
		if err := b.verifyGitAuthSecret(ctx, spec.GitAuthSecret); err != nil {
			return err
		}
	}

	// The IDE's own environment comes first, so a template's Env can override it;
	// the access secret comes last, so a template cannot shadow the password the
	// student was handed.
	env := []corev1.EnvVar{}
	if p.profileEnv != nil {
		profileEnv, err := p.profileEnv(spec, p)
		if err != nil {
			return err
		}
		env = append(env, profileEnv...)
	}
	for k, v := range spec.Env {
		env = append(env, corev1.EnvVar{Name: k, Value: v})
	}
	env = append(env, corev1.EnvVar{Name: p.authEnv, Value: spec.Token})
	// After the template's Env for the same reason as the access secret: these are
	// what the in-IDE notification extension reads, and a template must not be
	// able to point it somewhere else. Both are absent when the lab has nowhere
	// for the IDE to poll, and the extension is then not installed either.
	if url := strings.TrimSpace(spec.NotifyURL); url != "" {
		env = append(env,
			corev1.EnvVar{Name: envNotifyURL, Value: url},
			corev1.EnvVar{Name: envNotifyToken, Value: spec.NotifyToken},
		)
		// Lets the extension ask for this template's slides link. Only set on new
		// workspaces: reconcileNotifyEnv deliberately never adds it, since that
		// would restart running workspaces.
		if tpl := strings.TrimSpace(spec.Template); tpl != "" {
			env = append(env, corev1.EnvVar{Name: envTemplate, Value: tpl})
		}
	}

	container := corev1.Container{
		Name:  workspaceContainerName,
		Image: image,
		// Every workspace pod on a lab shares the same handful of images; once one
		// pod has pulled it onto a node, the rest should reuse that cache instead
		// of re-hitting the registry (Always, the default for a :latest tag, does
		// not — see the same field on the init containers below for why that
		// matters at burst scale).
		ImagePullPolicy: corev1.PullIfNotPresent,
		Ports:           []corev1.ContainerPort{{ContainerPort: p.port, Name: "http"}},
		Env:             env,
		// A baked (PrebuiltImage) devcontainer is an ordinary pull + IDE start, the
		// same cost profile as a plain image: workspace — it does not run envbuilder's
		// extraction step, so it should not carry the beefier devcontainer defaults.
		Resources: buildResources(spec.CPU, spec.Memory, spec.CPULimit, spec.MemoryLimit, spec.Devcontainer != nil && spec.Devcontainer.PrebuiltImage == ""),
		// Only mark the pod Ready once the IDE is actually listening — a wrapped
		// startup script runs before the server exec, so the port opens late.
		ReadinessProbe: &corev1.Probe{
			ProbeHandler:        corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt(int(p.port))}},
			InitialDelaySeconds: 5,
			PeriodSeconds:       10,
		},
	}

	volumes := []corev1.Volume{}
	initContainers := []corev1.Container{}

	if spec.Devcontainer != nil {
		dockerConfig, err := b.envbuilderDockerConfig(ctx, spec.Devcontainer.RegistryAuthSecret, spec.Devcontainer.CacheRepo)
		if err != nil {
			return err
		}
		applyDevcontainer(&container, spec, devcontainerProfile(p), dockerConfig)
		initContainers = append(initContainers, ideInjectInit(p))
		volumes = append(volumes, corev1.Volume{
			Name:         ideVolumeName,
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
		})
		// A separately-cloned devcontainer config repo lands on its own volume,
		// outside the content repo's clone — envbuilder is pointed at it with an
		// absolute ENVBUILDER_DEVCONTAINER_DIR (see devcontainerEnv). A baked
		// (PrebuiltImage) workspace never runs envbuilder, so nothing reads this
		// clone — skip it.
		if repo := strings.TrimSpace(spec.Devcontainer.ConfigRepo); repo != "" && spec.Devcontainer.PrebuiltImage == "" {
			initContainers = append(initContainers, devcontainerConfigCloneInit(repo, spec.Devcontainer.ConfigBranch, spec.Devcontainer.ConfigAuthSecret))
			volumes = append(volumes, corev1.Volume{
				Name:         devcontainerConfigVolumeName,
				VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
			})
		}
	} else if command, args, wrapped := buildBootstrap(spec, p); wrapped {
		// Setup (startup script / dotfiles / extensions) wraps the IDE start command;
		// otherwise the plain per-IDE args run under the image entrypoint.
		container.Command = command
		container.Args = args
	} else {
		container.Args = args
	}

	// A workspace directory is needed whenever the workspace is persistent or
	// there's a git repo to clone into (a plain clone below, or envbuilder's own
	// clone in devcontainer mode). Only an Ephemeral template with no repo goes
	// without one.
	if hasPVC || strings.TrimSpace(spec.GitRepo) != "" {
		// A persistent plain workspace mounts the volume over the whole home
		// directory rather than just the project folder, so the student keeps their
		// installed extensions, IDE settings and dotfiles across a reschedule and
		// not only the files under project/. workspaceDir lives inside homeDir, so
		// every path the IDE, the clone and envbuilder reference is unchanged.
		//
		// Devcontainer mode is excluded on purpose: envbuilder replaces the entire
		// root filesystem and preserves only ENVBUILDER_IGNORE_PATHS (see
		// devcontainerEnv), and a devcontainer image's user home is frequently not
		// homeDir at all. A persistent devcontainer workspace splits the volume
		// instead: one sub-directory at the project folder, another at
		// ideStateMountPath for the IDE's settings and extensions (see
		// ideStateStep), which would otherwise be lost with the container.
		mountPath := p.workspaceDir
		cloneDir := p.workspaceDir
		seedHome := hasPVC && spec.Devcontainer == nil
		splitVolume := hasPVC && spec.Devcontainer != nil
		if seedHome {
			mountPath = p.homeDir
		}

		if splitVolume {
			container.VolumeMounts = append(container.VolumeMounts,
				corev1.VolumeMount{Name: workspaceVolumeName, MountPath: p.workspaceDir, SubPath: workspaceProjectSubPath},
				corev1.VolumeMount{Name: workspaceVolumeName, MountPath: ideStateMountPath, SubPath: workspaceIDEStateSubPath},
			)
			// The init containers see the volume whole, so the clone lands in the
			// sub-directory the IDE container mounts at workspaceDir.
			mountPath = workspaceRootMountPath
			cloneDir = path.Join(workspaceRootMountPath, workspaceProjectSubPath)
		} else {
			container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{Name: workspaceVolumeName, MountPath: mountPath})
		}
		vol := corev1.Volume{Name: workspaceVolumeName}
		if hasPVC {
			vol.VolumeSource = corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name},
			}
		} else {
			sizeLimit := resource.MustParse(defaultWorkspaceDiskSize)
			vol.VolumeSource = corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &sizeLimit},
			}
		}
		volumes = append(volumes, vol)

		// Ordered before the clone, which creates the project directory inside the
		// home the seeding is there to populate.
		if seedHome {
			initContainers = append(initContainers, homeSeedInit(image, p.homeDir, p.homeCarriesRuntime))
		}
		// Likewise ordered before the clone, which fills one of the directories
		// this creates.
		if splitVolume {
			initContainers = append(initContainers, workspaceDirsInit(p.defaultImage))
		}
		// In devcontainer mode envbuilder does its own clone, so a git-clone init
		// container would only race it for the same directory — unless the workspace
		// is running a baked (PrebuiltImage) image, which has no envbuilder to do it
		// and needs the ordinary clone, same as a plain image: + git_repo template.
		// A bake that also snapshotted the repo (PrebuiltRepo) seeds from the image
		// instead, so starting the workspace never reaches the git host at all.
		if strings.TrimSpace(spec.GitRepo) != "" && (spec.Devcontainer == nil || spec.Devcontainer.PrebuiltImage != "") {
			if spec.Devcontainer != nil && spec.Devcontainer.PrebuiltRepo {
				initContainers = append(initContainers, bakedRepoSeedInit(spec.Devcontainer.PrebuiltImage, cloneDir, mountPath))
			} else {
				initContainers = append(initContainers, gitCloneInit(spec.GitRepo, spec.GitBranch, cloneDir, mountPath, spec.GitAuthSecret, spec.GitShallow))
			}
		}
	}

	// ConfigMap/Secret mounts.
	for i, m := range spec.Mounts {
		vol, mount, ok := buildMount(i, m)
		if !ok {
			continue
		}
		volumes = append(volumes, vol)
		container.VolumeMounts = append(container.VolumeMounts, mount)
	}

	containers := []corev1.Container{container}
	// Sidecar containers (e.g. a database) co-located in the pod.
	for _, sc := range spec.Sidecars {
		if c, ok := buildSidecar(sc); ok {
			containers = append(containers, c)
		}
	}

	replicas := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: b.namespace,
			Labels:    labels,
			Annotations: map[string]string{
				annotationDomain:     spec.Domain,
				annotationScheme:     scheme,
				annotationIDE:        p.kind,
				annotationToken:      spec.Token,
				annotationTemplate:   spec.Template,
				annotationOwnerEmail: spec.OwnerEmail,
			},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			// The workspace volume is ReadWriteOnce, so the default RollingUpdate
			// (which for a single replica surges a second pod before removing the
			// first) would deadlock the replacement on a Multi-Attach error. A
			// workspace has one user and no availability to preserve anyway.
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			// Generous deadline so a long image pull or apt-get startup script does
			// not get marked ProgressDeadlineExceeded (→ failed) prematurely.
			ProgressDeadlineSeconds: int32Ptr(1800),
			Selector:                &metav1.LabelSelector{MatchLabels: map[string]string{labelName: name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
					// A workspace holds a student's live session for the length of a
					// workshop. On clusters running the autoscaler (AKS enables it
					// whenever min/max node counts are set) it would otherwise be fair
					// game for a consolidation drain mid-session — survivable now that
					// the volume persists, but still a lost IDE connection and a
					// restarted environment for no gain.
					Annotations: map[string]string{"cluster-autoscaler.kubernetes.io/safe-to-evict": "false"},
				},
				Spec: corev1.PodSpec{
					// Both IDE images run as uid/gid 1000; fsGroup makes freshly
					// provisioned PVCs group-writable so the IDE can write.
					SecurityContext: &corev1.PodSecurityContext{FSGroup: int64Ptr(1000)},
					// A devcontainer build relocates the whole root filesystem, and
					// envbuilder cannot remount the projected service-account token — it
					// dies with "temp remount ... permission denied". The workspace never
					// calls the Kubernetes API, so the token is only dead weight (and
					// something a student with a shell should not be handed); dropping it
					// removes the mount the build trips on. Plain workspaces keep the
					// cluster default.
					AutomountServiceAccountToken: automountServiceAccountToken(spec),
					// Pod-level, so it covers the IDE image, the sidecars and the init
					// containers alike. The devcontainer build pulls from inside the pod
					// with its own credentials and is unaffected by this.
					ImagePullSecrets: imagePullSecrets(workspacePullSecrets(spec)),
					InitContainers:   initContainers,
					Containers:       containers,
					Volumes:          volumes,
					NodeSelector:     spec.NodeSelector,
				},
			},
		},
	}
	if _, err := b.client.AppsV1().Deployments(b.namespace).Create(ctx, dep, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("failed to create deployment %s: %w", name, err)
	}
	return nil
}

func int64Ptr(v int64) *int64 { return &v }
func int32Ptr(v int32) *int32 { return &v }

// automountServiceAccountToken opts devcontainer workspaces out of the projected
// service-account token: envbuilder remounts the whole filesystem to build and
// fails on that mount ("temp remount ... permission denied"). Returning nil leaves
// the cluster default for plain workspaces, so their behaviour is unchanged.
func automountServiceAccountToken(spec workspace.Spec) *bool {
	if spec.Devcontainer == nil {
		return nil
	}
	v := false
	return &v
}

// openFolder returns the directory the IDE should open (repo subfolder or the
// workspace root).
func openFolder(spec workspace.Spec, p ideProfile) string {
	if f := strings.Trim(strings.TrimSpace(spec.GitFolder), "/"); f != "" {
		return p.workspaceDir + "/" + f
	}
	return p.workspaceDir
}

// ideStartArgs returns the args that start the IDE server, as the profile
// defines them. A profile without startArgs starts under the image's own
// entrypoint with no arguments.
func ideStartArgs(spec workspace.Spec, p ideProfile) []string {
	if p.startArgs == nil {
		return nil
	}
	return p.startArgs(spec, p)
}

// codeServerStartArgs binds code-server to the pod's port and opens the
// student's folder, which is code-server's positional argument.
func codeServerStartArgs(spec workspace.Spec, p ideProfile) []string {
	args := []string{"--bind-addr", fmt.Sprintf("0.0.0.0:%d", p.port), "--auth", "password"}
	// VS Code runs no automatic task in an untrusted workspace, so a lab that
	// wants its repo's folder-open tasks to start on their own needs trust out of
	// the way — and the only thing that reliably turns it off in code-server is
	// this flag. It is session-scoped, so it is passed on every start rather than
	// written into the student's home once.
	if spec.AutoRunTasks {
		args = append(args, "--disable-workspace-trust")
	}
	// The folder is positional: it stays last, or code-server reads the flag
	// after it as a second folder.
	return append(args, openFolder(spec, p))
}

// openChamberEnv is OpenChamber's environment beyond its password.
//
// OPENCHAMBER_HOST is load-bearing, not cosmetic: the CLI binds 127.0.0.1 by
// default, and the readiness probe is a TCP dial from the kubelet, so a
// loopback bind means the pod never goes Ready and the student waits forever.
// Upstream's Docker entrypoint sets it, but the image is the admin's, so we set
// it ourselves rather than depending on theirs.
//
// OPENCODE_JWT_SECRET signs the UI's own auth tokens. Left unset, OpenChamber
// generates one per start, so every pod restart — including an idle pause and
// resume — signs the student out. A per-workspace value keeps them signed in:
// it is stable for the workspace's life, because EnsureWorkspace returns early
// once the Deployment exists and scaling 0->1 reuses the pod template.
func openChamberEnv(_ workspace.Spec, _ ideProfile) ([]corev1.EnvVar, error) {
	secret, err := randomSecretHex()
	if err != nil {
		return nil, fmt.Errorf("failed to generate OpenChamber session secret: %w", err)
	}
	return []corev1.EnvVar{
		{Name: "OPENCHAMBER_HOST", Value: "0.0.0.0"},
		{Name: openChamberSessionSecretEnv, Value: secret},
	}, nil
}

// randomSecretHex returns 256 bits of randomness, hex-encoded.
func randomSecretHex() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("failed to read random bytes: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// buildBootstrap returns the container command/args. When a startup script,
// dotfiles repo, or extensions are configured it returns a wrapped command that
// runs setup best-effort and then execs the IDE; otherwise it returns the plain
// IDE args (wrapped=false) to run under the image's entrypoint.
func buildBootstrap(spec workspace.Spec, p ideProfile) (command, args []string, wrapped bool) {
	setup := setupSteps(spec, p)
	if setup == "" {
		return nil, ideStartArgs(spec, p), false
	}
	return []string{"/bin/bash", "-lc", setup + ideExecLine(spec, p)}, nil, true
}

// setupSteps returns the best-effort setup lines (startup script, dotfiles,
// extensions) that run before the IDE starts, or "" when there is nothing to do.
// Shared by the plain bootstrap and the devcontainer init script so a workspace
// is provisioned the same way whichever built its image.
func setupSteps(spec workspace.Spec, p ideProfile) string {
	var b strings.Builder
	if s := strings.TrimSpace(spec.StartupScript); s != "" {
		fmt.Fprintf(&b, "{ %s ; } || true\n", s)
	}
	if repo := strings.TrimSpace(spec.DotfilesRepo); repo != "" {
		fmt.Fprintf(&b, "if git clone %s \"$HOME/.dotfiles\"; then for s in install.sh setup.sh bootstrap.sh; do [ -x \"$HOME/.dotfiles/$s\" ] && \"$HOME/.dotfiles/$s\" && break; done; fi\n", shellQuote(repo))
	}
	// Settings and extensions are VS Code concepts. An IDE that has no notion of
	// them skips both rather than running a flag its binary does not know:
	// validation rejects the combination up front, so this is the backstop for a
	// lab saved before that rule existed.
	if p.supportsUserSettings {
		if line := userSettingsStep(effectiveUserSettings(spec)); line != "" {
			b.WriteString(line)
		}
	}
	if p.supportsExtensions {
		for _, ext := range spec.Extensions {
			ext = strings.TrimSpace(ext)
			if ext == "" {
				continue
			}
			fmt.Fprintf(&b, "%s --install-extension %s || true\n", p.serverBin, shellQuote(ext))
		}
	}
	// Last, so a template's own extensions are installed whatever this one does.
	b.WriteString(notifyExtensionStep(spec, p))
	return b.String()
}

// autoRunTasksSettingKey is the VS Code setting that decides whether a folder's
// "runOn": "folderOpen" tasks run without asking. Its values are the strings
// "on" and "off": a JSON boolean there is ignored, silently, which in a workshop
// is the worst way to learn a setting was wrong.
const autoRunTasksSettingKey = "task.allowAutomaticTasks"

// effectiveUserSettings returns the settings to seed the IDE's user
// settings.json with: the template's own, plus what a template option implies.
//
// Only Spec.AutoRunTasks adds anything today, and it adds the second half of
// what an automatic task needs — the first being the trust flag in
// codeServerStartArgs. The two are one option precisely because each is inert
// without the other.
//
// A template's own value wins, decided on the key being present rather than on
// what it holds: vscode_settings accepts any JSON value, so an admin who wrote
// the key at all meant it — "off" included, which is how a lab keeps automatic
// tasks off while still starting the IDE with trust disabled.
//
// The template's map is never written to. specFromTemplate passes the map stored
// on the job itself, so merging in place would persist into the lab's job file
// and into its templates export.
func effectiveUserSettings(spec workspace.Spec) map[string]any {
	if !spec.AutoRunTasks {
		return spec.VSCodeSettings
	}
	if _, ok := spec.VSCodeSettings[autoRunTasksSettingKey]; ok {
		return spec.VSCodeSettings
	}
	out := make(map[string]any, len(spec.VSCodeSettings)+1)
	for k, v := range spec.VSCodeSettings {
		out[k] = v
	}
	out[autoRunTasksSettingKey] = "on"
	return out
}

// userSettingsStep returns the line that seeds the IDE's user settings.json, or
// "" when there are no settings (or they cannot be encoded — validation rejects
// those before a template is saved). The User layer rather than Machine, because
// code-server ignores application-scoped settings such as
// security.workspace.trust.enabled at Machine level.
//
// It only writes when the file does not exist: on a persistent home that is the
// first start, so the student's own changes survive every restart after it.
func userSettingsStep(settings map[string]any) string {
	if len(settings) == 0 {
		return ""
	}
	content, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return ""
	}
	return fmt.Sprintf("d=\"${XDG_DATA_HOME:-$HOME/.local/share}/code-server/User\"; [ -e \"$d/settings.json\" ] || { mkdir -p \"$d\" && printf '%%s\\n' %s > \"$d/settings.json\"; } || true\n",
		shellQuote(string(content)))
}

// ideExecLine returns the line that execs the IDE with its start args,
// shell-quoted. An IDE started purely from its environment contributes no args,
// so this is just "exec <serverBin>" for it.
func ideExecLine(spec workspace.Spec, p ideProfile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "exec %s", p.serverBin)
	for _, a := range ideStartArgs(spec, p) {
		fmt.Fprintf(&b, " %s", shellQuote(a))
	}
	return b.String()
}

// devcontainerProfile retargets an IDE profile at the injected bundle: in
// devcontainer mode the IDE is not in the image, it sits on the /ide volume.
func devcontainerProfile(p ideProfile) ideProfile {
	p.serverBin = ideMountPath + "/" + p.bundleBin
	return p
}

// applyDevcontainer turns the workspace container into an envbuilder build of the
// repo's devcontainer.json.
//
// envbuilder clones the repo, builds devcontainer.json (image or Dockerfile, plus
// features) into the container's own filesystem, then drops root and execs the
// init script inside the result. Because the build replaces the filesystem,
// anything the IDE needs must arrive on a volume the build is told to leave alone.
func applyDevcontainer(c *corev1.Container, spec workspace.Spec, p ideProfile, dockerConfig string) {
	if img := strings.TrimSpace(spec.Devcontainer.PrebuiltImage); img != "" {
		applyPrebuiltDevcontainer(c, spec, p, img)
		return
	}
	c.Image = envbuilderImage
	// envbuilder requires root to build; it drops to the devcontainer's user
	// before running the init script, so the IDE itself does not stay root.
	c.SecurityContext = &corev1.SecurityContext{RunAsUser: int64Ptr(0)}
	c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: ideVolumeName, MountPath: ideMountPath})
	if spec.Devcontainer != nil && strings.TrimSpace(spec.Devcontainer.ConfigRepo) != "" {
		// envbuilder reads devcontainer.json from here at build time — see
		// devcontainerEnv's ENVBUILDER_DEVCONTAINER_DIR.
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: devcontainerConfigVolumeName, MountPath: devcontainerConfigMountPath})
	}
	// envbuilder is driven entirely by env; its own entrypoint must run.
	c.Command = nil
	c.Args = nil
	c.Env = append(c.Env, devcontainerEnv(spec, p, dockerConfig)...)
}

// applyPrebuiltDevcontainer runs a previously-baked devcontainer image directly,
// skipping envbuilder entirely. The image carries the devcontainer's environment but
// no IDE, so it still needs the same IDE-injection volume a live envbuilder build
// gets — just no build to configure, and no forced root (that was only ever an
// envbuilder-needs-root-to-build artifact).
func applyPrebuiltDevcontainer(c *corev1.Container, spec workspace.Spec, p ideProfile, image string) {
	c.Image = image
	c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: ideVolumeName, MountPath: ideMountPath})
	script := devcontainerInitScript(spec, p)
	if user := strings.TrimSpace(spec.Devcontainer.RemoteUser); user != "" {
		// envbuilder normally drops to the devcontainer's declared remoteUser itself
		// before running the init script; bypassing envbuilder here loses that, so
		// replicate it with su rather than resolving a numeric UID for a
		// SecurityContext — the image's own /etc/passwd already knows this user.
		script = fmt.Sprintf("exec su -s /bin/bash %s -c %s", shellQuote(user), shellQuote(script))
	}
	c.Command = []string{"/bin/bash", "-lc", script}
	c.Args = nil
}

// devcontainerEnv builds envbuilder's configuration.
func devcontainerEnv(spec workspace.Spec, p ideProfile, dockerConfig string) []corev1.EnvVar {
	dc := spec.Devcontainer

	// What the build must not wipe: the injected IDE, and the student's files —
	// plus a separately-cloned devcontainer config repo, if any.
	ignorePaths := []string{ideMountPath, p.workspaceDir, ideStateMountPath}
	configRepo := strings.TrimSpace(dc.ConfigRepo)
	if configRepo != "" {
		ignorePaths = append(ignorePaths, devcontainerConfigMountPath)
	}

	env := []corev1.EnvVar{
		{Name: "ENVBUILDER_GIT_URL", Value: gitURLWithRef(spec.GitRepo, spec.GitBranch)},
		// Clone where a plain workspace clones, so git_folder and the IDE's open
		// folder mean the same thing in both modes.
		{Name: "ENVBUILDER_WORKSPACE_FOLDER", Value: p.workspaceDir},
		{Name: "ENVBUILDER_INIT_SCRIPT", Value: devcontainerInitScript(spec, p)},
		{Name: "ENVBUILDER_IGNORE_PATHS", Value: strings.Join(ignorePaths, ",")},
		// A failed build must fail the pod. Continuing would present a workspace
		// that looks fine but is missing everything the devcontainer installs.
		{Name: "ENVBUILDER_EXIT_ON_BUILD_FAILURE", Value: "true"},
	}

	if configRepo != "" {
		// devcontainer.json lives in the separately-cloned config repo rather than
		// the content repo — point envbuilder at its absolute path on the config
		// volume instead of a path relative to the content clone. Defaulted here
		// (rather than left to envbuilder) because an absolute
		// ENVBUILDER_DEVCONTAINER_DIR is always set in this branch.
		dir := strings.TrimSpace(dc.Dir)
		if dir == "" {
			dir = defaultDevcontainerDirName
		}
		env = append(env, corev1.EnvVar{Name: "ENVBUILDER_DEVCONTAINER_DIR", Value: path.Join(devcontainerConfigMountPath, dir)})
	} else if v := strings.TrimSpace(dc.Dir); v != "" {
		env = append(env, corev1.EnvVar{Name: "ENVBUILDER_DEVCONTAINER_DIR", Value: v})
	}
	if v := strings.TrimSpace(dc.CacheRepo); v != "" {
		env = append(env,
			corev1.EnvVar{Name: "ENVBUILDER_CACHE_REPO", Value: v},
			// Push the built layers so the next student starts from the cache rather
			// than repeating the build. This is the whole point of requiring a cache
			// repo: the first workspace pays the build, the rest do not.
			corev1.EnvVar{Name: "ENVBUILDER_PUSH_IMAGE", Value: "true"},
		)
	}
	if v := strings.TrimSpace(dc.FallbackImage); v != "" {
		env = append(env, corev1.EnvVar{Name: "ENVBUILDER_FALLBACK_IMAGE", Value: v})
	}
	if dockerConfig != "" {
		env = append(env, corev1.EnvVar{Name: "ENVBUILDER_DOCKER_CONFIG_BASE64", Value: dockerConfig})
	}
	if dc.Insecure {
		env = append(env, corev1.EnvVar{Name: "ENVBUILDER_INSECURE", Value: "true"})
	}
	// Same opt-in as the plain clone's --depth 1 (see gitCloneInit).
	if spec.GitShallow {
		env = append(env, corev1.EnvVar{Name: "ENVBUILDER_GIT_CLONE_DEPTH", Value: "1"})
	}
	// Credentials for a private workshop repo, by reference so the token stays out
	// of the Deployment. Safe to hand envbuilder despite the IDE running as its
	// child: envbuilder's run() defers options.UnsetEnv(), which strips both the
	// prefixed and unprefixed names before it execs the init script, so the
	// student's shell does not inherit the workshop author's token.
	//
	// That behaviour is what makes this safe, and envbuilderImage tracks :latest —
	// if the scrub ever goes away, the token would reach every student. The
	// end-to-end check for it is in docs/templates.md.
	if s := strings.TrimSpace(spec.GitAuthSecret); s != "" {
		env = append(env, basicAuthEnv(s, "ENVBUILDER_GIT_USERNAME", "ENVBUILDER_GIT_PASSWORD")...)
	}
	return env
}

// devcontainerInitScript is what envbuilder execs inside the image it just built.
// It applies the same setup a plain workspace gets, then starts the IDE from the
// injected bundle rather than from the image, which has none.
func devcontainerInitScript(spec workspace.Spec, p ideProfile) string {
	return ideStateStep() + setupSteps(spec, p) + ideExecLine(spec, p)
}

// ideStateStep returns the line that makes the IDE keep its settings and
// extensions on the workspace volume in devcontainer mode, where the home
// directory itself is not persisted: it replaces code-server's data directory
// with a symlink to ideStateMountPath. A symlink rather than --user-data-dir, so
// the settings seeding and the extension installs in setupSteps follow it without
// each needing to be told.
//
// It guards itself rather than taking a flag: an Ephemeral workspace has nothing
// mounted there, and a devcontainer user outside gid 1000 cannot write to it —
// both then keep the data directory in the home, exactly as before. Anything the
// image already ships in that directory is carried over first, without
// overwriting what a returning student has.
func ideStateStep() string {
	return fmt.Sprintf("s=%s; d=\"${XDG_DATA_HOME:-$HOME/.local/share}/code-server\"; if [ -w \"$s\" ] && [ ! -L \"$d\" ]; then mkdir -p \"${d%%/*}\" && { [ ! -d \"$d\" ] || { cp -an \"$d/.\" \"$s/\"; rm -rf \"$d\"; }; } && ln -s \"$s\" \"$d\"; fi || true\n",
		ideStateMountPath)
}

// gitURLWithRef appends the branch the way envbuilder takes it: as a fragment on
// the clone URL rather than a separate option.
func gitURLWithRef(repo, branch string) string {
	repo = strings.TrimSpace(repo)
	if b := strings.TrimSpace(branch); b != "" {
		return repo + "#refs/heads/" + b
	}
	return repo
}

// ideInjectInit copies the IDE bundle onto a shared volume so the built
// devcontainer has an IDE to start.
func ideInjectInit(p ideProfile) corev1.Container {
	// Run as root: the emptyDir mount root at ideMountPath is owned by root, but the
	// IDE image's default user is uid 1000. As uid 1000 both the copy and the chmod
	// fail with EPERM on the mount root itself -- cp -a can't set its timestamps and
	// chmod -R can't change its mode. Root sidesteps that, and a+rX below is what
	// grants the devcontainer's own (possibly non-root) user read/execute access.
	// cp -dR rather than -a: we neither need nor want source ownership/timestamps,
	// and -d keeps the bundle's relative node_modules/.bin symlinks as links, which
	// still resolve once the tree lands at ideMountPath. Dereferencing instead would
	// turn any inert dangling link into a failed init container.
	script := fmt.Sprintf(`cp -dR "%s/." %s/ && chmod -R a+rX %s`,
		p.bundleRoot, ideMountPath, ideMountPath)
	return corev1.Container{
		Name:  "ide-inject",
		Image: p.defaultImage,
		// See the workspace container's ImagePullPolicy comment: this image is the
		// same one on every workspace pod, so once a node has it, later pods on
		// that node should reuse it rather than re-hitting the registry.
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"sh", "-c", script},
		SecurityContext: &corev1.SecurityContext{RunAsUser: int64Ptr(0)},
		VolumeMounts:    []corev1.VolumeMount{{Name: ideVolumeName, MountPath: ideMountPath}},
	}
}

// dockerConfigFromSecret reads a dockerconfigjson Secret and base64-encodes it for
// ENVBUILDER_DOCKER_CONFIG_BASE64. Credentials are referenced by Secret name
// rather than carried in the lab config, so they never reach the templates export.
// An empty name means an anonymous cache registry, which is allowed.
func (b *Backend) dockerConfigFromSecret(ctx context.Context, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}

	sec, err := b.client.CoreV1().Secrets(b.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("failed to read registry auth secret %q: %w", name, err)
	}
	for _, key := range []string{corev1.DockerConfigJsonKey, "config.json"} {
		if data := sec.Data[key]; len(data) > 0 {
			return base64.StdEncoding.EncodeToString(data), nil
		}
	}
	return "", fmt.Errorf("registry auth secret %q has no %q key", name, corev1.DockerConfigJsonKey)
}

// envbuilderDockerConfig is dockerConfigFromSecret plus, when cacheRepo is this
// backend's own in-cluster registry, that registry's generated credentials — which
// no template names, because the template never sees them. They are merged into
// rather than substituted for the named Secret's config: a template can still need
// its own registry_auth_secret alongside, e.g. for a private base image.
func (b *Backend) envbuilderDockerConfig(ctx context.Context, secretName, cacheRepo string) (string, error) {
	encoded, err := b.dockerConfigFromSecret(ctx, secretName)
	if err != nil {
		return "", err
	}
	host, _, _ := splitImageRef(strings.TrimSpace(cacheRepo))
	if !isOwnRegistryHost(host) {
		return encoded, nil
	}
	own, err := b.registryAuths(ctx)
	if err != nil {
		return "", err
	}
	if len(own) == 0 {
		return encoded, nil
	}

	// Decoded loosely so anything else the named Secret's config carries (credHelpers,
	// other top-level keys) survives the merge untouched.
	cfg := map[string]json.RawMessage{}
	auths := map[string]json.RawMessage{}
	if encoded != "" {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return "", fmt.Errorf("failed to decode registry auth secret %q: %w", secretName, err)
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return "", fmt.Errorf("failed to parse registry auth secret %q: %w", secretName, err)
		}
		if a, ok := cfg["auths"]; ok {
			if err := json.Unmarshal(a, &auths); err != nil {
				return "", fmt.Errorf("failed to parse registry auth secret %q: %w", secretName, err)
			}
		}
	}
	for h, auth := range own {
		entry, err := json.Marshal(auth)
		if err != nil {
			return "", fmt.Errorf("failed to encode registry credentials: %w", err)
		}
		auths[h] = entry
	}
	mergedAuths, err := json.Marshal(auths)
	if err != nil {
		return "", fmt.Errorf("failed to encode registry credentials: %w", err)
	}
	cfg["auths"] = mergedAuths
	merged, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("failed to encode registry credentials: %w", err)
	}
	return base64.StdEncoding.EncodeToString(merged), nil
}

// verifyGitAuthSecret checks the referenced basic-auth Secret exists and carries
// the keys the clone will read, so a typo fails here — where the admin sees it —
// rather than as a pod stuck in CreateContainerConfigError, which only a cluster
// operator would ever look at.
//
// The values are read but deliberately not returned: they reach git through a
// secretKeyRef resolved by the kubelet, so this process never handles the token.
// An empty name means an anonymous repo, which is allowed.
func (b *Backend) verifyGitAuthSecret(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}

	sec, err := b.client.CoreV1().Secrets(b.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to read git auth secret %q: %w", name, err)
	}
	for _, key := range []string{corev1.BasicAuthUsernameKey, corev1.BasicAuthPasswordKey} {
		if len(sec.Data[key]) == 0 {
			return fmt.Errorf("git auth secret %q has no %q key", name, key)
		}
	}
	return nil
}

// buildMount turns a ConfigMap/Secret mount spec into a Volume + VolumeMount.
func buildMount(i int, m workspace.Mount) (corev1.Volume, corev1.VolumeMount, bool) {
	if strings.TrimSpace(m.Name) == "" || strings.TrimSpace(m.Path) == "" {
		return corev1.Volume{}, corev1.VolumeMount{}, false
	}
	volName := fmt.Sprintf("mount-%d", i)
	vol := corev1.Volume{Name: volName}
	switch strings.ToLower(strings.TrimSpace(m.Type)) {
	case "secret":
		vol.VolumeSource = corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: m.Name}}
	default: // configmap
		vol.VolumeSource = corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: m.Name}}}
	}
	return vol, corev1.VolumeMount{Name: volName, MountPath: m.Path, ReadOnly: true}, true
}

// buildSidecar turns a sidecar spec into a container.
func buildSidecar(sc workspace.Sidecar) (corev1.Container, bool) {
	scName := sanitizeDNS(sc.Name)
	if scName == "" || scName == workspaceContainerName || strings.TrimSpace(sc.Image) == "" {
		return corev1.Container{}, false
	}
	// See the workspace container's ImagePullPolicy comment: every student on a
	// lab using this template shares the same sidecar image, so later pods on a
	// node that already has it should reuse the cache instead of re-pulling.
	c := corev1.Container{Name: scName, Image: sc.Image, ImagePullPolicy: corev1.PullIfNotPresent}
	for _, port := range sc.Ports {
		c.Ports = append(c.Ports, corev1.ContainerPort{ContainerPort: int32(port)})
	}
	for k, v := range sc.Env {
		c.Env = append(c.Env, corev1.EnvVar{Name: k, Value: v})
	}
	if sc.Privileged || len(sc.Capabilities) > 0 {
		secCtx := &corev1.SecurityContext{}
		if sc.Privileged {
			priv := true
			secCtx.Privileged = &priv
		}
		if len(sc.Capabilities) > 0 {
			caps := make([]corev1.Capability, 0, len(sc.Capabilities))
			for _, name := range sc.Capabilities {
				if name = strings.TrimSpace(name); name != "" {
					caps = append(caps, corev1.Capability(name))
				}
			}
			secCtx.Capabilities = &corev1.Capabilities{Add: caps}
		}
		c.SecurityContext = secCtx
	}
	return c, true
}

// gitCredentialHelper feeds git the credentials from the environment. The token
// reaches git down the helper's stdout rather than through the clone URL, so it
// never lands in the Deployment's container args — which anything with read
// access to the namespace can fetch with `kubectl get deploy -o yaml`.
//
// The ${...} are expanded by the shell git spawns to run the helper, not by the
// shell running the clone script: shellQuote keeps them literal on the way in.
// git passes the operation (get/store/erase) as $1, which f ignores — fine for a
// one-shot clone that only ever needs "get".
const gitCredentialHelper = `!f() { printf '%s\n' "username=${GIT_USERNAME}" "password=${GIT_PASSWORD}"; }; f`

// credential.helper is multi-valued and git asks each configured helper in order,
// taking the first answer. Setting it only appends, so any helper already
// configured in the image or a mounted gitconfig would answer first and silently
// win — handing the clone the wrong credentials. An empty value resets the list,
// so this pair means "ours, and only ours".
var gitCredentialArgs = []string{"-c", "credential.helper=", "-c", "credential.helper=" + shellQuote(gitCredentialHelper)}

// basicAuthEnv references a basic-auth Secret's username/password from a
// container's environment. The kubelet resolves the values when the container
// starts, so the Deployment carries the Secret's name and nothing else.
func basicAuthEnv(secretName, userVar, passVar string) []corev1.EnvVar {
	ref := func(key string) *corev1.EnvVarSource {
		return &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
			Key:                  key,
		}}
	}
	return []corev1.EnvVar{
		{Name: userVar, ValueFrom: ref(corev1.BasicAuthUsernameKey)},
		{Name: passVar, ValueFrom: ref(corev1.BasicAuthPasswordKey)},
	}
}

// workspacePullSecrets is the template's image_pull_secrets plus, when the workspace
// runs an image baked into this backend's own in-cluster registry, that registry's
// credentials — which the template cannot name, because it never sees them. The
// template's slice is copied rather than appended to, so the caller's spec is left
// untouched.
func workspacePullSecrets(spec workspace.Spec) []string {
	if spec.Devcontainer == nil {
		return spec.ImagePullSecrets
	}
	host, _, _ := splitImageRef(strings.TrimSpace(spec.Devcontainer.PrebuiltImage))
	if !isOwnRegistryHost(host) {
		return spec.ImagePullSecrets
	}
	return append(append([]string{}, spec.ImagePullSecrets...), registryAuthSecretName)
}

// imagePullSecrets turns Secret names into the pod-level references the kubelet
// pulls with. Blank entries are skipped rather than passed on as an unnamed
// reference, which the API server would reject for the whole pod.
func imagePullSecrets(names []string) []corev1.LocalObjectReference {
	out := make([]corev1.LocalObjectReference, 0, len(names))
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, corev1.LocalObjectReference{Name: n})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// homeSeedInit returns an init container that copies the workspace image's own
// home directory onto the volume mounted over it. Without this, mounting a PVC
// at homeDir hides everything the image ships there — the shell rc files, and
// for code-server the state directory its settings and installed extensions
// live in — leaving the student with a bare home.
//
// The copy is guarded by a marker file rather than by the directory being
// empty: a marker is only written once the copy has actually succeeded, so a
// half-finished seed is retried (cp -a overwrites) instead of leaving a broken
// home behind forever, while a returning student's populated volume is never
// touched. An image with no homeDir of its own just gets the marker, which
// leaves the volume as the empty home it would have had anyway.
//
// For an IDE whose own installation lives inside the home (homeCarriesRuntime —
// OpenChamber keeps both itself and the opencode CLI there), the marker is tied
// to the image instead. Otherwise pointing the template at a newer image would
// be silently a no-op on every existing volume: the student would keep running
// the install their home was first seeded with, which is the opposite of what
// changing the image means. code-server keeps the plain marker, since its
// bundle lives in /usr and a re-seed there would only overwrite a returning
// student's shell configuration for nothing.
func homeSeedInit(image, homeDir string, versioned bool) corev1.Container {
	marker := homeSeedMountPath + "/.easylab-home-seeded"
	if versioned {
		sum := sha1.Sum([]byte(image))
		marker += "-" + hex.EncodeToString(sum[:])[:12]
	}
	script := fmt.Sprintf(`if [ ! -e %s ]; then if [ -d %s ]; then cp -a %s/. %s/; fi; touch %s; fi`,
		marker, homeDir, homeDir, homeSeedMountPath, marker)
	return corev1.Container{
		Name:  "seed-home",
		Image: image,
		// The workspace image is pulled for the main container anyway, so this
		// never costs an extra pull. Same reuse rationale as the container above.
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"sh", "-c", script},
		// uid 1000 is the IDE user; the pod's fsGroup (see createDeployment) makes
		// a freshly provisioned volume group-writable for it.
		SecurityContext: &corev1.SecurityContext{RunAsUser: int64Ptr(1000)},
		VolumeMounts:    []corev1.VolumeMount{{Name: workspaceVolumeName, MountPath: homeSeedMountPath}},
	}
}

// workspaceDirsInit returns an init container that creates the two
// sub-directories a persistent devcontainer workspace mounts (see
// createDeployment). Left to the kubelet they would be created root-owned and
// not group-writable, so neither envbuilder's unprivileged user nor the IDE could
// write to them; this gives them what the volume root itself gets from the pod's
// fsGroup. Existing directories are left alone, so a returning student's files
// keep whatever ownership they have.
func workspaceDirsInit(image string) corev1.Container {
	script := fmt.Sprintf(`cd %s && for d in %s %s; do [ -d "$d" ] || { mkdir "$d" && chown 1000:1000 "$d" && chmod 2775 "$d"; }; done`,
		workspaceRootMountPath, workspaceProjectSubPath, workspaceIDEStateSubPath)
	return corev1.Container{
		Name:  "workspace-dirs",
		Image: image,
		// The IDE image, which ide-inject pulls for every devcontainer workspace
		// anyway, so this never costs an extra pull.
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"sh", "-c", script},
		SecurityContext: &corev1.SecurityContext{RunAsUser: int64Ptr(0)},
		VolumeMounts:    []corev1.VolumeMount{{Name: workspaceVolumeName, MountPath: workspaceRootMountPath}},
	}
}

// gitCloneInit returns an init container that clones repo into the workspace
// volume on first start (skipped if the volume already has contents) and chowns
// it to uid/gid 1000 (both IDE users) so the IDE can write. An optional branch
// selects a single branch to clone. A non-empty authSecret names a basic-auth
// Secret whose credentials are fed to git through a credential helper.
//
// mountPath is where the workspace volume is mounted, which is dir itself for a
// project-only mount and the home directory above it when the whole home is
// persisted — dir is created either way before the clone.
//
// shallow clones only the tip commit (--depth 1, which implies --single-branch),
// trading the repo's history for a much faster first start on large repos.
func gitCloneInit(repo, branch, dir, mountPath, authSecret string, shallow bool) corev1.Container {
	branchFlag := ""
	if shallow {
		branchFlag = "--depth 1 "
	}
	if b := strings.TrimSpace(branch); b != "" {
		branchFlag += fmt.Sprintf("--branch %s --single-branch ", shellQuote(b))
	}

	// gitCmd carries a literal %s (from the helper's printf). It is only ever
	// passed to Sprintf as an argument, never as part of the format string, so it
	// is not rescanned — folding it into the format below would break the clone.
	gitCmd := "git"
	var env []corev1.EnvVar
	if s := strings.TrimSpace(authSecret); s != "" {
		gitCmd = "git " + strings.Join(gitCredentialArgs, " ")
		env = basicAuthEnv(s, "GIT_USERNAME", "GIT_PASSWORD")
	}

	script := fmt.Sprintf(`mkdir -p %s; if %s; then %s clone %s%s %s && chown -R 1000:1000 %s; fi`,
		dir, dirEmptyTest(dir), gitCmd, branchFlag, shellQuote(repo), dir, dir)
	return corev1.Container{
		Name:  "git-clone",
		Image: GitCloneImage,
		// See the workspace container's ImagePullPolicy comment: this image is
		// shared by every workspace pod, so reuse the node's cache once present.
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"sh", "-c", script},
		Env:             env,
		VolumeMounts:    []corev1.VolumeMount{{Name: workspaceVolumeName, MountPath: mountPath}},
	}
}

// bakedRepoSeedInit returns an init container that copies the repo snapshot a bake
// left at bakedRepoPath (see bakeRepoSteps) onto the workspace volume — the
// network-free counterpart of gitCloneInit, with the same guard: only an empty dir
// is filled, so a returning student's files are never touched.
//
// The snapshot sits outside the workspace dir on purpose: the workspace volume is
// mounted over dir, which hides whatever the image carried there. It runs the baked
// image itself, which the workspace container pulls anyway, so this costs no extra
// pull; as root, because the devcontainer's default user need not be, and the copy
// is chowned to uid/gid 1000 exactly as a clone would be.
func bakedRepoSeedInit(image, dir, mountPath string) corev1.Container {
	script := fmt.Sprintf(`mkdir -p %s; if %s; then cp -a %s/. %s/ && chown -R 1000:1000 %s; fi`,
		dir, dirEmptyTest(dir), bakedRepoPath, dir, dir)
	return corev1.Container{
		Name:  "seed-repo",
		Image: image,
		// Same reuse rationale as the workspace container: this is its image.
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"sh", "-c", script},
		SecurityContext: &corev1.SecurityContext{RunAsUser: int64Ptr(0)},
		VolumeMounts:    []corev1.VolumeMount{{Name: workspaceVolumeName, MountPath: mountPath}},
	}
}

// devcontainerConfigCloneInit returns an init container that clones a
// devcontainer config repo (Devcontainer.ConfigRepo) into its own volume,
// separate from the content repo — same clone-script pattern as gitCloneInit,
// mounted at devcontainerConfigMountPath instead of the workspace PVC. envbuilder
// runs the build as root (see applyDevcontainer), so this does not need the
// chown to uid/gid 1000 that gitCloneInit applies for the IDE's benefit.
func devcontainerConfigCloneInit(repo, branch, authSecret string) corev1.Container {
	branchFlag := ""
	if b := strings.TrimSpace(branch); b != "" {
		branchFlag = fmt.Sprintf("--branch %s --single-branch ", shellQuote(b))
	}

	gitCmd := "git"
	var env []corev1.EnvVar
	if s := strings.TrimSpace(authSecret); s != "" {
		gitCmd = "git " + strings.Join(gitCredentialArgs, " ")
		env = basicAuthEnv(s, "GIT_USERNAME", "GIT_PASSWORD")
	}

	script := fmt.Sprintf(`if %s; then %s clone %s%s %s; fi`,
		dirEmptyTest(devcontainerConfigMountPath), gitCmd, branchFlag, shellQuote(repo), devcontainerConfigMountPath)
	return corev1.Container{
		Name:  "devcontainer-config-clone",
		Image: "alpine/git:latest",
		// See the workspace container's ImagePullPolicy comment: this image is
		// shared by every workspace pod, so reuse the node's cache once present.
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"sh", "-c", script},
		Env:             env,
		VolumeMounts:    []corev1.VolumeMount{{Name: devcontainerConfigVolumeName, MountPath: devcontainerConfigMountPath}},
	}
}

func (b *Backend) createService(ctx context.Context, name string, labels map[string]string, targetPort int32) error {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: b.namespace, Labels: labels},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{labelName: name},
			Ports: []corev1.ServicePort{{
				Port:       80,
				TargetPort: intstr.FromInt(int(targetPort)),
				Protocol:   corev1.ProtocolTCP,
			}},
		},
	}
	if _, err := b.client.CoreV1().Services(b.namespace).Create(ctx, svc, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("failed to create service %s: %w", name, err)
	}
	return nil
}

// workspaceTLS resolves the certificate source for a workspace Ingress: the shared
// wildcard secret when the lab has one, otherwise a per-host certificate requested
// from cert-manager via the issuer annotation. An empty secret means "no certificate
// source at all" (the nip.io fallback), in which case the Ingress must not advertise
// TLS. It is the single definition of desired TLS state, shared by create and
// reconcile so the two cannot drift.
func workspaceTLS(name string, spec workspace.Spec) (tlsSecret, clusterIssuer string) {
	if spec.WildcardTLSSecret != "" {
		return spec.WildcardTLSSecret, ""
	}
	if spec.ClusterIssuer != "" {
		return name + "-tls", spec.ClusterIssuer
	}
	return "", ""
}

func (b *Backend) createIngress(ctx context.Context, name string, labels map[string]string, spec workspace.Spec) error {
	host := workspaceHost(name, spec.Domain)
	pathType := netv1.PathTypePrefix
	ingressClass := ingressClassFor(spec)

	// Websocket / long-lived IDE connections and unbounded request bodies need no
	// per-Ingress annotation under Traefik (unlike nginx): it streams bodies
	// unbounded by default, and the client-facing idle timeout is configured
	// chart-wide in ingress.SetupHTTPS's Traefik install instead.
	annotations := map[string]string{}

	tlsSecret, clusterIssuer := workspaceTLS(name, spec)
	if clusterIssuer != "" {
		annotations[clusterIssuerAnnotation] = clusterIssuer
	}

	ing := &netv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: b.namespace, Labels: labels, Annotations: annotations},
		Spec: netv1.IngressSpec{
			IngressClassName: &ingressClass,
			Rules: []netv1.IngressRule{{
				Host: host,
				IngressRuleValue: netv1.IngressRuleValue{
					HTTP: &netv1.HTTPIngressRuleValue{
						Paths: []netv1.HTTPIngressPath{{
							Path:     "/",
							PathType: &pathType,
							Backend: netv1.IngressBackend{
								Service: &netv1.IngressServiceBackend{
									Name: name,
									Port: netv1.ServiceBackendPort{Number: 80},
								},
							},
						}},
					},
				},
			}},
		},
	}
	// Only advertise TLS when a certificate source exists: the nip.io fallback has
	// no ClusterIssuer, and an ingress pointing at a secret nothing ever creates
	// would serve the controller's self-signed default certificate.
	if host != "" && tlsSecret != "" {
		ing.Spec.TLS = []netv1.IngressTLS{{Hosts: []string{host}, SecretName: tlsSecret}}
	}
	if _, err := b.client.NetworkingV1().Ingresses(b.namespace).Create(ctx, ing, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("failed to create ingress %s: %w", name, err)
	}
	return nil
}

// reconcileIngressTLS brings an existing workspace Ingress' certificate configuration
// back in line with the lab's current settings.
//
// Every workspace resource is created once and never touched again (EnsureWorkspace
// returns early as soon as the Deployment exists), so an Ingress created before the
// lab had a DNS provider — or under a ClusterIssuer that has since been renamed —
// keeps pointing at a secret nothing issues, and Traefik serves its default
// self-signed certificate for the rest of the lab's life. Certificates are the one
// piece of that state we can safely re-derive, so this reconciles them alone.
//
// It deliberately does not touch the host: the student's URL is recorded on the
// Deployment at create time and may already be bookmarked or handed out, and a
// workspace on the nip.io fallback has no certificate source to move to anyway.
// Anything not served under the lab's current domain is therefore left alone.
func (b *Backend) reconcileIngressTLS(ctx context.Context, name string, spec workspace.Spec) error {
	if strings.TrimSpace(spec.Domain) == "" {
		return nil
	}

	ing, err := b.client.NetworkingV1().Ingresses(b.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("failed to look up ingress %s: %w", name, err)
	}

	host := workspaceHost(name, spec.Domain)
	if len(ing.Spec.Rules) == 0 || ing.Spec.Rules[0].Host != host {
		// Created under a different domain (nip.io fallback, or a domain the lab has
		// since changed): re-pointing it would change the student's URL.
		return nil
	}

	tlsSecret, clusterIssuer := workspaceTLS(name, spec)
	if tlsSecret == "" {
		return nil
	}

	desiredTLS := []netv1.IngressTLS{{Hosts: []string{host}, SecretName: tlsSecret}}
	changed := false

	if !equality.Semantic.DeepEqual(ing.Spec.TLS, desiredTLS) {
		ing.Spec.TLS = desiredTLS
		changed = true
	}
	if ing.Annotations[clusterIssuerAnnotation] != clusterIssuer {
		if clusterIssuer == "" {
			// Switched to the shared wildcard: the per-host Certificate request must
			// go, or cert-manager keeps renewing a certificate nothing serves.
			delete(ing.Annotations, clusterIssuerAnnotation)
		} else {
			if ing.Annotations == nil {
				ing.Annotations = map[string]string{}
			}
			ing.Annotations[clusterIssuerAnnotation] = clusterIssuer
		}
		changed = true
	}
	// Workspaces provisioned before the switch from ingress-nginx to Traefik still
	// name the old class, so nothing routes to them and no ACME challenge resolves.
	// Reconcile toward the lab's own class, not the built-in default: a lab reusing
	// a non-Traefik controller would otherwise have its class overwritten here on
	// the first student request after creation, breaking routing with no error
	// anywhere, since the Ingress update itself succeeds. A lab that names no class
	// still resolves to Traefik, so the repair above keeps working.
	desiredClass := ingressClassFor(spec)
	if ing.Spec.IngressClassName == nil || *ing.Spec.IngressClassName != desiredClass {
		ing.Spec.IngressClassName = &desiredClass
		changed = true
	}

	if !changed {
		return nil
	}

	if _, err := b.client.NetworkingV1().Ingresses(b.namespace).Update(ctx, ing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("failed to reconcile ingress %s: %w", name, err)
	}
	log.Printf("Reconciled TLS on workspace ingress %s (secret %q, issuer %q)", name, tlsSecret, clusterIssuer)
	return nil
}

// toWorkspace maps a Deployment (plus routing context) to a workspace.Workspace.
func (b *Backend) toWorkspace(dep *appsv1.Deployment, domain, token string) workspace.Workspace {
	phase, ready := deploymentReadiness(dep)
	// Report the IDE the workspace is actually driven by, which is what the
	// student UI branches on to open it. Going through profileFor normalizes on
	// the way out: a Deployment created before OpenVSCode support was removed
	// still carries the retired annotation, and resolves to code-server here
	// rather than leaking that value into the API.
	ide := profileFor(dep.Annotations[annotationIDE]).kind
	host := workspaceHost(dep.Name, domain)
	// URL is the base workspace URL (shown to the student). OpenURL is the redirect
	// target — the same URL, since the student authenticates with Token on the
	// IDE's own login page.
	url, openURL := "", ""
	if host != "" {
		url = fmt.Sprintf("%s://%s/", schemeFromDeployment(dep), host)
		openURL = url
	}
	return workspace.Workspace{
		ID:            dep.Name,
		Name:          dep.Name,
		Owner:         dep.Labels[labelOwner],
		OwnerEmail:    dep.Annotations[annotationOwnerEmail],
		URL:           url,
		OpenURL:       openURL,
		Token:         token,
		SessionSecret: sessionSecretFromDeployment(dep),
		IDE:           ide,
		Template:      dep.Annotations[annotationTemplate],
		CreatedAt:     dep.CreationTimestamp.Time,
		UpdatedAt:     deploymentUpdatedAt(dep),
		Ready:         ready,
		Ephemeral:     !hasPersistentVolume(dep),
		Phase:         phase,
	}
}

// deploymentUpdatedAt returns the newest condition transition time, falling back
// to the creation time.
func deploymentUpdatedAt(dep *appsv1.Deployment) time.Time {
	latest := dep.CreationTimestamp.Time
	for _, c := range dep.Status.Conditions {
		if c.LastUpdateTime.Time.After(latest) {
			latest = c.LastUpdateTime.Time
		}
	}
	return latest
}

// workspaceHost builds the ingress host for a workspace. Returns "" when no
// domain is configured (workspace is reachable only in-cluster).
func workspaceHost(name, domain string) string {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return ""
	}
	return name + "." + domain
}

// buildResources computes the workspace container's resource requests/limits.
// isDevcontainer workspaces that leave cpu, mem, cpuLimit and memLimit all blank
// get a non-BestEffort default instead of no reservation at all: envbuilder's
// layer-extraction step (materializing the built image onto the pod's own root
// filesystem) is CPU- and disk-I/O-heavy and runs on every single pod regardless
// of build-cache state, so a burst of BestEffort devcontainer pods has no
// fair-share basis to divide a node's CPU/disk between them. A template setting
// any of the four explicitly always wins outright over the default.
//
// cpuLimit/memLimit are optional overrides for the limit side only: left blank,
// the limit equals the request (cpu/mem), matching this function's behavior
// before these two parameters existed.
func buildResources(cpu, mem, cpuLimit, memLimit string, isDevcontainer bool) corev1.ResourceRequirements {
	cpu = strings.TrimSpace(cpu)
	mem = strings.TrimSpace(mem)
	cpuLimit = strings.TrimSpace(cpuLimit)
	memLimit = strings.TrimSpace(memLimit)

	if isDevcontainer && cpu == "" && mem == "" && cpuLimit == "" && memLimit == "" {
		// Request and limit deliberately differ for CPU — see the constants'
		// doc comment for why — but not for memory/ephemeral-storage.
		reqs := corev1.ResourceList{
			corev1.ResourceCPU:              resource.MustParse(defaultDevcontainerCPURequest),
			corev1.ResourceMemory:           resource.MustParse(defaultDevcontainerMemory),
			corev1.ResourceEphemeralStorage: resource.MustParse(defaultDevcontainerEphemeralStorage),
		}
		limits := corev1.ResourceList{
			corev1.ResourceCPU:              resource.MustParse(defaultDevcontainerCPULimit),
			corev1.ResourceMemory:           resource.MustParse(defaultDevcontainerMemory),
			corev1.ResourceEphemeralStorage: resource.MustParse(defaultDevcontainerEphemeralStorage),
		}
		return corev1.ResourceRequirements{Requests: reqs, Limits: limits}
	}

	reqs := corev1.ResourceList{}
	if q, err := resource.ParseQuantity(cpu); err == nil && cpu != "" {
		reqs[corev1.ResourceCPU] = q
	}
	if q, err := resource.ParseQuantity(mem); err == nil && mem != "" {
		reqs[corev1.ResourceMemory] = q
	}
	if len(reqs) == 0 && cpuLimit == "" && memLimit == "" {
		return corev1.ResourceRequirements{}
	}

	// Limits start as a copy of Requests (blank limit == request, unchanged
	// behavior), then an explicit cpuLimit/memLimit overrides its entry. A
	// fresh map, not an alias of reqs: the two can now diverge.
	limits := corev1.ResourceList{}
	for k, v := range reqs {
		limits[k] = v
	}
	if q, err := resource.ParseQuantity(cpuLimit); err == nil && cpuLimit != "" {
		limits[corev1.ResourceCPU] = q
	}
	if q, err := resource.ParseQuantity(memLimit); err == nil && memLimit != "" {
		limits[corev1.ResourceMemory] = q
	}
	return corev1.ResourceRequirements{Requests: reqs, Limits: limits}
}

// shellQuote single-quotes a value for safe embedding in a sh -c script.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// dirEmptyTest returns a shell test expression that is true when dir holds no
// user content. It ignores the lost+found directory that ext4/xfs create on a
// freshly formatted persistent volume: a plain "ls -A" would report lost+found
// and make an empty PVC look populated, silently skipping the clone/seed that
// guards on it (see gitCloneInit, bakedRepoSeedInit, devcontainerConfigCloneInit).
func dirEmptyTest(dir string) string {
	return fmt.Sprintf(`[ -z "$(ls -A %s 2>/dev/null | grep -v '^lost+found$')" ]`, dir)
}

// domainFromDeployment reconstructs the base domain from a workspace's ingress
// host label if present. It returns "" so callers fall back to lab config; the
// canonical domain is supplied by handlers, this is a best-effort convenience.
func domainFromDeployment(dep *appsv1.Deployment) string {
	return dep.Annotations[annotationDomain]
}

// schemeFromDeployment returns the URL scheme recorded at create time. Workspaces
// created before the scheme was tracked predate the nip.io fallback and were
// always TLS-terminated, so they default to https.
func schemeFromDeployment(dep *appsv1.Deployment) string {
	if s := dep.Annotations[annotationScheme]; s != "" {
		return s
	}
	return schemeHTTPS
}

// tokenFromDeployment returns the workspace access token stored at create time.
func tokenFromDeployment(dep *appsv1.Deployment) string {
	return dep.Annotations[annotationToken]
}

// sessionSecretFromDeployment returns the key the IDE signs its own browser
// sessions with, read back off the container that runs it. It is deliberately
// read from the pod template rather than mirrored into an annotation: the
// container's environment is the value that is actually in force, and a
// template that overrode it would otherwise leave the two disagreeing.
//
// Returns "" for an IDE that has no such key (code-server authenticates with
// the password itself) and for a workspace created before the IDE set one.
func sessionSecretFromDeployment(dep *appsv1.Deployment) string {
	secret := ""
	for _, c := range dep.Spec.Template.Spec.Containers {
		if c.Name != workspaceContainerName {
			continue
		}
		// Last write wins, as it does for the kubelet: a duplicated name in the
		// pod template takes the value the container will actually see.
		for _, e := range c.Env {
			if e.Name == openChamberSessionSecretEnv {
				secret = e.Value
			}
		}
	}
	return secret
}

// deploymentReadiness derives a readiness phase from a Deployment's status.
func deploymentReadiness(dep *appsv1.Deployment) (phase string, ready bool) {
	// Checked first: a Deployment just scaled to zero can still report its old pod
	// as ready for a moment, and a stopped one would otherwise read as "starting".
	if isStopped(dep) {
		return workspace.PhaseStopped, false
	}
	if dep.Status.ReadyReplicas >= 1 {
		return workspace.PhaseRunning, true
	}
	for _, cond := range dep.Status.Conditions {
		if cond.Type == appsv1.DeploymentProgressing && cond.Status == corev1.ConditionFalse && cond.Reason == "ProgressDeadlineExceeded" {
			return workspace.PhaseFailed, false
		}
		if cond.Type == appsv1.DeploymentReplicaFailure && cond.Status == corev1.ConditionTrue {
			return workspace.PhaseFailed, false
		}
	}
	if dep.Status.UnavailableReplicas > 0 || dep.Status.ReadyReplicas == 0 {
		return workspace.PhaseAgentsStarting, false
	}
	return workspace.PhaseProvisioning, false
}
