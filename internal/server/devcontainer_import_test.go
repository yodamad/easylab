package server

import (
	"archive/zip"
	"bytes"
	"easylab/internal/devcontainer"
	"easylab/internal/providers/workspace"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetectDevcontainer_FromUploadedJSON(t *testing.T) {
	t.Parallel()

	body := `{
		// A workshop devcontainer.
		"name": "Go Workshop",
		"image": "mcr.microsoft.com/devcontainers/go:1.22",
		"hostRequirements": {"cpus": 2, "memory": "4gb"},
		"customizations": {"vscode": {"extensions": ["golang.go"]}},
		"postCreateCommand": "go mod download",
	}`

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(body), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"git_branch": {"main"},
		"cache_repo": {"registry.example.com/easylab/cache"},
	})

	assert.Equal(t, "image", got.Base.Kind)
	assert.Equal(t, "mcr.microsoft.com/devcontainers/go:1.22", got.Base.Image)
	assert.Empty(t, got.Warnings)

	// The seeded YAML must be exactly what the editor would accept back.
	assert.Contains(t, got.TemplatesYAML, "name: go-workshop")
	assert.Contains(t, got.TemplatesYAML, "git_repo: https://gitlab.com/org/workshop.git")
	assert.Contains(t, got.TemplatesYAML, "cpu: \"2\"")
	assert.Contains(t, got.TemplatesYAML, "memory: 4Gi")
	assert.Contains(t, got.TemplatesYAML, "- golang.go")
	assert.Contains(t, got.TemplatesYAML, "enabled: true")
	assert.Contains(t, got.TemplatesYAML, "cache_repo: registry.example.com/easylab/cache")

	// envbuilder reads the image and the lifecycle commands from the repo, so they
	// must not be copied into the template.
	assert.NotContains(t, got.TemplatesYAML, "image: mcr.microsoft.com")
	assert.NotContains(t, got.TemplatesYAML, "go mod download")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err, "the seeded YAML must survive the editor's own validation")
	require.Len(t, templates, 1)
	require.NotNil(t, templates[0].Devcontainer)
	assert.True(t, templates[0].Devcontainer.Enabled)
}

// TestDetectDevcontainer_ExplicitCPUMemoryOverrideHostRequirements covers the
// admin-typed override path: an explicit cpu/memory in the import form wins
// over whatever the devcontainer.json's hostRequirements would have set,
// mirroring how template_name already overrides the devcontainer's own name.
func TestDetectDevcontainer_ExplicitCPUMemoryOverrideHostRequirements(t *testing.T) {
	t.Parallel()

	body := `{"name": "Go Workshop", "image": "golang:1.22", "hostRequirements": {"cpus": 2, "memory": "4gb"}}`

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(body), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/easylab/cache"},
		"cpu":        {"4"},
		"memory":     {"8Gi"},
	})

	assert.Contains(t, got.TemplatesYAML, `cpu: "4"`)
	assert.Contains(t, got.TemplatesYAML, "memory: 8Gi")
	assert.NotContains(t, got.TemplatesYAML, `cpu: "2"`)
	assert.NotContains(t, got.TemplatesYAML, "memory: 4Gi")
}

// TestDetectDevcontainer_CPULimitMemoryLimitAreBakedIn covers cpu_limit and
// memory_limit: unlike cpu/memory, these have no devcontainer.json-derived
// source at all — hostRequirements carries no request/limit distinction — so
// they must come through purely from the admin-typed form fields.
func TestDetectDevcontainer_CPULimitMemoryLimitAreBakedIn(t *testing.T) {
	t.Parallel()

	body := `{"name": "Go Workshop", "image": "golang:1.22"}`

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(body), url.Values{
		"git_repo":     {"https://gitlab.com/org/workshop.git"},
		"cache_repo":   {"registry.example.com/easylab/cache"},
		"cpu_limit":    {"2"},
		"memory_limit": {"2Gi"},
	})

	assert.Contains(t, got.TemplatesYAML, `cpu_limit: "2"`)
	assert.Contains(t, got.TemplatesYAML, "memory_limit: 2Gi")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Equal(t, "2", templates[0].CPULimit)
	assert.Equal(t, "2Gi", templates[0].MemoryLimit)
}

