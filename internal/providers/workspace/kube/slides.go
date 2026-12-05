package kube

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log"
	"path"
	"strings"

	"easylab/internal/providers/workspace"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	// slidesNamePrefix names everything one template's deck is made of. The suffix
	// is a hash rather than the template name: a template name is free text, and
	// this has to be a DNS-1123 label under 63 characters whatever the admin typed.
	slidesNamePrefix = "easylab-slides-"

	// slidesHostPrefix puts a deck on "slides-{template}.{domain}" — one DNS label
	// deep on purpose. The lab's wildcard certificate is "*.{domain}", which covers
	// a single label; "slides.{template}.{domain}" would not be covered by it.
	slidesHostPrefix = "slides-"
	// slidesHostLabelMaxLen is the DNS-1123 limit for the one label we build.
	slidesHostLabelMaxLen = 63

	// slidesSrcMountPath is where the clone volume is mounted. It uses
	// workspaceVolumeName because gitCloneInit mounts that name — the same trick
	// bakeRepoSteps uses to reuse the clone step outside a workspace pod.
	slidesSrcMountPath = "/slides-src"
	slidesCloneDir     = slidesSrcMountPath + "/repo"

	// slidesOutVolumeName carries the built site from the build step to nginx.
	slidesOutVolumeName = "slides-out"
	slidesOutMountPath  = "/slides-out"

	// slidesOutputDir is where "slidesk save" writes, relative to its working
	// directory. Pinned by running gouz/slidesk:latest (v2.25.1) rather than read
	// from the docs, which do not state it: `slidesk save <talk>` from a directory
	// produced ./public/{index.html,slidesk.css,slidesk.js,...}.
	slidesOutputDir = "public"

	// SlidesBuilderImage builds the deck. Exported so the server can report which
	// image a lab's decks are built with, as portalImage() is.
	SlidesBuilderImage = "gouz/slidesk:latest"
	// SlidesServerImage serves the built static site. Any static web server would
	// do; nginx is the one already present on most nodes.
	SlidesServerImage = "nginx:alpine"

	slidesBuildContainerName = "slidesk-build"
	slidesContainerName      = "slides"
	slidesContainerPort      = 80
	slidesNginxRoot          = "/usr/share/nginx/html"

	// labelSlidesLab and labelSlidesTemplate mark a deck's resources. Deliberately
	// not labelLabID: that is what ListWorkspaces selects by, and a deck must never
	// show up in a student's or an admin's workspace list — the same trap
	// portalLabels and bakeLabels avoid.
	labelSlidesLab      = "easylab.io/slides-lab"
	labelSlidesTemplate = "easylab.io/slides-template"

	// annotationSlidesHash records what the Deployment was built from, for the same
	// reason as annotationPortalHash: comparing pod templates directly would see the
	// API server's defaults as a change on every reconcile. Changing the repo,
	// branch or folder changes the hash, which rolls the pod — and since the clone
	// and build are init containers, rolling the pod is what rebuilds the deck.
	annotationSlidesHash = "easylab.io/slides-hash"
)

// slidesName returns the base name of one template's deck resources. Hashed so it
// is a valid, short DNS label whatever the template is called, and deterministic
// so EnsureSlides, SlidesStatus and RemoveSlides agree on it without anything
// having to be persisted.
func slidesName(labID, template string) string {
	sum := sha1.Sum([]byte(sanitizeDNS(labID) + "\x00" + sanitizeDNS(template)))
	return slidesNamePrefix + hex.EncodeToString(sum[:])[:16]
}

func slidesLabels(labID, template string) map[string]string {
	return map[string]string{
		labelManagedBy:      managedByValue,
		labelName:           slidesName(labID, template),
		labelSlidesLab:      sanitizeDNS(labID),
		labelSlidesTemplate: sanitizeDNS(template),
	}
}

// slidesHost builds the ingress host for a template's deck, or "" when there is no
// domain to hang it off (the deck is then in-cluster only, like a workspace).
//
// The template name is sanitized and truncated rather than hashed: unlike the
// resource name, this is what a student reads in their address bar.
func slidesHost(template, domain string) string {
	label := sanitizeDNS(template)
	if label == "" {
		return ""
	}
	label = slidesHostPrefix + label
	if len(label) > slidesHostLabelMaxLen {
		label = strings.TrimRight(label[:slidesHostLabelMaxLen], "-")
	}
	return workspaceHost(label, domain)
}

