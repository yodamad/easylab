package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPulumiExecutor_outputValueToString(t *testing.T) {
	pe := &PulumiExecutor{}

	tests := []struct {
		name     string
		input    interface{}
		expected string
	}{
		{
			name:     "plain string",
			input:    "http://example.com",
			expected: "http://example.com",
		},
		{
			name:     "nil value",
			input:    nil,
			expected: "",
		},
		{
			name: "ConfigValue map format",
			input: map[string]interface{}{
				"Value":  "http://example.com",
				"Secret": false,
			},
			expected: "http://example.com",
		},
		{
			name: "ConfigValue map with secret true",
			input: map[string]interface{}{
				"Value":  "secret-token",
				"Secret": true,
			},
			expected: "secret-token",
		},
		{
			name:     "JSON-encoded string",
			input:    json.RawMessage(`"http://example.com"`),
			expected: "http://example.com",
		},
		{
			name:     "number",
			input:    123,
			expected: "123",
		},
		{
			name: "map without Value key",
			input: map[string]interface{}{
				"other": "value",
			},
			expected: `{"other":"value"}`,
		},
		{
			name:     "pulumi.StringOutput (should return empty)",
			input:    pulumi.String("test").ToStringOutput(),
			expected: "",
		},
		{
			name: "ConfigValue JSON marshaled",
			input: func() interface{} {
				jsonStr := `{"Value":"http://example.com","Secret":false}`
				var result interface{}
				json.Unmarshal([]byte(jsonStr), &result)
				return result
			}(),
			expected: "http://example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := pe.outputValueToString(tt.input)
			if result != tt.expected {
				t.Errorf("outputValueToString() = %q, want %q", result, tt.expected)
			}
		})
	}
}

