package utils

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

// GetEnvOrDefault returns the environment variable value or a default if not set
func GetEnvOrDefault(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func getConfig(ctx *pulumi.Context, group string, key string) string {
	return config.Require(ctx, fmt.Sprintf("%s:%s", group, key))
}

// Internal config group
const DEFAULT_WORK_DIR = "/tmp/easylab-jobs"
const DEFAULT_DATA_DIR = "/tmp/easylab-data"

// OVH config keys from environment variables
const OvhApplicationKey = "OVH_APPLICATION_KEY"
const OvhApplicationSecret = "OVH_APPLICATION_SECRET"
const OvhConsumerKey = "OVH_CONSUMER_KEY"
const OvhServiceName = "OVH_SERVICE_NAME"

// Azure config keys from environment variables
const AzureClientID = "AZURE_CLIENT_ID"
const AzureClientSecret = "AZURE_CLIENT_SECRET"
const AzureTenantID = "AZURE_TENANT_ID"
const AzureSubscriptionID = "AZURE_SUBSCRIPTION_ID"

// Azure Pulumi config group and keys
const AzureGroup = "azure"
const AzureLocation = "location"

func AzureConfigOptional(ctx *pulumi.Context, key string) string {
	return config.New(ctx, AzureGroup).Get(key)
}

// OVH cloud project config group (for inline Pulumi programs where env vars
// are set on the workspace, not on the process)
const OvhCloudGroup = "ovhcloud"
const OvhCloudServiceName = "serviceName"

func OvhCloudConfigOptional(ctx *pulumi.Context, key string) string {
	return config.New(ctx, OvhCloudGroup).Get(key)
}

// OVH config group
const OvhGroup = "network"
const OvhRegion = "region"
const OvhGatewayName = "gatewayName"
const OvhGatewayModel = "gatewayModel"
const OvhPrivateNetworkName = "privateNetworkName"
const OvhNetworkId = "networkId"
const OvhNetworkMask = "networkMask"
const OvhNetworkStartIP = "networkStartIp"
const OvhNetworkEndIP = "networkEndIp"

func OvhConfig(ctx *pulumi.Context, key string) string {
	return getConfig(ctx, OvhGroup, key)
}

// OvhConfigOptional returns an optional config value (empty string if not set)
func OvhConfigOptional(ctx *pulumi.Context, key string) string {
	return config.New(ctx, OvhGroup).Get(key)
}

// Node pool config group
const NodePoolGroup = "nodepool"
const NodePoolName = "name"
const NodePoolFlavor = "flavor"
const NodePoolDesiredNodeCount = "desiredNodeCount"
const NodePoolMinNodeCount = "minNodeCount"
const NodePoolMaxNodeCount = "maxNodeCount"

func NodePoolConfig(ctx *pulumi.Context, key string) string {
	return getConfig(ctx, NodePoolGroup, key)
}

func NodePoolConfigInt(ctx *pulumi.Context, key string) int {
	return config.RequireInt(ctx, fmt.Sprintf("%s:%s", NodePoolGroup, key))
}

// K8s config group
const K8sGroup = "k8s"
const K8sClusterName = "clusterName"
const K8sUseExistingCluster = "useExistingCluster"
const K8sExternalKubeconfigPath = "externalKubeconfigPath"

func K8sConfig(ctx *pulumi.Context, key string) string {
	return getConfig(ctx, K8sGroup, key)
}

func K8sConfigOptional(ctx *pulumi.Context, key string) string {
	return config.New(ctx, K8sGroup).Get(key)
}

// Lab config group: the workspace namespace plus the ingress/TLS settings that
// ingress.SetupHTTPS reads.
const LabGroup = "lab"
const LabNamespace = "namespace"
const LabDomain = "domain"
const LabAcmeEmail = "acmeEmail"
const LabWildcardDomain = "wildcardDomain"
const LabInstallNginxIngress = "installNginxIngress"
const LabInstallCertManager = "installCertManager"
const LabNginxIngressNamespace = "nginxIngressNamespace"
const LabNginxIngressServiceName = "nginxIngressServiceName"
const LabCertManagerNamespace = "certManagerNamespace"
const LabTraefikNodeSelector = "traefikNodeSelector"
const LabCertManagerNodeSelector = "certManagerNodeSelector"
const LabClusterIssuerName = "clusterIssuerName"

// DefaultClusterIssuerName is the ClusterIssuer name EasyLab creates and
// requests certificates from when LabClusterIssuerName is not set. Override
// it with LabClusterIssuerName when reusing an existing cert-manager (see
// DNSAlreadyConfigured) whose ClusterIssuer was created under a different name.
const DefaultClusterIssuerName = "letsencrypt-prod"

// DNS provider config group
const DNSGroup = "dns"
const DNSProviderKey = "provider"
const DNSZone = "zone"

// DNSExternalDNS opts a lab into ExternalDNS: instead of one wildcard A record
// covering every workspace subdomain, ExternalDNS watches the workspace ingresses
// and creates/deletes a record per workspace. Set to "true" to enable.
const DNSExternalDNS = "externalDns"

// DNSAlreadyConfigured skips creating the ClusterIssuer, DNS-01 webhook, and DNS
// credential secret, reusing the ones an earlier lab already created on this same
// cert-manager. Set to "true" to enable; only meaningful with DNSProviderKey set.
//
// It reuses the earlier lab's *credentials* along with its ClusterIssuer, since
// one ClusterIssuer carries one solver with one secret reference. That is only
// correct when the same credentials can write this lab's zone too. When they
// cannot, use DNSOwnIssuer instead.
const DNSAlreadyConfigured = "alreadyConfigured"

// DNSOwnIssuer gives a lab its own DNS credential secret and its own
// ClusterIssuer while reusing the DNS-01 solver webhook already installed on the
// cluster. It is what lets two labs whose zones need different provider
// credentials share one cluster: the webhook is cluster-wide infrastructure and
// serves any number of issuers, but each issuer carries its own credentials.
//
// Set to "true" to enable; only meaningful with DNSProviderKey set, and mutually
// exclusive with DNSAlreadyConfigured, which reuses the existing issuer wholesale.
// The names of the per-lab objects come from DNSCredentialSecretName and
// LabClusterIssuerName.
const DNSOwnIssuer = "ownIssuer"

// DNSCredentialSecretName overrides the name of the Kubernetes Secret holding
// this lab's DNS provider credentials. Empty means the shared, provider-wide
// default ("dns-credentials-<provider>"), which is what every lab created before
// DNSOwnIssuer existed uses — so leaving it unset keeps those labs byte-identical.
const DNSCredentialSecretName = "credentialSecretName"

// DNSIssuerScope set to "namespace" makes the lab's DNS-01 issuer a namespaced
// cert-manager Issuer living in the lab's own workspace namespace, alongside its
// DNS credential Secret (and, for OVH, the Role letting the solver webhook read
// it), instead of a ClusterIssuer and a Secret in the cert-manager namespace.
// Each lab then owns its DNS-01 setup outright: its own credentials and zone,
// removed with the lab on destroy.
//
// Set only for labs created with "Set it up for me" once this existed. Absent
// means the ClusterIssuer behaviour every earlier lab was deployed with, so
// leaving it unset keeps those stacks byte-identical.
const DNSIssuerScope = "issuerScope"

// DNSIssuerScopeNamespace is the DNSIssuerScope value selecting a namespaced Issuer.
const DNSIssuerScopeNamespace = "namespace"
const DNSOvhAppKey = "ovhAppKey"
const DNSOvhAppSecret = "ovhAppSecret"
const DNSOvhConsumerKey = "ovhConsumerKey"
const DNSOvhEndpoint = "ovhEndpoint"

const DNSAzureTenantId = "azureTenantId"
const DNSAzureSubscriptionId = "azureSubscriptionId"
const DNSAzureResourceGroup = "azureResourceGroup"
const DNSAzureClientId = "azureClientId"
const DNSAzureClientSecret = "azureClientSecret"

// LabConfigOptional returns an optional lab: config value (empty string if not set)
func LabConfigOptional(ctx *pulumi.Context, key string) string {
	return config.New(ctx, LabGroup).Get(key)
}

// DNSConfigOptional returns an optional dns: config value (empty string if not set)
func DNSConfigOptional(ctx *pulumi.Context, key string) string {
	return config.New(ctx, DNSGroup).Get(key)
}

// LabNodeSelectorFromConfig reads a JSON-encoded map[string]string node
// selector from the given lab: config key (e.g. LabTraefikNodeSelector or
// LabCertManagerNodeSelector). Returns nil if not set or invalid.
func LabNodeSelectorFromConfig(ctx *pulumi.Context, key string) map[string]string {
	val := LabConfigOptional(ctx, key)
	if val == "" {
		return nil
	}
	var selector map[string]string
	if err := json.Unmarshal([]byte(val), &selector); err != nil {
		return nil
	}
	return selector
}
