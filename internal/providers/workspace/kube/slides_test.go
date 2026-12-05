package kube

import (
	"context"
	"strings"
	"testing"
	"time"

	"easylab/internal/providers/workspace"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func slidesSpec(labID, template, domain string) workspace.SlidesSpec {
	return workspace.SlidesSpec{
		LabID:    labID,
		Template: template,
		Repo:     "https://gitlab.com/yodamad/talk.git",
		Domain:   domain,
	}
}

func TestSlidesName_DeterministicAndDNSSafe(t *testing.T) {
	t.Parallel()

	first := slidesName("job-abc", "K8s Intro!")
	require.Equal(t, first, slidesName("job-abc", "K8s Intro!"), "name must be deterministic")
	assert.NotEqual(t, first, slidesName("job-abc", "other"), "a different template needs its own deck")
	assert.NotEqual(t, first, slidesName("job-xyz", "K8s Intro!"), "a different lab needs its own deck")

	// Free-text template names are why this is hashed rather than interpolated.
	long := slidesName("job-abc", strings.Repeat("very-long-template-name", 10))
	assert.LessOrEqual(t, len(long), 63, "must fit a DNS-1123 label")
	assert.True(t, strings.HasPrefix(long, slidesNamePrefix), "keeps the prefix that identifies a deck")
	assert.NotContains(t, long, " ")
	assert.Equal(t, strings.ToLower(long), long)
}

// A deck must never be labelled with easylab.io/lab-id: that is the selector
// ListWorkspaces uses, so a deck carrying it would appear in students' and admins'
// workspace lists as if it were somebody's IDE.
func TestSlidesLabels_AreNotWorkspaceLabels(t *testing.T) {
	t.Parallel()

	labels := slidesLabels("job-abc", "K8s Intro")
	assert.NotContains(t, labels, labelLabID, "a deck must not be selectable as a workspace")
	assert.NotContains(t, labels, labelOwner)
	assert.Equal(t, managedByValue, labels[labelManagedBy])
	assert.Equal(t, slidesName("job-abc", "K8s Intro"), labels[labelName])
	assert.Equal(t, "job-abc", labels[labelSlidesLab])
	assert.Equal(t, "k8s-intro", labels[labelSlidesTemplate])
}

func TestSlidesHost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, template, domain, expected string
	}{
		{name: "one label under the lab domain", template: "k8s-intro", domain: "lab.example.com", expected: "slides-k8s-intro.lab.example.com"},
		{name: "template name is sanitized", template: "K8s Intro!", domain: "lab.example.com", expected: "slides-k8s-intro.lab.example.com"},
		{name: "no domain means in-cluster only", template: "k8s-intro", domain: "", expected: ""},
		{name: "unusable template name", template: "!!!", domain: "lab.example.com", expected: ""},
		{name: "nip.io fallback carries the prefix", template: "intro", domain: "1.2.3.4.nip.io", expected: "slides-intro.1.2.3.4.nip.io"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, slidesHost(tt.template, tt.domain))
		})
	}

	// The host is a single label so the lab's "*.<domain>" certificate covers it.
	host := slidesHost(strings.Repeat("t", 100), "lab.example.com")
	label := strings.SplitN(host, ".", 2)[0]
	assert.LessOrEqual(t, len(label), slidesHostLabelMaxLen)
	assert.False(t, strings.HasSuffix(label, "-"), "a truncated label must not end in a dash")
}

