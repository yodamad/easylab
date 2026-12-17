package server

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"easylab/internal/clusterscan"
	"easylab/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kubeconfigFor is testKubeconfig with a caller-chosen API server, so a test can
// put two labs on genuinely different clusters.
func kubeconfigFor(server string) string {
	return strings.Replace(testKubeconfig("tok"), "https://cluster.example.com:6443", server, 1)
}

// unknownIssuers is what a lab creation sees when the cluster could not be read:
// no evidence either way, so the decision falls back to the other labs' records.
func unknownIssuers() observedIssuers {
	return observedIssuers{}
}

// issuersOnCluster is the opposite: the cluster was read, and these are the
// DNS-01 capable ClusterIssuers it holds. An empty call means the cluster was
// read and holds none.
func issuersOnCluster(names ...string) observedIssuers {
	items := make([]clusterscan.ClusterIssuerInfo, 0, len(names))
	for _, name := range names {
		items = append(items, clusterscan.ClusterIssuerInfo{Name: name, Ready: true, HasDNS01: true})
	}
	return newObservedIssuers(items)
}

func TestClusterKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  *LabConfig
		want string
	}{
		{name: "nil config shares nothing", cfg: nil, want: ""},
		{
			name: "dedicated cluster shares nothing",
			cfg:  &LabConfig{UseExistingCluster: false, ExternalKubeconfig: kubeconfigFor("https://a.example:6443")},
			want: "",
		},
		{
			name: "byo cluster keys on the api server",
			cfg:  &LabConfig{UseExistingCluster: true, ExternalKubeconfig: kubeconfigFor("https://a.example:6443")},
			want: "host:https://a.example:6443",
		},
		{
			name: "profile name is the fallback identity",
			cfg:  &LabConfig{UseExistingCluster: true, ClusterProfile: "workshop-cluster"},
			want: "profile:workshop-cluster",
		},
		{
			name: "kubeconfig wins over the profile name",
			cfg: &LabConfig{
				UseExistingCluster: true,
				ExternalKubeconfig: kubeconfigFor("https://a.example:6443"),
				ClusterProfile:     "workshop-cluster",
			},
			want: "host:https://a.example:6443",
		},
		{
			name: "unparseable kubeconfig falls back to the profile",
			cfg:  &LabConfig{UseExistingCluster: true, ExternalKubeconfig: "not a kubeconfig", ClusterProfile: "p"},
			want: "profile:p",
		},
		{
			name: "byo cluster with no identity at all",
			cfg:  &LabConfig{UseExistingCluster: true},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, clusterKey(tt.cfg))
		})
	}
}

func TestClusterKeyDistinguishesClusters(t *testing.T) {
	t.Parallel()

	one := clusterKey(&LabConfig{UseExistingCluster: true, ExternalKubeconfig: kubeconfigFor("https://a.example:6443")})
	two := clusterKey(&LabConfig{UseExistingCluster: true, ExternalKubeconfig: kubeconfigFor("https://b.example:6443")})
	require.NotEmpty(t, one)
	assert.NotEqual(t, one, two)
}

func TestClusterNeighbours(t *testing.T) {
	t.Parallel()

	const key = "profile:shared"
	jobOn := func(id string, status JobStatus, profile, namespace string) *Job {
		return &Job{
			ID:     id,
			Status: status,
			Config: &LabConfig{
				StackName:          id,
				UseExistingCluster: true,
				ClusterProfile:     profile,
				WorkspaceNamespace: namespace,
			},
		}
	}

	tests := []struct {
		name     string
		jobs     []*Job
		wantNS   []string
		excluded string
	}{
		{
			name:     "excludes the lab being created",
			jobs:     []*Job{jobOn("self", JobStatusPending, "shared", "workshops")},
			excluded: "self",
			wantNS:   nil,
		},
		{
			name:   "includes a running lab on the same cluster",
			jobs:   []*Job{jobOn("other", JobStatusRunning, "shared", "workshops")},
			wantNS: []string{"workshops"},
		},
		{
			name:   "excludes a lab on another cluster",
			jobs:   []*Job{jobOn("other", JobStatusCompleted, "elsewhere", "workshops")},
			wantNS: nil,
		},
		{
			name:   "excludes a destroyed lab",
			jobs:   []*Job{jobOn("other", JobStatusDestroyed, "shared", "workshops")},
			wantNS: nil,
		},
		{
			name:   "excludes a dry run",
			jobs:   []*Job{jobOn("other", JobStatusDryRunCompleted, "shared", "workshops")},
			wantNS: nil,
		},
		{
			name:   "a failed lab still counts as occupying",
			jobs:   []*Job{jobOn("other", JobStatusFailed, "shared", "workshops")},
			wantNS: []string{"workshops"},
		},
		{
			name:   "an unset namespace reads as the default",
			jobs:   []*Job{jobOn("other", JobStatusCompleted, "shared", "")},
			wantNS: []string{defaultWorkspaceNamespace},
		},
		{
			name:   "skips a job with no config",
			jobs:   []*Job{{ID: "broken", Status: JobStatusRunning}},
			wantNS: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := clusterNeighbours(tt.jobs, key, tt.excluded)
			require.Len(t, got, len(tt.wantNS))
			for i, ns := range tt.wantNS {
				assert.Equal(t, ns, got[i].namespace)
			}
		})
	}
}

func TestClusterNeighboursWithoutKey(t *testing.T) {
	t.Parallel()

	// A lab on its own cluster has no key, and must not be told it has company.
	jobs := []*Job{{ID: "other", Status: JobStatusRunning, Config: &LabConfig{WorkspaceNamespace: "workshops"}}}
	assert.Empty(t, clusterNeighbours(jobs, "", "self"))
}

// sittingLab is a neighbour that has already set up everything a joining lab can
// reuse: an ingress controller, cert-manager and the DNS-01 plumbing.
func sittingLab() clusterNeighbour {
	return clusterNeighbour{
		stackName:            "workshop-one",
		domain:               "one.example.com",
		namespace:            defaultWorkspaceNamespace,
		dnsProvider:          "ovh",
		dnsZone:              "example.com",
		clusterIssuerName:    "letsencrypt",
		certManagerNamespace: "cert-manager",
		ingressNamespace:     "traefik",
		ingressServiceName:   "traefik",
		ingressClassName:     "traefik",
		dnsCredentials:       map[string]string{"ovhAppKey": "shared-key"},
	}
}

// joiningLab is the second domain on the cluster, configured the way the wizard
// hands it over by default: install everything, DNS-01 not yet set up.
func joiningLab() *LabConfig {
	return &LabConfig{
		StackName:          "workshop-two",
		Domain:             "two.example.com",
		DNSProvider:        "ovh",
		DNSZone:            "example.com",
		UseExistingCluster: true,
		ClusterProfile:     "shared",
		DNSCredentials:     map[string]string{"ovhAppKey": "shared-key"},
	}
}

