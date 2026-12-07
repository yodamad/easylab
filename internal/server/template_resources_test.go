package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// postTemplateResources drives SetTemplateResources with a urlencoded body.
func postTemplateResources(h *Handler, method, labID, template, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/labs/"+labID+"/templates/"+template+"/resources", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.SetTemplateResources(rec, req)
	return rec
}

// labTemplateResources returns each of a lab's templates mapped to its stored sizes.
func labTemplateResources(t *testing.T, jm *JobManager, id string) map[string]templateResources {
	t.Helper()
	job, ok := jm.GetJob(id)
	require.True(t, ok)
	job.mu.RLock()
	defer job.mu.RUnlock()
	out := make(map[string]templateResources, len(job.Config.WorkspaceTemplates))
	for _, tmpl := range job.Config.WorkspaceTemplates {
		out[tmpl.Name] = templateResources{CPU: tmpl.CPU, Memory: tmpl.Memory, CPULimit: tmpl.CPULimit, MemoryLimit: tmpl.MemoryLimit}
	}
	return out
}

func TestTemplateResources_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		input        templateResources
		devcontainer bool
		wantErr      string // substring of the error; "" means valid
	}{
		{name: "all four valid", input: templateResources{CPU: "500m", Memory: "512Mi", CPULimit: "2", MemoryLimit: "1Gi"}},
		{name: "all blank", input: templateResources{}},
		{name: "request equal to limit", input: templateResources{CPU: "1", Memory: "1Gi", CPULimit: "1", MemoryLimit: "1Gi"}},
		{name: "limit without a request", input: templateResources{CPULimit: "2", MemoryLimit: "1Gi"}},
		{name: "request without a limit", input: templateResources{CPU: "500m", Memory: "512Mi"}},
		{name: "unparseable cpu", input: templateResources{CPU: "abc"}, wantErr: "CPU is not a valid quantity"},
		{name: "unparseable memory", input: templateResources{Memory: "lots"}, wantErr: "Memory is not a valid quantity"},
		{name: "unparseable cpu limit", input: templateResources{CPULimit: "1 core"}, wantErr: "CPU limit is not a valid quantity"},
		{name: "unparseable memory limit", input: templateResources{MemoryLimit: "1Zz"}, wantErr: "Memory limit is not a valid quantity"},
		{name: "zero cpu", input: templateResources{CPU: "0"}, wantErr: "CPU must be greater than zero"},
		{name: "negative memory", input: templateResources{Memory: "-1Gi"}, wantErr: "Memory must be greater than zero"},
		{name: "zero cpu limit", input: templateResources{CPULimit: "0"}, wantErr: "CPU limit must be greater than zero"},
		{name: "negative memory limit", input: templateResources{MemoryLimit: "-512Mi"}, wantErr: "Memory limit must be greater than zero"},
		{name: "cpu limit below cpu request", input: templateResources{CPU: "1", CPULimit: "500m"}, wantErr: "CPU limit must not be lower than CPU"},
		{name: "memory limit below memory request", input: templateResources{Memory: "2Gi", MemoryLimit: "1Gi"}, wantErr: "Memory limit must not be lower than Memory"},
		{
			// The pairs must not cross: a 100m CPU limit is nowhere near "lower"
			// than a 1Gi memory request, they are different resources.
			name:  "cpu limit below the memory request is not compared",
			input: templateResources{Memory: "1Gi", CPULimit: "100m"},
		},
		{
			name:  "memory limit below the cpu request is not compared",
			input: templateResources{CPU: "2", MemoryLimit: "1Mi"},
		},

		// The two boxes being swapped. Both values parse, so only the unit tells
		// us the admin meant the other field.
		{name: "memory size typed into cpu", input: templateResources{CPU: "2Gi"}, wantErr: "CPU looks like a memory size"},
		{name: "memory size typed into cpu limit", input: templateResources{CPULimit: "512Mi"}, wantErr: "CPU limit looks like a memory size"},
		{name: "decimal byte suffix typed into cpu", input: templateResources{CPU: "2G"}, wantErr: "CPU looks like a memory size"},
		{name: "cpu value typed into memory", input: templateResources{Memory: "500m"}, wantErr: "Memory looks like a CPU value"},
		{name: "cpu value typed into memory limit", input: templateResources{MemoryLimit: "250m"}, wantErr: "Memory limit looks like a CPU value"},
		{name: "milli cpu is still fine", input: templateResources{CPU: "1500m"}},
		{name: "binary memory is still fine", input: templateResources{Memory: "1536Mi"}},

		// A devcontainer template keeps its built-in sizing only while CPU and
		// memory are both blank, so one without the other is refused.
		{
			name: "devcontainer with memory but no cpu", devcontainer: true,
			input:   templateResources{Memory: "4Gi"},
			wantErr: "set CPU and Memory together",
		},
		{
			name: "devcontainer with cpu but no memory", devcontainer: true,
			input:   templateResources{CPU: "1"},
			wantErr: "set CPU and Memory together",
		},
		{
			name: "devcontainer with both set", devcontainer: true,
			input: templateResources{CPU: "1", Memory: "4Gi"},
		},
		{
			name: "devcontainer with all blank", devcontainer: true,
			input: templateResources{},
		},
		{
			// Blank limits are not part of the rule: they default to the request.
			name: "devcontainer with both requests and no limits", devcontainer: true,
			input: templateResources{CPU: "500m", Memory: "2Gi"},
		},
		{
			// Limits alone pass the CPU/memory pairing on their own terms — both
			// requests are blank, so neither is "missing" relative to the other —
			// but they still skip the all-blank branch and take the 5Gi
			// ephemeral-storage reservation with them.
			name: "devcontainer with limits but no requests", devcontainer: true,
			input:   templateResources{CPULimit: "4", MemoryLimit: "8Gi"},
			wantErr: "set CPU and Memory together",
		},
		{
			name: "devcontainer with a memory limit alone", devcontainer: true,
			input:   templateResources{MemoryLimit: "8Gi"},
			wantErr: "set CPU and Memory together",
		},
		{
			// The same partial edit on a plain template is allowed: it never had
			// built-in defaults to lose.
			name:  "non-devcontainer with memory but no cpu",
			input: templateResources{Memory: "4Gi"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.input.validate(tt.devcontainer)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestWithTemplateResources(t *testing.T) {
	t.Parallel()

	res := templateResources{CPU: "500m", Memory: "1Gi", CPULimit: "1", MemoryLimit: "2Gi"}

	tests := []struct {
		name      string
		template  string
		wantFound bool
	}{
		{name: "first template", template: "go", wantFound: true},
		{name: "second template", template: "python", wantFound: true},
		{name: "unknown template", template: "rust"},
		{name: "empty name", template: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			input := []WorkspaceTemplate{{Name: "go", CPU: "100m"}, {Name: "python"}}
			before := make([]WorkspaceTemplate, len(input))
			copy(before, input)

			got, found := withTemplateResources(input, tt.template, res)
			require.Equal(t, tt.wantFound, found)
			assert.Equal(t, before, input, "the input slice is never mutated")
			if !tt.wantFound {
				assert.Nil(t, got)
				return
			}

			require.Len(t, got, 2)
			for i, tmpl := range got {
				if tmpl.Name == tt.template {
					assert.Equal(t, res.CPU, tmpl.CPU)
					assert.Equal(t, res.Memory, tmpl.Memory)
					assert.Equal(t, res.CPULimit, tmpl.CPULimit)
					assert.Equal(t, res.MemoryLimit, tmpl.MemoryLimit)
				} else {
					assert.Equal(t, before[i], tmpl, "the other template is left as it was")
				}
			}
		})
	}
}

// The result is handed to a job whose sanitized copies alias the old slice and
// are encoded outside the job lock, so writing through the input is a data race.
func TestWithTemplateResources_DoesNotAliasItsInput(t *testing.T) {
	t.Parallel()

	input := []WorkspaceTemplate{{Name: "go", CPU: "100m"}, {Name: "python"}}
	got, found := withTemplateResources(input, "go", templateResources{CPU: "2", Memory: "4Gi", CPULimit: "4", MemoryLimit: "8Gi"})
	require.True(t, found)
	require.Len(t, got, 2)

	assert.NotSame(t, &input[0], &got[0], "the result must be a fresh slice")
	assert.Equal(t, "100m", input[0].CPU, "the caller's element keeps its old size")
	assert.Empty(t, input[0].Memory)
	assert.Empty(t, input[0].CPULimit)
	assert.Empty(t, input[0].MemoryLimit)

	got[1].Name = "mutated"
	assert.Equal(t, "python", input[1].Name, "writing to the result must not reach the caller's slice")
}

func TestParseTemplateResourcesForm(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		form     url.Values
		expected templateResources
	}{
		{
			name:     "all four fields",
			form:     url.Values{"cpu": {"500m"}, "memory": {"1Gi"}, "cpu_limit": {"1"}, "memory_limit": {"2Gi"}},
			expected: templateResources{CPU: "500m", Memory: "1Gi", CPULimit: "1", MemoryLimit: "2Gi"},
		},
		{
			name:     "surrounding whitespace is trimmed",
			form:     url.Values{"cpu": {"  500m "}, "memory": {"\t1Gi\n"}, "cpu_limit": {" 1"}, "memory_limit": {"2Gi  "}},
			expected: templateResources{CPU: "500m", Memory: "1Gi", CPULimit: "1", MemoryLimit: "2Gi"},
		},
		{
			name:     "whitespace only is blank",
			form:     url.Values{"cpu": {"   "}},
			expected: templateResources{},
		},
		{
			name:     "absent fields are blank",
			form:     url.Values{},
			expected: templateResources{},
		},
		{
			name:     "only a limit",
			form:     url.Values{"cpu_limit": {"2"}},
			expected: templateResources{CPULimit: "2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := postForm(t, "/api/labs/lab-1/templates/go/resources", tt.form)
			require.NoError(t, req.ParseForm())

			got, err := parseTemplateResourcesForm(req)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}

	t.Run("nil request is an error", func(t *testing.T) {
		t.Parallel()
		_, err := parseTemplateResourcesForm(nil)
		assert.Error(t, err)
	})
}

func TestSetTemplateResources(t *testing.T) {
	t.Parallel()

	// The lab always holds "go" (pre-sized) and "python" (unset).
	initial := map[string]templateResources{
		"go":     {CPU: "250m", Memory: "512Mi", CPULimit: "500m", MemoryLimit: "1Gi"},
		"python": {},
	}

	tests := []struct {
		name      string
		method    string
		labID     string    // overrides the created lab's ID when set
		status    JobStatus // overrides the lab's status when set
		template  string
		body      string
		wantCode  int
		wantToast string // "toast-success" or "toast-error"; "" when the response is a plain error
		wantMsg   string
		wantGo    templateResources // stored "go" afterwards
		wantPy    templateResources // stored "python" afterwards
	}{
		{
			name: "success", method: http.MethodPost, template: "go",
			body:     "cpu=500m&memory=1Gi&cpu_limit=1&memory_limit=2Gi",
			wantCode: http.StatusOK, wantToast: "toast-success", wantMsg: "go",
			wantGo: templateResources{CPU: "500m", Memory: "1Gi", CPULimit: "1", MemoryLimit: "2Gi"}, wantPy: initial["python"],
		},
		{
			name: "success on the other template leaves the first alone", method: http.MethodPost, template: "python",
			body:     "cpu=2&memory=4Gi",
			wantCode: http.StatusOK, wantToast: "toast-success", wantMsg: "python",
			wantGo: initial["go"], wantPy: templateResources{CPU: "2", Memory: "4Gi"},
		},
		{
			name: "blank submission clears every value", method: http.MethodPost, template: "go",
			body:     "",
			wantCode: http.StatusOK, wantToast: "toast-success",
			wantGo: templateResources{}, wantPy: initial["python"],
		},
		{
			name: "the request replaces rather than patches", method: http.MethodPost, template: "go",
			body:     "cpu=1",
			wantCode: http.StatusOK, wantToast: "toast-success",
			wantGo: templateResources{CPU: "1"}, wantPy: initial["python"],
		},
		{
			name: "a limit alone is accepted", method: http.MethodPost, template: "python",
			body:     "cpu_limit=2&memory_limit=4Gi",
			wantCode: http.StatusOK, wantToast: "toast-success",
			wantGo: initial["go"], wantPy: templateResources{CPULimit: "2", MemoryLimit: "4Gi"},
		},
		{
			name: "whitespace around values is trimmed", method: http.MethodPost, template: "python",
			body:     "cpu=+500m+&memory=%201Gi%20",
			wantCode: http.StatusOK, wantToast: "toast-success",
			wantGo: initial["go"], wantPy: templateResources{CPU: "500m", Memory: "1Gi"},
		},
		{
			name: "wrong method", method: http.MethodGet, template: "go",
			body:     "cpu=500m",
			wantCode: http.StatusMethodNotAllowed,
			wantGo:   initial["go"], wantPy: initial["python"],
		},
		{
			// A toast, not a 404: HTMX would not swap a non-2xx response, so the
			// admin whose lab was deleted in another tab must still see something.
			name: "unknown lab", method: http.MethodPost, labID: "no-such-lab", template: "go",
			body:     "cpu=500m",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "no longer exists",
			wantGo:   initial["go"], wantPy: initial["python"],
		},
		{
			name: "lab still pending", method: http.MethodPost, status: JobStatusPending, template: "go",
			body:     "cpu=500m",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "not ready",
			wantGo: initial["go"], wantPy: initial["python"],
		},
		{
			name: "lab still provisioning", method: http.MethodPost, status: JobStatusRunning, template: "go",
			body:     "cpu=500m",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "not ready",
			wantGo: initial["go"], wantPy: initial["python"],
		},
		{
			name: "lab that failed", method: http.MethodPost, status: JobStatusFailed, template: "go",
			body:     "cpu=500m",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "not ready",
			wantGo: initial["go"], wantPy: initial["python"],
		},
		{
			name: "unparseable cpu names the field", method: http.MethodPost, template: "go",
			body:     "cpu=abc",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "CPU is not a valid quantity",
			wantGo: initial["go"], wantPy: initial["python"],
		},
		{
			name: "unparseable memory limit names the field", method: http.MethodPost, template: "go",
			body:     "memory_limit=lots",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "Memory limit is not a valid quantity",
			wantGo: initial["go"], wantPy: initial["python"],
		},
		{
			name: "zero is refused", method: http.MethodPost, template: "go",
			body:     "memory=0",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "Memory must be greater than zero",
			wantGo: initial["go"], wantPy: initial["python"],
		},
		{
			name: "negative is refused", method: http.MethodPost, template: "go",
			body:     "cpu=-1",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "CPU must be greater than zero",
			wantGo: initial["go"], wantPy: initial["python"],
		},
		{
			name: "cpu limit below request is refused", method: http.MethodPost, template: "go",
			body:     "cpu=2&cpu_limit=1",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "CPU limit must not be lower than CPU",
			wantGo: initial["go"], wantPy: initial["python"],
		},
		{
			name: "memory limit below request is refused", method: http.MethodPost, template: "go",
			body:     "memory=2Gi&memory_limit=1Gi",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "Memory limit must not be lower than Memory",
			wantGo: initial["go"], wantPy: initial["python"],
		},
		{
			name: "unknown template", method: http.MethodPost, template: "rust",
			body:     "cpu=500m",
			wantCode: http.StatusOK, wantToast: "toast-error", wantMsg: "no stored template called rust",
			wantGo: initial["go"], wantPy: initial["python"],
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, jm := newUploadTestHandler(t)
			labID := completedLab(t, jm,
				WorkspaceTemplate{Name: "go", CPU: initial["go"].CPU, Memory: initial["go"].Memory, CPULimit: initial["go"].CPULimit, MemoryLimit: initial["go"].MemoryLimit},
				WorkspaceTemplate{Name: "python"},
			)
			if tt.status != "" {
				job, ok := jm.GetJob(labID)
				require.True(t, ok)
				job.mu.Lock()
				job.Status = tt.status
				job.mu.Unlock()
			}
			target := labID
			if tt.labID != "" {
				target = tt.labID
			}

			rec := postTemplateResources(h, tt.method, target, tt.template, tt.body)
			require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())

			if tt.wantToast != "" {
				assert.Contains(t, rec.Body.String(), tt.wantToast)
				other := "toast-success"
				if tt.wantToast == "toast-success" {
					other = "toast-error"
				}
				assert.NotContains(t, rec.Body.String(), other)
			}
			if tt.wantMsg != "" {
				assert.Contains(t, rec.Body.String(), tt.wantMsg)
			}

			assert.Equal(t, map[string]templateResources{"go": tt.wantGo, "python": tt.wantPy}, labTemplateResources(t, jm, labID))
			assert.Equal(t, []string{"go", "python"}, labTemplateNames(t, jm, labID), "resizing never adds or removes a template")
		})
	}
}

// TestSetTemplateResources_DevcontainerPartialRefused guards the one way this
// endpoint could quietly make a lab worse. A devcontainer template keeps its
// built-in sizing only while CPU and memory are both blank (buildResources in
// internal/providers/workspace/kube); filling in one of them leaves the other
// with no request at all, so the workspace and the next bake run BestEffort on
// it. Nothing downstream complains, so the refusal has to happen here.
func TestSetTemplateResources_DevcontainerPartialRefused(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		body        string
		wantToast   string
		wantStored  templateResources
		wantMessage string
	}{
		{
			name: "memory alone is refused", body: "memory=4Gi",
			wantToast: "toast-error", wantStored: templateResources{},
			wantMessage: "set CPU and Memory together",
		},
		{
			name: "cpu alone is refused", body: "cpu=1",
			wantToast: "toast-error", wantStored: templateResources{},
			wantMessage: "set CPU and Memory together",
		},
		{
			// "Just raise the ceiling" is the plausible version of this mistake,
			// and it costs the ephemeral-storage reservation rather than a request.
			name: "limits without requests are refused", body: "cpu_limit=4&memory_limit=8Gi",
			wantToast: "toast-error", wantStored: templateResources{},
			wantMessage: "set CPU and Memory together",
		},
		{
			name: "both together are accepted", body: "cpu=1&memory=4Gi",
			wantToast: "toast-success", wantStored: templateResources{CPU: "1", Memory: "4Gi"},
		},
		{
			name: "clearing both restores the built-in sizing", body: "",
			wantToast: "toast-success", wantStored: templateResources{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, jm := newUploadTestHandler(t)
			labID := completedLab(t, jm, WorkspaceTemplate{
				Name:         "dev",
				Devcontainer: &DevcontainerConfig{Enabled: true},
			})

			rec := postTemplateResources(h, http.MethodPost, labID, "dev", tt.body)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), tt.wantToast)
			if tt.wantMessage != "" {
				assert.Contains(t, rec.Body.String(), tt.wantMessage)
			}
			assert.Equal(t, tt.wantStored, labTemplateResources(t, jm, labID)["dev"])
		})
	}
}