func TestSlidesTalkDir(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, folder, expected string
		ok                     bool
	}{
		{name: "empty means the repo root", folder: "", expected: slidesCloneDir, ok: true},
		{name: "nested folder", folder: "talks/intro", expected: slidesCloneDir + "/talks/intro", ok: true},
		{name: "slashes are trimmed", folder: "/talks/intro/", expected: slidesCloneDir + "/talks/intro", ok: true},
		// Contained whatever is passed, but reported as an escape so EnsureSlides can
		// refuse it rather than quietly build the repo root.
		{name: "traversal cannot escape the clone", folder: "../../etc", expected: slidesCloneDir, ok: false},
		{name: "deep traversal cannot escape the clone", folder: "talks/../../../etc", expected: slidesCloneDir, ok: false},
		{name: "an absolute path is not an escape once trimmed", folder: "/talks", expected: slidesCloneDir + "/talks", ok: true},
		// A sibling directory sharing the clone's prefix must not pass the check.
		{name: "a prefix sibling is an escape", folder: "../repo-evil", expected: slidesCloneDir, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := slidesTalkDir(tt.folder)
			assert.Equal(t, tt.expected, got)
			assert.Equal(t, tt.ok, ok)
			assert.True(t, got == slidesCloneDir || strings.HasPrefix(got, slidesCloneDir+"/"),
				"the talk dir must stay inside the clone, got %q", got)
		})
	}
}

// An escaping folder reaches the backend from the lab form, which has no validator
// of its own, so the backend is where it has to be refused.
func TestEnsureSlides_RefusesAFolderOutsideTheRepo(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend()
	spec := slidesSpec("job-abc", "intro", "lab.example.com")
	spec.Folder = "../../etc"

	_, err := b.EnsureSlides(context.Background(), spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "outside the repository")
}

// The build script is the one piece pinned to the real image's behaviour: the
// output directory, and changing into the talk's parent rather than the talk.
func TestSlidesBuildScript(t *testing.T) {
	t.Parallel()

	script := slidesBuildScript("talks/intro")
	assert.Contains(t, script, "slidesk save 'intro'", "pass the talk directory's name")
	assert.Contains(t, script, "cd '"+slidesCloneDir+"/talks'", "run from the talk's parent")
	assert.Contains(t, script, "cp -a public/. "+slidesOutMountPath+"/", "copy the pinned output dir")
	assert.Contains(t, script, "main.sdf", "check the repo really is a talk")
	assert.Contains(t, script, "public/index.html", "fail loudly on an empty export")
	assert.Contains(t, script, "set -e", "a failing step must fail the container")

	root := slidesBuildScript("")
	assert.Contains(t, root, "slidesk save 'repo'")
	assert.Contains(t, root, "cd '"+slidesSrcMountPath+"'")

	// A folder name is admin-supplied, so it must not be able to close the quoting
	// and run something else. The payload is allowed to appear as *data*, which is
	// the point of quoting it; what must never appear is the raw form, whose own
	// quote would end the string and leave the rest as commands.
	payload := "intro'; echo pwned; '"
	injected := slidesBuildScript(payload)
	assert.NotContains(t, injected, payload, "the folder must be escaped, never interpolated raw")
	assert.Contains(t, injected, `'\''`, "a quote in the folder must be escaped the shell's way")
}

func TestSlidesDeployment_BuildsAndServesInOnePod(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend()

	dep := b.slidesDeployment(slidesSpec("job-abc", "intro", "lab.example.com"))

	// Clone, then build, then serve: init containers are the only ordering a pod
	// has, and the build must not start before the clone has finished.
	var initNames []string
	for _, c := range dep.Spec.Template.Spec.InitContainers {
		initNames = append(initNames, c.Name)
	}
	require.Equal(t, []string{"git-clone", slidesBuildContainerName}, initNames)

	require.Len(t, dep.Spec.Template.Spec.Containers, 1)
	server := dep.Spec.Template.Spec.Containers[0]
	assert.Equal(t, SlidesServerImage, server.Image)
	require.Len(t, server.VolumeMounts, 1)
	assert.Equal(t, slidesNginxRoot, server.VolumeMounts[0].MountPath)
	assert.True(t, server.VolumeMounts[0].ReadOnly, "the server has no reason to write to the built site")

	// Both volumes are emptyDir: a Job writing to a PVC that nginx then mounted
	// would need ReadWriteMany, which the supported clouds do not provide.
	require.Len(t, dep.Spec.Template.Spec.Volumes, 2)
	for _, v := range dep.Spec.Template.Spec.Volumes {
		assert.NotNil(t, v.EmptyDir, "volume %q must need no storage class", v.Name)
	}

	build := dep.Spec.Template.Spec.InitContainers[1]
	assert.Equal(t, SlidesBuilderImage, build.Image)
	require.NotNil(t, build.SecurityContext)
	require.NotNil(t, build.SecurityContext.RunAsUser)
	assert.Equal(t, int64(0), *build.SecurityContext.RunAsUser, "the clone is chowned to 1000, so the build reads it as root")

	assert.NotEmpty(t, dep.Annotations[annotationSlidesHash])
}

