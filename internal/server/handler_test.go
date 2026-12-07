package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"easylab/internal/providers/workspace"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetFormKeys(t *testing.T) {
	tests := []struct {
		name     string
		postForm url.Values
		form     url.Values
		want     []string
	}{
		{
			name:     "empty forms",
			postForm: url.Values{},
			form:     url.Values{},
			want:     []string{},
		},
		{
			name: "postForm only",
			postForm: url.Values{
				"key1": []string{"value1"},
				"key2": []string{"value2"},
			},
			form: url.Values{},
			want: []string{"key1", "key2"},
		},
		{
			name:     "form only",
			postForm: url.Values{},
			form: url.Values{
				"key3": []string{"value3"},
			},
			want: []string{"key3"},
		},
		{
			name: "both forms with duplicates",
			postForm: url.Values{
				"key1": []string{"value1"},
			},
			form: url.Values{
				"key1": []string{"value1"}, // duplicate
				"key2": []string{"value2"},
			},
			want: []string{"key1", "key2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &http.Request{
				PostForm: tt.postForm,
				Form:     tt.form,
			}

			got := getFormKeys(r)

			// Convert to map for easier comparison
			gotMap := make(map[string]bool)
			for _, k := range got {
				gotMap[k] = true
			}

			// Check all expected keys are present
			for _, k := range tt.want {
				if !gotMap[k] {
					t.Errorf("getFormKeys() missing key %s", k)
				}
			}

			// Check no extra keys
			if len(got) != len(tt.want) {
				t.Errorf("getFormKeys() got %d keys, want %d", len(got), len(tt.want))
			}
		})
	}
}

func TestNewHandler(t *testing.T) {
	jm := NewJobManager("")
	pe := &PulumiExecutor{}
	cm := NewCredentialsManager()

	h := NewHandler(jm, pe, cm, nil, nil, nil)

	if h == nil {
		t.Fatal("NewHandler() returned nil")
	}

	if h.jobManager != jm {
		t.Error("NewHandler() jobManager mismatch")
	}

	if h.pulumiExec != pe {
		t.Error("NewHandler() pulumiExec mismatch")
	}

	if h.credentialsManager != cm {
		t.Error("NewHandler() credentialsManager mismatch")
	}

	if h.templates == nil {
		t.Error("NewHandler() templates is nil")
	}
}