func TestAdoptSharedClusterMovesNamespaceAndReusesInfra(t *testing.T) {
	t.Parallel()

	cfg := joiningLab()
	notices := adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888", []clusterNeighbour{sittingLab()}, unknownIssuers())

	// The namespace is the change that makes a second domain possible at all.
	assert.NotEqual(t, defaultWorkspaceNamespace, cfg.WorkspaceNamespace)
	assert.Equal(t, "workshops-workshop-two", cfg.WorkspaceNamespace)

	// Reinstalling either Helm release would fail on its name.
	require.NotNil(t, cfg.InstallNginxIngress)
	assert.False(t, *cfg.InstallNginxIngress)
	require.NotNil(t, cfg.InstallCertManager)
	assert.False(t, *cfg.InstallCertManager)
	assert.Equal(t, "traefik", cfg.NginxIngressNamespace)
	assert.Equal(t, "traefik", cfg.NginxIngressServiceName)
	assert.Equal(t, "traefik", cfg.IngressClassName)
	assert.Equal(t, "cert-manager", cfg.CertManagerNamespace)

	// The lab brought its own DNS credentials, so it gets its own issuer and its
	// own credential secret rather than leaning on the sitting lab's.
	assert.False(t, cfg.DNSAlreadyConfigured)
	assert.True(t, cfg.DNSOwnIssuer)
	assert.Equal(t, "easylab-workshop-two-11112222", cfg.ClusterIssuerName)
	assert.Equal(t, "dns-credentials-ovh-workshop-two-11112222", cfg.DNSCredentialSecretName)

	require.NotEmpty(t, notices)
	assert.Contains(t, strings.Join(notices, "\n"), "workshops-workshop-two")
}

func TestAdoptSharedClusterNoOp(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		cfg        *LabConfig
		neighbours []clusterNeighbour
	}{
		{name: "nil config", cfg: nil, neighbours: []clusterNeighbour{sittingLab()}},
		{name: "first lab on the cluster", cfg: joiningLab(), neighbours: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Empty(t, adoptSharedCluster(tt.cfg, "job-abc", tt.neighbours, unknownIssuers()))
			if tt.cfg != nil {
				assert.Empty(t, tt.cfg.WorkspaceNamespace)
				assert.Nil(t, tt.cfg.InstallCertManager)
				assert.False(t, tt.cfg.DNSAlreadyConfigured)
			}
		})
	}
}

func TestAdoptSharedClusterQuickStartLabKeepsItsNamespaceOnly(t *testing.T) {
	t.Parallel()

	// No domain means no cert-manager and no certificate, so there is nothing to
	// reuse — but the namespace still has to be its own.
	cfg := &LabConfig{StackName: "quick", UseExistingCluster: true, ClusterProfile: "shared"}
	notices := adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{sittingLab()}, unknownIssuers())

	assert.Equal(t, "workshops-quick", cfg.WorkspaceNamespace)
	assert.Nil(t, cfg.InstallCertManager)
	assert.False(t, cfg.DNSAlreadyConfigured)
	require.Len(t, notices, 1)
}

func TestAdoptSharedClusterRespectsExplicitChoices(t *testing.T) {
	t.Parallel()

	cfg := joiningLab()
	cfg.WorkspaceNamespace = "team-two"
	cfg.InstallNginxIngress = boolPtr(false)
	cfg.NginxIngressNamespace = "ingress-nginx"
	cfg.ClusterIssuerName = "my-issuer"

	notices := adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{sittingLab()}, unknownIssuers())

	// A namespace nobody holds is left exactly as the admin set it.
	assert.Equal(t, "team-two", cfg.WorkspaceNamespace)
	// An admin who already pointed at their own controller is not overridden.
	assert.Equal(t, "ingress-nginx", cfg.NginxIngressNamespace)
	assert.Equal(t, "my-issuer", cfg.ClusterIssuerName)
	assert.NotContains(t, strings.Join(notices, "\n"), "ingress controller already on this cluster")
}

// A namespace typed next to "Install Traefik" / "Install cert-manager" is where
// the admin wanted the component created. Flipping the lab to reuse the one
// already on the cluster makes that namespace a lookup address instead, and the
// admin's install target is the wrong one — nothing of theirs is there. It has to
// be replaced by the host's, or the Service lookup behind every nip.io URL misses.
func TestAdoptSharedClusterReplacesAnInstallTargetNamespace(t *testing.T) {
	t.Parallel()

	neighbour := sittingLab()
	neighbour.ingressNamespace = "edge"
	neighbour.certManagerNamespace = "certs"

	cfg := joiningLab()
	cfg.InstallNginxIngress = boolPtr(true)
	cfg.NginxIngressNamespace = "my-traefik"
	cfg.InstallCertManager = boolPtr(true)
	cfg.CertManagerNamespace = "my-certs"

	notices := adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{neighbour}, unknownIssuers())

	require.NotNil(t, cfg.InstallNginxIngress)
	assert.False(t, *cfg.InstallNginxIngress)
	assert.Equal(t, "edge", cfg.NginxIngressNamespace)
	require.NotNil(t, cfg.InstallCertManager)
	assert.False(t, *cfg.InstallCertManager)
	assert.Equal(t, "certs", cfg.CertManagerNamespace)
	assert.Contains(t, strings.Join(notices, "\n"), "ingress controller already on this cluster")
}

// Same flip, but the sitting lab used the defaults and so recorded no namespaces.
// The admin's install target still has to go: an empty value means "the default",
// which is where the host's components actually are.
func TestAdoptSharedClusterClearsAnInstallTargetWhenTheHostUsedDefaults(t *testing.T) {
	t.Parallel()

	neighbour := sittingLab()
	neighbour.ingressNamespace = ""
	neighbour.certManagerNamespace = ""

	cfg := joiningLab()
	cfg.InstallNginxIngress = boolPtr(true)
	cfg.NginxIngressNamespace = "my-traefik"
	cfg.CertManagerNamespace = "my-certs"

	adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{neighbour}, unknownIssuers())

	assert.Empty(t, cfg.NginxIngressNamespace)
	assert.Empty(t, cfg.CertManagerNamespace)
}

func TestAdoptSharedClusterWithoutADNS01Host(t *testing.T) {
	t.Parallel()

	// The sitting lab runs on nip.io: it installed no cert-manager and set up no
	// DNS-01, so there is nothing for the joining lab to reuse.
	neighbour := sittingLab()
	neighbour.domain = ""
	neighbour.dnsProvider = ""

	cfg := joiningLab()
	adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{neighbour}, unknownIssuers())

	assert.Equal(t, "workshops-workshop-two", cfg.WorkspaceNamespace)
	assert.Nil(t, cfg.InstallCertManager)
	assert.False(t, cfg.DNSAlreadyConfigured)
}