// slidesTalkDir resolves the directory inside the clone that holds the deck's
// main.sdf / main.md. Leading and trailing slashes are trimmed so a folder typed
// as "/talks/intro/" means the same as "talks/intro".
//
// ok is false for a folder that resolves outside the clone. path.Join collapses the
// ".." that gets it there, so the returned path is always contained whatever was
// passed — but a caller that ignored ok would build the repo root while believing
// it had built the folder the admin named, so EnsureSlides refuses instead.
func slidesTalkDir(folder string) (dir string, ok bool) {
	f := strings.Trim(strings.TrimSpace(folder), "/")
	if f == "" {
		return slidesCloneDir, true
	}
	dir = path.Join(slidesCloneDir, f)
	if !strings.HasPrefix(dir, slidesCloneDir+"/") {
		return slidesCloneDir, false
	}
	return dir, true
}

// slidesBuildScript is the build step. It mirrors the invocation that was verified
// against the real image — change into the talk's *parent* and pass the talk
// directory's name, which is what puts the output at ./public next to it.
//
// Both failure modes are checked and reported on stderr rather than left to
// surface as an empty site: a repo that is not a SliDesk talk, and a save that
// produced nothing. SlidesStatus reports those messages to the admin.
func slidesBuildScript(folder string) string {
	// The escape case is refused by EnsureSlides before this is reached; building
	// the contained path is the safe thing to do if it ever is.
	talk, _ := slidesTalkDir(folder)
	label := strings.Trim(strings.TrimSpace(folder), "/")
	if label == "" {
		label = "the repository root"
	}

	return fmt.Sprintf(`set -e
if [ ! -f %[1]s/main.sdf ] && [ ! -f %[1]s/main.md ]; then
  echo 'no main.sdf or main.md in '%[2]s' - is this a SliDesk talk?' >&2
  exit 1
fi
cd %[3]s
slidesk save %[4]s
if [ ! -f %[5]s/index.html ]; then
  echo 'slidesk save produced no %[5]s/index.html' >&2
  exit 1
fi
mkdir -p %[6]s
cp -a %[5]s/. %[6]s/
`,
		shellQuote(talk),
		shellQuote(label),
		shellQuote(path.Dir(talk)),
		shellQuote(path.Base(talk)),
		slidesOutputDir,
		slidesOutMountPath,
	)
}

// slidesBuildInit returns the container that turns the clone into a static site.
//
// It runs as root because gitCloneInit chowns the clone to the IDE's uid/gid 1000
// and this image's own user is not that — the same reason bakedRepoSeedInit does.
func slidesBuildInit(folder string) corev1.Container {
	return corev1.Container{
		Name:  slidesBuildContainerName,
		Image: SlidesBuilderImage,
		// Same reuse rationale as the workspace container: every deck in the lab
		// shares this image, so use the node's cache once it is there.
		ImagePullPolicy: corev1.PullIfNotPresent,
		Command:         []string{"sh", "-c", slidesBuildScript(folder)},
		SecurityContext: &corev1.SecurityContext{RunAsUser: int64Ptr(0)},
		VolumeMounts: []corev1.VolumeMount{
			{Name: workspaceVolumeName, MountPath: slidesSrcMountPath},
			{Name: slidesOutVolumeName, MountPath: slidesOutMountPath},
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("200m"),
				corev1.ResourceMemory: resource.MustParse("256Mi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceMemory: resource.MustParse("1Gi"),
			},
		},
	}
}