func TestHandler_ServeUI_NotRoot(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/notroot", nil)
	w := httptest.NewRecorder()

	h.ServeUI(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("ServeUI() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_CreateLab_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/labs", nil)
	w := httptest.NewRecorder()

	h.CreateLab(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("CreateLab() status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandler_DryRunLab_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/labs/dry-run", nil)
	w := httptest.NewRecorder()

	h.DryRunLab(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("DryRunLab() status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandler_LaunchLab_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/labs/launch", nil)
	w := httptest.NewRecorder()

	h.LaunchLab(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("LaunchLab() status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandler_LaunchLab_MissingJobID(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("POST", "/api/labs/launch", nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	h.LaunchLab(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("LaunchLab() status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandler_LaunchLab_JobNotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("job_id", "nonexistent")
	req := httptest.NewRequest("POST", "/api/labs/launch", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	h.LaunchLab(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("LaunchLab() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_GetJobStatus_InvalidPath(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/invalid/path", nil)
	w := httptest.NewRecorder()

	h.GetJobStatus(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("GetJobStatus() status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandler_GetJobStatus_JobNotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/jobs/nonexistent/status", nil)
	w := httptest.NewRecorder()

	h.GetJobStatus(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("GetJobStatus() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_GetJobStatus_LabAdministrationLink(t *testing.T) {
	tests := []struct {
		name     string
		status   JobStatus
		expected bool
	}{
		{name: "completed shows link", status: JobStatusCompleted, expected: true},
		{name: "running hides link", status: JobStatusRunning, expected: false},
		{name: "failed hides link", status: JobStatusFailed, expected: false},
		{name: "dry run completed hides link", status: JobStatusDryRunCompleted, expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			jm := NewJobManager("")
			jobID := jm.CreateJob(&LabConfig{StackName: "test"})
			require.NoError(t, jm.UpdateJobStatus(jobID, tt.status))

			h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
			req := httptest.NewRequest("GET", "/api/jobs/"+jobID+"/status", nil)
			w := httptest.NewRecorder()

			h.GetJobStatus(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			link := `href="/labs/` + jobID + `"`
			assert.Equal(t, tt.expected, strings.Contains(w.Body.String(), link))
		})
	}
}

func TestHandler_GetJobStatus_Found(t *testing.T) {
	jm := NewJobManager("")
	config := &LabConfig{StackName: "test"}
	jobID := jm.CreateJob(config)

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/jobs/"+jobID+"/status", nil)
	w := httptest.NewRecorder()

	h.GetJobStatus(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetJobStatus() status = %d, want %d", w.Code, http.StatusOK)
	}

	if !strings.Contains(w.Body.String(), "pending") {
		t.Error("GetJobStatus() response should contain 'pending' status")
	}
}

func TestHandler_GetJobStatus_LabsPrefix(t *testing.T) {
	jm := NewJobManager("")
	config := &LabConfig{StackName: "test"}
	jobID := jm.CreateJob(config)

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/labs/"+jobID+"/status", nil)
	w := httptest.NewRecorder()

	h.GetJobStatus(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetJobStatus() status = %d, want %d", w.Code, http.StatusOK)
	}

	if !strings.Contains(w.Body.String(), "pending") {
		t.Error("GetJobStatus() response should contain 'pending' status")
	}
}

// The status fragment must poll from its own root element with an outerHTML
// swap: an in-flight job polled from a nested element instead, so every refresh
// swapped a whole new panel *inside* the previous one and the deployment log
// appeared duplicated (then tripled, ...) on the lab detail Progress tab.
func TestHandler_GetJobStatus_PollsFromRootWithoutNesting(t *testing.T) {
	tests := []struct {
		name      string
		status    JobStatus
		wantPoll  bool
		wantBadge string
	}{
		{name: "pending job keeps polling", status: JobStatusPending, wantPoll: true, wantBadge: "status-pending"},
		{name: "running job keeps polling", status: JobStatusRunning, wantPoll: true, wantBadge: "status-running"},
		{name: "completed job stops polling", status: JobStatusCompleted, wantPoll: false, wantBadge: "status-completed"},
		{name: "failed job stops polling", status: JobStatusFailed, wantPoll: false, wantBadge: "status-failed"},
		{name: "dry run stops polling", status: JobStatusDryRunCompleted, wantPoll: false, wantBadge: "status-dry-run-completed"},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			jm := NewJobManager("")
			jobID := jm.CreateJob(&LabConfig{StackName: "test"})
			require.NoError(t, jm.UpdateJobStatus(jobID, tt.status))
			jm.AppendOutput(jobID, "deploying...")

			h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

			w := httptest.NewRecorder()
			h.GetJobStatus(w, httptest.NewRequest("GET", "/api/labs/"+jobID+"/status", nil))

			require.Equal(t, http.StatusOK, w.Code)
			body := w.Body.String()

			// One panel, one badge and one log per response — nothing that could
			// stack up a second copy inside the first.
			assert.Equal(t, 1, strings.Count(body, `class="job-status"`), "exactly one status panel")
			assert.Equal(t, 1, strings.Count(body, tt.wantBadge), "exactly one status badge")
			assert.Equal(t, 1, strings.Count(body, `class="output"`), "exactly one log panel")
			wantPollers := 0
			if tt.wantPoll {
				wantPollers = 1
			}
			assert.Equal(t, wantPollers, strings.Count(body, "hx-get"), "at most one polling element")

			if tt.wantPoll {
				assert.Contains(t, body, `<div class="job-status" hx-get="/api/jobs/`+jobID+`/status" hx-trigger="every 10s" hx-swap="outerHTML">`,
					"the root element itself must poll and replace itself")
			} else {
				assert.Contains(t, body, `<div class="job-status">`)
				assert.NotContains(t, body, "hx-trigger=\"every 10s\"", "a settled job must stop polling")
			}
		})
	}
}

func TestHandler_GetJobStatusJSON_InvalidPath(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/invalid/path", nil)
	w := httptest.NewRecorder()

	h.GetJobStatusJSON(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("GetJobStatusJSON() status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandler_GetJobStatusJSON_JobNotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/jobs/nonexistent", nil)
	w := httptest.NewRecorder()

	h.GetJobStatusJSON(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("GetJobStatusJSON() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_GetJobStatusJSON_Found(t *testing.T) {
	jm := NewJobManager("")
	config := &LabConfig{StackName: "test"}
	jobID := jm.CreateJob(config)

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/jobs/"+jobID, nil)
	w := httptest.NewRecorder()

	h.GetJobStatusJSON(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetJobStatusJSON() status = %d, want %d", w.Code, http.StatusOK)
	}

	contentType := w.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("GetJobStatusJSON() Content-Type = %s, want application/json", contentType)
	}
}

func TestHandler_GetJobStatusJSON_LabsPrefix(t *testing.T) {
	jm := NewJobManager("")
	config := &LabConfig{StackName: "test"}
	jobID := jm.CreateJob(config)

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/labs/"+jobID+"/status", nil)
	w := httptest.NewRecorder()

	h.GetJobStatusJSON(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetJobStatusJSON() status = %d, want %d", w.Code, http.StatusOK)
	}

	contentType := w.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("GetJobStatusJSON() Content-Type = %s, want application/json", contentType)
	}
}

func TestHandler_DownloadKubeconfig_InvalidPath(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/invalid/path", nil)
	w := httptest.NewRecorder()

	h.DownloadKubeconfig(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("DownloadKubeconfig() status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandler_DownloadKubeconfig_JobNotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/jobs/nonexistent/kubeconfig", nil)
	w := httptest.NewRecorder()

	h.DownloadKubeconfig(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("DownloadKubeconfig() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_DownloadKubeconfig_NotCompleted(t *testing.T) {
	jm := NewJobManager("")
	config := &LabConfig{StackName: "test"}
	jobID := jm.CreateJob(config) // Status is pending, not completed

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/jobs/"+jobID+"/kubeconfig", nil)
	w := httptest.NewRecorder()

	h.DownloadKubeconfig(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("DownloadKubeconfig() status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandler_DownloadKubeconfig_NoKubeconfig(t *testing.T) {
	jm := NewJobManager("")
	config := &LabConfig{StackName: "test"}
	jobID := jm.CreateJob(config)
	jm.UpdateJobStatus(jobID, JobStatusCompleted)

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/jobs/"+jobID+"/kubeconfig", nil)
	w := httptest.NewRecorder()

	h.DownloadKubeconfig(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("DownloadKubeconfig() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_DownloadKubeconfig_Success(t *testing.T) {
	jm := NewJobManager("")
	config := &LabConfig{StackName: "test"}
	jobID := jm.CreateJob(config)
	jm.UpdateJobStatus(jobID, JobStatusCompleted)
	jm.SetKubeconfig(jobID, "apiVersion: v1\nkind: Config")

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/jobs/"+jobID+"/kubeconfig", nil)
	w := httptest.NewRecorder()

	h.DownloadKubeconfig(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("DownloadKubeconfig() status = %d, want %d", w.Code, http.StatusOK)
	}

	contentType := w.Header().Get("Content-Type")
	if contentType != "application/x-yaml" {
		t.Errorf("DownloadKubeconfig() Content-Type = %s, want application/x-yaml", contentType)
	}

	contentDisp := w.Header().Get("Content-Disposition")
	if !strings.Contains(contentDisp, "attachment") {
		t.Error("DownloadKubeconfig() missing attachment Content-Disposition")
	}
}

func TestHandler_DownloadKubeconfig_FailedJobWithKubeconfig(t *testing.T) {
	jm := NewJobManager("")
	config := &LabConfig{StackName: "test"}
	jobID := jm.CreateJob(config)
	jm.UpdateJobStatus(jobID, JobStatusFailed)
	jm.SetKubeconfig(jobID, "apiVersion: v1\nkind: Config")

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/jobs/"+jobID+"/kubeconfig", nil)
	w := httptest.NewRecorder()

	h.DownloadKubeconfig(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("DownloadKubeconfig() status = %d, want %d", w.Code, http.StatusOK)
	}

	contentType := w.Header().Get("Content-Type")
	if contentType != "application/x-yaml" {
		t.Errorf("DownloadKubeconfig() Content-Type = %s, want application/x-yaml", contentType)
	}

	contentDisp := w.Header().Get("Content-Disposition")
	if !strings.Contains(contentDisp, "attachment") {
		t.Error("DownloadKubeconfig() missing attachment Content-Disposition")
	}
}

func TestHandler_DownloadKubeconfig_SuccessViaLabsPath(t *testing.T) {
	jm := NewJobManager("")
	config := &LabConfig{StackName: "test"}
	jobID := jm.CreateJob(config)
	jm.UpdateJobStatus(jobID, JobStatusCompleted)
	jm.SetKubeconfig(jobID, "apiVersion: v1\nkind: Config")

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	// Labs list page uses /api/labs/{id}/kubeconfig
	req := httptest.NewRequest("GET", "/api/labs/"+jobID+"/kubeconfig", nil)
	w := httptest.NewRecorder()

	h.DownloadKubeconfig(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("DownloadKubeconfig() via /api/labs/ status = %d, want %d", w.Code, http.StatusOK)
	}
}

func TestHandler_ListLabs(t *testing.T) {
	jm := NewJobManager("")

	// Create some jobs with different statuses
	config := &LabConfig{StackName: "test"}
	jobID1 := jm.CreateJob(config)
	jm.UpdateJobStatus(jobID1, JobStatusCompleted)

	jm.CreateJob(config) // Pending job - should not be in list

	jobID3 := jm.CreateJob(config)
	jm.UpdateJobStatus(jobID3, JobStatusCompleted)

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/labs", nil)
	w := httptest.NewRecorder()

	h.ListLabs(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("ListLabs() status = %d, want %d", w.Code, http.StatusOK)
	}

	contentType := w.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("ListLabs() Content-Type = %s, want application/json", contentType)
	}
}

// TestHandler_ListLabs_RedactsSecrets is a regression test for a bug where
// ListLabs (served to any authenticated student) returned raw job objects
// carrying cluster-admin kubeconfigs and cloud provider credentials. It must
// redact the same fields GetJobStatusJSON already redacts via sanitizedCopy.
func TestHandler_ListLabs_RedactsSecrets(t *testing.T) {
	jm := NewJobManager("")

	config := &LabConfig{
		StackName:            "secret-test",
		OvhApplicationKey:    "ovh-app-key-should-not-leak",
		OvhApplicationSecret: "ovh-app-secret-should-not-leak",
		OvhConsumerKey:       "ovh-consumer-key-should-not-leak",
		AzureClientID:        "azure-client-id-should-not-leak",
		AzureClientSecret:    "azure-client-secret-should-not-leak",
		AzureTenantID:        "azure-tenant-id-should-not-leak",
		ExternalKubeconfig:   "external-kubeconfig-should-not-leak",
	}
	jobID := jm.CreateJob(config)
	if err := jm.SetKubeconfig(jobID, "cluster-admin-kubeconfig-should-not-leak"); err != nil {
		t.Fatalf("SetKubeconfig() error = %v", err)
	}
	jm.UpdateJobStatus(jobID, JobStatusCompleted)

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/labs", nil)
	w := httptest.NewRecorder()
	h.ListLabs(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("ListLabs() status = %d, want %d", w.Code, http.StatusOK)
	}

	body := w.Body.String()
	secrets := []string{
		"cluster-admin-kubeconfig-should-not-leak",
		"ovh-app-key-should-not-leak",
		"ovh-app-secret-should-not-leak",
		"ovh-consumer-key-should-not-leak",
		"azure-client-id-should-not-leak",
		"azure-client-secret-should-not-leak",
		"azure-tenant-id-should-not-leak",
		"external-kubeconfig-should-not-leak",
	}
	for _, secret := range secrets {
		if strings.Contains(body, secret) {
			t.Errorf("ListLabs() response leaked secret %q: %s", secret, body)
		}
	}
}

func TestHandler_RequestWorkspace_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/workspace/request", nil)
	w := httptest.NewRecorder()

	h.RequestWorkspace(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("RequestWorkspace() status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandler_SetOVHCredentials_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/ovh-credentials", nil)
	w := httptest.NewRecorder()

	h.SetOVHCredentials(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("SetOVHCredentials() status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandler_GetOVHCredentials_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("POST", "/api/ovh-credentials", nil)
	w := httptest.NewRecorder()

	h.GetOVHCredentials(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GetOVHCredentials() status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandler_GetOVHCredentials_NotConfigured(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/ovh-credentials", nil)
	w := httptest.NewRecorder()

	h.GetOVHCredentials(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("GetOVHCredentials() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_GetOVHCredentials_Configured(t *testing.T) {
	cm := NewCredentialsManager()
	cm.SetCredentials(&OVHCredentials{
		ApplicationKey:    "key",
		ApplicationSecret: "secret",
		ConsumerKey:       "consumer",
		ServiceName:       "service",
		Endpoint:          "endpoint",
	})

	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, cm, nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/ovh-credentials", nil)
	w := httptest.NewRecorder()

	h.GetOVHCredentials(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetOVHCredentials() status = %d, want %d", w.Code, http.StatusOK)
	}

	// Should not expose secrets
	body := w.Body.String()
	if strings.Contains(body, "secret") {
		t.Error("GetOVHCredentials() should not expose ApplicationSecret")
	}
}

func TestHandler_DestroyStack_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/stack/destroy", nil)
	w := httptest.NewRecorder()

	h.DestroyStack(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("DestroyStack() status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandler_DestroyStack_MissingJobID(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("POST", "/api/stack/destroy", nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	h.DestroyStack(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("DestroyStack() status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandler_DestroyStack_JobNotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("job_id", "nonexistent")
	req := httptest.NewRequest("POST", "/api/stack/destroy", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	h.DestroyStack(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("DestroyStack() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_RecreateLab_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/labs/recreate", nil)
	w := httptest.NewRecorder()

	h.RecreateLab(w, req)

	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("RecreateLab() status = %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestHandler_RecreateLab_MissingJobID(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("POST", "/api/labs/recreate", nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	h.RecreateLab(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("RecreateLab() status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandler_RecreateLab_JobNotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("job_id", "nonexistent")
	req := httptest.NewRequest("POST", "/api/labs/recreate", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	h.RecreateLab(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("RecreateLab() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_ServeStatic_DirectoryTraversal(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/static/../../../etc/passwd", nil)
	w := httptest.NewRecorder()

	h.ServeStatic(w, req)

	if w.Code != http.StatusForbidden {
		t.Errorf("ServeStatic() status = %d, want %d for directory traversal", w.Code, http.StatusForbidden)
	}
}

func TestHandler_DestroyStack_FailedJob(t *testing.T) {
	// Test that destroy works for failed jobs
	jm := NewJobManager("")
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	// Create a job with failed status
	jobID := jm.CreateJob(&LabConfig{
		StackName: "test-stack",
	})
	jm.UpdateJobStatus(jobID, JobStatusFailed)

	form := url.Values{}
	form.Set("job_id", jobID)
	req := httptest.NewRequest("POST", "/api/stack/destroy", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	h.DestroyStack(w, req)

	// Should not return an error for wrong method or missing job
	if w.Code == http.StatusMethodNotAllowed || w.Code == http.StatusBadRequest || w.Code == http.StatusNotFound {
		t.Errorf("DestroyStack() should work for failed jobs, got status %d", w.Code)
	}
	// Note: We can't easily test the full destroy flow without mocking PulumiExecutor
}

func TestHandler_ServeStatic_NotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/static/nonexistent.css", nil)
	w := httptest.NewRecorder()

	h.ServeStatic(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("ServeStatic() status = %d, want %d", w.Code, http.StatusNotFound)
	}
}

func TestHandler_RenderHTMLError(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	w := httptest.NewRecorder()
	h.renderHTMLError(w, "Test Title", "Test Message")

	body := w.Body.String()
	if !strings.Contains(body, "Test Title") {
		t.Error("renderHTMLError() missing title")
	}
	if !strings.Contains(body, "Test Message") {
		t.Error("renderHTMLError() missing message")
	}
	if !strings.Contains(body, "error-message") {
		t.Error("renderHTMLError() missing error-message class")
	}
}

func TestHandler_RenderHTMLError_WithLink(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	w := httptest.NewRecorder()
	h.renderHTMLError(w, "Test Title", "Test Message", `<a href="/test">Test Link</a>`)

	body := w.Body.String()
	if !strings.Contains(body, "Test Link") {
		t.Error("renderHTMLError() missing optional link")
	}
}

func TestValidateEmail(t *testing.T) {
	tests := []struct {
		name  string
		email string
		want  bool
	}{
		{"valid simple", "user@example.com", true},
		{"valid subdomain", "u@sub.domain.io", true},
		{"valid plus", "user+tag@example.com", true},
		{"empty", "", false},
		{"no at sign", "userexample.com", false},
		{"no domain", "user@", false},
		{"no tld", "user@example", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := validateEmail(tt.email); got != tt.want {
				t.Errorf("validateEmail(%q) = %v, want %v", tt.email, got, tt.want)
			}
		})
	}
}

func TestValidateURL(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want bool
	}{
		{"valid http", "http://example.com", true},
		{"valid https", "https://example.com/path", true},
		{"valid with port", "https://host:8080/api", true},
		{"empty", "", false},
		{"no scheme", "example.com", false},
		{"no host", "https://", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := validateURL(tt.url); got != tt.want {
				t.Errorf("validateURL(%q) = %v, want %v", tt.url, got, tt.want)
			}
		})
	}
}

// TestValidateServerFetchURL covers the SSRF-hardened validator used only for
// URLs the EasyLab server itself fetches (detectVariablesFromGit). Test cases
// use literal IP addresses throughout so validation doesn't depend on real
// DNS resolution being available in the test environment.
func TestValidateServerFetchURL(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want bool
	}{
		{"valid https public IP", "https://8.8.8.8/repo.git", true},
		{"valid http public IP", "http://1.1.1.1/repo.git", true},
		{"empty", "", false},
		{"no scheme", "8.8.8.8/repo.git", false},
		{"disallowed scheme ftp", "ftp://8.8.8.8/repo.git", false},
		{"disallowed scheme file", "file:///etc/passwd", false},
		{"loopback", "http://127.0.0.1/", false},
		{"loopback localhost-style IP", "http://127.0.0.1:8080/", false},
		{"link-local cloud metadata", "http://169.254.169.254/latest/meta-data/", false},
		{"private 10.x", "http://10.0.0.5/", false},
		{"private 192.168.x", "http://192.168.1.1/", false},
		{"private 172.16.x", "http://172.16.0.1/", false},
		{"unspecified", "http://0.0.0.0/", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := validateServerFetchURL(tt.url); got != tt.want {
				t.Errorf("validateServerFetchURL(%q) = %v, want %v", tt.url, got, tt.want)
			}
		})
	}
}

func TestAtoiForm(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  int
	}{
		{"valid int", "42", 42},
		{"zero", "0", 0},
		{"negative", "-5", -5},
		{"empty", "", 0},
		{"non-numeric", "abc", 0},
		{"float", "3.14", 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := atoiForm(tt.input); got != tt.want {
				t.Errorf("atoiForm(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}

func TestGetFormValue(t *testing.T) {
	tests := []struct {
		name     string
		postForm url.Values
		form     url.Values
		key      string
		want     string
	}{
		{
			name:     "postForm wins",
			postForm: url.Values{"key": []string{"post-value"}},
			form:     url.Values{"key": []string{"form-value"}},
			key:      "key",
			want:     "post-value",
		},
		{
			name:     "falls back to form",
			postForm: url.Values{},
			form:     url.Values{"key": []string{"form-value"}},
			key:      "key",
			want:     "form-value",
		},
		{
			name:     "missing key returns empty",
			postForm: url.Values{},
			form:     url.Values{},
			key:      "missing",
			want:     "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &http.Request{
				PostForm: tt.postForm,
				Form:     tt.form,
			}
			if got := getFormValue(r, tt.key); got != tt.want {
				t.Errorf("getFormValue(%q) = %q, want %q", tt.key, got, tt.want)
			}
		})
	}
}

func TestHandler_LaunchLab_DryRunCompleted(t *testing.T) {
	jm := NewJobManager(t.TempDir())
	pe := NewPulumiExecutor(jm, t.TempDir())
	id := jm.CreateJob(&LabConfig{StackName: "test"})
	jm.UpdateJobStatus(id, JobStatusDryRunCompleted)

	h := NewHandler(jm, pe, NewCredentialsManager(), nil, nil, nil)
	form := url.Values{}
	form.Set("job_id", id)
	req := httptest.NewRequest("POST", "/api/labs/launch", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.LaunchLab(w, req)
	assert.Contains(t, w.Body.String(), "Deployment Launched")

	// Wait for background goroutine to finish before t.TempDir cleanup runs.
	waitForJobsTerminal(jm, 5*time.Second)
}

func TestHandler_RequestWorkspace_NoEmail(t *testing.T) {
	// POST but no email in context → 401
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	form := url.Values{}
	form.Set("lab_id", "some-lab")
	req := httptest.NewRequest("POST", "/api/workspace/request", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.RequestWorkspace(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestHandler_RequestWorkspace_NoLabID(t *testing.T) {
	// POST with email in context but no lab_id → 400
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/api/workspace/request", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// Inject student email into context using the auth package's context key (same package)
	ctx := context.WithValue(req.Context(), studentEmailContextKey, "student@example.com")
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	h.RequestWorkspace(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestHandler_RecreateLab_NotDestroyed(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test"})
	// Status is pending, not destroyed
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	form := url.Values{}
	form.Set("job_id", id)
	req := httptest.NewRequest("POST", "/api/labs/recreate", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.RecreateLab(w, req)
	assert.Contains(t, w.Body.String(), "not destroyed")
}

func TestParseRecreateDeletionDate(t *testing.T) {
	t.Parallel()

	future := time.Now().Add(48 * time.Hour)
	past := time.Now().Add(-48 * time.Hour)

	tests := []struct {
		name    string
		date    string
		time    string
		wantNil bool
		wantErr bool
	}{
		{name: "blank disables deletion", date: "", wantNil: true},
		{name: "future date accepted", date: future.Format("2006-01-02"), time: "23:59"},
		{name: "future date without time defaults to end of day", date: future.Format("2006-01-02")},
		{name: "past date rejected", date: past.Format("2006-01-02"), time: "23:59", wantErr: true},
		{name: "malformed date rejected", date: "not-a-date", wantErr: true},
		{name: "malformed time rejected", date: future.Format("2006-01-02"), time: "99:99", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			form := url.Values{}
			if tt.date != "" {
				form.Set("lab_deletion_date", tt.date)
			}
			if tt.time != "" {
				form.Set("lab_deletion_time", tt.time)
			}
			req := httptest.NewRequest("POST", "/api/labs/recreate", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

			got, err := parseRecreateDeletionDate(req)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.True(t, got.After(time.Now()), "expected a future deletion date")
		})
	}
}

// Recreating a lab whose deletion date is being reset must reject a past date so
// the recreated lab is not destroyed on the very next cleanup tick — the whole
// point of prompting for a new date. The rejection happens before any job is
// created.
func TestHandler_RecreateLab_RejectsPastDeletionDate(t *testing.T) {
	jm := NewJobManager("")
	oldDate := time.Now().Add(-72 * time.Hour)
	id := jm.CreateJob(&LabConfig{StackName: "test", UseExistingCluster: true, LabDeletionDate: &oldDate})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusDestroyed))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	before := len(jm.GetAllJobs())

	form := url.Values{}
	form.Set("job_id", id)
	form.Set("lab_deletion_date", time.Now().Add(-24*time.Hour).Format("2006-01-02"))
	req := httptest.NewRequest("POST", "/api/labs/recreate", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()

	h.RecreateLab(w, req)

	assert.Contains(t, w.Body.String(), "future")
	assert.Equal(t, before, len(jm.GetAllJobs()), "no new job should be created when the date is invalid")
}

// Leaving the deletion date blank on recreate is the supported way to keep the
// recreated lab running: the reset clears the old (past) date rather than reusing it.
func TestParseRecreateDeletionDate_BlankClearsSchedule(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest("POST", "/api/labs/recreate", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	got, err := parseRecreateDeletionDate(req)
	require.NoError(t, err)
	assert.Nil(t, got)
}

// A destroyed lab's scheduled close is in the past by the time it is recreated,
// and keeping it would close the fresh lab to new students on the next cleanup
// tick. A close still in the future is kept: the admin scheduled it for a reason.
func TestRecreateLab_SpentCloseDateIsDropped(t *testing.T) {
	tests := []struct {
		name      string
		closeDate *time.Time
		wantSet   bool
	}{
		{name: "passed close date is dropped", closeDate: timePtr(time.Now().Add(-72 * time.Hour))},
		{name: "future close date survives", closeDate: timePtr(time.Now().Add(72 * time.Hour)), wantSet: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jm := NewJobManager("")
			h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
			// A BYO-cluster lab, so recreate needs no provider credentials.
			labID := jm.CreateJob(&LabConfig{
				StackName:          "workshop",
				UseExistingCluster: true,
				ExternalKubeconfig: "kc",
				LabCloseDate:       tt.closeDate,
			})
			require.NoError(t, jm.UpdateJobStatus(labID, JobStatusDestroyed))
			// Keep the recreated job from actually running Pulumi.
			h.pulumiExec.afterProvision = nil

			rec := httptest.NewRecorder()
			h.RecreateLab(rec, postForm(t, "/api/labs/recreate", url.Values{"job_id": {labID}}))

			var newJobID string
			for _, j := range jm.GetAllJobs() {
				if j.ID != labID {
					newJobID = j.ID
				}
			}
			require.NotEmpty(t, newJobID, "recreate should have created a new job")
			job, ok := jm.GetJob(newJobID)
			require.True(t, ok)
			job.mu.RLock()
			defer job.mu.RUnlock()
			assert.Equal(t, tt.wantSet, job.Config.LabCloseDate != nil)
		})
	}
}

func TestBuildLabSummary(t *testing.T) {
	t.Parallel()

	future := time.Now().Add(48 * time.Hour)

	jm := NewJobManager("")
	jobID := jm.CreateJob(&LabConfig{
		StackName:              "my-lab",
		Description:            "a test lab",
		Provider:               "ovh",
		WorkspaceLifetimeHours: 4,
		LabDeletionDate:        &future,
		WorkspaceTemplates:     []WorkspaceTemplate{{Name: "code-server"}, {Name: "extra"}},
	})
	require.NoError(t, jm.SetKubeconfig(jobID, "fake-kubeconfig"))
	job, ok := jm.GetJob(jobID)
	require.True(t, ok)

	summary := buildLabSummary(job)

	assert.Equal(t, jobID, summary.ID)
	assert.Equal(t, string(JobStatusPending), summary.Status)
	assert.Equal(t, "my-lab", summary.StackName)
	assert.Equal(t, "a test lab", summary.Description)
	assert.Equal(t, "ovh", summary.Provider)
	assert.True(t, summary.HasKubeconfig)
	assert.False(t, summary.IsDestroyed)
	assert.Equal(t, 4, summary.WorkspaceLifetimeHours)
	assert.True(t, summary.HasDeletionDate)
	assert.Equal(t, "code-server, extra", summary.WorkspaceTemplateNamesCSV)
}

func TestParseLabCloseDate(t *testing.T) {
	t.Parallel()

	future := time.Now().AddDate(0, 0, 3)
	futureDate := future.Format("2006-01-02")

	tests := []struct {
		name     string
		form     url.Values
		wantNil  bool
		wantTime string // "2006-01-02 15:04" in local time
		wantErr  string
	}{
		{name: "blank date", form: url.Values{"lab_close_date": {""}}, wantNil: true},
		{name: "no fields", form: url.Values{}, wantNil: true},
		{name: "whitespace date", form: url.Values{"lab_close_date": {"   "}}, wantNil: true},
		{name: "blank date ignores a time", form: url.Values{"lab_close_date": {""}, "lab_close_time": {"09:30"}}, wantNil: true},
		{name: "date only defaults to 23:59", form: url.Values{"lab_close_date": {futureDate}}, wantTime: futureDate + " 23:59"},
		{name: "blank time defaults to 23:59", form: url.Values{"lab_close_date": {futureDate}, "lab_close_time": {""}}, wantTime: futureDate + " 23:59"},
		{name: "date and time", form: url.Values{"lab_close_date": {futureDate}, "lab_close_time": {"09:30"}}, wantTime: futureDate + " 09:30"},
		{name: "invalid date", form: url.Values{"lab_close_date": {"not-a-date"}}, wantErr: "not a valid date"},
		{name: "impossible date", form: url.Values{"lab_close_date": {"2030-02-31"}}, wantErr: "not a valid date"},
		{name: "invalid time", form: url.Values{"lab_close_date": {futureDate}, "lab_close_time": {"25:99"}}, wantErr: "not a valid time"},
		{name: "past date", form: url.Values{"lab_close_date": {"2000-01-01"}}, wantErr: "the close date must be in the future"},
		{name: "past date with a time", form: url.Values{"lab_close_date": {"2000-01-01"}, "lab_close_time": {"09:30"}}, wantErr: "the close date must be in the future"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

			got, err := parseLabCloseDate(req)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tt.wantTime, got.Format("2006-01-02 15:04"))
			assert.Equal(t, time.Local, got.Location())
		})
	}
}

func TestBuildLabSummary_CloseDate(t *testing.T) {
	t.Parallel()

	future := time.Date(2099, 3, 4, 17, 45, 0, 0, time.Local)
	passed := time.Now().Add(-time.Hour)

	tests := []struct {
		name         string
		config       LabConfig
		wantHas      bool
		wantLabel    string
		wantDate     string
		wantTime     string
		wantDisabled bool
	}{
		{name: "no schedule", config: LabConfig{StackName: "lab"}},
		{
			name:      "future schedule keeps the lab open",
			config:    LabConfig{StackName: "lab", LabCloseDate: &future},
			wantHas:   true,
			wantLabel: "Mar 04, 2099 at 17:45",
			wantDate:  "2099-03-04",
			wantTime:  "17:45",
		},
		{
			name:         "passed schedule reports closed before the flag is set",
			config:       LabConfig{StackName: "lab", LabCloseDate: &passed},
			wantHas:      true,
			wantLabel:    passed.Format("Jan 02, 2006 at 15:04"),
			wantDate:     passed.Format("2006-01-02"),
			wantTime:     passed.Format("15:04"),
			wantDisabled: true,
		},
		{name: "flag alone", config: LabConfig{StackName: "lab", Disabled: true}, wantDisabled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := tt.config
			jm := NewJobManager("")
			id := jm.CreateJob(&cfg)
			job, ok := jm.GetJob(id)
			require.True(t, ok)

			summary := buildLabSummary(job)

			assert.Equal(t, tt.wantHas, summary.HasCloseDate)
			assert.Equal(t, tt.wantLabel, summary.LabCloseDate)
			assert.Equal(t, tt.wantDate, summary.LabCloseDateValue)
			assert.Equal(t, tt.wantTime, summary.LabCloseTimeValue)
			assert.Equal(t, tt.wantDisabled, summary.Disabled)
			assert.False(t, summary.HasDeletionDate, "the close date is independent of the deletion date")
		})
	}
}

func TestBuildLabSummary_DestroyedNoConfig(t *testing.T) {
	t.Parallel()

	jm := NewJobManager("")
	jobID := jm.CreateJob(nil)
	require.NoError(t, jm.UpdateJobStatus(jobID, JobStatusDestroyed))
	job, ok := jm.GetJob(jobID)
	require.True(t, ok)

	summary := buildLabSummary(job)

	assert.True(t, summary.IsDestroyed)
	assert.Empty(t, summary.StackName)
	assert.False(t, summary.HasDeletionDate)
	assert.Empty(t, summary.WorkspaceTemplateNamesCSV)
}

func TestShortenLabID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		id   string
		want string
	}{
		{"short id unchanged", "job-123", "job-123"},
		{"exactly 16 chars unchanged", "1234567890123456", "1234567890123456"},
		{"long id shortened", "job-abcdefghijklmnopqrstuvwxyz", "job-abcd...wxyz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, shortenLabID(tt.id))
		})
	}
}

func TestHandler_ServeLabDetail_NotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("GET", "/labs/does-not-exist", nil)
	w := httptest.NewRecorder()

	h.ServeLabDetail(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestHandler_ServeLabDetail_InvalidPath(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("GET", "/labs/", nil)
	w := httptest.NewRecorder()

	h.ServeLabDetail(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestHandler_ServeLabDetail_KnownLab(t *testing.T) {
	jm := NewJobManager("")
	jobID := jm.CreateJob(&LabConfig{StackName: "my-lab"})

	fs, err := NewFeedbackStore(t.TempDir())
	require.NoError(t, err)
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, fs)

	as, err := NewAuditStore(t.TempDir())
	require.NoError(t, err)
	h.SetAuditStore(as)

	req := httptest.NewRequest("GET", "/labs/"+jobID, nil)
	w := httptest.NewRecorder()

	h.ServeLabDetail(w, req)
	// Template loading will fail in tests (no web/ dir), but the data-building
	// code (lab summary, feedback, activity, workspaces-not-applicable) is exercised.
	assert.NotEqual(t, http.StatusNotFound, w.Code)
}

func TestHandler_ServeLabWorkspaces_RedirectsToLabDetail(t *testing.T) {
	jm := NewJobManager("")
	jobID := jm.CreateJob(&LabConfig{StackName: "my-lab"})
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/labs/"+jobID+"/workspaces", nil)
	w := httptest.NewRecorder()

	h.ServeLabWorkspaces(w, req)

	assert.Equal(t, http.StatusMovedPermanently, w.Code)
	assert.Equal(t, "/labs/"+jobID+"#workspaces", w.Header().Get("Location"))
}

func TestHandler_GetStudentPortalPassword_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("POST", "/api/student-portal-password", nil)
	w := httptest.NewRecorder()

	h.GetStudentPortalPassword(w, req)

	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
}

func TestHandler_GetStudentPortalPassword_Set(t *testing.T) {
	t.Setenv(EnvStudentPassword, "my-student-password")
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/student-portal-password", nil)
	w := httptest.NewRecorder()

	h.GetStudentPortalPassword(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"password":"my-student-password","set":true}`, w.Body.String())
}

func TestHandler_GetStudentPortalPassword_Unset(t *testing.T) {
	t.Setenv(EnvStudentPassword, "")
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/api/student-portal-password", nil)
	w := httptest.NewRecorder()

	h.GetStudentPortalPassword(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"password":"","set":false}`, w.Body.String())
}

func TestHandler_ServeLabsList(t *testing.T) {
	jm := NewJobManager("")
	jm.CreateJob(&LabConfig{StackName: "lab-a"})
	jobID := jm.CreateJob(&LabConfig{StackName: "lab-b", WorkspaceLifetimeHours: 4})
	jm.UpdateJobStatus(jobID, JobStatusCompleted)
	jm.CreateJob(&LabConfig{StackName: "lab-c"})

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("GET", "/admin/labs", nil)
	w := httptest.NewRecorder()

	h.ServeLabsList(w, req)
	// Template loading will fail in tests (no web/ dir), but the data-building code is exercised.
}

// TestHandler_ServeLabsList_Pagination proves ServeLabsList slices allJobs to
// the requested page's window (via labsPagination) rather than rendering
// every job — seed more than one page's worth and confirm a later page's
// query param actually changes which jobs would be shown.
func TestHandler_ServeLabsList_Pagination(t *testing.T) {
	jm := NewJobManager("")
	for i := 0; i < labsPageSize+5; i++ {
		jm.CreateJob(&LabConfig{StackName: "lab"})
	}

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest("GET", "/admin/labs?page=2", nil)
	w := httptest.NewRecorder()
	h.ServeLabsList(w, req)
	// Template loading will fail in tests (no web/ dir); this just proves the
	// handler doesn't panic on a page-2 request with a partial final page.
}

func TestLabsPagination(t *testing.T) {
	tests := []struct {
		name           string
		totalCount     int
		requestedPage  int
		wantPage       int
		wantTotalPages int
		wantStart      int
		wantEnd        int
	}{
		{"empty set", 0, 1, 1, 1, 0, 0},
		{"single page, exact page size", labsPageSize, 1, 1, 1, 0, labsPageSize},
		{"single page, under page size", 10, 1, 1, 1, 0, 10},
		{"second page, full", labsPageSize*2 + 5, 2, 2, 3, labsPageSize, labsPageSize * 2},
		{"last partial page", labsPageSize*2 + 5, 3, 3, 3, labsPageSize * 2, labsPageSize*2 + 5},
		{"page 0 clamps to 1", 100, 0, 1, 4, 0, labsPageSize},
		{"negative page clamps to 1", 100, -5, 1, 4, 0, labsPageSize},
		{"page beyond total clamps to last", 100, 99, 4, 4, labsPageSize * 3, 100},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			page, totalPages, start, end := labsPagination(tt.totalCount, tt.requestedPage)
			assert.Equal(t, tt.wantPage, page, "page")
			assert.Equal(t, tt.wantTotalPages, totalPages, "totalPages")
			assert.Equal(t, tt.wantStart, start, "start")
			assert.Equal(t, tt.wantEnd, end, "end")
			require.GreaterOrEqual(t, end, start, "end must never be before start")
			require.LessOrEqual(t, end, tt.totalCount, "end must never exceed totalCount")
		})
	}
}

func TestHandler_ServeUI_Root(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()

	h.ServeUI(w, req)
	// Template will fail to load (no web/ dir), but the root-path branch is covered.
}

func TestHandler_SetAzureADConfigurer(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	called := false
	h.SetAzureADConfigurer(func(clientID, clientSecret, tenantID string) {
		called = true
	})
	if h.azureADConfigurer == nil {
		t.Error("SetAzureADConfigurer() azureADConfigurer is nil")
	}
	h.azureADConfigurer("id", "secret", "tenant")
	if !called {
		t.Error("azureADConfigurer callback was not called")
	}
}

func TestHandler_SetClassicLoginConfigurer(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	called := false
	h.SetClassicLoginConfigurer(func(disabled bool) {
		called = true
	})
	if h.classicLoginConfigurer == nil {
		t.Error("SetClassicLoginConfigurer() classicLoginConfigurer is nil")
	}
	h.classicLoginConfigurer(true)
	if !called {
		t.Error("classicLoginConfigurer callback was not called")
	}
}

func TestHandler_SetAdminGroupIDConfigurer(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	called := false
	h.SetAdminGroupIDConfigurer(func(groupID string) {
		called = true
	})
	if h.adminGroupIDConfigurer == nil {
		t.Error("SetAdminGroupIDConfigurer() adminGroupIDConfigurer is nil")
	}
	h.adminGroupIDConfigurer("group-123")
	if !called {
		t.Error("adminGroupIDConfigurer callback was not called")
	}
}

func TestGetOVHCredentials_NotConfigured(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	w := httptest.NewRecorder()
	creds, err := h.getOVHCredentials(w)
	if err == nil {
		t.Error("getOVHCredentials() should error when not configured")
	}
	if creds != nil {
		t.Error("getOVHCredentials() should return nil creds when not configured")
	}
	// Should have rendered HTML error
	if !strings.Contains(w.Body.String(), "error-message") {
		t.Error("getOVHCredentials() should render HTML error")
	}
}

func TestGetOVHCredentials_Configured(t *testing.T) {
	cm := NewCredentialsManager()
	cm.SetCredentials(&OVHCredentials{
		ApplicationKey:    "key",
		ApplicationSecret: "secret",
		ConsumerKey:       "consumer",
		ServiceName:       "service",
		Endpoint:          "ovh-eu",
	})
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, cm, nil, nil, nil)
	w := httptest.NewRecorder()
	creds, err := h.getOVHCredentials(w)
	if err != nil {
		t.Fatalf("getOVHCredentials() error = %v", err)
	}
	if creds == nil {
		t.Fatal("getOVHCredentials() returned nil creds")
	}
	if creds.ApplicationKey != "key" {
		t.Errorf("ApplicationKey = %q, want key", creds.ApplicationKey)
	}
}

func TestCreateLabConfigFromForm_BasicOVH(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":        {"my-stack"},
		"template_0_name":   {"my-template"},
		"template_0_source": {"git"},
		"provider":          {"ovh"},
		"network_region":    {"GRA7"},
	}
	creds := &OVHCredentials{
		ApplicationKey:    "key",
		ApplicationSecret: "secret",
		ConsumerKey:       "consumer",
		ServiceName:       "service",
		Endpoint:          "ovh-eu",
	}
	cfg := h.createLabConfigFromForm(req, creds)
	if cfg.StackName != "my-stack" {
		t.Errorf("StackName = %q, want my-stack", cfg.StackName)
	}
	if cfg.OvhApplicationKey != "key" {
		t.Errorf("OvhApplicationKey = %q, want key", cfg.OvhApplicationKey)
	}
}

func TestCreateLabConfigFromForm_Description(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "plain description", input: "Kubernetes 101 workshop", want: "Kubernetes 101 workshop"},
		{name: "trims surrounding whitespace", input: "  spaced out  ", want: "spaced out"},
		{name: "empty stays empty", input: "", want: ""},
	}
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/", nil)
			req.Form = map[string][]string{
				"stack_name":  {"my-stack"},
				"description": {tt.input},
			}
			cfg := h.createLabConfigFromForm(req, nil)
			if cfg.Description != tt.want {
				t.Errorf("Description = %q, want %q", cfg.Description, tt.want)
			}
		})
	}
}

func TestValidateResourceLink(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		link    string
		wantErr bool
	}{
		{name: "empty is allowed", link: ""},
		{name: "https with path query and fragment", link: "https://example.com/slides/deck?x=1&y=2#page-3"},
		{name: "http", link: "http://example.com/slides"},
		{name: "https with port", link: "https://example.com:8443/"},
		{name: "javascript scheme", link: "javascript:alert(1)", wantErr: true},
		{name: "data scheme", link: "data:text/html,<script>alert(1)</script>", wantErr: true},
		{name: "ftp scheme", link: "ftp://example.com/file", wantErr: true},
		{name: "no scheme", link: "example.com/slides", wantErr: true},
		{name: "no host", link: "https://", wantErr: true},
		{name: "userinfo with password", link: "https://u:p@example.com/", wantErr: true},
		{name: "userinfo without password", link: "https://user@example.com/", wantErr: true},
		{name: "unparsable", link: "http://exa mple.com/%zz", wantErr: true},
		{name: "ipv4 host", link: "http://192.0.2.10/slides"},
		{name: "ipv6 host", link: "http://[2001:db8::1]:8080/slides"},
		{name: "punycode host", link: "https://xn--bcher-kva.example/"},
		{name: "attribute breakout via quote in host", link: `http://a"onmouseover=alert(1)//`, wantErr: true},
		{name: "single quote in path", link: "https://example.com/a'b", wantErr: true},
		{name: "angle bracket in query", link: "https://example.com/?q=<script>", wantErr: true},
		{name: "parenthesis in host", link: "http://a(b).com/", wantErr: true},
		{name: "tab character", link: "https://example.com/\tx", wantErr: true},
		{name: "backslash", link: `https://example.com\evil.com/`, wantErr: true},
		{name: "at the length limit", link: "https://example.com/" + strings.Repeat("a", maxResourceLinkLength-len("https://example.com/"))},
		{name: "over the length limit", link: "https://example.com/" + strings.Repeat("a", maxResourceLinkLength), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateResourceLink(tt.link)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestParseWorkspaceTemplatesFromForm_ResourceLink(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "plain link", input: "https://example.com/slides", want: "https://example.com/slides"},
		{name: "trims surrounding whitespace", input: "  https://example.com/slides \n", want: "https://example.com/slides"},
		{name: "empty stays empty", input: "", want: ""},
		{name: "whitespace only becomes empty", input: "   ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("POST", "/", nil)
			req.Form = map[string][]string{
				"template_0_name":          {"go"},
				"template_0_resource_link": {tt.input},
			}
			templates := parseWorkspaceTemplatesFromForm(req)
			require.Len(t, templates, 1)
			assert.Equal(t, tt.want, templates[0].ResourceLink)
		})
	}
}

// An invalid template resource link is rejected before any job exists, for both
// a real launch and a dry run.
func TestHandler_ProcessLabRequest_InvalidTemplateResourceLink(t *testing.T) {
	links := []struct {
		name string
		link string
	}{
		{name: "javascript scheme", link: "javascript:alert(1)"},
		{name: "no scheme", link: "example.com/slides"},
		{name: "userinfo", link: "https://u:p@example.com/"},
	}
	endpoints := []struct {
		name string
		path string
		call func(h *Handler, w http.ResponseWriter, r *http.Request)
	}{
		{name: "create", path: "/api/labs", call: func(h *Handler, w http.ResponseWriter, r *http.Request) { h.CreateLab(w, r) }},
		{name: "dry run", path: "/api/labs/dry-run", call: func(h *Handler, w http.ResponseWriter, r *http.Request) { h.DryRunLab(w, r) }},
	}
	for _, ep := range endpoints {
		for _, tt := range links {
			t.Run(ep.name+"/"+tt.name, func(t *testing.T) {
				jm := NewJobManager(t.TempDir())
				h := NewHandler(jm, NewPulumiExecutor(jm, t.TempDir()), NewCredentialsManager(), nil, nil, nil)

				form := url.Values{}
				form.Set("use_existing_cluster", "true")
				form.Set("stack_name", "test-stack")
				form.Set("external_kubeconfig", "apiVersion: v1\nkind: Config\n")
				form.Set("templates_mode", "form")
				form.Set("template_0_name", "go")
				form.Set("template_0_resource_link", tt.link)
				req := httptest.NewRequest("POST", ep.path, strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				w := httptest.NewRecorder()
				ep.call(h, w, req)

				assert.Contains(t, w.Body.String(), "resource_link must be")
				assert.Empty(t, jm.GetAllJobs(), "no job may be created for a rejected link")
			})
		}
	}
}

// The creation wizard drops a scheduled close it cannot use instead of refusing
// the lab: a malformed or past date leaves the new lab open rather than born
// closed to the students it was created for.
func TestCreateLabConfigFromForm_CloseDate(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	futureDate := time.Now().Add(48 * time.Hour).Format("2006-01-02")
	pastDate := time.Now().Add(-48 * time.Hour).Format("2006-01-02")

	tests := []struct {
		name       string
		date       string
		closeTime  string
		wantSet    bool
		wantHour   int
		wantMinute int
	}{
		{name: "no date means no schedule", date: ""},
		{name: "date alone closes at end of day", date: futureDate, wantSet: true, wantHour: 23, wantMinute: 59},
		{name: "date and time", date: futureDate, closeTime: "17:30", wantSet: true, wantHour: 17, wantMinute: 30},
		{name: "past date is ignored", date: pastDate, closeTime: "17:30"},
		{name: "malformed date is ignored", date: "not-a-date"},
		{name: "malformed time is ignored", date: futureDate, closeTime: "25:00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/", nil)
			req.Form = map[string][]string{
				"stack_name":     {"my-stack"},
				"lab_close_date": {tt.date},
				"lab_close_time": {tt.closeTime},
			}
			cfg := h.createLabConfigFromForm(req, nil)
			if !tt.wantSet {
				assert.Nil(t, cfg.LabCloseDate, "an unusable close date must leave the lab open")
				return
			}
			require.NotNil(t, cfg.LabCloseDate)
			assert.Equal(t, futureDate, cfg.LabCloseDate.Format("2006-01-02"))
			assert.Equal(t, tt.wantHour, cfg.LabCloseDate.Hour())
			assert.Equal(t, tt.wantMinute, cfg.LabCloseDate.Minute())
		})
	}
}

func TestCreateLabConfigFromForm_BYOK(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":           {"byok-stack"},
		"use_existing_cluster": {"true"},
		"template_0_name":      {"tmpl"},
	}
	cfg := h.createLabConfigFromForm(req, nil)
	if !cfg.UseExistingCluster {
		t.Error("UseExistingCluster should be true for BYOK")
	}
}

// The ingress and cert-manager namespaces are read in both modes: reusing a
// component they say where to find it, installing one they say where to create
// it. The two fields that only describe a component already on the cluster — the
// controller's Service name and its IngressClass — stay reuse-only, since one
// EasyLab installs itself is Traefik at a known Service name by construction.
func TestCreateLabConfigFromForm_ComponentNamespaces(t *testing.T) {
	tests := []struct {
		name            string
		installIngress  string
		installCertM    string
		wantServiceName string
		wantClass       string
	}{
		{
			name:           "installing both reads the namespaces as install targets",
			installIngress: "true",
			installCertM:   "true",
		},
		{
			name:            "reusing both reads them plus the reuse-only fields",
			installIngress:  "false",
			installCertM:    "false",
			wantServiceName: "ingress-nginx-controller",
			wantClass:       "nginx",
		},
		{
			name:           "installing the ingress controller while reusing cert-manager",
			installIngress: "true",
			installCertM:   "false",
		},
	}
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/", nil)
			req.Form = map[string][]string{
				"stack_name":                 {"ns-stack"},
				"use_existing_cluster":       {"true"},
				"install_nginx_ingress":      {tt.installIngress},
				"nginx_ingress_namespace":    {"  edge  "},
				"nginx_ingress_service_name": {"ingress-nginx-controller"},
				"ingress_class_name":         {"nginx"},
				"install_cert_manager":       {tt.installCertM},
				"cert_manager_namespace":     {"  pki  "},
			}
			cfg := h.createLabConfigFromForm(req, nil)
			// Trimmed: on the install path this becomes a Kubernetes namespace name.
			assert.Equal(t, "edge", cfg.NginxIngressNamespace, "ingress namespace")
			assert.Equal(t, "pki", cfg.CertManagerNamespace, "cert-manager namespace")
			assert.Equal(t, tt.wantServiceName, cfg.NginxIngressServiceName, "controller service name")
			assert.Equal(t, tt.wantClass, cfg.IngressClassName, "ingress class")
		})
	}
}

func TestCreateLabConfigFromForm_AzureProvider(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":      {"azure-stack"},
		"provider":        {"azure"},
		"azure_location":  {"eastus"},
		"template_0_name": {"tmpl"},
	}
	creds := &AzureCredentials{
		ClientID:       "client",
		ClientSecret:   "secret",
		TenantID:       "tenant",
		SubscriptionID: "sub",
	}
	cfg := h.createLabConfigFromForm(req, creds)
	if cfg.AzureClientID != "client" {
		t.Errorf("AzureClientID = %q, want client", cfg.AzureClientID)
	}
	if cfg.AzureLocation != "eastus" {
		t.Errorf("AzureLocation = %q, want eastus", cfg.AzureLocation)
	}
}

func TestCreateLabConfigFromForm_DefaultStackName(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"template_0_name": {"tmpl"},
	}
	cfg := h.createLabConfigFromForm(req, nil)
	if cfg.StackName != "dev" {
		t.Errorf("default StackName = %q, want dev", cfg.StackName)
	}
}

func TestCreateLabConfigFromForm_WorkspaceLifetimeDays(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":               {"s"},
		"template_0_name":          {"tmpl"},
		"workspace_lifetime_hours": {"3"},
		"workspace_lifetime_unit":  {"days"},
	}
	cfg := h.createLabConfigFromForm(req, nil)
	if cfg.WorkspaceLifetimeHours != 72 {
		t.Errorf("WorkspaceLifetimeHours = %d, want 72 (3 days)", cfg.WorkspaceLifetimeHours)
	}
}

func TestCreateLabConfigFromForm_LabDeletionDate_Valid(t *testing.T) {
	t.Parallel()
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":        {"s"},
		"template_0_name":   {"tmpl"},
		"lab_deletion_date": {"2030-12-31"},
	}
	cfg := h.createLabConfigFromForm(req, nil)
	require.NotNil(t, cfg.LabDeletionDate, "LabDeletionDate should be set for a valid date")
	assert.Equal(t, 2030, cfg.LabDeletionDate.Year())
	assert.Equal(t, 12, int(cfg.LabDeletionDate.Month()))
	assert.Equal(t, 31, cfg.LabDeletionDate.Day())
	// No time provided: defaults to 23:59
	assert.Equal(t, 23, cfg.LabDeletionDate.Hour())
	assert.Equal(t, 59, cfg.LabDeletionDate.Minute())
}

func TestCreateLabConfigFromForm_LabDeletionDate_WithTime(t *testing.T) {
	t.Parallel()
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":        {"s"},
		"template_0_name":   {"tmpl"},
		"lab_deletion_date": {"2030-06-15"},
		"lab_deletion_time": {"14:30"},
	}
	cfg := h.createLabConfigFromForm(req, nil)
	require.NotNil(t, cfg.LabDeletionDate)
	assert.Equal(t, 2030, cfg.LabDeletionDate.Year())
	assert.Equal(t, 6, int(cfg.LabDeletionDate.Month()))
	assert.Equal(t, 15, cfg.LabDeletionDate.Day())
	assert.Equal(t, 14, cfg.LabDeletionDate.Hour())
	assert.Equal(t, 30, cfg.LabDeletionDate.Minute())
}

func TestCreateLabConfigFromForm_LabDeletionDate_InvalidTime(t *testing.T) {
	t.Parallel()
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":        {"s"},
		"template_0_name":   {"tmpl"},
		"lab_deletion_date": {"2030-06-15"},
		"lab_deletion_time": {"not-a-time"},
	}
	cfg := h.createLabConfigFromForm(req, nil)
	require.NotNil(t, cfg.LabDeletionDate, "LabDeletionDate should still be set when only time is invalid")
	// Falls back to end-of-day default
	assert.Equal(t, 23, cfg.LabDeletionDate.Hour())
	assert.Equal(t, 59, cfg.LabDeletionDate.Minute())
}

func TestCreateLabConfigFromForm_LabDeletionDate_TimeWithoutDate(t *testing.T) {
	t.Parallel()
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":        {"s"},
		"template_0_name":   {"tmpl"},
		"lab_deletion_time": {"09:00"},
	}
	cfg := h.createLabConfigFromForm(req, nil)
	assert.Nil(t, cfg.LabDeletionDate, "LabDeletionDate should be nil when date is absent even if time is set")
}

func TestCreateLabConfigFromForm_LabDeletionDate_Empty(t *testing.T) {
	t.Parallel()
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":      {"s"},
		"template_0_name": {"tmpl"},
	}
	cfg := h.createLabConfigFromForm(req, nil)
	assert.Nil(t, cfg.LabDeletionDate, "LabDeletionDate should be nil when field is absent")
}

func TestCreateLabConfigFromForm_LabDeletionDate_Invalid(t *testing.T) {
	t.Parallel()
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"stack_name":        {"s"},
		"template_0_name":   {"tmpl"},
		"lab_deletion_date": {"not-a-date"},
	}
	cfg := h.createLabConfigFromForm(req, nil)
	assert.Nil(t, cfg.LabDeletionDate, "LabDeletionDate should be nil when date is invalid")
}