// The hash is what rolls the pod, and rolling the pod is what rebuilds the deck.
func TestSlidesDeployment_HashTracksItsInputs(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend()

	base := slidesSpec("job-abc", "intro", "lab.example.com")
	hashOf := func(spec workspace.SlidesSpec) string {
		return b.slidesDeployment(spec).Annotations[annotationSlidesHash]
	}
	original := hashOf(base)

	assert.Equal(t, original, hashOf(base), "the same inputs must hash the same")

	// The domain is not an input: it changes the Ingress, not what is built.
	elsewhere := base
	elsewhere.Domain = "other.example.com"
	assert.Equal(t, original, hashOf(elsewhere), "a domain change must not rebuild the deck")

	for _, tt := range []struct {
		name   string
		mutate func(*workspace.SlidesSpec)
	}{
		{"repo", func(s *workspace.SlidesSpec) { s.Repo = "https://gitlab.com/yodamad/other.git" }},
		{"branch", func(s *workspace.SlidesSpec) { s.Branch = "draft" }},
		{"folder", func(s *workspace.SlidesSpec) { s.Folder = "talks/intro" }},
		{"auth secret", func(s *workspace.SlidesSpec) { s.AuthSecret = "gitcred" }},
	} {
		t.Run(tt.name+" rolls the pod", func(t *testing.T) {
			changed := base
			tt.mutate(&changed)
			assert.NotEqual(t, original, hashOf(changed))
		})
	}
}

func TestEnsureSlides_Routing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		domain        string
		wildcard      string
		clusterIssuer string
		wantURL       string
		wantSecret    string
		wantIssuer    string
	}{
		{
			name: "wildcard certificate covers the deck", domain: "lab.example.com",
			wildcard: "easylab-wildcard-tls", clusterIssuer: "letsencrypt-prod",
			wantURL: "https://slides-intro.lab.example.com", wantSecret: "easylab-wildcard-tls", wantIssuer: "",
		},
		{
			name: "per-host certificate without a wildcard", domain: "lab.example.com",
			clusterIssuer: "letsencrypt-prod",
			wantURL:       "https://slides-intro.lab.example.com",
			wantSecret:    slidesName("job-abc", "intro") + "-tls", wantIssuer: "letsencrypt-prod",
		},
		{
			name: "no certificate source at all", domain: "lab.example.com",
			wantURL: "http://slides-intro.lab.example.com", wantSecret: "", wantIssuer: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, cs := newTestBackend()
			spec := slidesSpec("job-abc", "intro", tt.domain)
			spec.WildcardTLSSecret = tt.wildcard
			spec.ClusterIssuer = tt.clusterIssuer

			url, err := b.EnsureSlides(context.Background(), spec)
			require.NoError(t, err)
			assert.Equal(t, tt.wantURL, url)

			name := slidesName("job-abc", "intro")
			ing, err := cs.NetworkingV1().Ingresses(portalTestNS).Get(context.Background(), name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Len(t, ing.Spec.Rules, 1)
			assert.Equal(t, "slides-intro."+tt.domain, ing.Spec.Rules[0].Host)
			assert.Equal(t, tt.wantIssuer, ing.Annotations[clusterIssuerAnnotation])
			if tt.wantSecret == "" {
				assert.Empty(t, ing.Spec.TLS, "no certificate source means no TLS block")
			} else {
				require.Len(t, ing.Spec.TLS, 1)
				assert.Equal(t, tt.wantSecret, ing.Spec.TLS[0].SecretName)
			}

			svc, err := cs.CoreV1().Services(portalTestNS).Get(context.Background(), name, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, name, svc.Spec.Selector[labelName])
		})
	}
}