// slidesDeployment builds the pod that clones, builds and serves one deck. The
// build is two init containers of the serving pod rather than a separate Job on
// purpose: handing a Job's output to nginx would need ReadWriteMany storage, which
// neither OVHcloud Cinder nor Azure Disk provides. Sharing an emptyDir inside one
// pod needs no storage class at all, and makes every restart a fresh rebuild.
func (b *Backend) slidesDeployment(spec workspace.SlidesSpec) *appsv1.Deployment {
	name := slidesName(spec.LabID, spec.Template)
	labels := slidesLabels(spec.LabID, spec.Template)
	replicas := int32(1)

	authSecret := strings.TrimSpace(spec.AuthSecret)
	sum := sha1.Sum([]byte(strings.Join([]string{
		strings.TrimSpace(spec.Repo),
		strings.TrimSpace(spec.Branch),
		strings.Trim(strings.TrimSpace(spec.Folder), "/"),
		authSecret,
		SlidesBuilderImage,
		SlidesServerImage,
	}, "\x00")))

	probe := func() *corev1.Probe {
		return &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{Path: "/", Port: intstr.FromInt(slidesContainerPort)},
			},
			PeriodSeconds: 10,
		}
	}

	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   b.namespace,
			Labels:      labels,
			Annotations: map[string]string{annotationSlidesHash: hex.EncodeToString(sum[:])},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{labelName: name}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					// A shallow clone always: a deck is built from the tip, and nobody
					// reads git history in a pod with no shell.
					InitContainers: []corev1.Container{
						gitCloneInit(spec.Repo, spec.Branch, slidesCloneDir, slidesSrcMountPath, authSecret, true),
						slidesBuildInit(spec.Folder),
					},
					Containers: []corev1.Container{{
						Name:            slidesContainerName,
						Image:           SlidesServerImage,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Ports:           []corev1.ContainerPort{{ContainerPort: slidesContainerPort}},
						ReadinessProbe:  probe(),
						LivenessProbe:   probe(),
						// Read-only: the build steps produced this, and nothing serving
						// it has any reason to write to it.
						VolumeMounts: []corev1.VolumeMount{
							{Name: slidesOutVolumeName, MountPath: slidesNginxRoot, ReadOnly: true},
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("20m"),
								corev1.ResourceMemory: resource.MustParse("32Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceMemory: resource.MustParse("128Mi"),
							},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: workspaceVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
						{Name: slidesOutVolumeName, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
					},
				},
			},
		},
	}
}

// applySlidesDeployment creates the deck's Deployment, or rolls it when what it is
// built from changed — which is how a new repo, branch or folder gets rebuilt.
func (b *Backend) applySlidesDeployment(ctx context.Context, desired *appsv1.Deployment) error {
	deployments := b.client.AppsV1().Deployments(b.namespace)
	existing, err := deployments.Get(ctx, desired.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := deployments.Create(ctx, desired, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("failed to create slides deployment %s: %w", desired.Name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to look up slides deployment %s: %w", desired.Name, err)
	}
	if existing.Annotations[annotationSlidesHash] == desired.Annotations[annotationSlidesHash] {
		return nil
	}
	if existing.Annotations == nil {
		existing.Annotations = map[string]string{}
	}
	existing.Annotations[annotationSlidesHash] = desired.Annotations[annotationSlidesHash]
	existing.Spec.Template = desired.Spec.Template
	if _, err := deployments.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("failed to update slides deployment %s: %w", desired.Name, err)
	}
	return nil
}

// applySlidesIngress exposes the deck under host, creating the Ingress or bringing
// an existing one back in line. Like the portal's and unlike a workspace's, the
// host is re-derived on every reconcile: nobody has bookmarked a URL the lab's
// domain no longer serves.
func (b *Backend) applySlidesIngress(ctx context.Context, labID, template, host, tlsSecret, clusterIssuer, class string) error {
	name := slidesName(labID, template)
	pathType := netv1.PathTypePrefix
	// Resolved through the shared helper so a deck is served by the same controller
	// as the lab's workspaces: this replaces the whole .Spec when it differs, so a
	// hardcoded class would stamp over a reused one.
	ingressClass := ingressClassFor(workspace.Spec{IngressClass: class})

	desired := &netv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: b.namespace, Labels: slidesLabels(labID, template), Annotations: map[string]string{}},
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
	if clusterIssuer != "" {
		desired.Annotations[clusterIssuerAnnotation] = clusterIssuer
	}
	if tlsSecret != "" {
		desired.Spec.TLS = []netv1.IngressTLS{{Hosts: []string{host}, SecretName: tlsSecret}}
	}

	ingresses := b.client.NetworkingV1().Ingresses(b.namespace)
	existing, err := ingresses.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := ingresses.Create(ctx, desired, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("failed to create slides ingress %s: %w", name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to look up slides ingress %s: %w", name, err)
	}

	changed := false
	if !equality.Semantic.DeepEqual(existing.Spec, desired.Spec) {
		existing.Spec = desired.Spec
		changed = true
	}
	if existing.Annotations[clusterIssuerAnnotation] != clusterIssuer {
		if clusterIssuer == "" {
			delete(existing.Annotations, clusterIssuerAnnotation)
		} else {
			if existing.Annotations == nil {
				existing.Annotations = map[string]string{}
			}
			existing.Annotations[clusterIssuerAnnotation] = clusterIssuer
		}
		changed = true
	}
	if !changed {
		return nil
	}
	if _, err := ingresses.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("failed to reconcile slides ingress %s: %w", name, err)
	}
	log.Printf("Reconciled slides ingress %s (host %q, secret %q, issuer %q)", name, host, tlsSecret, clusterIssuer)
	return nil
}