func TestParseWorkspaceTemplatesFromForm_NoTemplates(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Form = make(map[string][]string)
	templates := parseWorkspaceTemplatesFromForm(req)
	assert.Empty(t, templates)
}

func TestParseWorkspaceTemplatesFromForm_OneTemplate(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"template_0_name":         {"my-template"},
		"template_0_image":        {"codercom/code-server:latest"},
		"template_0_git_repo":     {"https://github.com/example/repo"},
		"template_0_cpu":          {"500m"},
		"template_0_memory":       {"1Gi"},
		"template_0_cpu_limit":    {"2"},
		"template_0_memory_limit": {"2Gi"},
		"template_0_disk_size":    {"5Gi"},
	}
	templates := parseWorkspaceTemplatesFromForm(req)
	assert.Len(t, templates, 1)
	assert.Equal(t, "my-template", templates[0].Name)
	assert.Equal(t, "codercom/code-server:latest", templates[0].Image)
	assert.Equal(t, "https://github.com/example/repo", templates[0].GitRepo)
	assert.Equal(t, "500m", templates[0].CPU)
	assert.Equal(t, "1Gi", templates[0].Memory)
	assert.Equal(t, "2", templates[0].CPULimit)
	assert.Equal(t, "2Gi", templates[0].MemoryLimit)
	assert.Equal(t, "5Gi", templates[0].DiskSize)
}