func Test_extractStringFromConfigValue(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "plain string",
			input:    "http://example.com",
			expected: "http://example.com",
		},
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
		{
			name:     "ConfigValue JSON string",
			input:    `{"Value":"http://example.com","Secret":false}`,
			expected: "http://example.com",
		},
		{
			name:     "ConfigValue JSON with secret true",
			input:    `{"Value":"secret-token","Secret":true}`,
			expected: "secret-token",
		},
		{
			name:     "invalid JSON (not ConfigValue)",
			input:    `{"other":"value"}`,
			expected: `{"other":"value"}`,
		},
		{
			name:     "not JSON at all",
			input:    "just a regular string",
			expected: "just a regular string",
		},
		{
			name:     "malformed JSON",
			input:    `{"Value":"test"`,
			expected: `{"Value":"test"`,
		},
		{
			name:     "ConfigValue with non-string Value",
			input:    `{"Value":123,"Secret":false}`,
			expected: `{"Value":123,"Secret":false}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := extractStringFromConfigValue(tt.input)
			if result != tt.expected {
				t.Errorf("extractStringFromConfigValue() = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestGetEnvOrDefault_Server(t *testing.T) {
	tests := []struct {
		name         string
		key          string
		envValue     string
		defaultValue string
		want         string
	}{
		{"env set", "TEST_SERVER_PRESENT", "set-value", "default", "set-value"},
		{"env not set", "TEST_SERVER_ABSENT", "", "fallback", "fallback"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(tt.key, tt.envValue)
			got := getEnvOrDefault(tt.key, tt.defaultValue)
			if got != tt.want {
				t.Errorf("getEnvOrDefault(%q, %q) = %q, want %q", tt.key, tt.defaultValue, got, tt.want)
			}
		})
	}
}

func TestGetAppBaseDir_WorkDir(t *testing.T) {
	t.Setenv("WORK_DIR", "/app/jobs")
	t.Setenv("PULUMI_HOME", "")
	t.Setenv("GOMODCACHE", "")
	t.Setenv("GOPATH", "")
	t.Setenv("DATA_DIR", "")
	got := getAppBaseDir()
	if got != "/app" {
		t.Errorf("getAppBaseDir() = %q, want /app", got)
	}
}

func TestGetAppBaseDir_Fallback(t *testing.T) {
	t.Setenv("WORK_DIR", "")
	t.Setenv("PULUMI_HOME", "")
	t.Setenv("GOMODCACHE", "")
	t.Setenv("GOPATH", "")
	t.Setenv("DATA_DIR", "")
	got := getAppBaseDir()
	if got != "/app" {
		t.Errorf("getAppBaseDir() fallback = %q, want /app", got)
	}
}

func TestGetAppBaseDir_PulumiHome(t *testing.T) {
	t.Setenv("WORK_DIR", "")
	t.Setenv("PULUMI_HOME", "/app/.pulumi")
	t.Setenv("GOMODCACHE", "")
	t.Setenv("GOPATH", "")
	t.Setenv("DATA_DIR", "")
	got := getAppBaseDir()
	if got != "/app" {
		t.Errorf("getAppBaseDir() PULUMI_HOME = %q, want /app", got)
	}
}

func TestGetAppBaseDir_GOMODCACHE(t *testing.T) {
	t.Setenv("WORK_DIR", "")
	t.Setenv("PULUMI_HOME", "")
	t.Setenv("GOMODCACHE", "/app/.go/pkg/mod")
	t.Setenv("GOPATH", "")
	t.Setenv("DATA_DIR", "")
	got := getAppBaseDir()
	if got != "/app" {
		t.Errorf("getAppBaseDir() GOMODCACHE = %q, want /app", got)
	}
}

func TestGetAppBaseDir_GOPATH(t *testing.T) {
	t.Setenv("WORK_DIR", "")
	t.Setenv("PULUMI_HOME", "")
	t.Setenv("GOMODCACHE", "")
	t.Setenv("GOPATH", "/app/.go")
	t.Setenv("DATA_DIR", "")
	got := getAppBaseDir()
	if got != "/app" {
		t.Errorf("getAppBaseDir() GOPATH = %q, want /app", got)
	}
}

func TestGetAppBaseDir_DataDir(t *testing.T) {
	t.Setenv("WORK_DIR", "")
	t.Setenv("PULUMI_HOME", "")
	t.Setenv("GOMODCACHE", "")
	t.Setenv("GOPATH", "")
	t.Setenv("DATA_DIR", "/app/data")
	got := getAppBaseDir()
	if got != "/app" {
		t.Errorf("getAppBaseDir() DATA_DIR = %q, want /app", got)
	}
}

func TestGetAppBaseDir_RootWorkDir_Fallthrough(t *testing.T) {
	// WORK_DIR at root level should fall through to PULUMI_HOME
	t.Setenv("WORK_DIR", "/jobs") // filepath.Dir("/jobs") = "/"
	t.Setenv("PULUMI_HOME", "/app/.pulumi")
	t.Setenv("GOMODCACHE", "")
	t.Setenv("GOPATH", "")
	t.Setenv("DATA_DIR", "")
	got := getAppBaseDir()
	if got != "/app" {
		t.Errorf("getAppBaseDir() root WORK_DIR = %q, want /app", got)
	}
}

func TestNewPulumiExecutor_And_GetWorkDir(t *testing.T) {
	jm := NewJobManager("")
	pe := NewPulumiExecutor(jm, "/tmp/test-workdir")
	if pe == nil {
		t.Fatal("NewPulumiExecutor() returned nil")
	}
	if pe.GetWorkDir() != "/tmp/test-workdir" {
		t.Errorf("GetWorkDir() = %q, want /tmp/test-workdir", pe.GetWorkDir())
	}
}

func TestJobOutputWriter_Write_And_Flush(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test"})
	w := &jobOutputWriter{jobID: id, jobManager: jm}

	n, err := w.Write([]byte("line one\nline two\n"))
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if n != 18 {
		t.Errorf("Write() n = %d, want 18", n)
	}

	// Flush remaining buffer (returns void)
	w.Flush()
}

func TestJobOutputWriter_Write_NoNewline(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test"})
	w := &jobOutputWriter{jobID: id, jobManager: jm}

	// Write without newline - buffered until Flush
	_, err := w.Write([]byte("partial line"))
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	w.Flush()
}

func TestIsJobDirectoryReady_MissingDir(t *testing.T) {
	pe := &PulumiExecutor{workDir: t.TempDir()}
	if pe.isJobDirectoryReady("nonexistent-job") {
		t.Error("isJobDirectoryReady() should return false for missing dir")
	}
}

func TestIsJobDirectoryReady_MissingFiles(t *testing.T) {
	dir := t.TempDir()
	pe := &PulumiExecutor{workDir: dir}

	jobID := "test-job"
	jobDir := filepath.Join(dir, jobID)
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}

	if pe.isJobDirectoryReady(jobID) {
		t.Error("isJobDirectoryReady() should return false when required files are missing")
	}
}

func TestGetLocalBackendEnvVars_NoWorkDir(t *testing.T) {
	vars := getLocalBackendEnvVars()
	if vars["PULUMI_BACKEND_URL"] != "file://" {
		t.Errorf("PULUMI_BACKEND_URL = %q, want file://", vars["PULUMI_BACKEND_URL"])
	}
	if vars["PULUMI_CONFIG_PASSPHRASE"] == "" {
		t.Error("PULUMI_CONFIG_PASSPHRASE should not be empty")
	}
	if vars["GOWORK"] != "off" {
		t.Errorf("GOWORK = %q, want off", vars["GOWORK"])
	}
}

func TestGetLocalBackendEnvVars_WithWorkDir(t *testing.T) {
	dir := t.TempDir()
	vars := getLocalBackendEnvVars(dir)
	if vars["GOMODCACHE"] != dir+"/.gomodcache" {
		t.Errorf("GOMODCACHE = %q, want %s/.gomodcache", vars["GOMODCACHE"], dir)
	}
}

func TestGetPulumiEnvVars_OVHProvider(t *testing.T) {
	cfg := &LabConfig{
		Provider:             "ovh",
		OvhApplicationKey:    "app-key",
		OvhApplicationSecret: "app-secret",
		OvhConsumerKey:       "consumer-key",
		OvhServiceName:       "service",
	}
	vars := getPulumiEnvVars(cfg)
	if vars["OVH_APPLICATION_KEY"] != "app-key" {
		t.Errorf("OVH_APPLICATION_KEY = %q, want app-key", vars["OVH_APPLICATION_KEY"])
	}
}

func TestGetPulumiEnvVars_AzureProvider(t *testing.T) {
	cfg := &LabConfig{
		Provider:            "azure",
		AzureClientID:       "client-id",
		AzureClientSecret:   "secret",
		AzureTenantID:       "tenant",
		AzureSubscriptionID: "sub-id",
	}
	vars := getPulumiEnvVars(cfg)
	if vars["AZURE_CLIENT_ID"] != "client-id" {
		t.Errorf("AZURE_CLIENT_ID = %q, want client-id", vars["AZURE_CLIENT_ID"])
	}
}

func TestGetPulumiEnvVars_NilConfig(t *testing.T) {
	// Should not panic with nil config
	vars := getPulumiEnvVars(nil)
	if vars["PULUMI_BACKEND_URL"] != "file://" {
		t.Errorf("PULUMI_BACKEND_URL = %q, want file://", vars["PULUMI_BACKEND_URL"])
	}
}

func TestGetPulumiEnvVars_DefaultOVH(t *testing.T) {
	// Empty provider defaults to OVH
	cfg := &LabConfig{OvhApplicationKey: "key"}
	vars := getPulumiEnvVars(cfg)
	if vars["OVH_APPLICATION_KEY"] != "key" {
		t.Errorf("OVH_APPLICATION_KEY = %q, want key", vars["OVH_APPLICATION_KEY"])
	}
}

func TestGetConfigCommands_BYOK(t *testing.T) {
	pe := &PulumiExecutor{}
	cfg := &LabConfig{
		UseExistingCluster: true,
		WorkspaceNamespace: "workshops",
	}
	cmds := pe.getConfigCommands(cfg)
	if len(cmds) == 0 {
		t.Error("getConfigCommands() returned empty for BYOK mode")
	}
	// Find k8s:useExistingCluster
	found := false
	for _, c := range cmds {
		if c.key == "k8s:useExistingCluster" && c.value == "true" {
			found = true
		}
	}
	if !found {
		t.Error("getConfigCommands() BYOK should contain k8s:useExistingCluster=true")
	}
}

func TestGetConfigCommands_OVH(t *testing.T) {
	pe := &PulumiExecutor{}
	cfg := &LabConfig{
		Provider:           "ovh",
		StackName:          "my-stack",
		NetworkGatewayName: "gw",
	}
	cmds := pe.getConfigCommands(cfg)
	if len(cmds) == 0 {
		t.Error("getConfigCommands() returned empty for OVH mode")
	}
}

func TestGetConfigCommands_Azure(t *testing.T) {
	pe := &PulumiExecutor{}
	cfg := &LabConfig{
		Provider:       "azure",
		StackName:      "my-stack",
		AzureLocation:  "eastus",
		K8sClusterName: "aks",
		NodePoolName:   "pool",
	}
	cmds := pe.getConfigCommands(cfg)
	if len(cmds) == 0 {
		t.Error("getConfigCommands() returned empty for Azure mode")
	}
}

func TestGetConfigCommands_WithDomain(t *testing.T) {
	pe := &PulumiExecutor{}
	cfg := &LabConfig{
		Domain:    "lab.example.com",
		AcmeEmail: "acme@example.com",
	}
	cmds := pe.getConfigCommands(cfg)
	found := false
	for _, c := range cmds {
		if c.key == "lab:domain" {
			found = true
		}
	}
	if !found {
		t.Error("getConfigCommands() with domain should contain lab:domain")
	}
}

func TestGetConfigCommands_DNSAlreadyConfigured(t *testing.T) {
	tests := []struct {
		name                  string
		cfg                   *LabConfig
		wantAlreadyConfigured bool
	}{
		{
			name: "flag set with a DNS provider emits dns:alreadyConfigured",
			cfg: &LabConfig{
				Domain:               "lab.example.com",
				DNSProvider:          "ovh",
				DNSZone:              "example.com",
				DNSAlreadyConfigured: true,
			},
			wantAlreadyConfigured: true,
		},
		{
			name: "unset by default",
			cfg: &LabConfig{
				Domain:      "lab.example.com",
				DNSProvider: "ovh",
				DNSZone:     "example.com",
			},
			wantAlreadyConfigured: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pe := &PulumiExecutor{}
			cmds := pe.getConfigCommands(tt.cfg)

			found := false
			for _, c := range cmds {
				if c.key == "dns:alreadyConfigured" && c.value == "true" {
					found = true
				}
			}
			if found != tt.wantAlreadyConfigured {
				t.Errorf("dns:alreadyConfigured present = %v, want %v", found, tt.wantAlreadyConfigured)
			}
		})
	}
}

// A lab deployed before per-lab issuers existed carries neither new field, and
// must emit neither new config key: the Pulumi program then falls back to the
// cluster-wide names and the stack sees the objects it already has. This is the
// unit-testable half of the "no existing stack churns" guarantee; the other half
// is a zero-change `pulumi preview` on a deployed lab.
func TestGetConfigCommands_PerLabIssuerKeysAreOptIn(t *testing.T) {
	legacy := &LabConfig{
		Domain:      "lab.example.com",
		DNSProvider: "ovh",
		DNSZone:     "example.com",
	}
	perLab := &LabConfig{
		Domain:                  "two.example.com",
		DNSProvider:             "ovh",
		DNSZone:                 "two.example",
		DNSOwnIssuer:            true,
		DNSCredentialSecretName: "dns-credentials-ovh-two",
		ClusterIssuerName:       "easylab-two",
	}

	keys := func(cfg *LabConfig) map[string]string {
		pe := &PulumiExecutor{}
		out := map[string]string{}
		for _, c := range pe.getConfigCommands(cfg) {
			out[c.key] = c.value
		}
		return out
	}

	legacyKeys := keys(legacy)
	assert.NotContains(t, legacyKeys, "dns:ownIssuer")
	assert.NotContains(t, legacyKeys, "dns:credentialSecretName")
	assert.NotContains(t, legacyKeys, "lab:clusterIssuerName")

	perLabKeys := keys(perLab)
	assert.Equal(t, "true", perLabKeys["dns:ownIssuer"])
	assert.Equal(t, "dns-credentials-ovh-two", perLabKeys["dns:credentialSecretName"])
	assert.Equal(t, "easylab-two", perLabKeys["lab:clusterIssuerName"])
}

func TestGetConfigCommands_ClusterIssuerName(t *testing.T) {
	installCertM := false

	tests := []struct {
		name     string
		cfg      *LabConfig
		wantVal  string
		wantSeen bool
	}{
		{
			name: "override emits lab:clusterIssuerName",
			cfg: &LabConfig{
				Domain:             "lab.example.com",
				AcmeEmail:          "acme@example.com",
				InstallCertManager: &installCertM,
				ClusterIssuerName:  "letsencrypt-ovh",
			},
			wantVal:  "letsencrypt-ovh",
			wantSeen: true,
		},
		{
			name: "unset by default (ingress/https.go falls back to letsencrypt-prod)",
			cfg: &LabConfig{
				Domain:    "lab.example.com",
				AcmeEmail: "acme@example.com",
			},
			wantSeen: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pe := &PulumiExecutor{}
			cmds := pe.getConfigCommands(tt.cfg)

			var gotVal string
			seen := false
			for _, c := range cmds {
				if c.key == "lab:clusterIssuerName" {
					seen = true
					gotVal = c.value
				}
			}
			if seen != tt.wantSeen {
				t.Errorf("lab:clusterIssuerName present = %v, want %v", seen, tt.wantSeen)
			}
			if seen && gotVal != tt.wantVal {
				t.Errorf("lab:clusterIssuerName = %q, want %q", gotVal, tt.wantVal)
			}
		})
	}
}

func TestGetConfigCommands_NodeSelectors(t *testing.T) {
	installTrue := true
	installFalse := false

	tests := []struct {
		name               string
		cfg                *LabConfig
		wantTraefikKey     string
		wantCertManagerKey string
	}{
		{
			name: "installing traefik and cert-manager emits node selectors",
			cfg: &LabConfig{
				Domain:                  "lab.example.com",
				AcmeEmail:               "acme@example.com",
				InstallNginxIngress:     &installTrue,
				InstallCertManager:      &installTrue,
				TraefikNodeSelector:     map[string]string{"pool": "infra"},
				CertManagerNodeSelector: map[string]string{"pool": "infra"},
			},
			wantTraefikKey:     `{"pool":"infra"}`,
			wantCertManagerKey: `{"pool":"infra"}`,
		},
		{
			name: "nil install pointer (backward-compat default) still emits node selectors",
			cfg: &LabConfig{
				Domain:                  "lab.example.com",
				AcmeEmail:               "acme@example.com",
				TraefikNodeSelector:     map[string]string{"pool": "infra"},
				CertManagerNodeSelector: map[string]string{"pool": "infra"},
			},
			wantTraefikKey:     `{"pool":"infra"}`,
			wantCertManagerKey: `{"pool":"infra"}`,
		},
		{
			name: "reusing existing controllers suppresses node selectors",
			cfg: &LabConfig{
				Domain:                  "lab.example.com",
				AcmeEmail:               "acme@example.com",
				InstallNginxIngress:     &installFalse,
				InstallCertManager:      &installFalse,
				TraefikNodeSelector:     map[string]string{"pool": "infra"},
				CertManagerNodeSelector: map[string]string{"pool": "infra"},
			},
			wantTraefikKey:     "",
			wantCertManagerKey: "",
		},
		{
			name: "no node selectors configured emits nothing",
			cfg: &LabConfig{
				Domain:    "lab.example.com",
				AcmeEmail: "acme@example.com",
			},
			wantTraefikKey:     "",
			wantCertManagerKey: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pe := &PulumiExecutor{}
			cmds := pe.getConfigCommands(tt.cfg)

			var gotTraefik, gotCertManager string
			for _, c := range cmds {
				if c.key == "lab:traefikNodeSelector" {
					gotTraefik = c.value
				}
				if c.key == "lab:certManagerNodeSelector" {
					gotCertManager = c.value
				}
			}
			if gotTraefik != tt.wantTraefikKey {
				t.Errorf("lab:traefikNodeSelector = %q, want %q", gotTraefik, tt.wantTraefikKey)
			}
			if gotCertManager != tt.wantCertManagerKey {
				t.Errorf("lab:certManagerNodeSelector = %q, want %q", gotCertManager, tt.wantCertManagerKey)
			}
		})
	}
}

// The namespaces are admin-configurable on both paths, so they have to reach the
// stack when EasyLab installs the component as well as when it reuses one:
// ingress.SetupHTTPS reads a single key for both and creates the namespace on the
// install path. Unlike the node selectors above, these are not suppressed by the
// reuse choice — only their meaning changes.
func TestGetConfigCommands_ComponentNamespaces(t *testing.T) {
	installTrue := true
	installFalse := false

	tests := []struct {
		name          string
		cfg           *LabConfig
		wantIngressNs string
		wantCertManNs string
	}{
		{
			name: "installing both passes the namespaces as install targets",
			cfg: &LabConfig{
				Domain:                "lab.example.com",
				AcmeEmail:             "acme@example.com",
				InstallNginxIngress:   &installTrue,
				InstallCertManager:    &installTrue,
				NginxIngressNamespace: "edge",
				CertManagerNamespace:  "pki",
			},
			wantIngressNs: "edge",
			wantCertManNs: "pki",
		},
		{
			name: "reusing both still passes them as lookup namespaces",
			cfg: &LabConfig{
				Domain:                "lab.example.com",
				AcmeEmail:             "acme@example.com",
				InstallNginxIngress:   &installFalse,
				InstallCertManager:    &installFalse,
				NginxIngressNamespace: "ingress-nginx",
				CertManagerNamespace:  "certs",
			},
			wantIngressNs: "ingress-nginx",
			wantCertManNs: "certs",
		},
		{
			name: "nil install pointer (backward-compat default) passes them too",
			cfg: &LabConfig{
				Domain:                "lab.example.com",
				AcmeEmail:             "acme@example.com",
				NginxIngressNamespace: "edge",
				CertManagerNamespace:  "pki",
			},
			wantIngressNs: "edge",
			wantCertManNs: "pki",
		},
		{
			name: "unset namespaces emit nothing, leaving the chart defaults",
			cfg: &LabConfig{
				Domain:              "lab.example.com",
				AcmeEmail:           "acme@example.com",
				InstallNginxIngress: &installTrue,
				InstallCertManager:  &installTrue,
			},
		},
		{
			// A domainless lab has no certificate to issue, so cert-manager is never
			// installed and its namespace is meaningless — but the ingress controller
			// is still what serves workspaces over nip.io.
			name: "without a domain only the ingress namespace is passed",
			cfg: &LabConfig{
				InstallNginxIngress:   &installTrue,
				InstallCertManager:    &installTrue,
				NginxIngressNamespace: "edge",
				CertManagerNamespace:  "pki",
			},
			wantIngressNs: "edge",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pe := &PulumiExecutor{}
			cmds := pe.getConfigCommands(tt.cfg)

			var gotIngressNs, gotCertManNs string
			for _, c := range cmds {
				switch c.key {
				case "lab:nginxIngressNamespace":
					gotIngressNs = c.value
				case "lab:certManagerNamespace":
					gotCertManNs = c.value
				}
			}
			assert.Equal(t, tt.wantIngressNs, gotIngressNs, "lab:nginxIngressNamespace")
			assert.Equal(t, tt.wantCertManNs, gotCertManNs, "lab:certManagerNamespace")
		})
	}
}

func TestIsJobDirectoryReady_AllFiles(t *testing.T) {
	dir := t.TempDir()
	pe := &PulumiExecutor{workDir: dir}

	jobID := "test-job"
	jobDir := filepath.Join(dir, jobID)
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}

	for _, f := range []string{"Pulumi.yaml", "main.go", "go.mod"} {
		if err := os.WriteFile(filepath.Join(jobDir, f), []byte("# test"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	if !pe.isJobDirectoryReady(jobID) {
		t.Error("isJobDirectoryReady() should return true when all required files exist")
	}
}

func TestCheckLocalKubeconfigFile_Missing(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test"})
	pe := &PulumiExecutor{workDir: t.TempDir(), jobManager: jm}

	// Should not panic; no files → no kubeconfig set
	pe.checkLocalKubeconfigFile(id)

	job, _ := jm.GetJob(id)
	job.mu.RLock()
	kc := job.Kubeconfig
	job.mu.RUnlock()
	if kc != "" {
		t.Errorf("checkLocalKubeconfigFile() set kubeconfig from non-existent files: %q", kc)
	}
}

func TestCheckLocalKubeconfigFile_ValidKubeconfig(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test"})
	dir := t.TempDir()
	pe := &PulumiExecutor{workDir: dir, jobManager: jm}

	jobDir := filepath.Join(dir, id)
	if err := os.MkdirAll(jobDir, 0755); err != nil {
		t.Fatal(err)
	}
	kubeconfig := "apiVersion: v1\nkind: Config"
	if err := os.WriteFile(filepath.Join(jobDir, "kubeconfig.yaml"), []byte(kubeconfig), 0644); err != nil {
		t.Fatal(err)
	}

	pe.checkLocalKubeconfigFile(id)

	job, _ := jm.GetJob(id)
	job.mu.RLock()
	kc := job.Kubeconfig
	job.mu.RUnlock()
	if kc != kubeconfig {
		t.Errorf("checkLocalKubeconfigFile() set kubeconfig = %q, want %q", kc, kubeconfig)
	}
}

func TestParseStateURNs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		raw      string
		expected []string
		wantErr  bool
	}{
		{
			name:     "empty deployment",
			raw:      "",
			expected: nil,
		},
		{
			name:     "stack with no resources",
			raw:      `{"manifest":{},"resources":[]}`,
			expected: nil,
		},
		{
			name: "collects resource urns",
			raw: `{"resources":[
				{"urn":"urn:pulumi:dev::easylab::pulumi:pulumi:Stack::easylab-dev","type":"pulumi:pulumi:Stack"},
				{"urn":"urn:pulumi:dev::easylab::kubernetes:core/v1:Namespace::cert-manager-ns","type":"kubernetes:core/v1:Namespace"}
			]}`,
			expected: []string{
				"urn:pulumi:dev::easylab::pulumi:pulumi:Stack::easylab-dev",
				"urn:pulumi:dev::easylab::kubernetes:core/v1:Namespace::cert-manager-ns",
			},
		},
		{
			name:     "skips resources without a urn",
			raw:      `{"resources":[{"type":"kubernetes:core/v1:Namespace"},{"urn":"urn:pulumi:dev::easylab::kubernetes:core/v1:Namespace::traefik-ns"}]}`,
			expected: []string{"urn:pulumi:dev::easylab::kubernetes:core/v1:Namespace::traefik-ns"},
		},
		{
			name:    "invalid json",
			raw:     `{"resources":`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			urns, err := parseStateURNs(json.RawMessage(tt.raw))
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Len(t, urns, len(tt.expected))
			for _, urn := range tt.expected {
				assert.True(t, urns[urn], "expected URN %q to be present", urn)
			}
		})
	}
}

func TestFilterKnownURNs(t *testing.T) {
	t.Parallel()

	certManagerNs := "urn:pulumi:dev::easylab::kubernetes:core/v1:Namespace::cert-manager-ns"
	traefikNs := "urn:pulumi:dev::easylab::kubernetes:core/v1:Namespace::traefik-ns"
	webhookNs := "urn:pulumi:dev::easylab::kubernetes:core/v1:Namespace::cert-manager-webhook-ovh-ns"

	tests := []struct {
		name       string
		candidates []string
		known      map[string]bool
		expected   []string
	}{
		{
			name:       "keeps only urns present in state",
			candidates: []string{certManagerNs, traefikNs, webhookNs},
			known:      map[string]bool{traefikNs: true},
			expected:   []string{traefikNs},
		},
		{
			name:       "keeps all when the stack owns everything",
			candidates: []string{certManagerNs, traefikNs},
			known:      map[string]bool{certManagerNs: true, traefikNs: true},
			expected:   []string{certManagerNs, traefikNs},
		},
		{
			name:       "returns empty when the stack owns nothing shared",
			candidates: []string{certManagerNs, traefikNs},
			known:      map[string]bool{"urn:pulumi:dev::easylab::ovh:index/kube:Kube::cluster": true},
			expected:   []string{},
		},
		{
			name:       "empty state drops every candidate",
			candidates: []string{certManagerNs},
			known:      map[string]bool{},
			expected:   []string{},
		},
		{
			name:       "no candidates",
			candidates: nil,
			known:      map[string]bool{certManagerNs: true},
			expected:   []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.expected, filterKnownURNs(tt.candidates, tt.known))
		})
	}
}

func TestSharedInfraURNs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		useExistingCluster bool
		expectedCount      int
	}{
		{
			name:               "dedicated cluster excludes nothing so the cluster itself is destroyed",
			useExistingCluster: false,
			expectedCount:      0,
		},
		{
			name:               "existing cluster preserves shared ingress, TLS and DNS-01 resources",
			useExistingCluster: true,
			expectedCount:      10,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			urns := sharedInfraURNs("dev", destroyExclusions{useExistingCluster: tt.useExistingCluster})
			require.Len(t, urns, tt.expectedCount)
			for _, urn := range urns {
				assert.True(t, strings.HasPrefix(urn, "urn:pulumi:dev::easylab::kubernetes:"), urn)
			}
			if tt.useExistingCluster {
				assert.Contains(t, urns, "urn:pulumi:dev::easylab::kubernetes:helm.sh/v3:Release::cert-manager")
				assert.Contains(t, urns, "urn:pulumi:dev::easylab::kubernetes:helm.sh/v3:Release::traefik")
			}
		})
	}
}

func TestGetConfigCommands_DNSIssuerScope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		scope   string
		wantKey bool
	}{
		{name: "namespace scope is emitted", scope: "namespace", wantKey: true},
		{name: "unset scope emits no key", scope: "", wantKey: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &LabConfig{
				Domain:         "lab.example.com",
				DNSProvider:    "ovh",
				DNSZone:        "example.com",
				DNSIssuerScope: tt.scope,
			}
			pe := &PulumiExecutor{}
			got := map[string]string{}
			for _, c := range pe.getConfigCommands(cfg) {
				got[c.key] = c.value
			}
			if tt.wantKey {
				assert.Equal(t, "namespace", got["dns:issuerScope"])
			} else {
				assert.NotContains(t, got, "dns:issuerScope")
			}
		})
	}
}