func TestSetTemplateResources_RecordsAudit(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantDetail string
	}{
		{
			name:       "all four set",
			body:       "cpu=500m&memory=1Gi&cpu_limit=1&memory_limit=2Gi",
			wantDetail: "go: cpu=500m memory=1Gi cpu_limit=1 memory_limit=2Gi",
		},
		{
			name:       "blank values read as default",
			body:       "",
			wantDetail: "go: cpu=(default) memory=(default) cpu_limit=(default) memory_limit=(default)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, jm := newUploadTestHandler(t)
			as, err := NewAuditStore(t.TempDir())
			require.NoError(t, err)
			h.SetAuditStore(as)
			labID := completedLab(t, jm, WorkspaceTemplate{Name: "go"})

			rec := postTemplateResources(h, http.MethodPost, labID, "go", tt.body)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			entries := waitForAuditEntry(t, as, "lab.template_resources")
			require.Len(t, entries, 1)
			assert.Equal(t, "admin", entries[0].Role)
			assert.Equal(t, labID, entries[0].LabID)
			assert.Contains(t, entries[0].Detail, "go")
			assert.Equal(t, tt.wantDetail, entries[0].Detail)
		})
	}
}

// A refused request records nothing.
func TestSetTemplateResources_RejectedRecordsNoAudit(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	as, err := NewAuditStore(t.TempDir())
	require.NoError(t, err)
	h.SetAuditStore(as)
	labID := completedLab(t, jm, WorkspaceTemplate{Name: "go"})

	rec := postTemplateResources(h, http.MethodPost, labID, "go", "cpu=abc")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "toast-error")

	// recordAudit is asynchronous, so give a wrongly recorded entry time to land.
	time.Sleep(50 * time.Millisecond)
	entries, err := as.Recent(0)
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotEqual(t, "lab.template_resources", e.Action)
	}
}