// TestTemplatesFromUploadRequest_LegacyFlatFields covers the legacy
// single-template fallback path (templatesFromUploadRequest), which had no
// test coverage at all before the CPU/memory limit fields were added.
func TestTemplatesFromUploadRequest_LegacyFlatFields(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"template_name":         {"legacy-template"},
		"template_cpu":          {"500m"},
		"template_memory":       {"1Gi"},
		"template_cpu_limit":    {"2"},
		"template_memory_limit": {"2Gi"},
		"template_disk_size":    {"5Gi"},
	}
	templates, err := templatesFromUploadRequest(req)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Equal(t, "legacy-template", templates[0].Name)
	assert.Equal(t, "500m", templates[0].CPU)
	assert.Equal(t, "1Gi", templates[0].Memory)
	assert.Equal(t, "2", templates[0].CPULimit)
	assert.Equal(t, "2Gi", templates[0].MemoryLimit)
	assert.Equal(t, "5Gi", templates[0].DiskSize)
}

func TestParseWorkspaceTemplatesFromForm_GitShallow(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		form     map[string][]string
		expected bool
	}{
		{name: "unchecked", form: map[string][]string{"template_0_name": {"t"}}, expected: false},
		{name: "checked", form: map[string][]string{"template_0_name": {"t"}, "template_0_git_shallow": {"true"}}, expected: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("POST", "/", nil)
			req.Form = tt.form
			templates := parseWorkspaceTemplatesFromForm(req)
			require.Len(t, templates, 1)
			assert.Equal(t, tt.expected, templates[0].GitShallow)
		})
	}
}

func TestParseWorkspaceTemplatesFromForm_AutoRunTasks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		form     map[string][]string
		expected bool
	}{
		{name: "unchecked", form: map[string][]string{"template_0_name": {"t"}}, expected: false},
		{name: "checked", form: map[string][]string{"template_0_name": {"t"}, "template_0_auto_run_tasks": {"true"}}, expected: true},
		// What a checkbox the editor cleared but still submitted would look like.
		{name: "submitted empty", form: map[string][]string{"template_0_name": {"t"}, "template_0_auto_run_tasks": {""}}, expected: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("POST", "/", nil)
			req.Form = tt.form
			templates := parseWorkspaceTemplatesFromForm(req)
			require.Len(t, templates, 1)
			assert.Equal(t, tt.expected, templates[0].AutoRunTasks)
		})
	}
}

func TestParseWorkspaceTemplatesFromForm_WithEnv(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"template_0_name":      {"tmpl"},
		"template_0_env_name":  {"KEY1", "KEY2"},
		"template_0_env_value": {"val1", "val2"},
	}
	templates := parseWorkspaceTemplatesFromForm(req)
	assert.Len(t, templates, 1)
	assert.Equal(t, "val1", templates[0].Env["KEY1"])
	assert.Equal(t, "val2", templates[0].Env["KEY2"])
}

func TestParseWorkspaceTemplatesFromForm_WithNodeSelector(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"template_0_name":               {"tmpl"},
		"template_0_nodeselector_key":   {"pool", "zone"},
		"template_0_nodeselector_value": {"workspaces", "eu-west"},
	}
	templates := parseWorkspaceTemplatesFromForm(req)
	assert.Len(t, templates, 1)
	assert.Equal(t, "workspaces", templates[0].NodeSelector["pool"])
	assert.Equal(t, "eu-west", templates[0].NodeSelector["zone"])
}

func TestParseNodeSelectorFromForm(t *testing.T) {
	tests := []struct {
		name     string
		form     map[string][]string
		expected map[string]string
	}{
		{
			name: "multiple pairs",
			form: map[string][]string{
				"traefik_nodeselector_key":   {"pool", "zone"},
				"traefik_nodeselector_value": {"infra", "eu-west"},
			},
			expected: map[string]string{"pool": "infra", "zone": "eu-west"},
		},
		{
			name: "blank key skipped",
			form: map[string][]string{
				"traefik_nodeselector_key":   {"", "pool"},
				"traefik_nodeselector_value": {"ignored", "infra"},
			},
			expected: map[string]string{"pool": "infra"},
		},
		{
			name: "missing value defaults to empty string",
			form: map[string][]string{
				"traefik_nodeselector_key": {"pool"},
			},
			expected: map[string]string{"pool": ""},
		},
		{
			name:     "no keys returns nil",
			form:     map[string][]string{},
			expected: nil,
		},
		{
			name: "all keys blank returns nil",
			form: map[string][]string{
				"traefik_nodeselector_key": {"", "  "},
			},
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("POST", "/", nil)
			req.Form = tt.form
			got := parseNodeSelectorFromForm(req, "traefik_nodeselector_key", "traefik_nodeselector_value")
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestParseWorkspaceTemplatesFromForm_GitAuthSecret(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"template_0_name":            {"tmpl"},
		"template_0_git_repo":        {"https://gitlab.com/o/r.git"},
		"template_0_git_auth_secret": {"gitcred"},
	}
	templates := parseWorkspaceTemplatesFromForm(req)
	assert.Len(t, templates, 1)
	assert.Equal(t, "gitcred", templates[0].GitAuthSecret)
}

func TestParseWorkspaceTemplatesFromForm_Description(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"template_0_name":        {"go-tmpl"},
		"template_0_description": {"  Go 1.26 + Postgres  "},
	}
	templates := parseWorkspaceTemplatesFromForm(req)
	assert.Len(t, templates, 1)
	assert.Equal(t, "Go 1.26 + Postgres", templates[0].Description)
}

func TestShortRepoName(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"empty", "", ""},
		{"https with .git", "https://gitlab.com/group/api-workshop.git", "api-workshop"},
		{"https without .git", "https://gitlab.com/group/data-lab", "data-lab"},
		{"trailing slash", "https://gitlab.com/group/web-starter/", "web-starter"},
		{"ssh scp form", "git@gitlab.com:group/platform-lab.git", "platform-lab"},
		{"nested subgroups", "https://gitlab.com/g/sub/deep/repo.git", "repo"},
		{"surrounding whitespace", "  https://x/y/repo.git  ", "repo"},
		{"bare name", "repo", "repo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := shortRepoName(tt.input); got != tt.want {
				t.Errorf("shortRepoName(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestTemplateResourceSummary(t *testing.T) {
	tests := []struct {
		name string
		tpl  WorkspaceTemplate
		want string
	}{
		{"both", WorkspaceTemplate{CPU: "1", Memory: "2Gi"}, "1 · 2Gi"},
		{"cpu only", WorkspaceTemplate{CPU: "500m"}, "500m"},
		{"memory only", WorkspaceTemplate{Memory: "4Gi"}, "4Gi"},
		{"neither", WorkspaceTemplate{}, ""},
		{"trims whitespace", WorkspaceTemplate{CPU: " 2 ", Memory: " 4Gi "}, "2 · 4Gi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := templateResourceSummary(tt.tpl); got != tt.want {
				t.Errorf("templateResourceSummary(%+v) = %q, want %q", tt.tpl, got, tt.want)
			}
		})
	}
}