func TestDetectDevcontainer_GitAuthSecretIsBakedIn(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Priv","image":"rust:1"}`), url.Values{
		"git_repo":        {"https://gitlab.com/org/private.git"},
		"cache_repo":      {"registry.example.com/cache"},
		"git_auth_secret": {"gitcred"},
	})

	// A private-repo devcontainer workshop clones the repo inside each student's pod,
	// so the generated template must name the credential it clones with.
	assert.Contains(t, got.TemplatesYAML, "git_auth_secret: gitcred")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Equal(t, "gitcred", templates[0].GitAuthSecret)
}

func TestDetectDevcontainer_SlidesAreBakedIn(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Talk","image":"rust:1"}`), url.Values{
		"git_repo":           {"https://gitlab.com/org/exercises.git"},
		"cache_repo":         {"registry.example.com/cache"},
		"slides_repo":        {"https://gitlab.com/org/talk.git"},
		"slides_branch":      {"main"},
		"slides_folder":      {"talks/intro"},
		"slides_auth_secret": {"deckcred"},
	})

	// The import panel is the wizard's default path, so a deck chosen there has to
	// survive into the YAML it generates — otherwise the admin fills the field in
	// and the lab is created without any slides at all.
	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	require.NotNil(t, templates[0].Slides)
	assert.Equal(t, "https://gitlab.com/org/talk.git", templates[0].Slides.Repo)
	assert.Equal(t, "main", templates[0].Slides.Branch)
	assert.Equal(t, "talks/intro", templates[0].Slides.Folder)
	assert.Equal(t, "deckcred", templates[0].Slides.AuthSecret)
}

func TestDetectDevcontainer_WithoutSlidesStaysNil(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Plain","image":"rust:1"}`), url.Values{
		"git_repo":   {"https://gitlab.com/org/exercises.git"},
		"cache_repo": {"registry.example.com/cache"},
	})

	// No repository means no deck, never an empty block: an export of this lab has
	// to stay re-importable, and parseWorkspaceTemplatesYAML rejects a slides entry
	// with nothing to build.
	assert.NotContains(t, got.TemplatesYAML, "slides:")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Nil(t, templates[0].Slides)
}

func TestDetectDevcontainer_RegistryAuthSecretIsBakedIn(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Priv","image":"rust:1"}`), url.Values{
		"git_repo":             {"https://gitlab.com/org/private.git"},
		"cache_repo":           {"registry.example.com/cache"},
		"registry_auth_secret": {"regcred"},
	})

	// A devcontainer that builds from a private base image (or pushes to a private
	// cache) authenticates to the registry inside each student's pod, so the generated
	// template must name the credential envbuilder pulls and pushes with — otherwise
	// the base-image pull falls back to anonymous and the build fails.
	assert.Contains(t, got.TemplatesYAML, "registry_auth_secret: regcred")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	require.NotNil(t, templates[0].Devcontainer)
	assert.Equal(t, "regcred", templates[0].Devcontainer.RegistryAuthSecret)
}

func TestDetectDevcontainer_RegistryAuthSecretWithInClusterCache(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Priv","image":"registry.example.com/private/base:1"}`), url.Values{
		"git_repo":             {"https://gitlab.com/org/private.git"},
		"use_in_cluster_cache": {"true"},
		"registry_auth_secret": {"regcred"},
	})

	// Hosting the cache in-cluster says nothing about where the base image lives: a
	// private one still needs its credential named, alongside the in-cluster cache.
	assert.Contains(t, got.TemplatesYAML, "use_in_cluster_cache: true")
	assert.Contains(t, got.TemplatesYAML, "registry_auth_secret: regcred")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	require.NotNil(t, templates[0].Devcontainer)
	assert.True(t, templates[0].Devcontainer.UseInClusterCache)
	assert.Equal(t, "regcred", templates[0].Devcontainer.RegistryAuthSecret)
}

func TestDetectDevcontainer_ConfigRepoIsBakedIn(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Go","image":"golang:1.22"}`), url.Values{
		"git_repo":                        {"https://gitlab.com/org/workshop.git"},
		"cache_repo":                      {"registry.example.com/cache"},
		"devcontainer_config_repo":        {"https://gitlab.com/org/devcontainer-config.git"},
		"devcontainer_config_branch":      {"main"},
		"devcontainer_config_auth_secret": {"configcred"},
	})

	assert.Contains(t, got.TemplatesYAML, "config_repo: https://gitlab.com/org/devcontainer-config.git")
	assert.Contains(t, got.TemplatesYAML, "config_branch: main")
	assert.Contains(t, got.TemplatesYAML, "config_auth_secret: configcred")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	require.NotNil(t, templates[0].Devcontainer)
	assert.Equal(t, "https://gitlab.com/org/devcontainer-config.git", templates[0].Devcontainer.ConfigRepo)
	assert.Equal(t, "main", templates[0].Devcontainer.ConfigBranch)
	assert.Equal(t, "configcred", templates[0].Devcontainer.ConfigAuthSecret)
	// git_repo stays the content repo the student's workspace clones.
	assert.Equal(t, "https://gitlab.com/org/workshop.git", templates[0].GitRepo)
}