// The handler saves off the response's critical path; the new size must still
// land on disk so it survives a restart.
func TestSetTemplateResources_PersistsAsynchronously(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	jm := NewJobManager(dataDir)
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	labID := completedLab(t, jm, WorkspaceTemplate{Name: "go"}, WorkspaceTemplate{Name: "python"})

	rec := postTemplateResources(h, http.MethodPost, labID, "go", "cpu=500m&memory=1Gi&cpu_limit=1&memory_limit=2Gi")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	jobFile := filepath.Join(dataDir, "jobs", labID+".json")
	deadline := time.Now().Add(2 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(jobFile)
		if err == nil {
			var persisted struct {
				Config struct {
					WorkspaceTemplates []struct {
						Name        string `json:"name"`
						CPU         string `json:"cpu"`
						Memory      string `json:"memory"`
						CPULimit    string `json:"cpu_limit"`
						MemoryLimit string `json:"memory_limit"`
					} `json:"workspace_templates"`
				} `json:"config"`
			}
			if json.Unmarshal(data, &persisted) == nil {
				for _, tmpl := range persisted.Config.WorkspaceTemplates {
					if tmpl.Name == "go" && tmpl.CPU == "500m" && tmpl.Memory == "1Gi" && tmpl.CPULimit == "1" && tmpl.MemoryLimit == "2Gi" {
						return // the async save landed
					}
				}
			}
		} else {
			lastErr = err
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job file never reflected the new template size within the deadline (last read error: %v)", lastErr)
}