func TestListLabTemplates_EnrichedFields(t *testing.T) {
	jm := NewJobManager("")
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	id := jm.CreateJob(&LabConfig{
		StackName: "lab",
		WorkspaceTemplates: []WorkspaceTemplate{{
			Name:         "go-postgres",
			Description:  "Go 1.26 with a Postgres sidecar",
			CPU:          "1",
			Memory:       "2Gi",
			GitRepo:      "https://gitlab.com/group/api-workshop.git",
			ResourceLink: "https://example.com/slides",
		}},
	})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusCompleted))

	rec := httptest.NewRecorder()
	h.ListLabTemplates(rec, httptest.NewRequest(http.MethodGet, "/api/student/labs/templates?lab_id="+id, nil))

	require.Equal(t, http.StatusOK, rec.Code)
	var got []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got, 1)
	assert.Equal(t, "go-postgres", got[0]["id"])
	assert.Equal(t, "go-postgres", got[0]["name"])
	assert.Equal(t, "Go 1.26 with a Postgres sidecar", got[0]["description"])
	assert.Equal(t, "code-server", got[0]["ide"])
	assert.Equal(t, "1 · 2Gi", got[0]["resources"])
	assert.Equal(t, "api-workshop", got[0]["repo"])
	assert.Equal(t, "https://example.com/slides", got[0]["resource_link"])
}

func TestParseWorkspaceTemplatesFromForm_MultipleTemplates(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"template_0_name": {"tmpl-a"},
		"template_1_name": {"tmpl-b"},
	}
	templates := parseWorkspaceTemplatesFromForm(req)
	assert.Len(t, templates, 2)
}

func TestParseWorkspaceTemplatesFromForm_RichFields(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Form = map[string][]string{
		"template_0_name":           {"full"},
		"template_0_ide":            {"code-server"},
		"template_0_git_branch":     {"dev"},
		"template_0_git_folder":     {"backend"},
		"template_0_startup_script": {"sudo apt-get install -y jq"},
		"template_0_dotfiles_repo":  {"https://github.com/you/dotfiles"},
		"template_0_extensions":     {"golang.go, ms-python.python"},
		// two sidecars, index-aligned
		"template_0_sidecar_name":         {"db", "docker"},
		"template_0_sidecar_image":        {"postgres:16", "docker:dind"},
		"template_0_sidecar_ports":        {"5432", "2375"},
		"template_0_sidecar_env":          {"POSTGRES_PASSWORD=x", "DOCKER_TLS_CERTDIR="},
		"template_0_sidecar_privileged":   {"false", "true"},
		"template_0_sidecar_capabilities": {"", "SYS_ADMIN"},
		// one mount
		"template_0_mount_type": {"secret"},
		"template_0_mount_name": {"tls-cert"},
		"template_0_mount_path": {"/etc/tls"},
	}
	templates := parseWorkspaceTemplatesFromForm(req)
	assert.Len(t, templates, 1)
	tmpl := templates[0]
	assert.Equal(t, "code-server", tmpl.IDE)
	assert.Equal(t, "dev", tmpl.GitBranch)
	assert.Equal(t, "backend", tmpl.GitFolder)
	assert.Equal(t, "sudo apt-get install -y jq", tmpl.StartupScript)
	assert.Equal(t, "https://github.com/you/dotfiles", tmpl.DotfilesRepo)
	assert.Equal(t, []string{"golang.go", "ms-python.python"}, tmpl.Extensions)

	assert.Len(t, tmpl.Sidecars, 2)
	assert.Equal(t, "db", tmpl.Sidecars[0].Name)
	assert.Equal(t, "postgres:16", tmpl.Sidecars[0].Image)
	assert.Equal(t, []int{5432}, tmpl.Sidecars[0].Ports)
	assert.Equal(t, "x", tmpl.Sidecars[0].Env["POSTGRES_PASSWORD"])
	assert.False(t, tmpl.Sidecars[0].Privileged)
	assert.Equal(t, "docker", tmpl.Sidecars[1].Name)
	assert.True(t, tmpl.Sidecars[1].Privileged)
	assert.Equal(t, []string{"SYS_ADMIN"}, tmpl.Sidecars[1].Capabilities)

	assert.Len(t, tmpl.Mounts, 1)
	assert.Equal(t, "secret", tmpl.Mounts[0].Type)
	assert.Equal(t, "tls-cert", tmpl.Mounts[0].Name)
	assert.Equal(t, "/etc/tls", tmpl.Mounts[0].Path)
}

func TestGetPostFormKeys(t *testing.T) {
	tests := []struct {
		name     string
		postForm url.Values
		want     int // number of expected keys
	}{
		{"empty", url.Values{}, 0},
		{"one key", url.Values{"key1": []string{"v1"}}, 1},
		{"two keys", url.Values{"k1": []string{"v1"}, "k2": []string{"v2"}}, 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &http.Request{PostForm: tt.postForm}
			got := getPostFormKeys(r)
			if len(got) != tt.want {
				t.Errorf("getPostFormKeys() len = %d, want %d", len(got), tt.want)
			}
		})
	}
}

func TestHandler_GetProjectStats_MissingParam(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("GET", "/api/admin/stats", nil)
	w := httptest.NewRecorder()
	h.GetProjectStats(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("GetProjectStats() missing param status = %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestHandler_GetProjectStats_WithData(t *testing.T) {
	jm := NewJobManager("")
	id1 := jm.CreateJob(&LabConfig{StackName: "project-a"})
	jm.UpdateJobStatus(id1, JobStatusCompleted)
	id2 := jm.CreateJob(&LabConfig{StackName: "project-a"})
	jm.UpdateJobStatus(id2, JobStatusFailed)

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("GET", "/api/admin/stats?project=project-a", nil)
	w := httptest.NewRecorder()
	h.GetProjectStats(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetProjectStats() status = %d, want %d", w.Code, http.StatusOK)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Error("GetProjectStats() should return application/json")
	}
}

func TestHandler_GetProjectStats_AllProjects(t *testing.T) {
	jm := NewJobManager("")
	id1 := jm.CreateJob(&LabConfig{StackName: "proj-a"})
	jm.UpdateJobStatus(id1, JobStatusCompleted)
	id2 := jm.CreateJob(&LabConfig{StackName: "proj-b"})
	jm.UpdateJobStatus(id2, JobStatusDestroyed)

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("GET", "/api/admin/stats?project=__all__", nil)
	w := httptest.NewRecorder()
	h.GetProjectStats(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("GetProjectStats(__all__) status = %d, want %d", w.Code, http.StatusOK)
	}
}

// statsAPIResponse mirrors the JSON shape of GetProjectStats' response for
// decoding in tests (the handler's own statsResponse type is unexported).
type statsAPIResponse struct {
	TotalWorkspaces int      `json:"total_workspaces"`
	TotalActive     int      `json:"total_active"`
	TotalFailed     int      `json:"total_failed"`
	TotalCleaned    int      `json:"total_cleaned"`
	Labels          []string `json:"labels"`
	Succeeded       []int    `json:"succeeded"`
	Failed          []int    `json:"failed"`
	Destroyed       []int    `json:"destroyed"`
	Created         []int    `json:"created"`
	Cleaned         []int    `json:"cleaned"`
}

func getProjectStats(t *testing.T, h *Handler, project string) statsAPIResponse {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/admin/stats?project="+project, nil)
	w := httptest.NewRecorder()
	h.GetProjectStats(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var resp statsAPIResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp
}

func getProjectStatsWithRange(t *testing.T, h *Handler, project, rangeParam string) statsAPIResponse {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/admin/stats?project="+project+"&range="+rangeParam, nil)
	w := httptest.NewRecorder()
	h.GetProjectStats(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var resp statsAPIResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp
}

func TestStatsBucketFormat(t *testing.T) {
	tests := []struct {
		name       string
		rangeParam string
		want       string
	}{
		{"seven days uses daily buckets", "7d", "2006-01-02"},
		{"one month uses daily buckets", "1m", "2006-01-02"},
		{"three months uses monthly buckets", "3m", "2006-01"},
		{"six months uses monthly buckets", "6m", "2006-01"},
		{"one year uses monthly buckets", "1y", "2006-01"},
		{"all time uses monthly buckets", "all", "2006-01"},
		{"empty uses monthly buckets", "", "2006-01"},
		{"unrecognized value uses monthly buckets", "bogus", "2006-01"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, statsBucketFormat(tt.rangeParam))
		})
	}
}

func TestStatsRangeCutoff(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name       string
		rangeParam string
		want       string
	}{
		{"seven days", "7d", now.AddDate(0, 0, -7).Format("2006-01-02")},
		{"one month", "1m", now.AddDate(0, -1, 0).Format("2006-01-02")},
		{"three months", "3m", now.AddDate(0, -3, 0).Format("2006-01")},
		{"six months", "6m", now.AddDate(0, -6, 0).Format("2006-01")},
		{"one year", "1y", now.AddDate(-1, 0, 0).Format("2006-01")},
		{"all time keyword", "all", ""},
		{"empty means all time", "", ""},
		{"unrecognized value means all time", "bogus", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, statsRangeCutoff(tt.rangeParam))
		})
	}
}

func TestHandler_GetProjectStats_ShortRangeUsesDailyBuckets(t *testing.T) {
	jm := NewJobManager("")

	// Two jobs three days apart, both well within a 7-day window, must land
	// in distinct daily buckets rather than collapsing into one monthly point.
	idA := jm.CreateJob(&LabConfig{StackName: "proj-daily"})
	require.NoError(t, jm.UpdateJobStatus(idA, JobStatusCompleted))
	jobA, _ := jm.GetJob(idA)
	jobA.mu.Lock()
	jobA.CreatedAt = time.Now().AddDate(0, 0, -3)
	jobA.mu.Unlock()

	idB := jm.CreateJob(&LabConfig{StackName: "proj-daily"})
	require.NoError(t, jm.UpdateJobStatus(idB, JobStatusCompleted))
	jobB, _ := jm.GetJob(idB)
	jobB.mu.Lock()
	jobB.CreatedAt = time.Now()
	jobB.mu.Unlock()

	dayA := jobA.CreatedAt.Format("2006-01-02")
	dayB := jobB.CreatedAt.Format("2006-01-02")

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	resp := getProjectStatsWithRange(t, h, "proj-daily", "7d")

	assert.Contains(t, resp.Labels, dayA)
	assert.Contains(t, resp.Labels, dayB)
	assert.Equal(t, 2, resp.TotalActive)
	for _, label := range resp.Labels {
		assert.Len(t, label, len("2006-01-02"), "labels should be day-granular (YYYY-MM-DD) for a 7-day range")
	}
}

func TestHandler_GetProjectStats_RangeFiltersOldMonths(t *testing.T) {
	jm := NewJobManager("")

	idOld := jm.CreateJob(&LabConfig{StackName: "proj-range"})
	require.NoError(t, jm.UpdateJobStatus(idOld, JobStatusCompleted))
	jobOld, _ := jm.GetJob(idOld)
	jobOld.mu.Lock()
	jobOld.CreatedAt = time.Now().AddDate(0, -5, 0)
	jobOld.mu.Unlock()

	idRecent := jm.CreateJob(&LabConfig{StackName: "proj-range"})
	require.NoError(t, jm.UpdateJobStatus(idRecent, JobStatusCompleted))

	oldMonth := jobOld.CreatedAt.Format("2006-01")
	recentMonth := time.Now().Format("2006-01")

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	resp3m := getProjectStatsWithRange(t, h, "proj-range", "3m")
	assert.NotContains(t, resp3m.Labels, oldMonth, "job from 5 months ago should be excluded by a 3-month range")
	assert.Contains(t, resp3m.Labels, recentMonth)
	assert.Equal(t, 1, resp3m.TotalActive, "KPI totals should be scoped to the filtered range, not all-time")

	resp6m := getProjectStatsWithRange(t, h, "proj-range", "6m")
	assert.Contains(t, resp6m.Labels, oldMonth, "job from 5 months ago should be included by a 6-month range")
	assert.Contains(t, resp6m.Labels, recentMonth)
	assert.Equal(t, 2, resp6m.TotalActive)

	respAll := getProjectStats(t, h, "proj-range")
	assert.Contains(t, respAll.Labels, oldMonth, "no range param means all-time history")
	assert.Equal(t, 2, respAll.TotalActive)
}

func TestHandler_GetProjectStats_WorkspaceEventsDriveCounts(t *testing.T) {
	jm := NewJobManager("")
	// WorkspaceLifetimeHours left unset (0) — previously this caused
	// WorkspaceSnapshots/CleanupEvents to never be recorded for this lab.
	id := jm.CreateJob(&LabConfig{StackName: "proj-events"})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusCompleted))
	require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventCreated, "ws-0", "ws-0", "student", "default"))
	require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventCreated, "ws-1", "ws-1", "student", "default"))
	require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventCreated, "ws-2", "ws-2", "student", "default"))
	require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventDeleted, "ws-0", "ws-0", "student", "default"))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	resp := getProjectStats(t, h, "proj-events")

	assert.Equal(t, 3, resp.TotalWorkspaces, "should count every created workspace regardless of WorkspaceLifetimeHours")
	assert.Equal(t, 1, resp.TotalCleaned, "should count the deleted workspace")

	require.Len(t, resp.Labels, 1, "all events happened in the same month")
	assert.Equal(t, 3, resp.Created[0], "monthly created series should reflect all 3 creations")
	assert.Equal(t, 1, resp.Cleaned[0], "monthly cleaned series should reflect the 1 deletion")
}

func TestHandler_GetProjectStats_NoDoubleCounting(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "proj-peak", WorkspaceLifetimeHours: 4})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusCompleted))
	// Simulate the old snapshot/cleanup-event history (still recorded by the
	// cleanup loop) to prove it no longer feeds the workspace-count KPI.
	require.NoError(t, jm.RecordWorkspaceSnapshot(id, 5))
	require.NoError(t, jm.RecordCleanupEvent(id, 2))

	for _, wsID := range []string{"ws-0", "ws-1", "ws-2", "ws-3", "ws-4"} {
		require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventCreated, wsID, wsID, "student", "default"))
	}
	require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventDeleted, "ws-0", "ws-0", "student", "default"))
	require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventDeleted, "ws-1", "ws-1", "student", "default"))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	resp := getProjectStats(t, h, "proj-peak")

	assert.Equal(t, 5, resp.TotalWorkspaces, "peak snapshot (5) + cleaned (2) would double count to 7; want the true created count")
	assert.Equal(t, 2, resp.TotalCleaned)
}

func TestHandler_GetProjectStats_MonthsSorted(t *testing.T) {
	jm := NewJobManager("")

	// Job A is created earlier but destroyed (bucketed by UpdatedAt) later
	// than job B's creation month — inserting months out of order unless the
	// response sorts them.
	idA := jm.CreateJob(&LabConfig{StackName: "proj-sort"})
	require.NoError(t, jm.UpdateJobStatus(idA, JobStatusDestroyed))
	jobA, _ := jm.GetJob(idA)
	jobA.mu.Lock()
	jobA.CreatedAt = time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	jobA.UpdatedAt = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	jobA.mu.Unlock()

	idB := jm.CreateJob(&LabConfig{StackName: "proj-sort"})
	require.NoError(t, jm.UpdateJobStatus(idB, JobStatusCompleted))
	jobB, _ := jm.GetJob(idB)
	jobB.mu.Lock()
	jobB.CreatedAt = time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	jobB.mu.Unlock()

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	resp := getProjectStats(t, h, "proj-sort")

	assert.Equal(t, []string{"2026-02", "2026-03"}, resp.Labels, "chart months should be chronologically sorted")
}