func TestDetectDevcontainer_NoConfigRepoLeavesItUnset(t *testing.T) {
	t.Parallel()

	// The common, single-repo case: no devcontainer_config_repo posted at all, so
	// the generated template must look exactly as it did before this field existed.
	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Go","image":"golang:1.22"}`), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/cache"},
	})

	assert.NotContains(t, got.TemplatesYAML, "config_repo")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	require.NotNil(t, templates[0].Devcontainer)
	assert.Empty(t, templates[0].Devcontainer.ConfigRepo)
}

// TestDevcontainerCloneSource pins the selection detectDevcontainerFromGit relies
// on: devcontainer_config_repo, when set, is what gets cloned to read
// devcontainer.json — not git_repo, which stays untouched by this and keeps
// meaning "the student's content repo".
func TestDevcontainerCloneSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		form           url.Values
		wantURL        string
		wantBranch     string
		wantUsername   string
		wantAuthSecret string
		wantErr        string
	}{
		{
			name:    "git_repo is required",
			form:    url.Values{},
			wantErr: "git_repo is required",
		},
		{
			name:    "invalid git_repo",
			form:    url.Values{"git_repo": {"not-a-url"}},
			wantErr: "git_repo must be an http(s) URL",
		},
		// The server clones this URL itself, with a credential out of the lab's
		// cluster, so the SSRF-hardened validator applies: no metadata endpoint,
		// no loopback, no private address, and no scheme it cannot fetch.
		{
			name:    "git_repo pointing at cloud metadata",
			form:    url.Values{"git_repo": {"http://169.254.169.254/latest/meta-data/"}},
			wantErr: "git_repo must be an http(s) URL",
		},
		{
			name:    "git_repo pointing at loopback",
			form:    url.Values{"git_repo": {"http://127.0.0.1:8080/repo.git"}},
			wantErr: "git_repo must be an http(s) URL",
		},
		{
			name:    "git_repo pointing at a private address",
			form:    url.Values{"git_repo": {"http://10.0.0.5/repo.git"}},
			wantErr: "git_repo must be an http(s) URL",
		},
		{
			name:    "ssh git_repo cannot be detected server-side",
			form:    url.Values{"git_repo": {"ssh://git@gitlab.com/org/workshop.git"}},
			wantErr: "git_repo must be an http(s) URL",
		},
		{
			name: "config repo pointing at cloud metadata",
			form: url.Values{
				"git_repo":                 {"https://gitlab.com/org/workshop.git"},
				"devcontainer_config_repo": {"http://169.254.169.254/"},
			},
			wantErr: "devcontainer_config_repo must be an http(s) URL",
		},
		{
			name: "no config repo clones git_repo",
			form: url.Values{
				"git_repo":        {"https://gitlab.com/org/workshop.git"},
				"git_branch":      {"main"},
				"git_username":    {"alice"},
				"git_auth_secret": {"gitcred"},
			},
			wantURL:        "https://gitlab.com/org/workshop.git",
			wantBranch:     "main",
			wantUsername:   "alice",
			wantAuthSecret: "gitcred",
		},
		{
			name: "config repo wins over git_repo",
			form: url.Values{
				"git_repo":                        {"https://gitlab.com/org/workshop.git"},
				"git_branch":                      {"main"},
				"devcontainer_config_repo":        {"https://gitlab.com/org/devcontainer-config.git"},
				"devcontainer_config_branch":      {"config-branch"},
				"devcontainer_config_username":    {"bob"},
				"devcontainer_config_auth_secret": {"configcred"},
				// The workshop repo's own credential must not leak into the config
				// repo's clone: they can be different tokens.
				"git_auth_secret": {"gitcred"},
			},
			wantURL:        "https://gitlab.com/org/devcontainer-config.git",
			wantBranch:     "config-branch",
			wantUsername:   "bob",
			wantAuthSecret: "configcred",
		},
		{
			name: "invalid config repo",
			form: url.Values{
				"git_repo":                 {"https://gitlab.com/org/workshop.git"},
				"devcontainer_config_repo": {"not-a-url"},
			},
			wantErr: "devcontainer_config_repo must be an http(s) URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := postForm(t, "/api/templates/detect-devcontainer", tt.form)

			gotURL, branch, username, _, authSecret, err := devcontainerCloneSource(req)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantURL, gotURL)
			assert.Equal(t, tt.wantBranch, branch)
			assert.Equal(t, tt.wantUsername, username)
			assert.Equal(t, tt.wantAuthSecret, authSecret)
		})
	}
}