func TestAdoptSharedClusterFallsBackToTheDefaultIssuerInItsNotice(t *testing.T) {
	t.Parallel()

	neighbour := sittingLab()
	neighbour.clusterIssuerName = ""

	// Only a lab that brought no DNS credentials of its own reuses the sitting
	// lab's issuer, so that is the case where the notice has to name one.
	cfg := joiningLab()
	cfg.DNSCredentials = nil
	notices := adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{neighbour}, unknownIssuers())

	assert.True(t, cfg.DNSAlreadyConfigured)
	assert.Contains(t, strings.Join(notices, "\n"), utils.DefaultClusterIssuerName)
}

func TestAdoptSharedClusterHazards(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		mutate     func(*LabConfig, *clusterNeighbour)
		wantNotice string
		wantAbsent string
	}{
		{
			name:       "external dns on the joining lab",
			mutate:     func(cfg *LabConfig, _ *clusterNeighbour) { cfg.UseExternalDNS = true },
			wantNotice: "ExternalDNS cannot be shared",
		},
		{
			name:       "external dns on the sitting lab",
			mutate:     func(_ *LabConfig, n *clusterNeighbour) { n.usesExternalDNS = true },
			wantNotice: "ExternalDNS cannot be shared",
		},
		{
			name:       "neither lab uses external dns",
			mutate:     func(*LabConfig, *clusterNeighbour) {},
			wantAbsent: "ExternalDNS cannot be shared",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := joiningLab()
			neighbour := sittingLab()
			tt.mutate(cfg, &neighbour)

			joined := strings.Join(adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{neighbour}, unknownIssuers()), "\n")
			if tt.wantNotice != "" {
				assert.Contains(t, joined, tt.wantNotice)
			}
			if tt.wantAbsent != "" {
				assert.NotContains(t, joined, tt.wantAbsent)
			}
		})
	}
}

func TestFreeWorkspaceNamespace(t *testing.T) {
	t.Parallel()

	const jobID = "job-11112222-3333-4444-5555-666677778888"

	tests := []struct {
		name      string
		stackName string
		taken     map[string]bool
		want      string
	}{
		{
			name:      "prefers the readable stack-derived name",
			stackName: "devoxx",
			taken:     map[string]bool{"workshops": true},
			want:      "workshops-devoxx",
		},
		{
			name:      "adds the job suffix when the stack name is taken too",
			stackName: "devoxx",
			taken:     map[string]bool{"workshops": true, "workshops-devoxx": true},
			want:      "workshops-devoxx-11112222",
		},
		{
			name:      "falls back to the job suffix alone without a usable stack name",
			stackName: "!!!",
			taken:     map[string]bool{"workshops": true},
			want:      "workshops-11112222",
		},
		{
			name:      "sanitises an unruly stack name",
			stackName: "Devoxx BE.2026",
			taken:     map[string]bool{"workshops": true},
			want:      "workshops-devoxxbe-2026",
		},
		{
			name:      "reports exhaustion rather than returning a clash",
			stackName: "devoxx",
			taken: map[string]bool{
				"workshops":                 true,
				"workshops-devoxx":          true,
				"workshops-devoxx-11112222": true,
				"workshops-11112222":        true,
			},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := freeWorkspaceNamespace(defaultWorkspaceNamespace, tt.stackName, jobID, tt.taken)
			assert.Equal(t, tt.want, got)
			if got != "" {
				assert.LessOrEqual(t, len(got), maxNamespaceLength)
				assert.False(t, tt.taken[got])
			}
		})
	}
}

func TestFreeWorkspaceNamespaceStaysWithinTheLabelLimit(t *testing.T) {
	t.Parallel()

	got := freeWorkspaceNamespace(defaultWorkspaceNamespace, strings.Repeat("a", 200), "job-1111", map[string]bool{"workshops": true})
	require.NotEmpty(t, got)
	assert.LessOrEqual(t, len(got), maxNamespaceLength)
	assert.False(t, strings.HasSuffix(got, "-"))
}

func TestResolveNamespaceClashReportsExhaustionWithoutChangingConfig(t *testing.T) {
	t.Parallel()

	cfg := &LabConfig{StackName: "devoxx", WorkspaceNamespace: "workshops"}
	neighbours := []clusterNeighbour{
		{stackName: "one", namespace: "workshops"},
		{stackName: "two", namespace: "workshops-devoxx"},
		{stackName: "three", namespace: "workshops-devoxx-11112222"},
		{stackName: "four", namespace: "workshops-11112222"},
	}

	notices := resolveNamespaceClash(cfg, "job-11112222-3333-4444-5555-666677778888", neighbours)

	assert.Equal(t, "workshops", cfg.WorkspaceNamespace, "a clash that cannot be resolved must not be silently kept")
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0], "no free alternative")
}

func TestSameDNSCredentials(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		a, b map[string]string
		want bool
	}{
		{name: "both empty", want: true},
		{name: "equal", a: map[string]string{"k": "v"}, b: map[string]string{"k": "v"}, want: true},
		{name: "different value", a: map[string]string{"k": "v"}, b: map[string]string{"k": "w"}, want: false},
		{name: "different key", a: map[string]string{"k": "v"}, b: map[string]string{"j": "v"}, want: false},
		{name: "different size", a: map[string]string{"k": "v"}, b: map[string]string{"k": "v", "j": "w"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, sameDNSCredentials(tt.a, tt.b))
		})
	}
}

func TestSharedInfraURNsProtectsASharedWorkspaceNamespace(t *testing.T) {
	t.Parallel()

	const namespaceURN = "urn:pulumi:dev::easylab::kubernetes:core/v1:Namespace::workspace-namespace"

	shared := sharedInfraURNs("dev", destroyExclusions{useExistingCluster: true, sharedWorkspaceNamespace: true})
	assert.Contains(t, shared, namespaceURN,
		"a namespace another lab is in must survive this lab's destroy")

	alone := sharedInfraURNs("dev", destroyExclusions{useExistingCluster: true})
	assert.NotContains(t, alone, namespaceURN,
		"a lab alone in its namespace has to take it with it, or every destroy leaks a namespace")

	// The dedicated-cluster short circuit must stay absolute: excluding anything
	// there orphans the whole cloud cluster.
	assert.Empty(t, sharedInfraURNs("dev", destroyExclusions{sharedWorkspaceNamespace: true, ownsDNSIssuer: true}))
}

func TestSharedInfraURNsReleasesAPerLabIssuer(t *testing.T) {
	t.Parallel()

	const (
		issuerURN  = "urn:pulumi:dev::easylab::kubernetes:cert-manager.io/v1:ClusterIssuer::letsencrypt-prod-issuer"
		secretURN  = "urn:pulumi:dev::easylab::kubernetes:core/v1:Secret::dns-credentials-secret"
		webhookURN = "urn:pulumi:dev::easylab::kubernetes:helm.sh/v3:Release::cert-manager-webhook-ovh"
	)

	// A lab on the cluster-wide names must leave them for the other labs.
	onSharedNames := sharedInfraURNs("dev", destroyExclusions{useExistingCluster: true})
	assert.Contains(t, onSharedNames, issuerURN)
	assert.Contains(t, onSharedNames, secretURN)

	// A lab with its own issuer owns both outright and has to remove them, or it
	// leaves a dead issuer and a live copy of its DNS credentials on the cluster.
	ownIssuer := sharedInfraURNs("dev", destroyExclusions{useExistingCluster: true, ownsDNSIssuer: true})
	assert.NotContains(t, ownIssuer, issuerURN)
	assert.NotContains(t, ownIssuer, secretURN)

	// The webhook is cluster-wide either way.
	assert.Contains(t, ownIssuer, webhookURN)
}