// Without a domain the deck is in-cluster only: the workload exists, but there is
// no Ingress and so no URL to hand a student.
func TestEnsureSlides_NoDomainMakesNoIngress(t *testing.T) {
	t.Parallel()
	b, cs := newTestBackend()

	url, err := b.EnsureSlides(context.Background(), slidesSpec("job-abc", "intro", ""))
	require.NoError(t, err)
	assert.Empty(t, url)

	name := slidesName("job-abc", "intro")
	_, err = cs.AppsV1().Deployments(portalTestNS).Get(context.Background(), name, metav1.GetOptions{})
	require.NoError(t, err, "the deck is still built, just not exposed")
	_, err = cs.NetworkingV1().Ingresses(portalTestNS).Get(context.Background(), name, metav1.GetOptions{})
	assert.Error(t, err)
}

func TestEnsureSlides_RejectsIncompleteSpecs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		spec workspace.SlidesSpec
	}{
		{"no lab", workspace.SlidesSpec{Template: "intro", Repo: "https://example.com/t.git"}},
		{"no template", workspace.SlidesSpec{LabID: "job-abc", Repo: "https://example.com/t.git"}},
		{"no repo", workspace.SlidesSpec{LabID: "job-abc", Template: "intro"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, _ := newTestBackend()
			_, err := b.EnsureSlides(context.Background(), tt.spec)
			assert.Error(t, err)
		})
	}
}