// slidesHostOwner returns the lab/template already serving host in this namespace,
// or "" when it is free (or is this deck's own). Two labs sharing both a namespace
// and a domain, with a template of the same name, would otherwise answer on the
// same URL — the collision portalHostOwner exists to prevent.
func (b *Backend) slidesHostOwner(ctx context.Context, labID, template, host string) (string, error) {
	list, err := b.client.NetworkingV1().Ingresses(b.namespace).List(ctx, metav1.ListOptions{LabelSelector: labelSlidesLab})
	if err != nil {
		return "", fmt.Errorf("failed to list slides ingresses: %w", err)
	}
	mine := slidesName(labID, template)
	for _, ing := range list.Items {
		if ing.Name == mine {
			continue
		}
		for _, rule := range ing.Spec.Rules {
			if rule.Host == host {
				owner := ing.Labels[labelSlidesLab]
				if t := ing.Labels[labelSlidesTemplate]; t != "" {
					owner += "/" + t
				}
				return owner, nil
			}
		}
	}
	return "", nil
}

// slidesURL reads the public URL back off a deployed deck's Ingress, so status
// does not have to re-derive routing it cannot see.
func slidesURL(ing *netv1.Ingress) string {
	if len(ing.Spec.Rules) == 0 || ing.Spec.Rules[0].Host == "" {
		return ""
	}
	scheme := schemeHTTP
	if len(ing.Spec.TLS) > 0 {
		scheme = schemeHTTPS
	}
	return fmt.Sprintf("%s://%s", scheme, ing.Spec.Rules[0].Host)
}

// EnsureSlides builds and serves one workspace template's SliDesk deck. See
// workspace.SlidesDeployer.
func (b *Backend) EnsureSlides(ctx context.Context, spec workspace.SlidesSpec) (string, error) {
	if strings.TrimSpace(spec.LabID) == "" {
		return "", fmt.Errorf("cannot deploy slides without a lab ID")
	}
	if strings.TrimSpace(spec.Template) == "" {
		return "", fmt.Errorf("cannot deploy slides without a template name")
	}
	if strings.TrimSpace(spec.Repo) == "" {
		return "", fmt.Errorf("cannot deploy slides without a git repository")
	}
	// Refused here as well as in validateSlides, because only the YAML path goes
	// through that validator: the lab form reaches this with whatever was typed.
	// Containment in slidesTalkDir means an escaping folder could not read outside
	// the clone anyway, but it would silently build the repo root instead, and the
	// admin would be left wondering which deck they were looking at.
	if _, ok := slidesTalkDir(spec.Folder); !ok {
		return "", fmt.Errorf("slides folder %q points outside the repository", spec.Folder)
	}

	name := slidesName(spec.LabID, spec.Template)
	labels := slidesLabels(spec.LabID, spec.Template)

	// Same routing decision as a workspace: the lab's domain over HTTPS, else
	// nip.io over HTTP with no certificate source at all.
	routed, scheme := b.resolveRouting(ctx, workspace.Spec{
		Domain:            spec.Domain,
		WildcardTLSSecret: spec.WildcardTLSSecret,
		ClusterIssuer:     spec.ClusterIssuer,
		IngressClass:      spec.IngressClass,
		IngressNamespace:  spec.IngressNamespace,
		IngressService:    spec.IngressService,
	})

	host := slidesHost(spec.Template, routed.Domain)
	if host != "" {
		owner, err := b.slidesHostOwner(ctx, spec.LabID, spec.Template, host)
		if err != nil {
			return "", err
		}
		if owner != "" {
			return "", fmt.Errorf("slides host %s is already used by %s in namespace %s", host, owner, b.namespace)
		}
	}

	if err := b.applySlidesDeployment(ctx, b.slidesDeployment(spec)); err != nil {
		return "", err
	}
	if err := b.createService(ctx, name, labels, slidesContainerPort); err != nil {
		return "", err
	}

	if host == "" {
		return "", nil
	}
	tlsSecret, clusterIssuer := workspaceTLS(name, routed)
	if err := b.applySlidesIngress(ctx, spec.LabID, spec.Template, host, tlsSecret, clusterIssuer, spec.IngressClass); err != nil {
		return "", err
	}
	if tlsSecret == "" {
		scheme = schemeHTTP
	}
	return fmt.Sprintf("%s://%s", scheme, host), nil
}