func TestAdoptSharedClusterGivesADifferentlyCredentialedLabItsOwnIssuer(t *testing.T) {
	t.Parallel()

	cfg := joiningLab()
	cfg.DNSZone = "two.example"
	cfg.DNSCredentials = map[string]string{"ovhAppKey": "key-for-two"}

	notices := adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888", []clusterNeighbour{sittingLab()}, unknownIssuers())

	// Reusing the sitting issuer would issue with credentials that cannot write
	// this lab's zone, and fail silently.
	assert.False(t, cfg.DNSAlreadyConfigured)
	assert.True(t, cfg.DNSOwnIssuer)
	assert.Equal(t, "easylab-workshop-two-11112222", cfg.ClusterIssuerName)
	assert.Equal(t, "dns-credentials-ovh-workshop-two-11112222", cfg.DNSCredentialSecretName)

	// cert-manager and the ingress controller are still shared.
	require.NotNil(t, cfg.InstallCertManager)
	assert.False(t, *cfg.InstallCertManager)

	joined := strings.Join(notices, "\n")
	assert.Contains(t, joined, "its own ClusterIssuer")
	assert.Contains(t, joined, "two.example")
}

func TestAdoptSharedClusterKeepsAnExplicitIssuerName(t *testing.T) {
	t.Parallel()

	cfg := joiningLab()
	cfg.DNSCredentials = map[string]string{"ovhAppKey": "different"}
	cfg.ClusterIssuerName = "my-own-issuer"
	cfg.DNSCredentialSecretName = "my-own-secret"

	adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{sittingLab()}, unknownIssuers())

	assert.True(t, cfg.DNSOwnIssuer)
	assert.Equal(t, "my-own-issuer", cfg.ClusterIssuerName)
	assert.Equal(t, "my-own-secret", cfg.DNSCredentialSecretName)
}

// A lab that already asked for its own issuer is left where it is: adoption has
// nothing to add, and must not rename the objects the admin named.
func TestAdoptSharedClusterLeavesAnOwnIssuerChoiceAlone(t *testing.T) {
	t.Parallel()

	cfg := joiningLab()
	cfg.DNSOwnIssuer = true
	before := *cfg

	adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{sittingLab()}, unknownIssuers())

	assert.Equal(t, before.DNSAlreadyConfigured, cfg.DNSAlreadyConfigured)
	assert.Equal(t, before.DNSOwnIssuer, cfg.DNSOwnIssuer)
	assert.Empty(t, cfg.DNSCredentialSecretName)
}

func TestLabObjectSuffix(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		stackName string
		jobID     string
		want      string
	}{
		{name: "stack and job", stackName: "devoxx", jobID: "job-aabbccdd-1111", want: "devoxx-aabbccdd"},
		{name: "unusable stack name", stackName: "!!!", jobID: "job-aabbccdd-1111", want: "aabbccdd"},
		{name: "no job id", stackName: "devoxx", jobID: "", want: "devoxx"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, labObjectSuffix(tt.stackName, tt.jobID))
		})
	}
}

// A lab must not be able to claim an issuer that belongs to the whole cluster:
// it destroys what it owns, so "owning" the shared issuer would take certificate
// issuance down for every other lab on that cluster.
func TestAdoptSharedClusterRefusesToClaimASharedIssuerName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		issuer     string
		secret     string
		wantIssuer string
		wantSecret string
	}{
		{
			name:       "the project default issuer is not this lab's to own",
			issuer:     utils.DefaultClusterIssuerName,
			wantIssuer: "easylab-workshop-two-11112222",
			wantSecret: "dns-credentials-ovh-workshop-two-11112222",
		},
		{
			name:       "the sitting lab's issuer is not this lab's to own",
			issuer:     "letsencrypt", // sittingLab's issuer
			wantIssuer: "easylab-workshop-two-11112222",
			wantSecret: "dns-credentials-ovh-workshop-two-11112222",
		},
		{
			name:       "the provider-wide secret is not this lab's to own",
			secret:     "dns-credentials-ovh",
			wantIssuer: "easylab-workshop-two-11112222",
			wantSecret: "dns-credentials-ovh-workshop-two-11112222",
		},
		{
			name:       "a genuinely distinct name is kept",
			issuer:     "my-own-issuer",
			secret:     "my-own-secret",
			wantIssuer: "my-own-issuer",
			wantSecret: "my-own-secret",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := joiningLab()
			cfg.DNSCredentials = map[string]string{"ovhAppKey": "different"}
			cfg.ClusterIssuerName = tt.issuer
			cfg.DNSCredentialSecretName = tt.secret

			adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888", []clusterNeighbour{sittingLab()}, unknownIssuers())

			assert.True(t, cfg.DNSOwnIssuer)
			assert.Equal(t, tt.wantIssuer, cfg.ClusterIssuerName)
			assert.Equal(t, tt.wantSecret, cfg.DNSCredentialSecretName)

			// Whatever it ended up named, the destroy side must agree it is owned.
			pe := &PulumiExecutor{jobManager: &JobManager{jobs: ownIssuerJob(cfg)}}
			assert.True(t, pe.ownsDNSIssuer("self"),
				"a lab that adoption gave its own issuer must be allowed to destroy it")
		})
	}
}

// The per-lab issuer and secret are decided by EasyLab at deploy time, so the
// edit form has no field to round-trip them. Losing them on Edit & Retry would
// point the lab back at the cluster-wide credential secret a sibling lab owns,
// reinstall the fixed-name webhook, and strand this lab's credentials on destroy.
func TestHandler_RetryJobWithConfig_KeepsPerLabIssuer(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{
		StackName:               "two",
		UseExistingCluster:      true,
		ExternalKubeconfig:      "orig-kubeconfig",
		Domain:                  "two.example.com",
		DNSProvider:             "ovh",
		DNSZone:                 "example.com",
		DNSCredentials:          map[string]string{"ovhAppKey": "key-for-two"},
		DNSOwnIssuer:            true,
		ClusterIssuerName:       "easylab-two-11112222",
		DNSCredentialSecretName: "dns-credentials-ovh-two-11112222",
	})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, url.Values{
		"use_existing_cluster": {"true"},
		"domain":               {"two.example.com"},
		"dns_provider":         {"ovh"},
		"dns_zone":             {"example.com"},
		"cluster_issuer_name":  {"easylab-two-11112222"},
	}))
	assert.NotContains(t, w.Body.String(), "error-message")

	job, ok := jm.GetJob(id)
	require.True(t, ok)
	job.mu.RLock()
	defer job.mu.RUnlock()

	assert.True(t, job.Config.DNSOwnIssuer, "the lab must still own its issuer after a retry")
	assert.Equal(t, "dns-credentials-ovh-two-11112222", job.Config.DNSCredentialSecretName)

	// And the destroy side must still agree, or the retry has quietly made the
	// lab leave its DNS credentials on the cluster.
	pe := &PulumiExecutor{jobManager: jm}
	assert.True(t, pe.ownsDNSIssuer(id))
}