func TestDetectDevcontainer_FromUploadedZip(t *testing.T) {
	t.Parallel()

	zipBytes := zipWith(t, map[string]string{
		"workshop-main/README.md":                       "hi",
		"workshop-main/.devcontainer/devcontainer.json": `{"name":"Rust","image":"rust:1"}`,
	})

	got := postDevcontainerUpload(t, "workshop.zip", zipBytes, url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/cache"},
	})

	assert.Equal(t, "workshop-main/.devcontainer/devcontainer.json", got.Path)
	assert.Equal(t, "rust:1", got.Base.Image)
	assert.Contains(t, got.TemplatesYAML, "name: rust")
}

func TestDetectDevcontainer_Features(t *testing.T) {
	t.Parallel()

	body := `{
		"image": "golang:1.22",
		"features": {
			"ghcr.io/devcontainers/features/docker-in-docker:2": {},
			"ghcr.io/devcontainers/features/node:1": {}
		}
	}`

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(body), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/cache"},
	})

	// Features are reported so the admin knows what the build will pull in, but
	// they stay in the repo for envbuilder to resolve.
	assert.Equal(t, []string{
		"ghcr.io/devcontainers/features/docker-in-docker:2",
		"ghcr.io/devcontainers/features/node:1",
	}, got.Features)
	assert.NotContains(t, got.TemplatesYAML, "features")
}

func TestDetectDevcontainer_ComposeIsRejected(t *testing.T) {
	t.Parallel()

	rec := postDevcontainerUploadRaw(t, "devcontainer.json",
		[]byte(`{"dockerComposeFile":"docker-compose.yml","service":"app"}`), url.Values{
			"git_repo":   {"https://gitlab.com/org/workshop.git"},
			"cache_repo": {"registry.example.com/cache"},
		})

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "docker-compose")
	assert.Contains(t, body, "dockerComposeFile")
}