// RemoveSlides deletes everything EnsureSlides created for one template. See
// workspace.SlidesDeployer.
func (b *Backend) RemoveSlides(ctx context.Context, labID, template string) error {
	name := slidesName(labID, template)
	del := func(kind string, remove func() error) error {
		if err := remove(); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete slides %s %s: %w", kind, name, err)
		}
		return nil
	}
	if err := del("ingress", func() error {
		return b.client.NetworkingV1().Ingresses(b.namespace).Delete(ctx, name, metav1.DeleteOptions{})
	}); err != nil {
		return err
	}
	if err := del("service", func() error {
		return b.client.CoreV1().Services(b.namespace).Delete(ctx, name, metav1.DeleteOptions{})
	}); err != nil {
		return err
	}
	return del("deployment", func() error {
		return b.client.AppsV1().Deployments(b.namespace).Delete(ctx, name, metav1.DeleteOptions{})
	})
}

// PruneSlides removes every deck of labID whose template is not in keep. It is
// what makes a template losing its slides config — or being deleted from the lab
// outright — take the deck down with it, which neither EnsureSlides nor
// RemoveSlides can do on its own: the caller cannot name a template it no longer
// has. Matching is on sanitizeDNS(template), as the labels store it.
func (b *Backend) PruneSlides(ctx context.Context, labID string, keep []string) error {
	wanted := make(map[string]struct{}, len(keep))
	for _, t := range keep {
		wanted[sanitizeDNS(t)] = struct{}{}
	}

	selector := fmt.Sprintf("%s=%s", labelSlidesLab, sanitizeDNS(labID))
	list, err := b.client.AppsV1().Deployments(b.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return fmt.Errorf("failed to list slides deployments: %w", err)
	}

	for _, dep := range list.Items {
		template := dep.Labels[labelSlidesTemplate]
		if _, ok := wanted[template]; ok {
			continue
		}
		// The name is derived from the label, which is already sanitized — so this
		// deletes the very objects slidesName produced for it.
		name := dep.Name
		for kind, remove := range map[string]func() error{
			"ingress": func() error {
				return b.client.NetworkingV1().Ingresses(b.namespace).Delete(ctx, name, metav1.DeleteOptions{})
			},
			"service": func() error {
				return b.client.CoreV1().Services(b.namespace).Delete(ctx, name, metav1.DeleteOptions{})
			},
			"deployment": func() error {
				return b.client.AppsV1().Deployments(b.namespace).Delete(ctx, name, metav1.DeleteOptions{})
			},
		} {
			if err := remove(); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("failed to prune slides %s %s: %w", kind, name, err)
			}
		}
		log.Printf("Pruned slides %s (lab %s, template %q no longer serves a deck)", name, labID, template)
	}
	return nil
}