// "Already configured" is the admin asking to reuse the sitting lab's issuer.
// When their credentials cannot write this lab's zone that request cannot be
// honoured — the OVH webhook answers the challenge with the other account's keys
// and gets a 404 — so the credentials win and the override is reported.
func TestAdoptSharedClusterOverridesAlreadyConfiguredWhenCredentialsDiffer(t *testing.T) {
	t.Parallel()

	cfg := joiningLab()
	cfg.DNSAlreadyConfigured = true // as set by the wizard or Detect from cluster
	cfg.DNSCredentials = map[string]string{"ovhAppKey": "key-for-two"}

	notices := adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888", []clusterNeighbour{sittingLab()}, unknownIssuers())

	assert.False(t, cfg.DNSAlreadyConfigured,
		"ingress/https.go treats alreadyConfigured as the stronger signal, so it has to be cleared")
	assert.True(t, cfg.DNSOwnIssuer)
	assert.Equal(t, "easylab-workshop-two-11112222", cfg.ClusterIssuerName)
	assert.Equal(t, "dns-credentials-ovh-workshop-two-11112222", cfg.DNSCredentialSecretName)

	joined := strings.Join(notices, "\n")
	assert.Contains(t, joined, "overrides the \"Already configured\" setting")
	assert.Contains(t, joined, "404")
}

// A lab that entered no credentials has nothing to build an issuer from, so
// reuse is the only option — it must not get an empty per-lab secret.
func TestAdoptSharedClusterReusesWhenTheLabSuppliedNoCredentials(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		creds map[string]string
	}{
		{name: "no credentials at all", creds: nil},
		{name: "credentials present but blank", creds: map[string]string{"ovhAppKey": "", "ovhAppSecret": "  "}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := joiningLab()
			cfg.DNSCredentials = tt.creds

			notices := adoptSharedCluster(cfg, "job-abc", []clusterNeighbour{sittingLab()}, unknownIssuers())

			assert.True(t, cfg.DNSAlreadyConfigured)
			assert.False(t, cfg.DNSOwnIssuer)
			assert.Empty(t, cfg.DNSCredentialSecretName)
			assert.Contains(t, strings.Join(notices, "\n"), "supplied no DNS credentials of its own")
		})
	}
}

func TestNormalizeAPIServer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		host string
		want string
	}{
		{name: "lowercases the host", host: "https://API.Example.com:6443", want: "https://api.example.com:6443"},
		{name: "drops the default https port", host: "https://api.example.com:443", want: "https://api.example.com"},
		{name: "drops a trailing slash", host: "https://api.example.com:6443/", want: "https://api.example.com:6443"},
		{name: "leaves a non-default port alone", host: "https://api.example.com:6443", want: "https://api.example.com:6443"},
		{name: "handles an unparseable value", host: "not a url/", want: "not a url"},
		{name: "empty stays empty", host: "", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, normalizeAPIServer(tt.host))
		})
	}
}

func TestClusterKeyIgnoresAPIServerSpelling(t *testing.T) {
	t.Parallel()

	// Two kubeconfigs for one cluster must not read as two clusters: that would
	// leave both labs in the same namespace and let either destroy delete it.
	plain := clusterKey(&LabConfig{UseExistingCluster: true, ExternalKubeconfig: kubeconfigFor("https://api.example.com:443")})
	dressed := clusterKey(&LabConfig{UseExistingCluster: true, ExternalKubeconfig: kubeconfigFor("https://API.example.com/")})
	require.NotEmpty(t, plain)
	assert.Equal(t, plain, dressed)
}

func TestClusterNeighboursCopiesCredentials(t *testing.T) {
	t.Parallel()

	creds := map[string]string{"ovhAppKey": "original"}
	jobs := []*Job{{
		ID:     "other",
		Status: JobStatusCompleted,
		Config: &LabConfig{
			UseExistingCluster: true,
			ClusterProfile:     "shared",
			DNSCredentials:     creds,
		},
	}}

	got := clusterNeighbours(jobs, "profile:shared", "self")
	require.Len(t, got, 1)

	// The snapshot outlives the job's lock, so it must not alias live job state.
	creds["ovhAppKey"] = "mutated"
	assert.Equal(t, "original", got[0].dnsCredentials["ovhAppKey"])
}

// ownIssuerJob wraps one config as the single job "self" that ownsDNSIssuer looks up.
func ownIssuerJob(cfg *LabConfig) map[string]*Job {
	return map[string]*Job{"self": {ID: "self", Config: cfg}}
}

func TestOwnsDNSIssuer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		jobs map[string]*Job
		want bool
	}{
		{
			name: "lab with its own issuer and its own secret",
			jobs: ownIssuerJob(&LabConfig{
				DNSOwnIssuer:            true,
				DNSProvider:             "ovh",
				ClusterIssuerName:       "easylab-two-11112222",
				DNSCredentialSecretName: "dns-credentials-ovh-two-11112222",
			}),
			want: true,
		},
		{
			name: "lab on the shared names",
			jobs: ownIssuerJob(&LabConfig{}),
			want: false,
		},
		// The flag alone must never release the shared objects: destroying the
		// cluster-wide issuer takes certificate issuance down for every other lab.
		{
			name: "flag set but the issuer is still the project default",
			jobs: ownIssuerJob(&LabConfig{
				DNSOwnIssuer:            true,
				DNSProvider:             "ovh",
				ClusterIssuerName:       utils.DefaultClusterIssuerName,
				DNSCredentialSecretName: "dns-credentials-ovh-two",
			}),
			want: false,
		},
		{
			name: "flag set but the issuer name is unset",
			jobs: ownIssuerJob(&LabConfig{
				DNSOwnIssuer:            true,
				DNSProvider:             "ovh",
				DNSCredentialSecretName: "dns-credentials-ovh-two",
			}),
			want: false,
		},
		{
			name: "flag set but the secret is still the provider-wide one",
			jobs: ownIssuerJob(&LabConfig{
				DNSOwnIssuer:            true,
				DNSProvider:             "ovh",
				ClusterIssuerName:       "easylab-two",
				DNSCredentialSecretName: "dns-credentials-ovh",
			}),
			want: false,
		},
		{
			name: "lab with no config",
			jobs: map[string]*Job{"self": {ID: "self"}},
			want: false,
		},
		{name: "unknown job", jobs: map[string]*Job{}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			pe := &PulumiExecutor{jobManager: &JobManager{jobs: tt.jobs}}
			assert.Equal(t, tt.want, pe.ownsDNSIssuer("self"))
		})
	}
}