func TestDetectDevcontainer_MissingCacheRepoWarns(t *testing.T) {
	t.Parallel()

	// The cache repo is what makes a devcontainer workshop viable, so its absence
	// must be visible at import, not only when saving.
	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"image":"golang:1.22"}`), url.Values{
		"git_repo": {"https://gitlab.com/org/workshop.git"},
	})

	require.Len(t, got.Warnings, 1)
	assert.Equal(t, "cache_repo", got.Warnings[0].Key)
	assert.Contains(t, got.Warnings[0].Message, "rebuilds")
}

func TestDetectDevcontainer_UnsupportedKeysWarn(t *testing.T) {
	t.Parallel()

	body := `{
		"image": "golang:1.22",
		"forwardPorts": [3000],
		"mounts": ["source=x,target=/x,type=bind"],
		"privileged": true
	}`

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(body), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/cache"},
	})

	keys := make([]string, 0, len(got.Warnings))
	for _, w := range got.Warnings {
		keys = append(keys, w.Key)
	}
	assert.Contains(t, keys, "forwardPorts")
	assert.Contains(t, keys, "mounts")
	assert.Contains(t, keys, "privileged")
}

func TestDetectDevcontainer_Errors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		filename   string
		content    string
		form       url.Values
		wantStatus int
		wantInBody string
	}{
		{
			name:       "malformed JSON points at the file",
			filename:   "devcontainer.json",
			content:    `{"image": }`,
			wantStatus: http.StatusUnprocessableEntity,
			wantInBody: "failed to parse devcontainer.json",
		},
		{
			name:       "zip without a devcontainer",
			filename:   "workshop.zip",
			wantStatus: http.StatusUnprocessableEntity,
			wantInBody: "no devcontainer.json found",
		},
		{
			name:       "unsupported file type",
			filename:   "devcontainer.yaml",
			content:    `image: golang`,
			wantStatus: http.StatusUnprocessableEntity,
			wantInBody: "unsupported file type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			content := []byte(tt.content)
			if tt.filename == "workshop.zip" {
				content = zipWith(t, map[string]string{"repo/README.md": "hi"})
			}

			rec := postDevcontainerUploadRaw(t, tt.filename, content, tt.form)
			require.Equal(t, tt.wantStatus, rec.Code)
			assert.Contains(t, rec.Body.String(), tt.wantInBody)
		})
	}
}

func TestDetectDevcontainer_InvalidSource(t *testing.T) {
	t.Parallel()

	h := newYAMLTestHandler()
	req := postForm(t, "/api/templates/detect-devcontainer", url.Values{"source": {"carrier-pigeon"}})
	rec := httptest.NewRecorder()

	h.DetectDevcontainer(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "must be 'upload' or 'git'")
}

func TestDetectDevcontainer_RejectsGET(t *testing.T) {
	t.Parallel()

	h := newYAMLTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/api/templates/detect-devcontainer", nil)
	rec := httptest.NewRecorder()

	h.DetectDevcontainer(rec, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

func TestDetectDevcontainer_GitRequiresRepo(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		form       url.Values
		wantInBody string
	}{
		{
			name:       "missing repo",
			form:       url.Values{"source": {"git"}},
			wantInBody: "git_repo is required",
		},
		{
			name:       "invalid repo URL is rejected before any clone",
			form:       url.Values{"source": {"git"}, "git_repo": {"not-a-url"}},
			wantInBody: "must be an http(s) URL",
		},
		{
			name:       "internal address is rejected before any clone",
			form:       url.Values{"source": {"git"}, "git_repo": {"http://169.254.169.254/"}},
			wantInBody: "must be an http(s) URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newYAMLTestHandler()
			req := postForm(t, "/api/templates/detect-devcontainer", tt.form)
			rec := httptest.NewRecorder()

			h.DetectDevcontainer(rec, req)

			require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
			assert.Contains(t, rec.Body.String(), tt.wantInBody)
		})
	}
}

// TestDevcontainerClientError pins the rule that only errors deliberately
// written for the admin reach the client; anything else collapses to a generic
// message so internal detail cannot leak by default.
func TestDevcontainerClientError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected string
	}{
		{
			name:     "marked client errors pass through",
			err:      clientErrorf("git_repo is required"),
			expected: "git_repo is required",
		},
		{
			name:     "clone failures are worded for the admin",
			err:      errDevcontainerClone,
			expected: errDevcontainerClone.Error(),
		},
		{
			name:     "not found explains where it looked",
			err:      devcontainer.ErrNotFound,
			expected: "no devcontainer.json found — looked for .devcontainer/devcontainer.json, .devcontainer.json, and .devcontainer/*/devcontainer.json",
		},
		{
			name:     "unmarked errors do not leak",
			err:      errors.New("dial tcp 10.0.0.1:5432: connect: connection refused"),
			expected: "could not read the devcontainer configuration",
		},
		{
			name:     "wrapped unmarked errors do not leak",
			err:      fmt.Errorf("reading %s: %w", "/etc/internal/path", errors.New("permission denied")),
			expected: "could not read the devcontainer configuration",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, devcontainerClientError(tt.err))
		})
	}
}

func TestDevcontainerClientError_ParseErrorsPointAtTheFile(t *testing.T) {
	t.Parallel()

	_, err := devcontainer.Parse([]byte(`{"image": }`))
	require.Error(t, err)

	got := devcontainerClientError(err)
	assert.Contains(t, got, "failed to parse devcontainer.json")
}

// TestRedactURL guards the one path where a repo URL reaches the log: a URL may
// carry credentials, and a clone failure is exactly when it gets logged.
func TestRedactURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "credentials are stripped",
			input:    "https://user:s3cret@gitlab.com/org/repo.git",
			expected: "https://redacted@gitlab.com/org/repo.git",
		},
		{
			name:     "token as username is stripped",
			input:    "https://glpat-xxxxxxxx@gitlab.com/org/repo.git",
			expected: "https://redacted@gitlab.com/org/repo.git",
		},
		{
			name:     "plain URL is untouched",
			input:    "https://gitlab.com/org/repo.git",
			expected: "https://gitlab.com/org/repo.git",
		},
		{
			name:     "unparseable URL does not leak",
			input:    "http://[::1]:namedport/x",
			expected: "[unparseable url]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := redactURL(tt.input)
			assert.Equal(t, tt.expected, got)
			assert.NotContains(t, got, "s3cret")
			assert.NotContains(t, got, "glpat-")
		})
	}
}

// postDevcontainerUpload posts an upload and requires a 200, returning the
// decoded response.
func postDevcontainerUpload(t *testing.T, filename string, content []byte, form url.Values) devcontainerImportResponse {
	t.Helper()

	rec := postDevcontainerUploadRaw(t, filename, content, form)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var got devcontainerImportResponse
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&got))
	return got
}

func postDevcontainerUploadRaw(t *testing.T, filename string, content []byte, form url.Values) *httptest.ResponseRecorder {
	t.Helper()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	require.NoError(t, mw.WriteField("source", "upload"))
	for k, vs := range form {
		for _, v := range vs {
			require.NoError(t, mw.WriteField(k, v))
		}
	}
	part, err := mw.CreateFormFile("devcontainer_file", filename)
	require.NoError(t, err)
	_, err = part.Write(content)
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, "/api/templates/detect-devcontainer", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	rec := httptest.NewRecorder()
	newYAMLTestHandler().DetectDevcontainer(rec, req)
	return rec
}

func zipWith(t *testing.T, entries map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range entries {
		e, err := w.Create(name)
		require.NoError(t, err)
		_, err = e.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func TestGitCloneAuth(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		username     string
		token        string
		wantNil      bool
		wantUsername string
	}{
		{
			// go-git spells "anonymous" as a nil AuthMethod, so a public repo needs no
			// special case at the call site.
			name:    "no token is anonymous",
			token:   "",
			wantNil: true,
		},
		{
			name:    "blank token is anonymous",
			token:   "   ",
			wantNil: true,
		},
		{
			name:         "token without a username defaults to oauth2",
			token:        "glpat-x",
			wantUsername: "oauth2",
		},
		{
			name:         "explicit username is honoured",
			username:     "bob",
			token:        "glpat-x",
			wantUsername: "bob",
		},
		{
			name:         "blank username falls back to the default",
			username:     "  ",
			token:        "glpat-x",
			wantUsername: "oauth2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := gitCloneAuth(tt.username, tt.token)
			if tt.wantNil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			basic, ok := got.(*githttp.BasicAuth)
			require.True(t, ok, "expected basic auth, got %T", got)
			assert.Equal(t, tt.wantUsername, basic.Username)
			assert.Equal(t, "glpat-x", basic.Password)
		})
	}
}

// The clone failure message must not tell admins the repo has to be public now
// that a token can be supplied.
func TestErrDevcontainerClone_MentionsTheToken(t *testing.T) {
	t.Parallel()

	assert.NotContains(t, errDevcontainerClone.Error(), "without credentials")
	assert.Contains(t, errDevcontainerClone.Error(), "access token")
}

func TestDetectDevcontainer_IDEIsCarriedIntoTheTemplate(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Rust","image":"rust:1"}`), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/cache"},
		"ide":        {"code-server"},
	})

	// The IDE is injected onto a volume the build leaves alone, so it is the admin's
	// choice rather than anything devcontainer.json dictates — and the generated
	// template has to carry it, since nothing downstream can infer it.
	assert.Contains(t, got.TemplatesYAML, "ide: code-server")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Equal(t, "code-server", templates[0].IDE)
}