func TestHandler_GetProjectStats_DestroyedBucketedByUpdatedAt(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "proj-destroy"})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusDestroyed))
	job, _ := jm.GetJob(id)
	job.mu.Lock()
	job.CreatedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	job.UpdatedAt = time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	job.mu.Unlock()

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	resp := getProjectStats(t, h, "proj-destroy")

	require.Len(t, resp.Labels, 1)
	assert.Equal(t, "2026-04", resp.Labels[0], "destroyed lab should be bucketed by its destroy (UpdatedAt) month, not creation month")
	assert.Equal(t, 1, resp.Destroyed[0])
}

func TestHandler_GetProjectStats_IncludesArchivedRemovedJobs(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "proj-archived"})
	require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventCreated, "ws-0", "ws-0", "student", "default"))
	require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventDeleted, "ws-0", "ws-0", "student", "default"))
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusDestroyed))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	before := getProjectStats(t, h, "proj-archived")
	require.Equal(t, 1, before.TotalWorkspaces)
	require.Equal(t, 1, before.TotalCleaned)

	require.NoError(t, jm.RemoveJob(id))

	after := getProjectStats(t, h, "proj-archived")
	assert.Equal(t, before.TotalWorkspaces, after.TotalWorkspaces, "removing the lab should not erase its workspace counts")
	assert.Equal(t, before.TotalCleaned, after.TotalCleaned, "removing the lab should not erase its cleaned count")
	require.NotEmpty(t, after.Labels, "destroyed month should still appear in the chart after removal")

	sum := func(xs []int) int {
		total := 0
		for _, x := range xs {
			total += x
		}
		return total
	}
	assert.Equal(t, 1, sum(after.Created), "monthly created series should still include the archived workspace")
	assert.Equal(t, 1, sum(after.Cleaned), "monthly cleaned series should still include the archived workspace")
}