// Two labs sharing a namespace and a domain, with a template of the same name,
// would otherwise both answer on one URL.
func TestEnsureSlides_RefusesAHostAnotherLabServes(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend()
	ctx := context.Background()

	_, err := b.EnsureSlides(ctx, slidesSpec("job-one", "intro", "lab.example.com"))
	require.NoError(t, err)

	_, err = b.EnsureSlides(ctx, slidesSpec("job-two", "intro", "lab.example.com"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already used")

	// Its own host is not a conflict, so a reconcile stays idempotent.
	_, err = b.EnsureSlides(ctx, slidesSpec("job-one", "intro", "lab.example.com"))
	assert.NoError(t, err)
}

func TestEnsureSlides_IsIdempotentAndRollsOnChange(t *testing.T) {
	t.Parallel()
	b, cs := newTestBackend()
	ctx := context.Background()
	spec := slidesSpec("job-abc", "intro", "lab.example.com")
	name := slidesName("job-abc", "intro")

	_, err := b.EnsureSlides(ctx, spec)
	require.NoError(t, err)
	before, err := cs.AppsV1().Deployments(portalTestNS).Get(ctx, name, metav1.GetOptions{})
	require.NoError(t, err)

	_, err = b.EnsureSlides(ctx, spec)
	require.NoError(t, err)
	unchanged, err := cs.AppsV1().Deployments(portalTestNS).Get(ctx, name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, before.Annotations[annotationSlidesHash], unchanged.Annotations[annotationSlidesHash])

	spec.Branch = "draft"
	_, err = b.EnsureSlides(ctx, spec)
	require.NoError(t, err)
	rolled, err := cs.AppsV1().Deployments(portalTestNS).Get(ctx, name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.NotEqual(t, before.Annotations[annotationSlidesHash], rolled.Annotations[annotationSlidesHash],
		"a new branch must roll the pod, which is what rebuilds the deck")
}

func TestRemoveSlides(t *testing.T) {
	t.Parallel()
	b, cs := newTestBackend()
	ctx := context.Background()

	_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", "intro", "lab.example.com"))
	require.NoError(t, err)
	require.NoError(t, b.RemoveSlides(ctx, "job-abc", "intro"))

	name := slidesName("job-abc", "intro")
	_, err = cs.AppsV1().Deployments(portalTestNS).Get(ctx, name, metav1.GetOptions{})
	assert.Error(t, err)
	_, err = cs.CoreV1().Services(portalTestNS).Get(ctx, name, metav1.GetOptions{})
	assert.Error(t, err)
	_, err = cs.NetworkingV1().Ingresses(portalTestNS).Get(ctx, name, metav1.GetOptions{})
	assert.Error(t, err)

	// Removing what is not there is how a reconcile tolerates a hand-deleted deck.
	assert.NoError(t, b.RemoveSlides(ctx, "job-abc", "intro"))
}

func TestPruneSlides(t *testing.T) {
	t.Parallel()
	b, cs := newTestBackend()
	ctx := context.Background()

	for _, tpl := range []string{"intro", "advanced"} {
		_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", tpl, "lab.example.com"))
		require.NoError(t, err)
	}
	// Another lab's deck must survive a prune of this one.
	_, err := b.EnsureSlides(ctx, slidesSpec("job-other", "intro", "other.example.com"))
	require.NoError(t, err)

	require.NoError(t, b.PruneSlides(ctx, "job-abc", []string{"intro"}))

	_, err = cs.AppsV1().Deployments(portalTestNS).Get(ctx, slidesName("job-abc", "intro"), metav1.GetOptions{})
	assert.NoError(t, err, "a template that still wants a deck keeps it")
	_, err = cs.AppsV1().Deployments(portalTestNS).Get(ctx, slidesName("job-abc", "advanced"), metav1.GetOptions{})
	assert.Error(t, err, "a template that no longer wants one loses it")
	_, err = cs.NetworkingV1().Ingresses(portalTestNS).Get(ctx, slidesName("job-abc", "advanced"), metav1.GetOptions{})
	assert.Error(t, err, "the pruned deck's Ingress goes too, freeing its host")
	_, err = cs.AppsV1().Deployments(portalTestNS).Get(ctx, slidesName("job-other", "intro"), metav1.GetOptions{})
	assert.NoError(t, err, "another lab's deck is not this lab's to prune")

	// Keeping nothing is how a destroyed lab's decks are removed.
	require.NoError(t, b.PruneSlides(ctx, "job-abc", nil))
	_, err = cs.AppsV1().Deployments(portalTestNS).Get(ctx, slidesName("job-abc", "intro"), metav1.GetOptions{})
	assert.Error(t, err)

	// The template name is sanitized in the label, so an unsanitized keep entry
	// must still match the deck it refers to.
	_, err = b.EnsureSlides(ctx, slidesSpec("job-abc", "K8s Intro", "lab.example.com"))
	require.NoError(t, err)
	require.NoError(t, b.PruneSlides(ctx, "job-abc", []string{"K8s Intro"}))
	_, err = cs.AppsV1().Deployments(portalTestNS).Get(ctx, slidesName("job-abc", "K8s Intro"), metav1.GetOptions{})
	assert.NoError(t, err, "a free-text template name must match its own deck")
}

func TestSlidesStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	name := slidesName("job-abc", "intro")

	t.Run("nothing deployed", func(t *testing.T) {
		t.Parallel()
		b, _ := newTestBackend()
		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateNone, status.State)
	})

	t.Run("deployed but not up yet is building", func(t *testing.T) {
		t.Parallel()
		b, _ := newTestBackend()
		spec := slidesSpec("job-abc", "intro", "lab.example.com")
		spec.WildcardTLSSecret = "easylab-wildcard-tls"
		_, err := b.EnsureSlides(ctx, spec)
		require.NoError(t, err)

		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateBuilding, status.State)
		assert.Equal(t, "https://slides-intro.lab.example.com", status.URL,
			"the address is known before the build finishes, which is what the admin copies")
	})

	t.Run("a ready replica is a built deck", func(t *testing.T) {
		t.Parallel()
		b, cs := newTestBackend()
		_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", "intro", "lab.example.com"))
		require.NoError(t, err)

		dep, err := cs.AppsV1().Deployments(portalTestNS).Get(ctx, name, metav1.GetOptions{})
		require.NoError(t, err)
		dep.Status.ReadyReplicas = 1
		_, err = cs.AppsV1().Deployments(portalTestNS).UpdateStatus(ctx, dep, metav1.UpdateOptions{})
		require.NoError(t, err)

		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateReady, status.State)
	})

	// The whole point of inspecting pods: a build that exits non-zero leaves the
	// Deployment merely unavailable, which looks exactly like a slow clone.
	t.Run("a failed build step reports its own message", func(t *testing.T) {
		t.Parallel()
		b, cs := newTestBackend()
		_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", "intro", "lab.example.com"))
		require.NoError(t, err)

		_, err = cs.CoreV1().Pods(portalTestNS).Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name + "-xyz",
				Namespace: portalTestNS,
				Labels:    map[string]string{labelName: name},
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name: slidesBuildContainerName,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						ExitCode: 1,
						Message:  "no main.sdf or main.md in the repository root",
					}},
				}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateFailed, status.State)
		assert.Contains(t, status.Error, "no main.sdf")
		assert.Contains(t, status.Error, slidesBuildContainerName)
	})

	t.Run("an unpullable builder image reports its waiting reason", func(t *testing.T) {
		t.Parallel()
		b, cs := newTestBackend()
		_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", "intro", "lab.example.com"))
		require.NoError(t, err)

		_, err = cs.CoreV1().Pods(portalTestNS).Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name + "-abc",
				Namespace: portalTestNS,
				Labels:    map[string]string{labelName: name},
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "git-clone",
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
				}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateFailed, status.State)
		assert.Contains(t, status.Error, "ImagePullBackOff")
	})

	// A clone still running must not be reported as a failure.
	t.Run("a running init container is still building", func(t *testing.T) {
		t.Parallel()
		b, cs := newTestBackend()
		_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", "intro", "lab.example.com"))
		require.NoError(t, err)

		_, err = cs.CoreV1().Pods(portalTestNS).Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name + "-run",
				Namespace: portalTestNS,
				Labels:    map[string]string{labelName: name},
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  "git-clone",
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateBuilding, status.State)
		assert.Empty(t, status.Error)
	})

	// A pod's restartPolicy is Always, so an init container that exits non-zero is
	// retried and backed off: it spends almost all of its life in Waiting with the
	// exit code left in LastTerminationState, not in Terminated. Reading only
	// Terminated is how a repo that is not a talk looks like it is still building,
	// and the admin never sees the reason at all.
	t.Run("a crash-looping build reports the reason", func(t *testing.T) {
		t.Parallel()
		b, cs := newTestBackend()
		_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", "intro", "lab.example.com"))
		require.NoError(t, err)

		_, err = cs.CoreV1().Pods(portalTestNS).Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name + "-loop",
				Namespace: portalTestNS,
				Labels:    map[string]string{labelName: name},
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  slidesBuildContainerName,
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						ExitCode: 1,
						Message:  "no main.sdf or main.md in 'talks/intro' - is this a SliDesk talk?",
					}},
				}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateFailed, status.State)
		assert.Contains(t, status.Error, "no main.sdf or main.md")
	})

	// A crash loop with nothing recorded yet still has to say something.
	t.Run("a crash loop with no message falls back to the reason", func(t *testing.T) {
		t.Parallel()
		b, cs := newTestBackend()
		_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", "intro", "lab.example.com"))
		require.NoError(t, err)

		_, err = cs.CoreV1().Pods(portalTestNS).Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name + "-bare",
				Namespace: portalTestNS,
				Labels:    map[string]string{labelName: name},
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  slidesBuildContainerName,
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateFailed, status.State)
		assert.Contains(t, status.Error, "CrashLoopBackOff")
	})

	// During a roll both pods carry the deck's name label, because maxUnavailable
	// for one replica rounds to zero. Reporting the old pod's failure while the
	// fixed build comes up is worse than saying nothing: the status fragment stops
	// polling on an error, so the stale message would stick until a manual reload.
	t.Run("a stale failed pod does not mask the new build", func(t *testing.T) {
		t.Parallel()
		b, cs := newTestBackend()
		_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", "intro", "lab.example.com"))
		require.NoError(t, err)

		old := metav1.NewTime(time.Now().Add(-10 * time.Minute))
		_, err = cs.CoreV1().Pods(portalTestNS).Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name + "-old",
				Namespace:         portalTestNS,
				Labels:            map[string]string{labelName: name},
				CreationTimestamp: old,
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name: slidesBuildContainerName,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						ExitCode: 1,
						Message:  "the failure the admin has already fixed",
					}},
				}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		_, err = cs.CoreV1().Pods(portalTestNS).Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name + "-new",
				Namespace:         portalTestNS,
				Labels:            map[string]string{labelName: name},
				CreationTimestamp: metav1.NewTime(time.Now()),
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name:  slidesBuildContainerName,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateBuilding, status.State)
		assert.Empty(t, status.Error, "the old pod's failure must not be reported over the new build")
	})

	// A pod on its way out is not the one to report on either.
	t.Run("a terminating failed pod is ignored", func(t *testing.T) {
		t.Parallel()
		b, cs := newTestBackend()
		_, err := b.EnsureSlides(ctx, slidesSpec("job-abc", "intro", "lab.example.com"))
		require.NoError(t, err)

		deleting := metav1.NewTime(time.Now())
		_, err = cs.CoreV1().Pods(portalTestNS).Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name + "-going",
				Namespace:         portalTestNS,
				Labels:            map[string]string{labelName: name},
				DeletionTimestamp: &deleting,
			},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{
					Name: slidesBuildContainerName,
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
						ExitCode: 1,
						Message:  "a failure on the way out",
					}},
				}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		status, err := b.SlidesStatus(ctx, "job-abc", "intro")
		require.NoError(t, err)
		assert.Equal(t, workspace.SlidesStateBuilding, status.State)
		assert.Empty(t, status.Error)
	})
}