func TestDetectDevcontainer_DescriptionIsCarriedIntoTheTemplate(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Rust","image":"rust:1"}`), url.Values{
		"git_repo":             {"https://gitlab.com/org/workshop.git"},
		"cache_repo":           {"registry.example.com/cache"},
		"template_description": {"Rust workshop, June 2025 cohort"},
	})

	// devcontainer.json has no description-like field, so this only ever comes from
	// the admin — and the student template picker falls back to showing IDE/resources/
	// repo chips when it is missing, so it has to reach the generated template.
	assert.Contains(t, got.TemplatesYAML, "description: Rust workshop, June 2025 cohort")

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Equal(t, "Rust workshop, June 2025 cohort", templates[0].Description)
}

func TestDetectDevcontainer_NoDescriptionLeavesItUnset(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Rust","image":"rust:1"}`), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/cache"},
	})

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Empty(t, templates[0].Description)
}

func TestDetectDevcontainer_TemplateNameIsChosenByTheAdmin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		templateName string
		expected     string
	}{
		// Two devcontainer imports into one lab both carry the repo's own display
		// name, and duplicate names are rejected — so the admin's name has to win.
		{name: "overrides the devcontainer name", templateName: "day-two", expected: "name: day-two"},
		// The name reaches Kubernetes resource names, so what is typed is normalised
		// the same way a name read from the devcontainer is.
		{name: "is slugified", templateName: "Day Two!", expected: "name: day-two"},
		// An older client posts no name at all: the devcontainer's own name still
		// applies rather than the import failing.
		{name: "falls back to the devcontainer name", templateName: "", expected: "name: go-workshop"},
		// Nothing left to slugify falls through to the devcontainer name too.
		{name: "falls back when nothing survives slugification", templateName: "***", expected: "name: go-workshop"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			form := url.Values{
				"git_repo":   {"https://gitlab.com/org/workshop.git"},
				"cache_repo": {"registry.example.com/cache"},
			}
			if tt.templateName != "" {
				form.Set("template_name", tt.templateName)
			}

			got := postDevcontainerUpload(t, "devcontainer.json",
				[]byte(`{"name":"Go Workshop","image":"golang:1.22"}`), form)

			assert.Contains(t, got.TemplatesYAML, tt.expected)

			templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
			require.NoError(t, err)
			require.Len(t, templates, 1)
			assert.Equal(t, tt.expected, "name: "+templates[0].Name)
		})
	}
}

