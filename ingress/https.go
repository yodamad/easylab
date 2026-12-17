package ingress

import (
	"fmt"
	"strings"

	dnsregistry "easylab/internal/providers/dns"
	internalK8s "easylab/k8s"
	"easylab/utils"

	k8s "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	"github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apiextensions"
	k8score "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	helmv3 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/helm/v3"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	rbacv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/rbac/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// SetupHTTPS installs the Traefik ingress controller and cert-manager and creates
// a Let's Encrypt ClusterIssuer, plus (when a DNS provider is configured) the DNS
// A-records that let per-student workspace subdomains resolve and the wildcard
// certificate they are served with. Per-student ingresses are created at runtime
// by the server; this function only provisions the shared TLS/ingress
// infrastructure. Returns the Traefik release and the LoadBalancer IP assigned to
// the Traefik controller service.
// kubeconfigOut is the kubeconfig file content as a StringOutput, used to read
// the LoadBalancer IP directly from the Kubernetes API (avoiding the Pulumi
// provider's await which blocks on OVHcloud's ipMode:VIP).
// workspaceNs is the namespace student workspaces are created in: the wildcard
// certificate must live there, because an ingress can only reference a TLS secret
// in its own namespace. It may be nil when the namespace is not managed here.
//
// If lab:domain is not set, only the ingress controller is installed: the
// server then exposes workspaces over plain HTTP via nip.io on the returned
// LoadBalancer IP, so the controller is still required, but there is no domain to
// certify.
func SetupHTTPS(
	ctx *pulumi.Context,
	k8sProvider *k8s.Provider,
	kubeconfigOut pulumi.StringOutput,
	workspaceNs *k8score.Namespace,
) (*helmv3.Release, pulumi.StringOutput, error) {
	domain := utils.LabConfigOptional(ctx, utils.LabDomain)

	acmeEmail := utils.LabConfigOptional(ctx, utils.LabAcmeEmail)

	clusterIssuerName := utils.LabConfigOptional(ctx, utils.LabClusterIssuerName)
	if clusterIssuerName == "" {
		clusterIssuerName = utils.DefaultClusterIssuerName
	}

	// Absent config key means "install" (default). Explicit "false" means skip (pre-installed).
	installCertManager := utils.LabConfigOptional(ctx, utils.LabInstallCertManager) != "false"
	// LabInstallNginxIngress/LabNginxIngressNamespace/LabNginxIngressServiceName
	// are historical Pulumi config key names (kept for backward compat with
	// already-provisioned stacks) that now gate the ingress controller generically —
	// the controller itself is Traefik, not nginx.
	installIngressController := utils.LabConfigOptional(ctx, utils.LabInstallNginxIngress) != "false"

	// Configurable namespace / service names (fall back to well-known defaults).
	certManagerNsName := utils.LabConfigOptional(ctx, utils.LabCertManagerNamespace)
	if certManagerNsName == "" {
		certManagerNsName = "cert-manager"
	}
	ingressNsName := utils.LabConfigOptional(ctx, utils.LabNginxIngressNamespace)
	if ingressNsName == "" {
		ingressNsName = "traefik"
	}
	ingressServiceName := utils.LabConfigOptional(ctx, utils.LabNginxIngressServiceName)
	if ingressServiceName == "" {
		ingressServiceName = "traefik"
	}

	// ── cert-manager ────────────────────────────────────────────────────────
	// Without a domain there is no ClusterIssuer and no certificate to request,
	// so cert-manager would sit idle — skip it.
	var certManagerRelease *helmv3.Release
	if installCertManager && domain != "" {
		certManagerNs, err := k8score.NewNamespace(ctx, "cert-manager-ns", &k8score.NamespaceArgs{
			Metadata: &metav1.ObjectMetaArgs{Name: pulumi.String(certManagerNsName)},
		}, pulumi.Provider(k8sProvider))
		if err != nil {
			return nil, pulumi.StringOutput{}, fmt.Errorf("failed to create cert-manager namespace: %w", err)
		}

		certManagerValues := pulumi.Map{"installCRDs": pulumi.Bool(true)}
		if ns := utils.LabNodeSelectorFromConfig(ctx, utils.LabCertManagerNodeSelector); len(ns) > 0 {
			certManagerValues["nodeSelector"] = nodeSelectorMap(ns)
		}

		certManagerRelease, err = internalK8s.InitHelm(ctx, k8sProvider, internalK8s.HelmChartInfo{
			Name:        "cert-manager",
			ChartName:   "cert-manager",
			Url:         "https://charts.jetstack.io",
			ReleaseName: "cert-manager",
			Values:      certManagerValues,
		}, certManagerNs)
		if err != nil {
			return nil, pulumi.StringOutput{}, fmt.Errorf("failed to install cert-manager: %w", err)
		}
	}

	// ── Traefik ──────────────────────────────────────────────────────────────
	var ingressRelease *helmv3.Release
	if installIngressController {
		ingressNs, err := k8score.NewNamespace(ctx, "traefik-ns", &k8score.NamespaceArgs{
			Metadata: &metav1.ObjectMetaArgs{Name: pulumi.String(ingressNsName)},
		}, pulumi.Provider(k8sProvider))
		if err != nil {
			return nil, pulumi.StringOutput{}, fmt.Errorf("failed to create traefik namespace: %w", err)
		}

		traefikValues := pulumi.Map{
			// OVHcloud sets ipMode:VIP on LoadBalancer services, which causes the Pulumi
			// Kubernetes provider's GetService await to block indefinitely. Adding the
			// skipAwait annotation to the controller service tells the provider to skip
			// the readiness check when reading it.
			"service": pulumi.Map{
				"annotations": pulumi.StringMap{
					"pulumi.kubernetes.io/skipAwait": pulumi.String("true"),
				},
			},
			// Chart-wide idle timeout for long-lived connections (the student IDE's
			// websocket): there is no per-Ingress annotation equivalent to nginx's old
			// proxy-read-timeout/proxy-send-timeout under Traefik, this is entrypoint-scoped.
			"ports": pulumi.Map{
				"web": pulumi.Map{
					"transport": pulumi.Map{
						"respondingTimeouts": pulumi.Map{"idleTimeout": pulumi.String("3600s")},
					},
				},
				"websecure": pulumi.Map{
					"transport": pulumi.Map{
						"respondingTimeouts": pulumi.Map{"idleTimeout": pulumi.String("3600s")},
					},
				},
			},
		}
		if ns := utils.LabNodeSelectorFromConfig(ctx, utils.LabTraefikNodeSelector); len(ns) > 0 {
			traefikValues["nodeSelector"] = nodeSelectorMap(ns)
		}

		ingressRelease, err = internalK8s.InitHelm(ctx, k8sProvider, internalK8s.HelmChartInfo{
			Name:        "traefik",
			ChartName:   "traefik",
			Url:         "https://traefik.github.io/charts",
			ReleaseName: "traefik",
			Values:      traefikValues,
		}, ingressNs)
		if err != nil {
			return nil, pulumi.StringOutput{}, fmt.Errorf("failed to install traefik: %w", err)
		}
	}

	// No domain: the ingress controller is all that is needed. Hand back its
	// LoadBalancer IP so the server can route workspaces at "{name}.{ip}.nip.io"
	// over plain HTTP, and skip the ACME ClusterIssuer and DNS records entirely.
	if domain == "" {
		ingressIP, ipErr := GetIngressIP(kubeconfigOut, ingressRelease, ingressNsName, ingressServiceName)
		if ipErr != nil {
			return nil, pulumi.StringOutput{}, fmt.Errorf("failed to get traefik IP: %w", ipErr)
		}
		return ingressRelease, ingressIP, nil
	}

	// ── ClusterIssuer (Let's Encrypt) ────────────────────────────────────────
	var solverSpec map[string]any
	// ingressIP is populated exactly once — either inside the DNS-01 branch (after
	// the webhook Helm install, giving the cloud time to provision the LoadBalancer)
	// or at the end for HTTP-01.  A second GetIngressIP call with the same Pulumi
	// resource name would cause a duplicate-URN error.
	var ingressIP pulumi.StringOutput
	ingressIPResolved := false

	dnsProviderName := utils.DNSConfigOptional(ctx, utils.DNSProviderKey)
	useExternalDNS := utils.DNSConfigOptional(ctx, utils.DNSExternalDNS) == "true"
	// An earlier lab already created the ClusterIssuer, DNS-01 webhook, and DNS
	// credential secret on this same cert-manager: skip recreating them and just
	// reuse them by their well-known names. This lab's own A-records still need
	// creating, since every lab has its own domain and ingress IP.
	//
	// Reusing the issuer means reusing the credentials it was built with, because
	// one ClusterIssuer carries one solver with one secret reference. ownIssuer is
	// the other way to join an occupied cluster, for when those credentials cannot
	// write this lab's zone: this lab builds its own secret and its own issuer
	// under its own names, against the webhook that is already installed. The
	// webhook is cluster-wide and serves any number of issuers, so only its
	// install — not the solver spec, which carries the credentials — is skipped.
	skipClusterIssuer := utils.DNSConfigOptional(ctx, utils.DNSAlreadyConfigured) == "true" && dnsProviderName != ""
	ownIssuer := !skipClusterIssuer && utils.DNSConfigOptional(ctx, utils.DNSOwnIssuer) == "true" && dnsProviderName != ""
	// nsScoped puts this lab's issuer, its DNS credential secret and (for OVH) the
	// webhook's read grant on that secret in the lab's own workspace namespace,
	// as a namespaced Issuer rather than a ClusterIssuer. That is what lets each
	// lab carry its own DNS credentials and zone, and take all of it with it on
	// destroy. The solver webhook itself stays cluster-wide and is installed, or
	// skipped, exactly as above. Only labs created with the scope set take this
	// path: a stack without the key keeps the ClusterIssuer objects it has.
	nsScoped := !skipClusterIssuer && dnsProviderName != "" &&
		utils.DNSConfigOptional(ctx, utils.DNSIssuerScope) == utils.DNSIssuerScopeNamespace
	if nsScoped && workspaceNs == nil {
		return nil, pulumi.StringOutput{}, fmt.Errorf("a namespaced DNS-01 issuer needs the workspace namespace to be managed by this lab")
	}
	// issuerDeps are what the issuer waits on beyond certDeps: the namespaced
	// secret and RBAC it reads, and the namespace they live in.
	var issuerDeps []pulumi.Resource
	// Declared here (rather than inside the DNS-01 block below) so the second
	// dnsProviderName != "" block further down — which wires up ExternalDNS — can
	// also see it.
	var zone string
	certDeps := []pulumi.Resource{}
	if certManagerRelease != nil {
		certDeps = append(certDeps, certManagerRelease)
	}

	if dnsProviderName != "" {
		dnsProvider, lookupErr := dnsregistry.Get(dnsProviderName)
		if lookupErr != nil {
			return nil, pulumi.StringOutput{}, fmt.Errorf("unknown DNS provider %q: %w", dnsProviderName, lookupErr)
		}

		zone = utils.DNSConfigOptional(ctx, utils.DNSZone)

		if !skipClusterIssuer {
			// Store DNS credentials in a Kubernetes Secret for cert-manager webhook
			var credSecret string
			var secretErr error
			if nsScoped {
				credSecret, issuerDeps, secretErr = createWorkspaceDNSCredentials(ctx, k8sProvider, workspaceNs, dnsProviderName, dnsProvider)
			} else {
				credSecret, secretErr = createDNSCredentialSecret(ctx, k8sProvider, certManagerNsName, dnsProviderName, dnsProvider)
			}
			if secretErr != nil {
				return nil, pulumi.StringOutput{}, secretErr
			}

			webhookSolver, webhookRelease, setupErr := dnsProvider.SetupCertManagerDNS01(
				ctx, k8sProvider, zone, credSecret, certManagerNsName, !ownIssuer, certDeps,
			)
			if setupErr != nil {
				return nil, pulumi.StringOutput{}, fmt.Errorf("failed to setup DNS-01 solver: %w", setupErr)
			}
			if webhookRelease != nil {
				certDeps = append(certDeps, webhookRelease)
			}

			solverSpec = map[string]any{"dns01": map[string]any(webhookSolver)}

			// The RBAC grant belongs to the webhook install, not to this lab: it is
			// a single get/list over every secret in the cert-manager namespace, so
			// the grant the installing lab created already covers this lab's own
			// credential secret. Recreating it would conflict on its fixed name.
			if err := grantWebhookSecretAccess(ctx, k8sProvider, certManagerNsName, ownIssuer, &certDeps); err != nil {
				return nil, pulumi.StringOutput{}, err
			}
		}

		// Resolve the LoadBalancer IP here — after the webhook Helm install, which
		// takes several minutes and gives the cloud provider time to assign the IP.
		var ipErr error
		ingressIP, ipErr = GetIngressIP(kubeconfigOut, ingressRelease, ingressNsName, ingressServiceName)
		if ipErr != nil {
			return nil, pulumi.StringOutput{}, ipErr
		}
		ingressIPResolved = true

		// The base record: no workspace ingress advertises it, so ExternalDNS would
		// never create it — it is always ours to make.
		subdomain := subdomainOf(domain, zone)
		if aErr := dnsProvider.CreateARecord(ctx, zone, subdomain, ingressIP, certDeps); aErr != nil {
			return nil, pulumi.StringOutput{}, aErr
		}

		// Workspace hosts are always "{name}.{domain}", so the wildcard record is
		// what makes any of them resolve — it is not optional. The one case that
		// does not need it is ExternalDNS, which creates a record per workspace
		// ingress instead.
		//
		// lab:wildcardDomain used to be the switch that turned this record on,
		// which meant a lab could be deployed with a domain and no way to reach any
		// workspace. It is now an override of the record name for the labs that set
		// it, and the record is created either way.
		if !useExternalDNS {
			wildcardRecord := wildcardOf(subdomain)
			if override := utils.LabConfigOptional(ctx, utils.LabWildcardDomain); override != "" {
				wildcardRecord = subdomainOf(override, zone)
			}
			if aErr := dnsProvider.CreateARecord(ctx, zone, wildcardRecord, ingressIP, certDeps); aErr != nil {
				return nil, pulumi.StringOutput{}, aErr
			}
		}
	} else {
		// HTTP-01 solver: cert-manager handles the challenge via Traefik.
		solverSpec = map[string]any{
			"http01": map[string]any{
				"ingress": map[string]any{"ingressClassName": "traefik"},
			},
		}
	}

	// Skipped when skipClusterIssuer is set: the ClusterIssuer already exists,
	// created by an earlier lab sharing this cert-manager under this same name.
	// createWildcardCertificate and per-workspace ingresses (handler.go) reference
	// it by clusterIssuerName either way, so nothing else needs to change.
	//
	// A namespace-scoped lab gets a namespaced Issuer of the same name instead,
	// under its own resource name so it never matches the ClusterIssuer URN that
	// a destroy on a shared cluster leaves standing.
	var issuer *apiextensions.CustomResource
	issuerKind := clusterIssuerKind
	if nsScoped {
		issuerKind = namespacedIssuerKind
	}
	if !skipClusterIssuer {
		issuerResourceName := "letsencrypt-prod-issuer"
		issuerMeta := &metav1.ObjectMetaArgs{
			Name: pulumi.String(clusterIssuerName),
		}
		deps := certDeps
		if nsScoped {
			issuerResourceName = "workspace-acme-issuer"
			issuerMeta.Namespace = pulumi.String(workspaceNamespace(ctx))
			deps = append(append(make([]pulumi.Resource, 0, len(certDeps)+len(issuerDeps)), certDeps...), issuerDeps...)
		}
		var issuerErr error
		issuer, issuerErr = apiextensions.NewCustomResource(ctx, issuerResourceName, &apiextensions.CustomResourceArgs{
			ApiVersion: pulumi.String("cert-manager.io/v1"),
			Kind:       pulumi.String(issuerKind),
			Metadata:   issuerMeta,
			OtherFields: map[string]any{
				"spec": map[string]any{
					"acme": map[string]any{
						"server": "https://acme-v02.api.letsencrypt.org/directory",
						"email":  acmeEmail,
						"privateKeySecretRef": map[string]any{
							"name": clusterIssuerName,
						},
						"solvers": []any{solverSpec},
					},
				},
			},
		}, pulumi.Provider(k8sProvider), pulumi.DependsOn(deps))
		if issuerErr != nil {
			return nil, pulumi.StringOutput{}, fmt.Errorf("failed to create %s: %w", issuerKind, issuerErr)
		}
	}

	// Per-student workspace ingresses are created at runtime by the server. With a
	// DNS provider they share the wildcard certificate created below; without one
	// each requests its own certificate through the ClusterIssuer above. No shared
	// workspace ingress is created here either way.
	//
	// The wildcard certificate needs a DNS-01 challenge — Let's Encrypt does not
	// issue wildcards over HTTP-01 — so it is only possible with a DNS provider.
	// It is worth the trouble: one certificate covers every workspace, which keeps
	// a workshop clear of Let's Encrypt's limit of 50 certificates per registered
	// domain per week, and workspaces come up already served over TLS instead of
	// waiting on an ACME round trip.
	if dnsProviderName != "" {
		// The certificate is issued by the ClusterIssuer, into the workspace
		// namespace: both have to exist first. With skipClusterIssuer there is no
		// Pulumi-tracked issuer resource to depend on — it already exists.
		wildcardDeps := make([]pulumi.Resource, 0, len(certDeps)+2)
		wildcardDeps = append(wildcardDeps, certDeps...)
		if issuer != nil {
			wildcardDeps = append(wildcardDeps, issuer)
		}
		if workspaceNs != nil {
			wildcardDeps = append(wildcardDeps, workspaceNs)
		}
		if certErr := createWildcardCertificate(ctx, k8sProvider, workspaceNamespace(ctx), domain, clusterIssuerName, issuerKind, wildcardDeps); certErr != nil {
			return nil, pulumi.StringOutput{}, certErr
		}

		if useExternalDNS {
			if edErr := setupExternalDNS(ctx, k8sProvider, dnsProviderName, zone, certDeps); edErr != nil {
				return nil, pulumi.StringOutput{}, edErr
			}
		}
	}

	// For HTTP-01 (no DNS provider), GetIngressIP hasn't been called yet.
	// Resolve it here after all setup is complete, giving the cloud provider
	// time to assign the LoadBalancer IP during the cert-manager/ingress install.
	if !ingressIPResolved {
		var ipErr error
		ingressIP, ipErr = GetIngressIP(kubeconfigOut, ingressRelease, ingressNsName, ingressServiceName)
		if ipErr != nil {
			return nil, pulumi.StringOutput{}, fmt.Errorf("failed to get traefik IP: %w", ipErr)
		}
	}

	return ingressRelease, ingressIP, nil
}

// nodeSelectorMap converts a plain node selector map into the pulumi.StringMap
// form expected by a Helm chart's "nodeSelector" value.
func nodeSelectorMap(selector map[string]string) pulumi.StringMap {
	m := pulumi.StringMap{}
	for k, v := range selector {
		m[k] = pulumi.String(v)
	}
	return m
}

// cert-manager issuer kinds a lab's certificate can be requested from.
const (
	clusterIssuerKind    = "ClusterIssuer"
	namespacedIssuerKind = "Issuer"
)

// WildcardTLSSecretName is the secret the wildcard certificate is written to, in
// the workspace namespace. The server hands the same name to workspace ingresses
// so they are served from it instead of requesting a certificate each.
const WildcardTLSSecretName = "easylab-wildcard-tls"

// subdomainOf reduces an FQDN to the record name relative to its DNS zone:
// ("lab.example.com", "example.com") -> "lab". A domain that is not inside the
// zone, or an empty zone, is returned unchanged — validateDNSConfig rejects that
// combination before a lab is ever deployed.
func subdomainOf(domain, zone string) string {
	if zone == "" || !strings.HasSuffix(domain, "."+zone) {
		return domain
	}
	return strings.TrimSuffix(domain, "."+zone)
}

// wildcardOf returns the wildcard form of a record name, matching every
// single-label host under it: "lab" -> "*.lab".
func wildcardOf(subdomain string) string {
	return "*." + subdomain
}

// workspaceNamespace returns the namespace student workspaces run in. It mirrors
// the default in k8s.InitNamespace, which is what actually creates it.
func workspaceNamespace(ctx *pulumi.Context) string {
	if ns := utils.LabConfigOptional(ctx, utils.LabNamespace); ns != "" {
		return ns
	}
	return "workshops"
}

// createWildcardCertificate requests a single certificate covering the lab domain
// and every host directly under it. It is created in the workspace namespace
// because an ingress may only reference a TLS secret in its own namespace.
func createWildcardCertificate(
	ctx *pulumi.Context,
	k8sProvider *k8s.Provider,
	nsName string,
	domain string,
	clusterIssuerName string,
	issuerKind string,
	deps []pulumi.Resource,
) error {
	_, err := apiextensions.NewCustomResource(ctx, "workspace-wildcard-certificate", &apiextensions.CustomResourceArgs{
		ApiVersion: pulumi.String("cert-manager.io/v1"),
		Kind:       pulumi.String("Certificate"),
		Metadata: &metav1.ObjectMetaArgs{
			Name:      pulumi.String(WildcardTLSSecretName),
			Namespace: pulumi.String(nsName),
		},
		OtherFields: map[string]any{
			"spec": map[string]any{
				"secretName": WildcardTLSSecretName,
				"dnsNames":   []any{domain, wildcardOf(domain)},
				"issuerRef": map[string]any{
					"name":  clusterIssuerName,
					"kind":  issuerKind,
					"group": "cert-manager.io",
				},
			},
		},
	}, pulumi.Provider(k8sProvider), pulumi.DependsOn(deps))
	if err != nil {
		return fmt.Errorf("failed to create wildcard certificate: %w", err)
	}
	return nil
}

// GetIngressIP returns the LoadBalancer IP assigned to the ingress controller service.
// It uses a direct Kubernetes API call instead of GetService to avoid the Pulumi provider's
// pending-initialisation await, which blocks indefinitely on OVHcloud clusters because
// OVHcloud sets ipMode:VIP on LoadBalancer services (not recognised as ready by the provider).
// ingressRelease may be nil when the ingress controller is pre-installed on the cluster.
func GetIngressIP(kubeconfigOut pulumi.StringOutput, ingressRelease *helmv3.Release, namespace, serviceName string) (pulumi.StringOutput, error) {
	var trigger interface{}
	if ingressRelease != nil {
		trigger = ingressRelease.ResourceNames
	} else {
		trigger = pulumi.String("") // no-op: service is already present
	}
	return internalK8s.GetServiceIP(kubeconfigOut, trigger, namespace, serviceName), nil
}

// grantWebhookSecretAccess lets the DNS-01 solver webhook's ServiceAccount read
// secrets in the cert-manager namespace. cert-manager passes
// ResourceNamespace=cert-manager for ClusterIssuer challenges, so credentials
// must live there and the webhook must be able to read them.
//
// The grant covers every secret in the namespace under one fixed name, so it
// belongs to whichever lab installed the webhook: a lab joining the cluster is
// already covered by it and recreating it would conflict. alreadyGranted skips
// it for exactly that case.
func grantWebhookSecretAccess(
	ctx *pulumi.Context,
	k8sProvider *k8s.Provider,
	certManagerNsName string,
	alreadyGranted bool,
	certDeps *[]pulumi.Resource,
) error {
	if alreadyGranted {
		return nil
	}

	webhookRole, err := rbacv1.NewRole(ctx, "cert-manager-webhook-ovh-secret-reader", &rbacv1.RoleArgs{
		Metadata: &metav1.ObjectMetaArgs{
			Name:      pulumi.String("cert-manager-webhook-ovh-secret-reader"),
			Namespace: pulumi.String(certManagerNsName),
		},
		Rules: rbacv1.PolicyRuleArray{
			&rbacv1.PolicyRuleArgs{
				ApiGroups: pulumi.StringArray{pulumi.String("")},
				Resources: pulumi.StringArray{pulumi.String("secrets")},
				Verbs:     pulumi.StringArray{pulumi.String("get"), pulumi.String("list")},
			},
		},
	}, pulumi.Provider(k8sProvider), pulumi.DependsOn(*certDeps))
	if err != nil {
		return fmt.Errorf("failed to create webhook RBAC role: %w", err)
	}

	_, err = rbacv1.NewRoleBinding(ctx, "cert-manager-webhook-ovh-secret-reader", &rbacv1.RoleBindingArgs{
		Metadata: &metav1.ObjectMetaArgs{
			Name:      pulumi.String("cert-manager-webhook-ovh-secret-reader"),
			Namespace: pulumi.String(certManagerNsName),
		},
		RoleRef: &rbacv1.RoleRefArgs{
			ApiGroup: pulumi.String("rbac.authorization.k8s.io"),
			Kind:     pulumi.String("Role"),
			Name:     pulumi.String("cert-manager-webhook-ovh-secret-reader"),
		},
		Subjects: rbacv1.SubjectArray{
			&rbacv1.SubjectArgs{
				Kind:      pulumi.String("ServiceAccount"),
				Name:      pulumi.String("cert-manager-webhook-ovh"),
				Namespace: pulumi.String("cert-manager-webhook-ovh"),
			},
		},
	}, pulumi.Provider(k8sProvider), pulumi.DependsOn([]pulumi.Resource{webhookRole}))
	if err != nil {
		return fmt.Errorf("failed to create webhook RBAC role binding: %w", err)
	}

	*certDeps = append(*certDeps, webhookRole)
	return nil
}

// createDNSCredentialSecret stores DNS provider API credentials in a Kubernetes Secret
// in the cert-manager namespace so cert-manager webhooks can access them.
//
// The name comes from DNSCredentialSecretName when a lab has one, which is how
// two labs whose zones need different credentials coexist on one cluster. Empty
// means the shared, provider-wide name every lab used before per-lab issuers
// existed — so a lab deployed earlier keeps exactly the object it has.
func createDNSCredentialSecret(
	ctx *pulumi.Context,
	k8sProvider *k8s.Provider,
	nsName string,
	providerName string,
	dnsProvider dnsregistry.Provider,
) (string, error) {
	secretName := dnsCredentialSecretName(utils.DNSConfigOptional(ctx, utils.DNSCredentialSecretName), providerName)
	secretData := dnsCredentialSecretData(ctx, providerName, dnsProvider)

	_, err := k8score.NewSecret(ctx, "dns-credentials-secret", &k8score.SecretArgs{
		Metadata: &metav1.ObjectMetaArgs{
			Name:      pulumi.String(secretName),
			Namespace: pulumi.String(nsName),
		},
		StringData: secretData,
	}, pulumi.Provider(k8sProvider))
	if err != nil {
		return "", fmt.Errorf("failed to create DNS credential secret: %w", err)
	}

	return secretName, nil
}

// dnsCredentialSecretName is the name of a lab's DNS credential Secret: the
// configured override when there is one, otherwise the provider-wide default.
func dnsCredentialSecretName(configured, providerName string) string {
	if configured != "" {
		return configured
	}
	return "dns-credentials-" + providerName
}

// dnsCredentialSecretData builds the contents of a DNS credential Secret: every
// credential field of the provider, plus the keys its cert-manager solver
// expects them under.
func dnsCredentialSecretData(ctx *pulumi.Context, providerName string, dnsProvider dnsregistry.Provider) pulumi.StringMap {
	secretData := pulumi.StringMap{}

	for _, f := range dnsProvider.GetCredentialFields() {
		val := utils.DNSConfigOptional(ctx, f.Name)
		secretData[f.Name] = pulumi.String(val)
	}

	// Map well-known OVH fields to the keys expected by cert-manager-webhook-ovh
	if providerName == "ovh" {
		if appKey := utils.DNSConfigOptional(ctx, utils.DNSOvhAppKey); appKey != "" {
			secretData["applicationKey"] = pulumi.String(appKey)
		}
		if appSecret := utils.DNSConfigOptional(ctx, utils.DNSOvhAppSecret); appSecret != "" {
			secretData["applicationSecret"] = pulumi.String(appSecret)
		}
		if consumerKey := utils.DNSConfigOptional(ctx, utils.DNSOvhConsumerKey); consumerKey != "" {
			secretData["consumerKey"] = pulumi.String(consumerKey)
		}
	}

	// Map Azure client secret to the key expected by cert-manager native Azure DNS solver
	if providerName == "azure" {
		if clientSecret := utils.DNSConfigOptional(ctx, utils.DNSAzureClientSecret); clientSecret != "" {
			secretData["client-secret"] = pulumi.String(clientSecret)
		}
	}

	return secretData
}

// ovhWebhookServiceAccount and ovhWebhookNamespace identify the
// cert-manager-webhook-ovh ServiceAccount, which reads the DNS credentials when
// it answers a challenge.
const (
	ovhWebhookServiceAccount = "cert-manager-webhook-ovh"
	ovhWebhookNamespace      = "cert-manager-webhook-ovh"
)

// createWorkspaceDNSCredentials creates a namespace-scoped lab's DNS credential
// Secret in its workspace namespace and, for OVH, the Role and RoleBinding that
// let the solver webhook read that one secret. For a namespaced Issuer,
// cert-manager hands the webhook the Issuer's own namespace to read credentials
// from, so the grant has to live there; cert-manager's native Azure solver reads
// it with cert-manager's own permissions and needs none.
//
// Every resource here has its own resource name, distinct from the cert-manager
// namespace ones, so none of them is ever excluded from a destroy: they all go
// with the lab. It returns the secret name and the resources the Issuer must
// wait on.
func createWorkspaceDNSCredentials(
	ctx *pulumi.Context,
	k8sProvider *k8s.Provider,
	workspaceNs *k8score.Namespace,
	providerName string,
	dnsProvider dnsregistry.Provider,
) (string, []pulumi.Resource, error) {
	nsName := workspaceNamespace(ctx)
	secretName := dnsCredentialSecretName(utils.DNSConfigOptional(ctx, utils.DNSCredentialSecretName), providerName)
	nsDeps := []pulumi.Resource{workspaceNs}

	secret, err := k8score.NewSecret(ctx, "workspace-dns-credentials-secret", &k8score.SecretArgs{
		Metadata: &metav1.ObjectMetaArgs{
			Name:      pulumi.String(secretName),
			Namespace: pulumi.String(nsName),
		},
		StringData: dnsCredentialSecretData(ctx, providerName, dnsProvider),
	}, pulumi.Provider(k8sProvider), pulumi.DependsOn(nsDeps))
	if err != nil {
		return "", nil, fmt.Errorf("failed to create workspace DNS credential secret: %w", err)
	}
	deps := []pulumi.Resource{workspaceNs, secret}

	if providerName != "ovh" {
		return secretName, deps, nil
	}

	const grantName = "easylab-dns-webhook-secret-reader"
	role, err := rbacv1.NewRole(ctx, "workspace-dns-webhook-secret-reader", &rbacv1.RoleArgs{
		Metadata: &metav1.ObjectMetaArgs{
			Name:      pulumi.String(grantName),
			Namespace: pulumi.String(nsName),
		},
		Rules: rbacv1.PolicyRuleArray{
			&rbacv1.PolicyRuleArgs{
				ApiGroups:     pulumi.StringArray{pulumi.String("")},
				Resources:     pulumi.StringArray{pulumi.String("secrets")},
				ResourceNames: pulumi.StringArray{pulumi.String(secretName)},
				Verbs:         pulumi.StringArray{pulumi.String("get")},
			},
		},
	}, pulumi.Provider(k8sProvider), pulumi.DependsOn(nsDeps))
	if err != nil {
		return "", nil, fmt.Errorf("failed to create workspace webhook RBAC role: %w", err)
	}

	binding, err := rbacv1.NewRoleBinding(ctx, "workspace-dns-webhook-secret-reader", &rbacv1.RoleBindingArgs{
		Metadata: &metav1.ObjectMetaArgs{
			Name:      pulumi.String(grantName),
			Namespace: pulumi.String(nsName),
		},
		RoleRef: &rbacv1.RoleRefArgs{
			ApiGroup: pulumi.String("rbac.authorization.k8s.io"),
			Kind:     pulumi.String("Role"),
			Name:     pulumi.String(grantName),
		},
		Subjects: rbacv1.SubjectArray{
			&rbacv1.SubjectArgs{
				Kind:      pulumi.String("ServiceAccount"),
				Name:      pulumi.String(ovhWebhookServiceAccount),
				Namespace: pulumi.String(ovhWebhookNamespace),
			},
		},
	}, pulumi.Provider(k8sProvider), pulumi.DependsOn([]pulumi.Resource{workspaceNs, role}))
	if err != nil {
		return "", nil, fmt.Errorf("failed to create workspace webhook RBAC role binding: %w", err)
	}

	return secretName, append(deps, role, binding), nil
}