func TestWorkspaceNamespaceShared(t *testing.T) {
	t.Parallel()

	newExecutor := func(jobs map[string]*Job) *PulumiExecutor {
		return &PulumiExecutor{jobManager: &JobManager{jobs: jobs}}
	}
	labOn := func(id, profile, namespace string) *Job {
		return &Job{
			ID:     id,
			Status: JobStatusCompleted,
			Config: &LabConfig{
				StackName:          id,
				UseExistingCluster: true,
				ClusterProfile:     profile,
				WorkspaceNamespace: namespace,
			},
		}
	}

	tests := []struct {
		name string
		jobs map[string]*Job
		want bool
	}{
		{
			name: "another lab in the same namespace",
			jobs: map[string]*Job{
				"self":  labOn("self", "shared", "workshops"),
				"other": labOn("other", "shared", "workshops"),
			},
			want: true,
		},
		{
			name: "another lab in its own namespace",
			jobs: map[string]*Job{
				"self":  labOn("self", "shared", "workshops"),
				"other": labOn("other", "shared", "workshops-two"),
			},
			want: false,
		},
		{
			name: "same namespace but a different cluster",
			jobs: map[string]*Job{
				"self":  labOn("self", "shared", "workshops"),
				"other": labOn("other", "elsewhere", "workshops"),
			},
			want: false,
		},
		{
			name: "alone on the cluster",
			jobs: map[string]*Job{"self": labOn("self", "shared", "workshops")},
			want: false,
		},
		{
			name: "dedicated cluster shares nothing",
			jobs: map[string]*Job{
				"self":  {ID: "self", Status: JobStatusCompleted, Config: &LabConfig{WorkspaceNamespace: "workshops"}},
				"other": labOn("other", "shared", "workshops"),
			},
			want: false,
		},
		{name: "unknown job", jobs: map[string]*Job{}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, newExecutor(tt.jobs).workspaceNamespaceShared("self"))
		})
	}
}

func TestRenderClusterNotices(t *testing.T) {
	t.Parallel()

	assert.Empty(t, renderClusterNotices(nil))

	html := renderClusterNotices([]string{`namespace set to "workshops-two" & <ok>`})
	assert.Contains(t, html, "This cluster already hosts another lab")
	assert.NotContains(t, html, "<ok>", "notices must be escaped before they reach the page")
	assert.Contains(t, html, "&lt;ok&gt;")
}

// One issuer per lab is the rule: a lab that brought DNS credentials of its own
// always gets its own ClusterIssuer and credential secret, so that destroying or
// rolling back any lab on the cluster can never take away the issuer the others
// request certificates from. Reuse survives only for a lab that supplied no
// credentials, since there is then nothing to build an issuer from.
func TestAdoptSharedClusterOwnsItsIssuerEvenWhenTheSharedOneWouldWork(t *testing.T) {
	t.Parallel()

	// Same DNS credentials as the sitting lab, and its issuer is on the cluster:
	// reuse would have worked, and is still not what happens.
	cfg := joiningLab()
	notices := adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888",
		[]clusterNeighbour{sittingLab()}, issuersOnCluster("letsencrypt"))

	assert.False(t, cfg.DNSAlreadyConfigured)
	assert.True(t, cfg.DNSOwnIssuer)
	assert.Equal(t, "easylab-workshop-two-11112222", cfg.ClusterIssuerName)
	assert.Equal(t, "dns-credentials-ovh-workshop-two-11112222", cfg.DNSCredentialSecretName)

	joined := strings.Join(notices, "\n")
	assert.Contains(t, joined, "Each lab on a shared cluster gets its own issuer")
	assert.Contains(t, joined, "solver webhook")
}

// An explicit "Already configured" choice in the wizard does not survive either,
// and the admin is told that it was overridden and why.
func TestAdoptSharedClusterOverridesAlreadyConfigured(t *testing.T) {
	t.Parallel()

	cfg := joiningLab()
	cfg.DNSAlreadyConfigured = true
	notices := adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888",
		[]clusterNeighbour{sittingLab()}, issuersOnCluster("letsencrypt"))

	assert.False(t, cfg.DNSAlreadyConfigured)
	assert.True(t, cfg.DNSOwnIssuer)
	assert.Contains(t, strings.Join(notices, "\n"), `overrides the "Already configured" setting`)
}

// A lab with no DNS credentials of its own cannot build an issuer, so it reuses
// the sitting lab's — the one case where adoption still happens.
func TestAdoptSharedClusterReusesIssuerWhenLabBroughtNoCredentials(t *testing.T) {
	t.Parallel()

	cfg := joiningLab()
	cfg.DNSCredentials = nil
	notices := adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888",
		[]clusterNeighbour{sittingLab()}, issuersOnCluster("letsencrypt"))

	assert.True(t, cfg.DNSAlreadyConfigured, "nothing to build an issuer from, so reuse it")
	assert.False(t, cfg.DNSOwnIssuer)
	assert.Equal(t, "letsencrypt", cfg.ClusterIssuerName)
	assert.Contains(t, strings.Join(notices, "\n"), `reusing ClusterIssuer "letsencrypt"`)
}

// A present-but-not-Ready issuer is still reused by a credential-less lab: on a
// cluster whose DNS-01 solver webhook is broken every issuer reads Ready=False.
// The admin is told, since nothing else in the wizard surfaces it.
func TestAdoptSharedClusterReusesAnIssuerThatIsNotReadyYet(t *testing.T) {
	t.Parallel()

	cfg := joiningLab()
	cfg.DNSCredentials = nil
	notices := adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888",
		[]clusterNeighbour{sittingLab()},
		newObservedIssuers([]clusterscan.ClusterIssuerInfo{
			{Name: "letsencrypt", Ready: false, HasDNS01: true}}))

	assert.True(t, cfg.DNSAlreadyConfigured)
	assert.False(t, cfg.DNSOwnIssuer, "a cluster-wide fault is not a reason to build a second issuer")
	assert.Equal(t, "letsencrypt", cfg.ClusterIssuerName)

	joined := strings.Join(notices, "\n")
	assert.Contains(t, joined, "on the cluster but not Ready")
	assert.Contains(t, joined, "solver webhook")
}

func TestAdoptSharedClusterOwnsIssuerWhenTheClusterSaysItIsGone(t *testing.T) {
	t.Parallel()

	// The lab owns its issuer either way; what the cluster lookup changes is the
	// explanation the admin reads — here, that the issuer the other labs' records
	// promise is not on the cluster at all, which a failed lab's rollback leaves
	// behind once it has taken the issuer with it.
	cfg := joiningLab()
	notices := adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888",
		[]clusterNeighbour{sittingLab()}, issuersOnCluster())

	assert.False(t, cfg.DNSAlreadyConfigured, "reusing an absent issuer strands every certificate")
	assert.True(t, cfg.DNSOwnIssuer)
	assert.Equal(t, "easylab-workshop-two-11112222", cfg.ClusterIssuerName)
	assert.Equal(t, "dns-credentials-ovh-workshop-two-11112222", cfg.DNSCredentialSecretName)

	joined := strings.Join(notices, "\n")
	assert.Contains(t, joined, `ClusterIssuer "letsencrypt" is not on this cluster either`)
	assert.Contains(t, joined, "its own ClusterIssuer")
}