func TestDetectDevcontainer_UnnamedDevcontainerKeepsTheFallbackName(t *testing.T) {
	t.Parallel()

	// A devcontainer with no name and no name from the admin still has to produce a
	// template: a name is required for the YAML to validate.
	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"image":"golang:1.22"}`), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/cache"},
	})

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Equal(t, fallbackDevcontainerTemplateName, templates[0].Name)
}

func TestDetectDevcontainer_NoIDESelectionStaysUnset(t *testing.T) {
	t.Parallel()

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(`{"name":"Rust","image":"rust:1"}`), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/cache"},
	})

	// An older client that posts no ide must still round-trip: an empty value is
	// omitted from the YAML and resolves to the default IDE at the backend.
	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Empty(t, templates[0].IDE)
}

// The devcontainer import clones the repo itself, so it needs real credentials —
// but where they come from differs by surface.
//
// The create-lab wizard has no cluster yet, so it sends the token straight from
// the page. The "Add Template" drawer works on a lab whose credentials are
// already in its cluster and must stay there, so it sends lab_id plus the
// credential's name and the Secret is read server-side. Only the name is ever
// written into the generated template either way.
func TestResolveCloneAuth(t *testing.T) {
	labWithCredential := func(t *testing.T) (*Handler, string) {
		t.Helper()
		h, fb, labID := newSecretsTestHandler(t)
		fb.gitAuth = map[string]gitCall{"gitcred": {Name: "gitcred", Username: "oauth2", Token: "glpat-x"}}
		// A real lab's git credential is also one of the credentials it offers;
		// only those may be read back out.
		fb.secrets = []workspace.AuthSecret{{Name: "gitcred", Type: workspace.AuthSecretGit, Username: "oauth2"}}
		return h, labID
	}

	t.Run("an explicit token is used as-is", func(t *testing.T) {
		h, labID := labWithCredential(t)
		req := postForm(t, "/api/templates/detect-devcontainer", url.Values{
			"lab_id":          {labID},
			"git_auth_secret": {"gitcred"},
			"git_username":    {"alice"},
			"git_token":       {"typed-by-hand"},
		})

		user, token := h.resolveCloneAuth(req, "alice", "typed-by-hand", "gitcred")
		assert.Equal(t, "alice", user)
		assert.Equal(t, "typed-by-hand", token, "the wizard's own token must win over the lab's")
	})

	t.Run("a credential name resolves against the lab", func(t *testing.T) {
		h, labID := labWithCredential(t)
		req := postForm(t, "/api/templates/detect-devcontainer", url.Values{
			"lab_id":          {labID},
			"git_auth_secret": {"gitcred"},
		})

		user, token := h.resolveCloneAuth(req, "", "", "gitcred")
		assert.Equal(t, "oauth2", user)
		assert.Equal(t, "glpat-x", token)
	})

	t.Run("no credential name stays anonymous", func(t *testing.T) {
		h, labID := labWithCredential(t)
		req := postForm(t, "/api/templates/detect-devcontainer", url.Values{"lab_id": {labID}})

		user, token := h.resolveCloneAuth(req, "", "", "")
		assert.Empty(t, user)
		assert.Empty(t, token)
	})

	t.Run("no lab_id stays anonymous", func(t *testing.T) {
		h, _ := labWithCredential(t)
		req := postForm(t, "/api/templates/detect-devcontainer", url.Values{"git_auth_secret": {"gitcred"}})

		user, token := h.resolveCloneAuth(req, "", "", "gitcred")
		assert.Empty(t, user, "without a lab there is no cluster to read the Secret from")
		assert.Empty(t, token)
	})

	// A credential that is named but missing must not stop the import: a public
	// repo still clones, and a private one fails at the clone with a message about
	// the repository rather than about EasyLab's plumbing.
	t.Run("an unknown credential falls back to anonymous", func(t *testing.T) {
		h, labID := labWithCredential(t)
		req := postForm(t, "/api/templates/detect-devcontainer", url.Values{
			"lab_id":          {labID},
			"git_auth_secret": {"deleted-last-week"},
		})

		user, token := h.resolveCloneAuth(req, "", "", "deleted-last-week")
		assert.Empty(t, user)
		assert.Empty(t, token)
	})

	// Security regression: ReadGitAuth is the one place secret material is read
	// back out, so it may only be reached for a credential the lab publishes as
	// a git credential. A Secret that merely happens to carry basic-auth keys in
	// the namespace — another lab's, or one made out of band — must not be
	// readable by naming it here, since its token would then be sent to whatever
	// host is being cloned.
	t.Run("a credential the lab does not offer is refused", func(t *testing.T) {
		h, fb, labID := newSecretsTestHandler(t)
		fb.gitAuth = map[string]gitCall{"other-labs-cred": {Name: "other-labs-cred", Username: "oauth2", Token: "glpat-secret"}}
		fb.secrets = nil // not among the credentials this lab offers

		req := postForm(t, "/api/templates/detect-devcontainer", url.Values{
			"lab_id":          {labID},
			"git_auth_secret": {"other-labs-cred"},
		})

		user, token := h.resolveCloneAuth(req, "", "", "other-labs-cred")
		assert.Empty(t, user)
		assert.Empty(t, token)
		assert.Empty(t, fb.ReadGitAuthCalls, "the credential must not even be read")
	})

	// A listing failure must not fall open: without knowing what the lab offers,
	// nothing is read.
	t.Run("a listing failure stays anonymous", func(t *testing.T) {
		h, fb, labID := newSecretsTestHandler(t)
		fb.gitAuth = map[string]gitCall{"gitcred": {Name: "gitcred", Username: "oauth2", Token: "glpat-x"}}
		fb.secrets = []workspace.AuthSecret{{Name: "gitcred", Type: workspace.AuthSecretGit}}
		fb.listErrSecrets = errors.New("api server unreachable")

		req := postForm(t, "/api/templates/detect-devcontainer", url.Values{
			"lab_id":          {labID},
			"git_auth_secret": {"gitcred"},
		})

		user, token := h.resolveCloneAuth(req, "", "", "gitcred")
		assert.Empty(t, user)
		assert.Empty(t, token)
		assert.Empty(t, fb.ReadGitAuthCalls)
	})
}

// TestDetectDevcontainer_CopiesVSCodeSettings covers customizations.vscode.settings
// reaching the template as vscode_settings, and removal entries ("-ext") being
// dropped rather than handed to --install-extension.
func TestDetectDevcontainer_CopiesVSCodeSettings(t *testing.T) {
	t.Parallel()

	body := `{
		"name": "Go Workshop",
		"image": "golang:1.22",
		"customizations": {"vscode": {
			"extensions": ["golang.go", "-GitHub.copilot-chat"],
			// JSONC: comments and trailing commas are allowed here.
			"settings": {
				"chat.disableAIFeatures": true,
				"security.workspace.trust.enabled": false,
			},
		}}
	}`

	got := postDevcontainerUpload(t, "devcontainer.json", []byte(body), url.Values{
		"git_repo":   {"https://gitlab.com/org/workshop.git"},
		"cache_repo": {"registry.example.com/easylab/cache"},
	})

	templates, err := parseWorkspaceTemplatesYAML(got.TemplatesYAML)
	require.NoError(t, err, "the seeded YAML must survive the editor's own validation")
	require.Len(t, templates, 1)
	assert.Equal(t, []string{"golang.go"}, templates[0].Extensions)
	assert.Equal(t, map[string]any{
		"chat.disableAIFeatures":           true,
		"security.workspace.trust.enabled": false,
	}, templates[0].VSCodeSettings)
}