// SlidesStatus reports the state of one template's deck. See
// workspace.SlidesDeployer.
//
// Readiness comes from the Deployment, but a *failure* only shows on the pod: an
// init container that exits non-zero leaves the Deployment merely unavailable,
// which is indistinguishable from a slow clone. So a not-yet-ready deck has its
// pods inspected, and the build's own stderr becomes the admin's error message.
func (b *Backend) SlidesStatus(ctx context.Context, labID, template string) (workspace.SlidesStatus, error) {
	name := slidesName(labID, template)
	dep, err := b.client.AppsV1().Deployments(b.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return workspace.SlidesStatus{State: workspace.SlidesStateNone}, nil
		}
		return workspace.SlidesStatus{}, fmt.Errorf("failed to look up slides deployment %s: %w", name, err)
	}

	status := workspace.SlidesStatus{State: workspace.SlidesStateBuilding}
	if ing, err := b.client.NetworkingV1().Ingresses(b.namespace).Get(ctx, name, metav1.GetOptions{}); err == nil {
		status.URL = slidesURL(ing)
	}

	if dep.Status.ReadyReplicas > 0 {
		status.State = workspace.SlidesStateReady
		return status, nil
	}

	if reason := b.slidesFailure(ctx, name); reason != "" {
		status.State = workspace.SlidesStateFailed
		status.Error = reason
	}
	return status, nil
}

// slidesFailure returns why a deck's pod cannot come up, or "" when it is simply
// not up yet. Only the clone and build steps are reported on: nginx failing to
// start with a built site present is not something the admin can fix by editing
// their repo, and saying "failed" there would be misleading.
func (b *Backend) slidesFailure(ctx context.Context, name string) string {
	pods, err := b.client.CoreV1().Pods(b.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=%s", labelName, name),
	})
	if err != nil {
		// Not the same thing as "nothing is wrong": a denied list reads as a deck
		// that is perpetually building, so say where the silence came from.
		log.Printf("[slides] could not list the pods of %s to report on its build: %v", name, err)
		return ""
	}
	pod := newestSlidesPod(pods.Items)
	if pod == nil {
		return ""
	}
	for _, cs := range pod.Status.InitContainerStatuses {
		if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
			return slidesInitFailure(cs.Name, strings.TrimSpace(t.Message), t.ExitCode)
		}
		// A failing init container spends most of its life here, not in Terminated:
		// a pod's restartPolicy is Always, so a build that exits non-zero is retried
		// and backed off, which shows as Waiting{CrashLoopBackOff} with the exit left
		// behind in LastTerminationState. Reading only Terminated is how a wrong repo
		// would look like it was still building, forever.
		if w := cs.State.Waiting; w != nil {
			if t := cs.LastTerminationState.Terminated; t != nil && t.ExitCode != 0 {
				return slidesInitFailure(cs.Name, strings.TrimSpace(t.Message), t.ExitCode)
			}
			// An image that cannot be pulled never terminates at all, so the waiting
			// reason is the only place that failure is ever visible.
			if w.Reason == "ImagePullBackOff" || w.Reason == "ErrImagePull" || w.Reason == "CreateContainerConfigError" || w.Reason == "CrashLoopBackOff" {
				if msg := strings.TrimSpace(w.Message); msg != "" {
					return fmt.Sprintf("%s: %s", cs.Name, msg)
				}
				return fmt.Sprintf("%s: %s", cs.Name, w.Reason)
			}
		}
	}
	return ""
}

// slidesInitFailure words one failed build or clone step for the admin, preferring
// the step's own message — for the build step that is the line the build script
// echoes, such as which talk directory held no main.sdf.
func slidesInitFailure(container, message string, exitCode int32) string {
	if message != "" {
		return fmt.Sprintf("%s: %s", container, message)
	}
	return fmt.Sprintf("%s failed (exit %d)", container, exitCode)
}

// newestSlidesPod picks the pod whose status is worth reporting: the most recently
// created one that is not on its way out.
//
// During a roll the previous pod still carries the deck's name label, and for a
// one-replica Deployment maxUnavailable rounds to 0, so both exist at once. Looking
// at every pod would report the old pod's failure while the fixed build is coming
// up — and because the status fragment stops polling once it sees an error, that
// stale message would stick on the admin's screen until a manual reload.
func newestSlidesPod(pods []corev1.Pod) *corev1.Pod {
	var newest *corev1.Pod
	for i := range pods {
		pod := &pods[i]
		if pod.DeletionTimestamp != nil {
			continue
		}
		if newest == nil || pod.CreationTimestamp.After(newest.CreationTimestamp.Time) {
			newest = pod
		}
	}
	return newest
}