func TestAdoptSharedClusterWarnsWhenIssuerIsGoneAndLabHasNoCredentials(t *testing.T) {
	t.Parallel()

	// With no DNS credentials of its own there is nothing to build an issuer
	// from, so adopting stays — but the admin has to be told, since the lab
	// cannot get a certificate until someone acts.
	cfg := joiningLab()
	cfg.DNSCredentials = nil
	notices := adoptSharedCluster(cfg, "job-11112222-3333-4444-5555-666677778888",
		[]clusterNeighbour{sittingLab()}, issuersOnCluster())

	assert.True(t, cfg.DNSAlreadyConfigured)
	assert.False(t, cfg.DNSOwnIssuer)
	assert.Equal(t, "letsencrypt", cfg.ClusterIssuerName)

	joined := strings.Join(notices, "\n")
	assert.Contains(t, joined, `ClusterIssuer "letsencrypt" is not on this cluster`)
	assert.Contains(t, joined, "cannot build an issuer of its own")
	assert.Contains(t, joined, "stays Pending")
}

// Presence plus a DNS-01 solver is what makes an issuer reusable. Readiness must
// not come into it: a cluster-wide fault such as a solver webhook with no
// APIService holds every issuer at Ready=False, and building a second issuer
// there would not work either.
func TestObservedIssuers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		items        []clusterscan.ClusterIssuerInfo
		query        string
		want         bool
		wantNotReady bool
	}{
		{name: "ready dns-01 issuer is there", items: []clusterscan.ClusterIssuerInfo{
			{Name: "letsencrypt", Ready: true, HasDNS01: true}}, query: "letsencrypt", want: true},
		{name: "another name is not there", items: []clusterscan.ClusterIssuerInfo{
			{Name: "letsencrypt", Ready: true, HasDNS01: true}}, query: "letsencrypt-prod", want: false},
		{
			name: "present but not ready is still reusable, and reported",
			items: []clusterscan.ClusterIssuerInfo{
				{Name: "letsencrypt", Ready: false, HasDNS01: true}},
			query: "letsencrypt", want: true, wantNotReady: true,
		},
		{name: "http-01 only cannot issue a wildcard", items: []clusterscan.ClusterIssuerInfo{
			{Name: "letsencrypt", Ready: true, HasHTTP01: true}}, query: "letsencrypt", want: false},
		{name: "cluster read and empty", items: nil, query: "letsencrypt", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			observed := newObservedIssuers(tt.items)
			assert.True(t, observed.known, "a cluster that was read is known, even when it holds nothing")
			assert.Equal(t, tt.want, observed.has(tt.query))
			assert.Equal(t, tt.wantNotReady, observed.notReady(tt.query))
		})
	}

	// An unknown lookup may not claim an issuer is waiting on readiness either.
	assert.False(t, unknownIssuers().notReady("letsencrypt"))

	// Unknown is the fallback, and it must never claim an issuer is present or
	// absent — has() false plus known false is what sends the decision back to
	// the other labs' records.
	assert.False(t, unknownIssuers().known)
	assert.False(t, unknownIssuers().has("letsencrypt"))
}

// A cluster that cannot be read must leave the pre-existing behaviour in place
// rather than deciding the issuer is gone: a timeout or a denied list is not
// evidence of absence.
func TestObserveClusterIssuers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		cfg        *LabConfig
		lookup     func(ctx context.Context, kubeconfig string) ([]clusterscan.ClusterIssuerInfo, error)
		unknownJob bool
		wantKnown  bool
		wantHas    bool
	}{
		{
			name:       "unknown job",
			cfg:        &LabConfig{ExternalKubeconfig: "kubeconfig"},
			unknownJob: true,
			lookup: func(context.Context, string) ([]clusterscan.ClusterIssuerInfo, error) {
				t.Error("no cluster should be read for a job that is not there")
				return nil, nil
			},
		},
		{
			name: "no kubeconfig to read the cluster with",
			cfg:  &LabConfig{},
			lookup: func(context.Context, string) ([]clusterscan.ClusterIssuerInfo, error) {
				t.Error("no cluster should be read without a kubeconfig")
				return nil, nil
			},
		},
		{
			name: "unreachable cluster stays unknown",
			cfg:  &LabConfig{ExternalKubeconfig: "kubeconfig"},
			lookup: func(context.Context, string) ([]clusterscan.ClusterIssuerInfo, error) {
				return nil, assert.AnError
			},
		},
		{
			name: "cluster read",
			cfg:  &LabConfig{ExternalKubeconfig: "kubeconfig"},
			lookup: func(context.Context, string) ([]clusterscan.ClusterIssuerInfo, error) {
				return []clusterscan.ClusterIssuerInfo{{Name: "letsencrypt", Ready: true, HasDNS01: true}}, nil
			},
			wantKnown: true,
			wantHas:   true,
		},
		{
			name: "cluster read and holds no usable issuer",
			cfg:  &LabConfig{ExternalKubeconfig: "kubeconfig"},
			lookup: func(context.Context, string) ([]clusterscan.ClusterIssuerInfo, error) {
				return nil, nil
			},
			wantKnown: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			jm := NewJobManager("")
			id := jm.CreateJob(tt.cfg)
			h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
			h.listClusterIssuers = tt.lookup
			if tt.unknownJob {
				id = "job-does-not-exist"
			}

			observed := h.observeClusterIssuers(context.Background(), id)
			assert.Equal(t, tt.wantKnown, observed.known)
			assert.Equal(t, tt.wantHas, observed.has("letsencrypt"))
		})
	}
}

// Without the seam wired up — a Handler built as a struct literal rather than
// through NewHandler — the lookup must be skipped, not panic.
func TestObserveClusterIssuersWithoutLookup(t *testing.T) {
	t.Parallel()

	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{ExternalKubeconfig: "kubeconfig"})
	h := &Handler{jobManager: jm}

	assert.False(t, h.observeClusterIssuers(context.Background(), id).known)
}