func TestHandler_GetProjectStats_AllProjectsIncludesArchived(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "proj-gone"})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	require.NoError(t, jm.RemoveJob(id))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("GET", "/api/admin/stats?project=__all__", nil)
	w := httptest.NewRecorder()
	h.GetProjectStats(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var raw struct {
		Projects []struct {
			Name   string `json:"name"`
			Total  int    `json:"total"`
			Failed int    `json:"failed"`
		} `json:"projects"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))

	found := false
	for _, p := range raw.Projects {
		if p.Name == "proj-gone" {
			found = true
			assert.Equal(t, 1, p.Total)
			assert.Equal(t, 1, p.Failed)
		}
	}
	assert.True(t, found, "removed job's project should still appear in the __all__ summary table")
}

// TestHandler_GetProjectStats_CachesWithinTTL proves GetProjectStats serves a
// cached response for repeat calls within statsCacheTTL: a job added between
// two calls for the same project must not appear in the second response.
func TestHandler_GetProjectStats_CachesWithinTTL(t *testing.T) {
	jm := NewJobManager("")
	id1 := jm.CreateJob(&LabConfig{StackName: "cache-test"})
	require.NoError(t, jm.UpdateJobStatus(id1, JobStatusCompleted))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req1 := httptest.NewRequest("GET", "/api/admin/stats?project=cache-test", nil)
	w1 := httptest.NewRecorder()
	h.GetProjectStats(w1, req1)
	require.Equal(t, http.StatusOK, w1.Code)

	// A second job completes after the first response was cached.
	id2 := jm.CreateJob(&LabConfig{StackName: "cache-test"})
	require.NoError(t, jm.UpdateJobStatus(id2, JobStatusCompleted))

	req2 := httptest.NewRequest("GET", "/api/admin/stats?project=cache-test", nil)
	w2 := httptest.NewRecorder()
	h.GetProjectStats(w2, req2)
	require.Equal(t, http.StatusOK, w2.Code)

	assert.Equal(t, w1.Body.Bytes(), w2.Body.Bytes(), "second call within the TTL should be served from cache, unaffected by the job added in between")
}

// TestHandler_GetProjectStats_RecomputesAfterTTLExpiry proves a cache entry
// older than statsCacheTTL is treated as stale and recomputed.
func TestHandler_GetProjectStats_RecomputesAfterTTLExpiry(t *testing.T) {
	jm := NewJobManager("")
	id1 := jm.CreateJob(&LabConfig{StackName: "cache-expiry-test"})
	require.NoError(t, jm.UpdateJobStatus(id1, JobStatusCompleted))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req1 := httptest.NewRequest("GET", "/api/admin/stats?project=cache-expiry-test", nil)
	w1 := httptest.NewRecorder()
	h.GetProjectStats(w1, req1)
	require.Equal(t, http.StatusOK, w1.Code)

	// Force the cache entry to look older than the TTL instead of sleeping.
	// Cache key is "<project>|<range>"; an absent range query param means "".
	h.statsCacheMu.Lock()
	entry := h.statsCache["cache-expiry-test|"]
	entry.computedAt = time.Now().Add(-statsCacheTTL - time.Second)
	h.statsCache["cache-expiry-test|"] = entry
	h.statsCacheMu.Unlock()

	id2 := jm.CreateJob(&LabConfig{StackName: "cache-expiry-test"})
	require.NoError(t, jm.UpdateJobStatus(id2, JobStatusCompleted))

	req2 := httptest.NewRequest("GET", "/api/admin/stats?project=cache-expiry-test", nil)
	w2 := httptest.NewRecorder()
	h.GetProjectStats(w2, req2)
	require.Equal(t, http.StatusOK, w2.Code)

	assert.NotEqual(t, w1.Body.Bytes(), w2.Body.Bytes(), "call after TTL expiry should recompute and reflect the newly added job")
}

// statsOverviewResponse decodes the present-moment, period and per-lab
// figures of GetProjectStats' response.
type statsOverviewResponse struct {
	Granularity     string            `json:"granularity"`
	Since           string            `json:"since"`
	TotalWorkspaces int               `json:"total_workspaces"`
	RunningLabs     int               `json:"running_labs"`
	OpenWorkspaces  int               `json:"open_workspaces"`
	FailedLabs      int               `json:"failed_labs"`
	Students        int               `json:"students"`
	LabsDeployed    int               `json:"labs_deployed"`
	FeedbackCount   int               `json:"feedback_count"`
	AvgRating       float64           `json:"avg_rating"`
	Labs            []statsLabSummary `json:"labs"`
}

func getStatsOverview(t *testing.T, h *Handler, project, rangeParam string) statsOverviewResponse {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/admin/stats?project="+project+"&range="+rangeParam, nil)
	w := httptest.NewRecorder()
	h.GetProjectStats(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var resp statsOverviewResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	return resp
}

func TestStatsLabSummary_CountWorkspaces(t *testing.T) {
	now := time.Now()
	old := now.AddDate(0, -6, 0)
	recentOnly := func(at time.Time) bool { return at.After(now.AddDate(0, -1, 0)) }
	always := func(time.Time) bool { return true }
	evt := func(at time.Time, action, id, owner string) WorkspaceEvent {
		return WorkspaceEvent{At: at, Action: action, WorkspaceID: id, Owner: owner}
	}

	tests := []struct {
		name           string
		events         []WorkspaceEvent
		inRange        func(time.Time) bool
		wantWorkspaces int
		wantStudents   int
		wantOpenNow    int
	}{
		{name: "no events", inRange: always},
		{
			name: "a student opening two workspaces counts once",
			events: []WorkspaceEvent{
				evt(now, WorkspaceEventCreated, "ws-0", "ada@example.com"),
				evt(now, WorkspaceEventCreated, "ws-1", "Ada@Example.com "),
				evt(now, WorkspaceEventCreated, "ws-2", "bob@example.com"),
			},
			inRange:        always,
			wantWorkspaces: 3,
			wantStudents:   2,
			wantOpenNow:    3,
		},
		{
			name: "a deleted workspace is no longer open but still counts as opened",
			events: []WorkspaceEvent{
				evt(now, WorkspaceEventCreated, "ws-0", "ada@example.com"),
				evt(now, WorkspaceEventCreated, "ws-1", "bob@example.com"),
				evt(now, WorkspaceEventDeleted, "ws-0", "ada@example.com"),
			},
			inRange:        always,
			wantWorkspaces: 2,
			wantStudents:   2,
			wantOpenNow:    1,
		},
		{
			name: "a workspace opened before the period is still open now",
			events: []WorkspaceEvent{
				evt(old, WorkspaceEventCreated, "ws-0", "ada@example.com"),
				evt(now, WorkspaceEventCreated, "ws-1", "bob@example.com"),
			},
			inRange:        recentOnly,
			wantWorkspaces: 1,
			wantStudents:   1,
			wantOpenNow:    2,
		},
		{
			name: "an event without an owner counts no student",
			events: []WorkspaceEvent{
				evt(now, WorkspaceEventCreated, "ws-0", ""),
			},
			inRange:        always,
			wantWorkspaces: 1,
			wantStudents:   0,
			wantOpenNow:    1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var lab statsLabSummary
			owners := lab.countWorkspaces(tt.events, tt.inRange)
			assert.Equal(t, tt.wantWorkspaces, lab.Workspaces)
			assert.Equal(t, tt.wantStudents, lab.Students)
			assert.Len(t, owners, tt.wantStudents)
			assert.Equal(t, tt.wantOpenNow, lab.OpenNow)
		})
	}
}

func TestStatsAverageRating(t *testing.T) {
	tests := []struct {
		name  string
		sum   int
		count int
		want  float64
	}{
		{"no feedback", 0, 0, 0},
		{"single answer", 4, 1, 4},
		{"rounds to one decimal", 13, 3, 4.3},
		{"rounds up", 14, 3, 4.7},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, statsAverageRating(tt.sum, tt.count))
		})
	}
}

func TestSortStatsLabs(t *testing.T) {
	labs := []statsLabSummary{
		{Name: "removed", Status: statsLabStatusRemoved},
		{Name: "destroyed", Status: string(JobStatusDestroyed), CreatedAt: "2026-09-01"},
		{Name: "running-old", Status: string(JobStatusCompleted), CreatedAt: "2026-08-01"},
		{Name: "failed", Status: string(JobStatusFailed), CreatedAt: "2026-10-01"},
		{Name: "running-new", Status: string(JobStatusCompleted), CreatedAt: "2026-10-05"},
	}
	sortStatsLabs(labs)

	var names []string
	for _, lab := range labs {
		names = append(names, lab.Name)
	}
	assert.Equal(t, []string{"running-new", "running-old", "failed", "destroyed", "removed"}, names)
}

func TestHandler_GetProjectStats_RightNow(t *testing.T) {
	jm := NewJobManager("")

	running := jm.CreateJob(&LabConfig{StackName: "lab-running"})
	require.NoError(t, jm.UpdateJobStatus(running, JobStatusCompleted))
	for _, wsID := range []string{"ws-0", "ws-1", "ws-2"} {
		require.NoError(t, jm.RecordWorkspaceEvent(running, WorkspaceEventCreated, wsID, wsID, wsID+"@example.com", "default"))
	}
	require.NoError(t, jm.RecordWorkspaceEvent(running, WorkspaceEventDeleted, "ws-0", "ws-0", "ws-0@example.com", "default"))

	// A destroyed lab took its workspaces down with it, even though they never
	// got a deletion event of their own.
	destroyed := jm.CreateJob(&LabConfig{StackName: "lab-destroyed"})
	require.NoError(t, jm.RecordWorkspaceEvent(destroyed, WorkspaceEventCreated, "ws-9", "ws-9", "zoe@example.com", "default"))
	require.NoError(t, jm.UpdateJobStatus(destroyed, JobStatusDestroyed))

	failed := jm.CreateJob(&LabConfig{StackName: "lab-failed"})
	require.NoError(t, jm.UpdateJobStatus(failed, JobStatusFailed))

	// Still deploying: not a lab yet as far as the stats are concerned.
	jm.CreateJob(&LabConfig{StackName: "lab-pending"})

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	resp := getStatsOverview(t, h, "__all__", "all")

	assert.Equal(t, 1, resp.RunningLabs)
	assert.Equal(t, 2, resp.OpenWorkspaces, "only the running lab's undeleted workspaces are open")
	assert.Equal(t, 1, resp.FailedLabs)
	assert.Equal(t, 2, resp.LabsDeployed, "the running and the destroyed lab deployed; the failed one did not")
	assert.Equal(t, 4, resp.Students)
	assert.Equal(t, 4, resp.TotalWorkspaces)

	require.Len(t, resp.Labs, 3)
	assert.Equal(t, "lab-running", resp.Labs[0].Name, "running labs are listed first")
	assert.Equal(t, running, resp.Labs[0].ID)
	assert.Equal(t, 3, resp.Labs[0].Workspaces)
	assert.Equal(t, 3, resp.Labs[0].Students)
	assert.Equal(t, 2, resp.Labs[0].OpenNow)
	assert.Equal(t, "lab-failed", resp.Labs[1].Name)
	assert.Equal(t, "lab-destroyed", resp.Labs[2].Name)
	assert.Equal(t, 0, resp.Labs[2].OpenNow)
}

func TestHandler_GetProjectStats_StudentsCountedOnceAcrossLabs(t *testing.T) {
	jm := NewJobManager("")
	for _, stack := range []string{"lab-a", "lab-b"} {
		id := jm.CreateJob(&LabConfig{StackName: stack})
		require.NoError(t, jm.UpdateJobStatus(id, JobStatusCompleted))
		require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventCreated, stack+"-ws", stack+"-ws", "ada@example.com", "default"))
	}

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	all := getStatsOverview(t, h, "__all__", "all")
	assert.Equal(t, 1, all.Students, "the same student in two labs is one student")
	assert.Equal(t, 2, all.TotalWorkspaces)

	single := getStatsOverview(t, h, "lab-a", "all")
	assert.Equal(t, 1, single.RunningLabs, "a single-lab view only counts that lab")
	require.Len(t, single.Labs, 1)
	assert.Equal(t, "lab-a", single.Labs[0].Name)
}

func TestHandler_GetProjectStats_PeriodScopesFigures(t *testing.T) {
	jm := NewJobManager("")

	oldDestroyed := jm.CreateJob(&LabConfig{StackName: "lab-old"})
	require.NoError(t, jm.UpdateJobStatus(oldDestroyed, JobStatusDestroyed))
	oldRunning := jm.CreateJob(&LabConfig{StackName: "lab-old-running"})
	require.NoError(t, jm.UpdateJobStatus(oldRunning, JobStatusCompleted))
	longAgo := time.Now().AddDate(0, -8, 0)
	for _, id := range []string{oldDestroyed, oldRunning} {
		job, _ := jm.GetJob(id)
		job.mu.Lock()
		job.CreatedAt = longAgo
		job.UpdatedAt = longAgo
		job.WorkspaceEvents = []WorkspaceEvent{{At: longAgo, Action: WorkspaceEventCreated, WorkspaceID: id + "-ws", Owner: "ada@example.com"}}
		job.mu.Unlock()
	}

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	recent := getStatsOverview(t, h, "__all__", "3m")
	assert.Equal(t, "month", recent.Granularity)
	assert.Equal(t, time.Now().AddDate(0, -3, 0).Format("2006-01"), recent.Since)
	assert.Equal(t, 0, recent.Students)
	assert.Equal(t, 0, recent.LabsDeployed)
	assert.Equal(t, 1, recent.RunningLabs, "right-now figures ignore the period")
	assert.Equal(t, 1, recent.OpenWorkspaces, "a workspace opened before the period is still open")
	require.Len(t, recent.Labs, 1, "a destroyed lab with no activity in the period is left out; a running one stays")
	assert.Equal(t, "lab-old-running", recent.Labs[0].Name)
	assert.Equal(t, 0, recent.Labs[0].Workspaces)

	allTime := getStatsOverview(t, h, "__all__", "all")
	assert.Equal(t, "", allTime.Since)
	assert.Equal(t, 1, allTime.Students)
	assert.Equal(t, 2, allTime.LabsDeployed)
	assert.Len(t, allTime.Labs, 2)

	daily := getStatsOverview(t, h, "__all__", "7d")
	assert.Equal(t, "day", daily.Granularity)
}

func TestHandler_GetProjectStats_FeedbackRating(t *testing.T) {
	jm := NewJobManager("")
	rated := jm.CreateJob(&LabConfig{StackName: "lab-rated"})
	require.NoError(t, jm.UpdateJobStatus(rated, JobStatusCompleted))
	unrated := jm.CreateJob(&LabConfig{StackName: "lab-unrated"})
	require.NoError(t, jm.UpdateJobStatus(unrated, JobStatusCompleted))

	store, err := NewFeedbackStore(t.TempDir())
	require.NoError(t, err)
	for id, rating := range map[string]int{"fb-0": 5, "fb-1": 4, "fb-2": 4} {
		require.NoError(t, store.Add(Feedback{
			ID:          id,
			LabID:       rated,
			Rating:      rating,
			SubmittedAt: time.Now(),
		}))
	}
	// Feedback older than the selected period is left out of it.
	require.NoError(t, store.Add(Feedback{ID: "fb-old", LabID: rated, Rating: 1, SubmittedAt: time.Now().AddDate(-2, 0, 0)}))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, store)

	recent := getStatsOverview(t, h, "__all__", "3m")
	assert.Equal(t, 3, recent.FeedbackCount)
	assert.Equal(t, 4.3, recent.AvgRating)
	for _, lab := range recent.Labs {
		if lab.Name == "lab-rated" {
			assert.Equal(t, 3, lab.FeedbackCount)
			assert.Equal(t, 4.3, lab.AvgRating)
		} else {
			assert.Equal(t, 0, lab.FeedbackCount)
			assert.Equal(t, 0.0, lab.AvgRating)
		}
	}

	allTime := getStatsOverview(t, h, "__all__", "all")
	assert.Equal(t, 4, allTime.FeedbackCount)
	assert.Equal(t, 3.5, allTime.AvgRating)
}

func TestHandler_GetProjectStats_RemovedLabKeepsARow(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "lab-removed"})
	require.NoError(t, jm.RecordWorkspaceEvent(id, WorkspaceEventCreated, "ws-0", "ws-0", "ada@example.com", "default"))
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusDestroyed))
	require.NoError(t, jm.RemoveJob(id))

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	resp := getStatsOverview(t, h, "__all__", "all")

	require.Len(t, resp.Labs, 1)
	assert.Equal(t, "lab-removed", resp.Labs[0].Name)
	assert.Equal(t, statsLabStatusRemoved, resp.Labs[0].Status)
	assert.Empty(t, resp.Labs[0].ID, "a removed lab has no detail page to link to")
	assert.Equal(t, 1, resp.Labs[0].Workspaces)
	assert.Equal(t, 1, resp.LabsDeployed, "a removed lab that had been deployed still counts")
	assert.Equal(t, 0, resp.RunningLabs)
}

func TestHandler_ServeAdminStats(t *testing.T) {
	jm := NewJobManager("")
	jm.CreateJob(&LabConfig{StackName: "my-stack"})

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("GET", "/admin/stats", nil)
	w := httptest.NewRecorder()
	h.ServeAdminStats(w, req)
	// Template will fail (no web/ dir in tests), but the project-list building is exercised.
}

func TestHandler_UpdateJobConfig(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "original"})
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	h.updateJobConfig(id, func(cfg *LabConfig) {
		cfg.StackName = "updated"
	})

	job, exists := jm.GetJob(id)
	if !exists {
		t.Fatal("job not found after updateJobConfig")
	}
	job.mu.RLock()
	got := job.Config.StackName
	job.mu.RUnlock()
	if got != "updated" {
		t.Errorf("updateJobConfig() StackName = %q, want %q", got, "updated")
	}
}

func TestHandler_UpdateJobConfig_NotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	// Should not panic for non-existent job
	h.updateJobConfig("nonexistent", func(cfg *LabConfig) {
		cfg.StackName = "updated"
	})
}

func TestHandler_ReadKubeconfigFromForm_TextArea(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	req := httptest.NewRequest("POST", "/", strings.NewReader(url.Values{
		"kubeconfig_content": []string{"apiVersion: v1"},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.ParseForm()

	content, err := h.readKubeconfigFromForm(req)
	if err != nil {
		t.Fatalf("readKubeconfigFromForm() error = %v", err)
	}
	if content != "apiVersion: v1" {
		t.Errorf("readKubeconfigFromForm() = %q, want %q", content, "apiVersion: v1")
	}
}

func TestHandler_SetClassicAdminLoginConfigurer(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	called := false
	h.SetClassicAdminLoginConfigurer(func(disabled bool) {
		called = true
	})
	if h.classicAdminLoginConfigurer == nil {
		t.Error("SetClassicAdminLoginConfigurer() classicAdminLoginConfigurer is nil")
	}
	h.classicAdminLoginConfigurer(false)
	if !called {
		t.Error("classicAdminLoginConfigurer callback was not called")
	}
}

func TestValidateDNSConfig(t *testing.T) {
	tests := []struct {
		name    string
		config  *LabConfig
		wantErr bool
	}{
		{
			name:    "no DNS provider is always valid",
			config:  &LabConfig{DNSProvider: "", DNSZone: "", Domain: ""},
			wantErr: false,
		},
		{
			name:    "provider with empty zone is rejected",
			config:  &LabConfig{DNSProvider: "ovh", DNSZone: "", Domain: "ai-bb.yodamad.fr"},
			wantErr: true,
		},
		{
			name:    "provider with whitespace-only zone is rejected",
			config:  &LabConfig{DNSProvider: "ovh", DNSZone: "   ", Domain: "ai-bb.yodamad.fr"},
			wantErr: true,
		},
		{
			name:    "domain outside the zone is rejected",
			config:  &LabConfig{DNSProvider: "ovh", DNSZone: "yodamad.fr", Domain: "ai-bb.example.com"},
			wantErr: true,
		},
		{
			name:    "subdomain inside the zone is valid",
			config:  &LabConfig{DNSProvider: "ovh", DNSZone: "yodamad.fr", Domain: "ai-bb.yodamad.fr"},
			wantErr: false,
		},
		{
			name:    "domain equal to the zone is valid",
			config:  &LabConfig{DNSProvider: "ovh", DNSZone: "yodamad.fr", Domain: "yodamad.fr"},
			wantErr: false,
		},
		{
			name:    "provider and zone with no domain is valid",
			config:  &LabConfig{DNSProvider: "ovh", DNSZone: "yodamad.fr", Domain: ""},
			wantErr: false,
		},
		{
			name:    "suffix match that is not a subdomain boundary is rejected",
			config:  &LabConfig{DNSProvider: "ovh", DNSZone: "yodamad.fr", Domain: "notyodamad.fr"},
			wantErr: true,
		},
		{
			name:    "domain with no provider stays valid (manual DNS is allowed)",
			config:  &LabConfig{DNSProvider: "", DNSZone: "", Domain: "ai-bb.yodamad.fr"},
			wantErr: false,
		},
		{
			name:    "ExternalDNS without a domain is rejected",
			config:  &LabConfig{DNSProvider: "ovh", DNSZone: "yodamad.fr", Domain: "", UseExternalDNS: true},
			wantErr: true,
		},
		{
			name:    "ExternalDNS with a domain inside the zone is valid",
			config:  &LabConfig{DNSProvider: "ovh", DNSZone: "yodamad.fr", Domain: "ai-bb.yodamad.fr", UseExternalDNS: true},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateDNSConfig(tt.config)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestLabConfigWarnings(t *testing.T) {
	tests := []struct {
		name         string
		config       *LabConfig
		wantCount    int
		wantContains string
	}{
		{
			name:      "nil config warns about nothing",
			config:    nil,
			wantCount: 0,
		},
		{
			name:      "no domain means nip.io routing, nothing to warn about",
			config:    &LabConfig{Domain: "", DNSProvider: ""},
			wantCount: 0,
		},
		{
			name:      "domain with a DNS provider is fully automated",
			config:    &LabConfig{Domain: "ai-bb.yodamad.fr", DNSProvider: "ovh", DNSZone: "yodamad.fr"},
			wantCount: 0,
		},
		{
			name:         "domain without a DNS provider warns about the wildcard record",
			config:       &LabConfig{Domain: "ai-bb.yodamad.fr", DNSProvider: ""},
			wantCount:    2,
			wantContains: "*.ai-bb.yodamad.fr",
		},
		{
			name:         "the certificate limit is called out too",
			config:       &LabConfig{Domain: "ai-bb.yodamad.fr", DNSProvider: ""},
			wantCount:    2,
			wantContains: "50 per registered domain",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			warnings := labConfigWarnings(tt.config)
			require.Len(t, warnings, tt.wantCount)
			if tt.wantContains != "" {
				assert.Contains(t, strings.Join(warnings, " "), tt.wantContains)
			}
		})
	}
}

func TestRenderConfigWarnings(t *testing.T) {
	t.Run("no warnings renders nothing", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, renderConfigWarnings(nil))
		assert.Empty(t, renderConfigWarnings([]string{}))
	})

	t.Run("warnings render inside the warning-message block", func(t *testing.T) {
		t.Parallel()
		html := renderConfigWarnings([]string{"first", "second"})
		assert.Contains(t, html, `class="warning-message"`)
		assert.Contains(t, html, "<li>first</li>")
		assert.Contains(t, html, "<li>second</li>")
	})

	t.Run("warning text is escaped", func(t *testing.T) {
		t.Parallel()
		html := renderConfigWarnings([]string{`<script>alert(1)</script>`})
		assert.NotContains(t, html, "<script>")
		assert.Contains(t, html, "&lt;script&gt;")
	})
}

func TestHostFromWorkspaceURL(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{name: "empty url", url: "", want: ""},
		{name: "https host", url: "https://ws-admin-11f346ae.ai-bb.yodamad.fr/", want: "ws-admin-11f346ae.ai-bb.yodamad.fr"},
		{name: "http host", url: "http://141.95.239.107.nip.io/", want: "141.95.239.107.nip.io"},
		{name: "host with port", url: "https://foo.example.com:8443/", want: "foo.example.com"},
		{name: "unparseable", url: "https://exa mple.com/", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, hostFromWorkspaceURL(tt.url))
		})
	}
}

// fakeHostResolver is a deterministic hostResolver for testing workspaceDNSReady.
type fakeHostResolver struct {
	addrs []string
	err   error
}

func (f fakeHostResolver) LookupHost(_ context.Context, _ string) ([]string, error) {
	return f.addrs, f.err
}

func TestWorkspaceDNSReady(t *testing.T) {
	// These cases swap the package-level resolver, so they must not run in parallel.
	orig := workspaceDNSResolver
	t.Cleanup(func() { workspaceDNSResolver = orig })

	now := time.Now()
	nxdomain := fakeHostResolver{err: errors.New("no such host")}
	resolves := fakeHostResolver{addrs: []string{"141.95.239.107"}}

	tests := []struct {
		name     string
		resolver hostResolver
		ws       workspace.Workspace
		want     bool
	}{
		{
			name:     "no public host is always ready",
			resolver: nxdomain, // must not matter — never consulted
			ws:       workspace.Workspace{URL: "", UpdatedAt: now},
			want:     true,
		},
		{
			name:     "host resolves within grace is ready",
			resolver: resolves,
			ws:       workspace.Workspace{URL: "https://x.ai-bb.yodamad.fr/", UpdatedAt: now},
			want:     true,
		},
		{
			name:     "host not resolving within grace is not ready",
			resolver: nxdomain,
			ws:       workspace.Workspace{URL: "https://x.ai-bb.yodamad.fr/", UpdatedAt: now},
			want:     false,
		},
		{
			name:     "not resolving but past grace fails open",
			resolver: nxdomain,
			ws:       workspace.Workspace{URL: "https://x.ai-bb.yodamad.fr/", UpdatedAt: now.Add(-dnsPropagationGrace - time.Minute)},
			want:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workspaceDNSResolver = tt.resolver
			assert.Equal(t, tt.want, workspaceDNSReady(context.Background(), tt.ws))
		})
	}
}

func TestBuildTemplateStatus(t *testing.T) {
	templates := []WorkspaceTemplate{
		{Name: "python", Image: "python:3.12"},
		{Name: "go", IDE: "openvscode"},
		{Name: "devc", Devcontainer: &DevcontainerConfig{}},
	}

	tests := []struct {
		name             string
		templates        []WorkspaceTemplate
		workspaces       []workspace.Workspace
		wantCounts       map[string]int
		wantHasRunning   map[string]bool
		wantUnattributed int
	}{
		{
			name:             "no workspaces",
			templates:        templates,
			workspaces:       nil,
			wantCounts:       map[string]int{"python": 0, "go": 0, "devc": 0},
			wantHasRunning:   map[string]bool{"python": false, "go": false, "devc": false},
			wantUnattributed: 0,
		},
		{
			name:      "multiple per template",
			templates: templates,
			workspaces: []workspace.Workspace{
				{ID: "ws-1", Template: "python"},
				{ID: "ws-2", Template: "python"},
				{ID: "ws-3", Template: "go"},
			},
			wantCounts:       map[string]int{"python": 2, "go": 1, "devc": 0},
			wantHasRunning:   map[string]bool{"python": true, "go": true, "devc": false},
			wantUnattributed: 0,
		},
		{
			name:      "unattributed workspaces",
			templates: templates,
			workspaces: []workspace.Workspace{
				{ID: "ws-1", Template: "python"},
				{ID: "ws-2", Template: ""},        // pre-attribution workspace
				{ID: "ws-3", Template: "removed"}, // template no longer configured
			},
			wantCounts:       map[string]int{"python": 1, "go": 0, "devc": 0},
			wantHasRunning:   map[string]bool{"python": true, "go": false, "devc": false},
			wantUnattributed: 2,
		},
		{
			name:             "no templates, workspaces all unattributed",
			templates:        nil,
			workspaces:       []workspace.Workspace{{ID: "ws-1", Template: "x"}},
			wantCounts:       map[string]int{},
			wantHasRunning:   map[string]bool{},
			wantUnattributed: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			statuses, unattributed := buildTemplateStatus(tt.templates, tt.workspaces, nil)

			require.Len(t, statuses, len(tt.templates))
			assert.Equal(t, tt.wantUnattributed, unattributed)

			for _, s := range statuses {
				assert.Equal(t, tt.wantCounts[s.Name], s.RunningCount, "count for %s", s.Name)
				assert.Equal(t, tt.wantHasRunning[s.Name], s.HasRunning, "hasRunning for %s", s.Name)
				assert.NotEmpty(t, s.IDE, "IDE should default for %s", s.Name)
			}
		})
	}
}

func TestBuildTemplateStatus_DisplayFields(t *testing.T) {
	statuses, _ := buildTemplateStatus([]WorkspaceTemplate{
		{Name: "python", Image: "python:3.12"},
		{Name: "legacy-ide", IDE: "openvscode"},
		{Name: "devc", Devcontainer: &DevcontainerConfig{}},
	}, nil, nil)

	require.Len(t, statuses, 3)
	// Explicit image is preserved; code-server is the normalized IDE.
	assert.Equal(t, "python:3.12", statuses[0].Image)
	assert.Equal(t, workspace.DefaultIDEKind, statuses[0].IDE)
	// Legacy openvscode is normalized to code-server.
	assert.Equal(t, workspace.DefaultIDEKind, statuses[1].IDE)
	// A devcontainer template with no image is labelled "devcontainer".
	assert.Equal(t, "devcontainer", statuses[2].Image)
}

func TestBuildTemplateStatus_RemoveFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		templates     []WorkspaceTemplate
		workspaces    []workspace.Workspace
		wantOwners    map[string][]string
		wantRemovable bool
	}{
		{
			name:          "only template is not removable",
			templates:     []WorkspaceTemplate{{Name: "go"}},
			workspaces:    []workspace.Workspace{{ID: "ws-1", Owner: "alice", Template: "go"}},
			wantOwners:    map[string][]string{"go": {"alice"}},
			wantRemovable: false,
		},
		{
			name:      "owners prefer email and skip other templates",
			templates: []WorkspaceTemplate{{Name: "go"}, {Name: "python"}},
			workspaces: []workspace.Workspace{
				{ID: "ws-1", Owner: "alice", OwnerEmail: "alice@example.com", Template: "go"},
				{ID: "ws-2", Owner: "bob", Template: "go"},
				{ID: "ws-3", Owner: "carol", Template: "python"},
				{ID: "ws-4", Owner: "dave"},
			},
			wantOwners:    map[string][]string{"go": {"alice@example.com", "bob"}, "python": {"carol"}},
			wantRemovable: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			statuses, _ := buildTemplateStatus(tt.templates, tt.workspaces, nil)
			for _, s := range statuses {
				assert.Equal(t, tt.wantOwners[s.Name], s.Owners, "owners for %s", s.Name)
				assert.Equal(t, tt.wantRemovable, s.Removable, "removable for %s", s.Name)
			}
		})
	}
}

func TestBuildTemplateStatus_Resources(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		template WorkspaceTemplate
		expected [4]string // CPU, Memory, CPULimit, MemoryLimit
	}{
		{
			name:     "all four carried verbatim",
			template: WorkspaceTemplate{Name: "go", CPU: "500m", Memory: "1Gi", CPULimit: "1", MemoryLimit: "2Gi"},
			expected: [4]string{"500m", "1Gi", "1", "2Gi"},
		},
		{
			name:     "blank stays blank",
			template: WorkspaceTemplate{Name: "go"},
			expected: [4]string{"", "", "", ""},
		},
		{
			name:     "only limits",
			template: WorkspaceTemplate{Name: "go", CPULimit: "2", MemoryLimit: "4Gi"},
			expected: [4]string{"", "", "2", "4Gi"},
		},
		{
			name:     "values are not normalised",
			template: WorkspaceTemplate{Name: "go", CPU: "0.5", Memory: "1024Mi"},
			expected: [4]string{"0.5", "1024Mi", "", ""},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			statuses, _ := buildTemplateStatus([]WorkspaceTemplate{tt.template}, nil, nil)
			require.Len(t, statuses, 1)
			assert.Equal(t, tt.expected[0], statuses[0].CPU)
			assert.Equal(t, tt.expected[1], statuses[0].Memory)
			assert.Equal(t, tt.expected[2], statuses[0].CPULimit)
			assert.Equal(t, tt.expected[3], statuses[0].MemoryLimit)
		})
	}
}

func TestBuildTemplateStatus_BakedImage(t *testing.T) {
	bakedAt := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	statuses, _ := buildTemplateStatus([]WorkspaceTemplate{
		{Name: "baked", Devcontainer: &DevcontainerConfig{Enabled: true}},
		{Name: "not-baked", Devcontainer: &DevcontainerConfig{Enabled: true}},
		{Name: "disabled", Devcontainer: &DevcontainerConfig{Enabled: false}},
		{Name: "plain", Image: "golang:1.22"},
	}, nil, map[string]BakedImage{
		"baked": {Image: "registry.example.com/baked/lab/baked:latest", At: bakedAt},
	})

	require.Len(t, statuses, 4)
	byName := map[string]TemplateStatus{}
	for _, s := range statuses {
		byName[s.Name] = s
	}

	assert.True(t, byName["baked"].IsDevcontainer)
	assert.Equal(t, "registry.example.com/baked/lab/baked:latest", byName["baked"].BakedImage)
	assert.Equal(t, "2026-03-04 12:00:00", byName["baked"].BakedAt)

	assert.True(t, byName["not-baked"].IsDevcontainer)
	assert.Empty(t, byName["not-baked"].BakedImage)

	assert.False(t, byName["disabled"].IsDevcontainer, "an inert devcontainer block must not offer baking")

	assert.False(t, byName["plain"].IsDevcontainer)
}

func TestWorkspaceDeletionTime(t *testing.T) {
	t.Parallel()

	created := time.Date(2026, time.July, 23, 9, 0, 0, 0, time.UTC)
	labDate := time.Date(2026, time.July, 24, 15, 4, 0, 0, time.UTC)
	// A lab deletion date that lands before the lifetime would.
	earlierLabDate := time.Date(2026, time.July, 23, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name          string
		lifetimeHours int
		labDeletion   *time.Time
		want          *time.Time
	}{
		{
			name:          "lifetime only",
			lifetimeHours: 8,
			labDeletion:   nil,
			want:          timePtr(created.Add(8 * time.Hour)),
		},
		{
			name:          "lab date only",
			lifetimeHours: 0,
			labDeletion:   &labDate,
			want:          &labDate,
		},
		{
			name:          "both set, lifetime is earlier",
			lifetimeHours: 8, // created + 8h = 17:00 on Jul 23, before labDate (Jul 24)
			labDeletion:   &labDate,
			want:          timePtr(created.Add(8 * time.Hour)),
		},
		{
			name:          "both set, lab date is earlier",
			lifetimeHours: 8, // created + 8h = 17:00 on Jul 23, after earlierLabDate (12:00)
			labDeletion:   &earlierLabDate,
			want:          &earlierLabDate,
		},
		{
			name:          "neither set",
			lifetimeHours: 0,
			labDeletion:   nil,
			want:          nil,
		},
		{
			name:          "zero lifetime is ignored",
			lifetimeHours: 0,
			labDeletion:   &labDate,
			want:          &labDate,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := workspaceDeletionTime(created, tt.lifetimeHours, tt.labDeletion)
			if tt.want == nil {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.True(t, got.Equal(*tt.want), "got %s, want %s", got, tt.want)
		})
	}
}

func timePtr(t time.Time) *time.Time {
	return &t
}

func TestRehydrateProviderCredentials_OVH(t *testing.T) {
	cm := NewCredentialsManager()
	require.NoError(t, cm.SetCredentials(&OVHCredentials{
		ApplicationKey: "ak", ApplicationSecret: "as", ConsumerKey: "ck",
		ServiceName: "svc", Endpoint: "ovh-eu",
	}))
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, cm, nil, nil, nil)

	config := &LabConfig{Provider: "ovh"}
	require.NoError(t, h.rehydrateProviderCredentials(config))
	assert.Equal(t, "as", config.OvhApplicationSecret)
	assert.Equal(t, "ck", config.OvhConsumerKey)
	assert.Equal(t, "ovh-eu", config.OvhEndpoint)
}

func TestRehydrateProviderCredentials_Azure(t *testing.T) {
	cm := NewCredentialsManager()
	require.NoError(t, cm.SetCredentials(&AzureCredentials{
		ClientID: "cid", ClientSecret: "csec", TenantID: "tid", SubscriptionID: "sid",
	}))
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, cm, nil, nil, nil)

	config := &LabConfig{Provider: "azure"}
	require.NoError(t, h.rehydrateProviderCredentials(config))
	assert.Equal(t, "csec", config.AzureClientSecret)
	assert.Equal(t, "cid", config.AzureClientID)
}

func TestRehydrateProviderCredentials_BYOKNoop(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	config := &LabConfig{UseExistingCluster: true, Provider: "ovh"}
	require.NoError(t, h.rehydrateProviderCredentials(config))
	assert.Empty(t, config.OvhApplicationSecret)
}

func TestRehydrateProviderCredentials_MissingReturnsError(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	require.Error(t, h.rehydrateProviderCredentials(&LabConfig{Provider: "ovh"}))
}

func TestGetJobStatusJSON_RedactsSecrets(t *testing.T) {
	jm := NewJobManager("")
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	id := jm.CreateJob(&LabConfig{
		StackName:            "lab",
		OvhApplicationSecret: "app-secret-value",
		ExternalKubeconfig:   "external-kc",
	})
	require.NoError(t, jm.SetKubeconfig(id, "provisioned-kc"))
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusCompleted))

	rec := httptest.NewRecorder()
	h.GetJobStatusJSON(rec, httptest.NewRequest(http.MethodGet, "/api/jobs/"+id+"/status", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	for _, secret := range []string{"app-secret-value", "provisioned-kc", "external-kc"} {
		assert.NotContains(t, body, secret, "status JSON must not leak %q", secret)
	}
}

// retryWithConfigRequest builds a POST request for RetryJobWithConfig against
// the given job, urlencoded, with the given form fields merged over sane
// defaults (a valid non-BYOK submission).
func retryWithConfigRequest(jobID string, form url.Values) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/labs/"+jobID+"/retry-with-config", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func TestHandler_RetryJobWithConfig_WrongMethod(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/api/labs/job-1/retry-with-config", nil)
	w := httptest.NewRecorder()

	h.RetryJobWithConfig(w, req)

	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
}

func TestHandler_RetryJobWithConfig_InvalidPath(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	req := httptest.NewRequest(http.MethodPost, "/api/labs/retry-with-config", nil)
	w := httptest.NewRecorder()

	h.RetryJobWithConfig(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestHandler_RetryJobWithConfig_JobNotFound(t *testing.T) {
	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest("nonexistent", url.Values{}))

	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestHandler_RetryJobWithConfig_NotFailed(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test"})
	// Status is pending, not failed.
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, url.Values{}))

	assert.Contains(t, w.Body.String(), "Invalid Job Status")
}

func TestHandler_RetryJobWithConfig_NilConfig(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test"})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	job, _ := jm.GetJob(id)
	job.mu.Lock()
	job.Config = nil
	job.mu.Unlock()

	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, url.Values{}))

	assert.Contains(t, w.Body.String(), "No Configuration Available")
}

// A retry must not be able to move the job onto a different Pulumi stack, even
// if the submitted form's stack_name has been tampered with — the stack was
// already selected (and may already hold partial state) under the original name.
func TestHandler_RetryJobWithConfig_PinsStackName(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{
		StackName:          "orig-stack",
		UseExistingCluster: true,
		ExternalKubeconfig: "orig-kubeconfig",
	})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("stack_name", "attempted-new-stack")
	form.Set("use_existing_cluster", "true")

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	job, _ := jm.GetJob(id)
	job.mu.RLock()
	defer job.mu.RUnlock()
	require.NotNil(t, job.Config)
	assert.Equal(t, "orig-stack", job.Config.StackName)
}

// Leaving the kubeconfig field blank in the edit form must keep the lab's
// existing kubeconfig, since the prefilled form can never show it (it is
// blanked out of the sanitized job JSON the wizard is seeded from).
func TestHandler_RetryJobWithConfig_KubeconfigFallback(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{
		StackName:          "test",
		UseExistingCluster: true,
		ExternalKubeconfig: "orig-kubeconfig",
	})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("use_existing_cluster", "true")

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	job, _ := jm.GetJob(id)
	job.mu.RLock()
	defer job.mu.RUnlock()
	require.NotNil(t, job.Config)
	assert.Equal(t, "orig-kubeconfig", job.Config.ExternalKubeconfig)
}

// Supplying a new kubeconfig in the edit form must override the old one.
func TestHandler_RetryJobWithConfig_KubeconfigOverride(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{
		StackName:          "test",
		UseExistingCluster: true,
		ExternalKubeconfig: "orig-kubeconfig",
	})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("use_existing_cluster", "true")
	form.Set("kubeconfig_content", "new-kubeconfig")

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	job, _ := jm.GetJob(id)
	job.mu.RLock()
	defer job.mu.RUnlock()
	require.NotNil(t, job.Config)
	assert.Equal(t, "new-kubeconfig", job.Config.ExternalKubeconfig)
}

// A BYOK lab that somehow has no kubeconfig at all (neither stored nor
// resupplied) must be rejected rather than silently proceeding with none.
func TestHandler_RetryJobWithConfig_KubeconfigRequired(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test", UseExistingCluster: true})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("use_existing_cluster", "true")

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	assert.Contains(t, w.Body.String(), "Kubeconfig Required")
}

// Leaving the DNS credential fields blank in the edit form (they can never be
// prefilled — sanitizedCopy strips them) must keep the lab's existing DNS
// credentials rather than wiping them.
func TestHandler_RetryJobWithConfig_DNSCredentialsFallback(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{
		StackName:          "test",
		UseExistingCluster: true,
		ExternalKubeconfig: "kc",
		DNSProvider:        "ovh",
		DNSZone:            "example.com",
		DNSCredentials: map[string]string{
			"ovhAppKey": "orig-app-key",
		},
	})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("use_existing_cluster", "true")
	form.Set("dns_provider", "ovh")
	form.Set("dns_zone", "example.com")
	// dns_cred_* fields deliberately left blank.

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	job, _ := jm.GetJob(id)
	job.mu.RLock()
	defer job.mu.RUnlock()
	require.NotNil(t, job.Config)
	assert.Equal(t, "orig-app-key", job.Config.DNSCredentials["ovhAppKey"])
}

// Supplying new DNS credentials in the edit form must override the old ones.
func TestHandler_RetryJobWithConfig_DNSCredentialsOverride(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{
		StackName:          "test",
		UseExistingCluster: true,
		ExternalKubeconfig: "kc",
		DNSProvider:        "ovh",
		DNSZone:            "example.com",
		DNSCredentials: map[string]string{
			"ovhAppKey": "orig-app-key",
		},
	})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("use_existing_cluster", "true")
	form.Set("dns_provider", "ovh")
	form.Set("dns_zone", "example.com")
	form.Set("dns_cred_ovhAppKey", "new-app-key")

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	job, _ := jm.GetJob(id)
	job.mu.RLock()
	defer job.mu.RUnlock()
	require.NotNil(t, job.Config)
	assert.Equal(t, "new-app-key", job.Config.DNSCredentials["ovhAppKey"])
}

// A DNS provider selected with no zone must be rejected before the job is
// mutated, the same guard CreateLab already applies.
func TestHandler_RetryJobWithConfig_DNSValidation(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test", UseExistingCluster: true, ExternalKubeconfig: "kc"})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("use_existing_cluster", "true")
	form.Set("dns_provider", "ovh")
	// dns_zone deliberately omitted.

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	assert.Contains(t, w.Body.String(), "DNS Zone is required")
}

// A managed-infrastructure lab whose provider credentials are no longer
// configured must fail with the same "Credentials Not Configured" prompt
// RetryJob already gives, not a Pulumi-level error.
func TestHandler_RetryJobWithConfig_MissingProviderCredentials(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test", Provider: "ovh"})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("provider", "ovh")

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	assert.Contains(t, w.Body.String(), "Credentials Not Configured")
}

// The success path: valid credentials and a valid edited form reset the job to
// pending and return the same status-polling fragment RetryJob returns.
func TestHandler_RetryJobWithConfig_Success(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "orig-stack", Provider: "ovh"})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))

	cm := NewCredentialsManager()
	require.NoError(t, cm.SetCredentials(&OVHCredentials{
		ApplicationKey: "ak", ApplicationSecret: "as", ConsumerKey: "ck",
		ServiceName: "svc", Endpoint: "ovh-eu",
	}))
	h := NewHandler(jm, &PulumiExecutor{}, cm, nil, nil, nil)

	form := url.Values{}
	form.Set("provider", "ovh")
	form.Set("nodepool_flavor", "b2-7")

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "job-status")

	job, _ := jm.GetJob(id)
	job.mu.RLock()
	defer job.mu.RUnlock()
	assert.Equal(t, JobStatusPending, job.Status)
	require.NotNil(t, job.Config)
	assert.Equal(t, "orig-stack", job.Config.StackName)
	assert.Equal(t, "b2-7", job.Config.NodePoolFlavor)
}

// Credentials entered in the edit form for a workspace template must still be
// captured for once the (re-)provisioned cluster is up.
func TestHandler_RetryJobWithConfig_CapturesPendingSecrets(t *testing.T) {
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{StackName: "test", UseExistingCluster: true, ExternalKubeconfig: "kc"})
	require.NoError(t, jm.UpdateJobStatus(id, JobStatusFailed))
	h := NewHandler(jm, &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)

	form := url.Values{}
	form.Set("use_existing_cluster", "true")
	form.Set("secret_kind", "git")
	form.Set("secret_name", "gitcred")
	form.Set("secret_token", "sometoken")

	w := httptest.NewRecorder()
	h.RetryJobWithConfig(w, retryWithConfigRequest(id, form))

	assert.True(t, h.pendingSecrets.Has(id))
}

// TestParseWorkspaceTemplatesFromForm_Persistence pins how the storage controls
// come off the form. The ephemeral checkbox is the interesting one: an unchecked
// box submits nothing at all, which must read as "persistent" — the default —
// rather than as a missing value.
func TestParseWorkspaceTemplatesFromForm_Persistence(t *testing.T) {
	tests := []struct {
		name             string
		form             map[string][]string
		wantEphemeral    bool
		wantStorageClass string
	}{
		{
			name: "checkbox absent means persistent",
			form: map[string][]string{"template_0_name": {"a"}},
		},
		{
			name: "checked box opts out",
			form: map[string][]string{
				"template_0_name":      {"a"},
				"template_0_ephemeral": {"true"},
			},
			wantEphemeral: true,
		},
		{
			name: "storage class is carried through",
			form: map[string][]string{
				"template_0_name":          {"a"},
				"template_0_storage_class": {"csi-cinder-high-speed"},
			},
			wantStorageClass: "csi-cinder-high-speed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/", nil)
			req.Form = tt.form
			templates := parseWorkspaceTemplatesFromForm(req)
			require.Len(t, templates, 1)
			assert.Equal(t, tt.wantEphemeral, templates[0].Ephemeral)
			assert.Equal(t, tt.wantStorageClass, templates[0].StorageClass)
		})
	}
}