// The kube backend has to satisfy the optional interface, or the server's type
// assertion silently skips every deck.
func TestBackend_ImplementsSlidesDeployer(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend()
	_, ok := interface{}(b).(workspace.SlidesDeployer)
	assert.True(t, ok, "*kube.Backend must implement workspace.SlidesDeployer")
}

// The scheme is read back off the Ingress rather than re-derived, so a deck on
// the nip.io fallback is not advertised as https.
func TestSlidesURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		ing      *netv1.Ingress
		expected string
	}{
		{
			name:     "no rules",
			ing:      &netv1.Ingress{},
			expected: "",
		},
		{
			name:     "plain http without TLS",
			ing:      &netv1.Ingress{Spec: netv1.IngressSpec{Rules: []netv1.IngressRule{{Host: "slides-intro.1.2.3.4.nip.io"}}}},
			expected: "http://slides-intro.1.2.3.4.nip.io",
		},
		{
			name: "https once a certificate is attached",
			ing: &netv1.Ingress{Spec: netv1.IngressSpec{
				Rules: []netv1.IngressRule{{Host: "slides-intro.lab.example.com"}},
				TLS:   []netv1.IngressTLS{{Hosts: []string{"slides-intro.lab.example.com"}, SecretName: "wildcard"}},
			}},
			expected: "https://slides-intro.lab.example.com",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, slidesURL(tt.ing))
		})
	}
}