func TestNamespacedDNSIssuerScope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  *LabConfig
		want string
	}{
		{
			name: "provider with credentials gets the namespaced scope",
			cfg:  &LabConfig{DNSProvider: "ovh", DNSCredentials: map[string]string{"ovhAppKey": "k"}},
			want: utils.DNSIssuerScopeNamespace,
		},
		{
			name: "one non-empty value among empty ones is enough",
			cfg:  &LabConfig{DNSProvider: "ovh", DNSCredentials: map[string]string{"ovhAppKey": "", "ovhAppSecret": "s"}},
			want: utils.DNSIssuerScopeNamespace,
		},
		{name: "nil config", cfg: nil, want: ""},
		{
			name: "no provider",
			cfg:  &LabConfig{DNSCredentials: map[string]string{"ovhAppKey": "k"}},
			want: "",
		},
		{
			name: "already configured reuses an existing ClusterIssuer",
			cfg:  &LabConfig{DNSProvider: "ovh", DNSAlreadyConfigured: true, DNSCredentials: map[string]string{"ovhAppKey": "k"}},
			want: "",
		},
		{name: "nil credentials", cfg: &LabConfig{DNSProvider: "ovh"}, want: ""},
		{
			name: "empty credentials",
			cfg:  &LabConfig{DNSProvider: "ovh", DNSCredentials: map[string]string{}},
			want: "",
		},
		{
			name: "credentials whose values are all empty",
			cfg:  &LabConfig{DNSProvider: "ovh", DNSCredentials: map[string]string{"ovhAppKey": "", "ovhAppSecret": ""}},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, namespacedDNSIssuerScope(tt.cfg))
		})
	}
}

func TestDNS01Host_PrefersAClusterIssuer(t *testing.T) {
	t.Parallel()

	named := func(name string, namespaced bool) clusterNeighbour {
		n := sittingLab()
		n.stackName = name
		n.namespacedIssuer = namespaced
		return n
	}
	noDNS := clusterNeighbour{stackName: "plain"}

	tests := []struct {
		name       string
		neighbours []clusterNeighbour
		want       string // stack name, "" for nil
	}{
		{name: "none", neighbours: nil, want: ""},
		{name: "no DNS-01 neighbour", neighbours: []clusterNeighbour{noDNS}, want: ""},
		{
			name:       "namespaced is the only DNS-01 neighbour",
			neighbours: []clusterNeighbour{noDNS, named("ns", true)},
			want:       "ns",
		},
		{
			name:       "a later ClusterIssuer lab beats an earlier namespaced one",
			neighbours: []clusterNeighbour{named("ns", true), named("cluster", false)},
			want:       "cluster",
		},
		{
			name:       "first namespaced wins among namespaced only",
			neighbours: []clusterNeighbour{named("ns1", true), named("ns2", true)},
			want:       "ns1",
		},
		{
			name:       "first ClusterIssuer lab wins among several",
			neighbours: []clusterNeighbour{named("c1", false), named("c2", false)},
			want:       "c1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := dns01Host(tt.neighbours)
			if tt.want == "" {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tt.want, got.stackName)
		})
	}
}

func TestAdoptSharedClusterNamespacedHostWithoutCredentials(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		creds   map[string]string
		issuers observedIssuers
	}{
		{name: "nil credentials, cluster unreadable", creds: nil, issuers: unknownIssuers()},
		{name: "empty values, cluster unreadable", creds: map[string]string{"ovhAppKey": ""}, issuers: unknownIssuers()},
		{name: "nil credentials, cluster has no issuer", creds: nil, issuers: issuersOnCluster()},
		{name: "nil credentials, cluster has the issuer", creds: nil, issuers: issuersOnCluster("letsencrypt")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			host := sittingLab()
			host.namespacedIssuer = true
			cfg := joiningLab()
			cfg.DNSCredentials = tt.creds

			// adoptIssuer alone: adoptSharedCluster also reports the namespace
			// move and the ingress/cert-manager reuse, which are not under test.
			notices := adoptIssuer(cfg, host, "job-11112222-3333-4444-5555-666677778888", tt.issuers)

			require.Len(t, notices, 1, "exactly the namespaced notice about the issuer")
			joined := strings.Join(notices, "\n")
			assert.Contains(t, joined, "no ClusterIssuer on this cluster for this lab to reuse")
			assert.Contains(t, joined, "in its own namespace")
			assert.Contains(t, joined, "stays Pending")
			assert.False(t, cfg.DNSOwnIssuer)
		})
	}
}

func TestOwnIssuerNoticeNamesTheIssuerKind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		scope      string
		wantKind   string
		notContain string
	}{
		{
			name:       "namespaced scope",
			scope:      utils.DNSIssuerScopeNamespace,
			wantKind:   "Issuer (in its own namespace)",
			notContain: "own ClusterIssuer",
		},
		{
			name:     "no scope",
			scope:    "",
			wantKind: "own ClusterIssuer",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := joiningLab()
			cfg.DNSCredentials = map[string]string{"ovhAppKey": "different"}
			cfg.DNSIssuerScope = tt.scope

			notices := ownIssuer(cfg, sittingLab(), "job-11112222-3333-4444-5555-666677778888", "because", "detail")
			require.Len(t, notices, 1)
			assert.Contains(t, notices[0], tt.wantKind)
			if tt.notContain != "" {
				assert.NotContains(t, notices[0], tt.notContain)
			}
		})
	}
}

func TestClusterNeighboursFillsNamespacedIssuer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		scope string
		want  bool
	}{
		{name: "namespace scope", scope: utils.DNSIssuerScopeNamespace, want: true},
		{name: "no scope", scope: "", want: false},
		{name: "unknown scope value", scope: "cluster", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			jobs := []*Job{{
				ID:     "other",
				Status: JobStatusCompleted,
				Config: &LabConfig{
					UseExistingCluster: true,
					ClusterProfile:     "shared",
					DNSIssuerScope:     tt.scope,
				},
			}}
			got := clusterNeighbours(jobs, "profile:shared", "self")
			require.Len(t, got, 1)
			assert.Equal(t, tt.want, got[0].namespacedIssuer)
		})
	}
}

// The scope is fixed at creation. Re-deriving it from the edit form would swap a
// lab's ClusterIssuer for a namespaced Issuer, deleting the one other labs use.
func TestHandler_RetryJobWithConfig_KeepsDNSIssuerScope(t *testing.T) {
	tests := []struct {
		name  string
		scope string
	}{
		{name: "namespaced lab stays namespaced", scope: utils.DNSIssuerScopeNamespace},
		{name: "ClusterIssuer lab stays on its ClusterIssuer", scope: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jm := NewJobManager("")
			id := jm.CreateJob(&LabConfig{
				StackName:          "two",
				UseExistingCluster: true,
				ExternalKubeconfig: "orig-kubeconfig",
				Domain:             "two.example.com",
				DNSProvider:        "ovh",
				DNSZone:            "example.com",
				DNSCredentials:     map[string]string{"ovhAppKey": "key-for-two"},
				DNSIssuerScope:     tt.scope,
			})
			require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))

			h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
			w := httptest.NewRecorder()
			h.RetryJobWithConfig(w, retryWithConfigRequest(id, url.Values{
				"use_existing_cluster": {"true"},
				"domain":               {"two.example.com"},
				"dns_provider":         {"ovh"},
				"dns_zone":             {"example.com"},
			}))
			assert.NotContains(t, w.Body.String(), "error-message")

			job, ok := jm.GetJob(id)
			require.True(t, ok)
			job.mu.RLock()
			defer job.mu.RUnlock()
			assert.Equal(t, tt.scope, job.Config.DNSIssuerScope)
		})
	}
}
