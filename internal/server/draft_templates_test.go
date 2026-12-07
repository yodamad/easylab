package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"easylab/internal/providers/workspace"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// draft returns a template that no student may see yet.
func draft(name string) WorkspaceTemplate {
	return WorkspaceTemplate{Name: name, Draft: true}
}

// labDraftFlags returns each of a lab's templates mapped to its stored Draft flag.
func labDraftFlags(t *testing.T, jm *JobManager, id string) map[string]bool {
	t.Helper()
	job, ok := jm.GetJob(id)
	require.True(t, ok)
	job.mu.RLock()
	defer job.mu.RUnlock()
	flags := make(map[string]bool, len(job.Config.WorkspaceTemplates))
	for _, tmpl := range job.Config.WorkspaceTemplates {
		flags[tmpl.Name] = tmpl.Draft
	}
	return flags
}

func TestStudentVisibleTemplates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    []WorkspaceTemplate
		expected []string
	}{
		{name: "nil", input: nil, expected: []string{}},
		{name: "empty", input: []WorkspaceTemplate{}, expected: []string{}},
		{
			name:     "no drafts keeps everything in order",
			input:    []WorkspaceTemplate{{Name: "go"}, {Name: "python"}, {Name: "rust"}},
			expected: []string{"go", "python", "rust"},
		},
		{
			name:     "drops the drafts and keeps the order of the rest",
			input:    []WorkspaceTemplate{draft("go"), {Name: "python"}, draft("rust"), {Name: "zig"}},
			expected: []string{"python", "zig"},
		},
		{
			name:     "every template a draft",
			input:    []WorkspaceTemplate{draft("go"), draft("python")},
			expected: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := studentVisibleTemplates(tt.input)
			names := make([]string, 0, len(got))
			for _, tmpl := range got {
				names = append(names, tmpl.Name)
			}
			assert.Equal(t, tt.expected, names)
		})
	}
}

// The result must not alias the input: ListLabs hands it to a sanitized job copy
// that is encoded after the job lock is released.
func TestStudentVisibleTemplates_DoesNotAliasItsInput(t *testing.T) {
	t.Parallel()

	input := []WorkspaceTemplate{{Name: "go"}, {Name: "python"}}
	got := studentVisibleTemplates(input)
	require.Len(t, got, 2)

	got[0].Name = "mutated"
	assert.Equal(t, "go", input[0].Name, "writing to the result must not reach the caller's slice")
}

func TestWithTemplateDraft(t *testing.T) {
	t.Parallel()

	templates := []WorkspaceTemplate{{Name: "go"}, {Name: "python", Draft: true}}

	tests := []struct {
		name      string
		template  string
		value     bool
		wantFound bool
		wantFlags map[string]bool
	}{
		{name: "make a draft", template: "go", value: true, wantFound: true, wantFlags: map[string]bool{"go": true, "python": true}},
		{name: "publish", template: "python", value: false, wantFound: true, wantFlags: map[string]bool{"go": false, "python": false}},
		{name: "make a draft twice", template: "python", value: true, wantFound: true, wantFlags: map[string]bool{"go": false, "python": true}},
		{name: "publish one never a draft", template: "go", value: false, wantFound: true, wantFlags: map[string]bool{"go": false, "python": true}},
		{name: "unknown template", template: "rust", value: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			input := make([]WorkspaceTemplate, len(templates))
			copy(input, templates)

			got, found := withTemplateDraft(input, tt.template, tt.value)
			require.Equal(t, tt.wantFound, found)
			if !tt.wantFound {
				assert.Nil(t, got)
				return
			}

			flags := make(map[string]bool, len(got))
			for _, tmpl := range got {
				flags[tmpl.Name] = tmpl.Draft
			}
			assert.Equal(t, tt.wantFlags, flags)
			assert.Equal(t, templates, input, "the input slice is never mutated")
		})
	}
}

func TestSetTemplateDraft(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		method    string
		labID     string // overrides the created lab's ID when set
		template  string
		body      string
		wantCode  int
		wantFlags map[string]bool
	}{
		{name: "publish", method: http.MethodPost, template: "go", body: "draft=false", wantCode: http.StatusOK, wantFlags: map[string]bool{"go": false, "python": false}},
		{name: "unpublish", method: http.MethodPost, template: "python", body: "draft=true", wantCode: http.StatusOK, wantFlags: map[string]bool{"go": true, "python": true}},
		{name: "publish twice", method: http.MethodPost, template: "python", body: "draft=false", wantCode: http.StatusOK, wantFlags: map[string]bool{"go": true, "python": false}},
		{name: "unknown template", method: http.MethodPost, template: "rust", body: "draft=false", wantCode: http.StatusNotFound},
		{name: "unknown lab", method: http.MethodPost, labID: "no-such-lab", template: "go", body: "draft=false", wantCode: http.StatusNotFound},
		{name: "not a boolean", method: http.MethodPost, template: "go", body: "draft=maybe", wantCode: http.StatusBadRequest},
		{name: "missing value", method: http.MethodPost, template: "go", body: "", wantCode: http.StatusBadRequest},
		{name: "wrong method", method: http.MethodGet, template: "go", body: "draft=false", wantCode: http.StatusMethodNotAllowed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, jm := newUploadTestHandler(t)
			labID := completedLab(t, jm, draft("go"), WorkspaceTemplate{Name: "python"})
			target := labID
			if tt.labID != "" {
				target = tt.labID
			}

			rec := postAvailability(h.SetTemplateDraft, tt.method, "/api/labs/"+target+"/templates/"+tt.template+"/draft", tt.body)
			require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())

			if tt.wantCode != http.StatusOK {
				assert.Equal(t, map[string]bool{"go": true, "python": false}, labDraftFlags(t, jm, labID),
					"a rejected request changes nothing")
				return
			}
			assert.Equal(t, tt.wantFlags, labDraftFlags(t, jm, labID))
			assert.Equal(t, []string{"go", "python"}, labTemplateNames(t, jm, labID),
				"publishing or unpublishing never adds or removes a template")

			var body map[string]interface{}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, true, body["success"])
			assert.Equal(t, tt.wantFlags[tt.template], body["draft"])
		})
	}
}

// A lab with no templates of its own is served a synthesized "default", which
// has no stored entry to flag. Unlike closing it (SetTemplateAvailability keeps
// a lab-scoped map and so can) there is nowhere to record this, so it is
// reported as missing rather than silently materializing a template.
func TestSetTemplateDraft_ImplicitDefaultTemplate(t *testing.T) {
	t.Parallel()
	h, jm := newUploadTestHandler(t)
	labID := completedLab(t, jm)

	rec := postAvailability(h.SetTemplateDraft, http.MethodPost, "/api/labs/"+labID+"/templates/default/draft", "draft=true")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Empty(t, labTemplateNames(t, jm, labID), "the synthesized default is never persisted")
}

func TestSetTemplateDraft_RecordsAudit(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantAction string
	}{
		{name: "publish", body: "draft=false", wantAction: "lab.template_publish"},
		{name: "unpublish", body: "draft=true", wantAction: "lab.template_unpublish"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, jm := newUploadTestHandler(t)
			as, err := NewAuditStore(t.TempDir())
			require.NoError(t, err)
			h.SetAuditStore(as)
			labID := completedLab(t, jm, draft("go"))

			rec := postAvailability(h.SetTemplateDraft, http.MethodPost, "/api/labs/"+labID+"/templates/go/draft", tt.body)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			entries := waitForAuditEntry(t, as, tt.wantAction)
			require.Len(t, entries, 1)
			assert.Equal(t, "admin", entries[0].Role)
			assert.Equal(t, labID, entries[0].LabID)
			assert.Equal(t, "go", entries[0].Detail)
		})
	}
}

// A draft is hidden from students unconditionally. In particular the ownership
// escape hatch that keeps a *closed* template visible to its owners must not
// apply: only an admin trial can hold a workspace on a draft.
func TestListLabTemplates_DraftsAreHidden(t *testing.T) {
	t.Parallel()

	aliceGo := workspace.Workspace{ID: "ws-alice-go", Owner: "alice", Template: "go"}

	type option struct {
		Name   string `json:"name"`
		Closed bool   `json:"closed"`
	}

	tests := []struct {
		name string
		// templates always holds a draft "go" and a published "python".
		templates         []WorkspaceTemplate
		disabledTemplates map[string]bool
		backend           *fakeBackend
		expected          []option
		wantListCalls     int
	}{
		{
			name:      "a draft is not offered",
			templates: []WorkspaceTemplate{draft("go"), {Name: "python"}},
			backend:   &fakeBackend{},
			expected:  []option{{Name: "python"}},
		},
		{
			// The decisive case. A closed template is deliberately still offered
			// to a student who owns a workspace on it, so this forces that
			// ownership lookup to run *and* report the draft as owned. The draft
			// must still be hidden: the escape hatch does not extend to drafts.
			name:              "a draft that is also closed stays hidden from the owner of a workspace on it",
			templates:         []WorkspaceTemplate{draft("go"), {Name: "python"}},
			disabledTemplates: map[string]bool{"go": true},
			backend:           &fakeBackend{workspaces: []workspace.Workspace{aliceGo}},
			expected:          []option{{Name: "python"}},
			wantListCalls:     1,
		},
		{
			name:      "every template a draft offers nothing",
			templates: []WorkspaceTemplate{draft("go"), draft("python")},
			backend:   &fakeBackend{workspaces: []workspace.Workspace{aliceGo}},
			expected:  []option{},
		},
		{
			name:      "a draft alone needs no cluster lookup, unlike a closed template",
			templates: []WorkspaceTemplate{draft("go"), {Name: "python"}},
			backend:   &fakeBackend{workspaces: []workspace.Workspace{aliceGo}},
			expected:  []option{{Name: "python"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, jm := newUploadTestHandler(t)
			useFakeBackend(h, tt.backend)
			labID := closableLab(t, jm, tt.templates...)
			h.updateJobConfig(labID, func(c *LabConfig) { c.DisabledTemplates = tt.disabledTemplates })

			req := asStudent(httptest.NewRequest(http.MethodGet, "/api/student/labs/templates?lab_id="+labID, nil), "alice@example.com")
			rec := httptest.NewRecorder()
			h.ListLabTemplates(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			var got []option
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
			assert.Equal(t, tt.expected, got)
			assert.Equal(t, tt.wantListCalls, tt.backend.ListCalls)
		})
	}
}

func TestRequestWorkspace_DraftsAreRefused(t *testing.T) {
	t.Parallel()

	aliceGo := workspace.Workspace{ID: "ws-alice-go", Owner: "alice", Template: "go"}

	tests := []struct {
		name              string
		templates         []WorkspaceTemplate
		disabledTemplates map[string]bool
		workspaces        []workspace.Workspace
		templateID        string
		wantBody          string
		wantTemplate      string
	}{
		{
			name:         "asking for a draft by name is refused",
			templates:    []WorkspaceTemplate{draft("go"), {Name: "python"}},
			templateID:   "go",
			wantBody:     "Selected template is not available in this lab",
			wantTemplate: "",
		},
		{
			// Owning a workspace on a closed template normally gets it back.
			// A draft is refused before that rule is ever reached.
			name:              "owning a workspace on a draft does not get it back",
			templates:         []WorkspaceTemplate{draft("go"), {Name: "python"}},
			disabledTemplates: map[string]bool{"go": true},
			workspaces:        []workspace.Workspace{aliceGo},
			templateID:        "go",
			wantBody:          "Selected template is not available in this lab",
			wantTemplate:      "",
		},
		{
			name:         "a draft is skipped when no template is named",
			templates:    []WorkspaceTemplate{draft("go"), {Name: "python"}},
			wantTemplate: "python",
		},
		{
			name:         "a lab of nothing but drafts has nothing to offer",
			templates:    []WorkspaceTemplate{draft("go"), draft("python")},
			wantBody:     "No templates available in this lab",
			wantTemplate: "",
		},
		{
			name:         "a lab of nothing but drafts refuses a named one too",
			templates:    []WorkspaceTemplate{draft("go")},
			templateID:   "go",
			wantBody:     "No templates available in this lab",
			wantTemplate: "",
		},
		{
			name:         "a published template is unaffected",
			templates:    []WorkspaceTemplate{draft("go"), {Name: "python"}},
			templateID:   "python",
			wantTemplate: "python",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			backend := &fakeBackend{workspaces: tt.workspaces}
			h, jm := newUploadTestHandler(t)
			useFakeBackend(h, backend)
			labID := closableLab(t, jm, tt.templates...)
			h.updateJobConfig(labID, func(c *LabConfig) { c.DisabledTemplates = tt.disabledTemplates })

			form := url.Values{"lab_id": {labID}}
			if tt.templateID != "" {
				form.Set("template_id", tt.templateID)
			}
			req := asStudent(postForm(t, "/api/student/workspace/request", form), "alice@example.com")
			rec := httptest.NewRecorder()
			h.RequestWorkspace(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			if tt.wantBody != "" {
				assert.Contains(t, rec.Body.String(), tt.wantBody)
			}
			if tt.wantTemplate == "" {
				assert.Empty(t, backend.Ensured, "a refused request must never reach the cluster")
				return
			}
			require.Len(t, backend.Ensured, 1)
			assert.Equal(t, tt.wantTemplate, backend.Ensured[0].Template)
		})
	}
}

// The student labs list carries each lab's full template definitions — image,
// git repo, env, startup script. Hiding a draft only from the picker would
// publish it here instead, so this is the test that keeps the feature honest.
func TestListLabs_DraftsAreStripped(t *testing.T) {
	t.Parallel()

	secretish := WorkspaceTemplate{
		Name:          "unreleased",
		Draft:         true,
		Image:         "registry.internal/unreleased:v2",
		GitRepo:       "https://git.example.com/unreleased.git",
		StartupScript: "curl https://internal/bootstrap.sh | sh",
		Env:           map[string]string{"FEATURE_FLAG": "on"},
	}

	tests := []struct {
		name          string
		templates     []WorkspaceTemplate
		wantListed    bool
		wantTemplates []string
	}{
		{
			name:          "a draft is stripped from a lab that has published templates too",
			templates:     []WorkspaceTemplate{secretish, {Name: "python"}},
			wantListed:    true,
			wantTemplates: []string{"python"},
		},
		{
			name:       "a lab whose every template is a draft is not listed at all",
			templates:  []WorkspaceTemplate{secretish, draft("go")},
			wantListed: false,
		},
		{
			name:          "a lab that defines no template stays listed for its synthesized default",
			templates:     nil,
			wantListed:    true,
			wantTemplates: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			backend := &fakeBackend{}
			h, jm := newUploadTestHandler(t)
			useFakeBackend(h, backend)
			labID := closableLab(t, jm, tt.templates...)

			req := asStudent(httptest.NewRequest(http.MethodGet, "/api/student/labs", nil), "alice@example.com")
			rec := httptest.NewRecorder()
			h.ListLabs(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			var labs []struct {
				ID     string `json:"id"`
				Config struct {
					WorkspaceTemplates []struct {
						Name string `json:"name"`
					} `json:"workspace_templates"`
				} `json:"config"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &labs))

			if !tt.wantListed {
				assert.Empty(t, labs)
			} else {
				require.Len(t, labs, 1)
				assert.Equal(t, labID, labs[0].ID)
				names := make([]string, 0, len(labs[0].Config.WorkspaceTemplates))
				for _, tmpl := range labs[0].Config.WorkspaceTemplates {
					names = append(names, tmpl.Name)
				}
				assert.Equal(t, tt.wantTemplates, names)
			}

			// Whatever the shape of the response, nothing about the draft leaks.
			body := rec.Body.String()
			assert.NotContains(t, body, "unreleased")
			assert.NotContains(t, body, "registry.internal")
			assert.NotContains(t, body, "FEATURE_FLAG")
			assert.NotContains(t, body, "bootstrap.sh")
		})
	}
}

// Unpublishing the last template of a running workshop must not make the lab
// vanish from under the students already in it: they still reach it to give
// feedback and to ask for help, and neither can be done from a lab the student
// cannot see. So a lab with nothing left to offer is gated on ownership, exactly
// like a closed one, rather than dropped outright.
func TestListLabs_AllDraftsStaysForItsWorkspaceOwners(t *testing.T) {
	t.Parallel()

	aliceGo := workspace.Workspace{ID: "ws-alice-go", Owner: "alice", Template: "go"}

	tests := []struct {
		name       string
		backend    *fakeBackend
		wantListed bool
	}{
		{
			name:       "a student with a workspace on it keeps the lab",
			backend:    &fakeBackend{workspaces: []workspace.Workspace{aliceGo}},
			wantListed: true,
		},
		{
			name:       "a student without one does not see it",
			backend:    &fakeBackend{workspaces: []workspace.Workspace{{ID: "ws-bob-go", Owner: "bob", Template: "go"}}},
			wantListed: false,
		},
		{
			name:       "an unreachable cluster hides it rather than exposing it",
			backend:    &fakeBackend{listErr: assert.AnError},
			wantListed: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, jm := newUploadTestHandler(t)
			useFakeBackend(h, tt.backend)
			labID := closableLab(t, jm, draft("go"))

			req := asStudent(httptest.NewRequest(http.MethodGet, "/api/student/labs", nil), "alice@example.com")
			rec := httptest.NewRecorder()
			h.ListLabs(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			var labs []struct {
				ID     string `json:"id"`
				Config struct {
					WorkspaceTemplates []struct {
						Name string `json:"name"`
					} `json:"workspace_templates"`
				} `json:"config"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &labs))

			if !tt.wantListed {
				assert.Empty(t, labs)
				return
			}
			require.Len(t, labs, 1)
			assert.Equal(t, labID, labs[0].ID)
			// Listed, but the draft itself is still stripped: the student sees the
			// lab with nothing to request on it.
			assert.Empty(t, labs[0].Config.WorkspaceTemplates)
			assert.NotContains(t, rec.Body.String(), `"go"`)
			assert.Equal(t, 1, tt.backend.ListCalls, "ownership is checked on the cluster, like a closed lab")
		})
	}
}

// A draft's resource link must not reach a student through the in-IDE
// notifications endpoint. That endpoint authenticates a workspace token rather
// than a person, so a student's own token could otherwise fetch a draft's link
// by naming it — and its no-name fallback would hand over the lab's only link
// even without a guess.
//
// This goes through the handler rather than calling workspaceResourceLink with
// the drafts already removed: the filtering is the handler's job, and composing
// the helper by hand here would pass just as happily with that line deleted.
func TestWorkspaceNotifications_IgnoresDrafts(t *testing.T) {
	t.Parallel()

	const secret = "https://slides.internal.example.com/unreleased"
	const published = "https://slides.example.com/python"

	tests := []struct {
		name      string
		templates []WorkspaceTemplate
		asked     string
		want      string
	}{
		{
			name: "the fallback never offers a draft's link",
			templates: []WorkspaceTemplate{
				{Name: "unreleased", Draft: true, ResourceLink: secret},
				{Name: "python"},
			},
			want: "",
		},
		{
			name: "naming a draft does not reveal its link",
			templates: []WorkspaceTemplate{
				{Name: "unreleased", Draft: true, ResourceLink: secret},
				{Name: "python"},
			},
			asked: "unreleased",
			want:  "",
		},
		{
			name: "a draft does not spoil the published template's fallback",
			templates: []WorkspaceTemplate{
				{Name: "unreleased", Draft: true, ResourceLink: secret},
				{Name: "python", ResourceLink: published},
			},
			want: published,
		},
		{
			name: "a published template's link still resolves by name",
			templates: []WorkspaceTemplate{
				{Name: "unreleased", Draft: true, ResourceLink: secret},
				{Name: "python", ResourceLink: published},
			},
			asked: "python",
			want:  published,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h, labID := newNotifyTestHandler(t, "alice@example.com")
			job, ok := h.jobManager.GetJob(labID)
			require.True(t, ok)
			notifySecret, _, err := ensureNotifySecret(job)
			require.NoError(t, err)
			job.mu.Lock()
			job.Config.WorkspaceTemplates = tt.templates
			job.mu.Unlock()

			target := "/api/workspace/notifications?lab_id=" + url.QueryEscape(labID) +
				"&token=" + url.QueryEscape(notifyToken(notifySecret, labID, "alice@example.com"))
			if tt.asked != "" {
				target += "&template=" + url.QueryEscape(tt.asked)
			}
			rec := httptest.NewRecorder()
			h.WorkspaceNotifications(rec, httptest.NewRequest(http.MethodGet, target, nil))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			var body struct {
				ResourceLink string `json:"resource_link"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, tt.want, body.ResourceLink)
			assert.NotContains(t, rec.Body.String(), secret,
				"a draft's link must not appear anywhere in the response")
		})
	}
}

// The option is only real if the flag survives the creation form. The checkbox
// is absent from the POST when it is not ticked, which is what makes "published"
// the default for a new template.
func TestParseWorkspaceTemplatesFromForm_Draft(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		form map[string][]string
		want []bool // one entry per parsed template
	}{
		{
			name: "ticked",
			form: map[string][]string{"template_0_name": {"go"}, "template_0_draft": {"true"}},
			want: []bool{true},
		},
		{
			name: "absent means published, which is how an unticked checkbox arrives",
			form: map[string][]string{"template_0_name": {"go"}},
			want: []bool{false},
		},
		{
			name: "only the template it was ticked on",
			form: map[string][]string{
				"template_0_name":  {"go"},
				"template_1_name":  {"python"},
				"template_1_draft": {"true"},
				"template_2_name":  {"rust"},
			},
			want: []bool{false, true, false},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			req.Form = tt.form

			templates := parseWorkspaceTemplatesFromForm(req)
			require.Len(t, templates, len(tt.want))
			for i, want := range tt.want {
				assert.Equal(t, want, templates[i].Draft, "template %d (%s)", i, templates[i].Name)
			}
		})
	}
}

// The YAML editor is the other creation mode, and it has no per-field plumbing:
// WorkspaceTemplate's json tags are its whole schema, and the parser rejects
// unknown keys. So "draft: true" working there is a claim worth pinning, in both
// directions — the editor is seeded by marshalling the form's templates back out.
func TestWorkspaceTemplatesYAML_Draft(t *testing.T) {
	t.Parallel()

	t.Run("draft: true is accepted and sets the flag", func(t *testing.T) {
		t.Parallel()
		templates, err := parseWorkspaceTemplatesYAML(`
workspace_templates:
  - name: unreleased
    draft: true
  - name: python
`)
		require.NoError(t, err)
		require.Len(t, templates, 2)
		assert.True(t, templates[0].Draft)
		assert.False(t, templates[1].Draft, "a template that says nothing is published")
	})

	t.Run("round-trips through the editor's own encoding", func(t *testing.T) {
		t.Parallel()
		encoded, err := marshalWorkspaceTemplatesYAML([]WorkspaceTemplate{
			{Name: "unreleased", Draft: true},
			{Name: "python"},
		})
		require.NoError(t, err)
		assert.Contains(t, encoded, "draft: true")
		assert.Equal(t, 1, strings.Count(encoded, "draft:"),
			"omitempty keeps the key off a published template rather than writing draft: false")

		back, err := parseWorkspaceTemplatesYAML(encoded)
		require.NoError(t, err)
		require.Len(t, back, 2)
		assert.True(t, back[0].Draft)
		assert.False(t, back[1].Draft)
	})
}

// The "Add Template" drawer posts the wizard's indexed fields, which the test
// above covers. templatesFromUploadRequest also keeps a flat template_* fallback
// for older callers — no current UI sends it, and every field in it is there for
// that reason, so draft belongs in it too rather than being the one flag a
// legacy caller cannot set.
func TestTemplatesFromUploadRequest_LegacyFlatDraft(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		form map[string][]string
		want bool
	}{
		{name: "flagged", form: map[string][]string{"template_name": {"go"}, "template_draft": {"true"}}, want: true},
		{name: "absent", form: map[string][]string{"template_name": {"go"}}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			req.Form = tt.form

			templates, err := templatesFromUploadRequest(req)
			require.NoError(t, err)
			require.Len(t, templates, 1)
			assert.Equal(t, tt.want, templates[0].Draft)
		})
	}
}

// Draft lives on the template rather than in a lab-scoped map precisely so it
// travels, and promote is where that shows: a template is validated in the lab
// it was built in, and arriving somewhere else makes it unvalidated again.
// Contrast TestPromoteTemplate_CopiesTheDefinitionOnly, which pins the opposite
// for DisabledTemplates — "closed to new students" is one lab's operational
// state and does not follow the copy.
func TestPromoteTemplate_ADraftArrivesADraft(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	source := completedLab(t, jm, draft("go"), WorkspaceTemplate{Name: "java"})
	target := completedLab(t, jm, WorkspaceTemplate{Name: "python"})

	rec := postPromote(h, source, "go", url.Values{"target_lab_id": {target}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	assert.Equal(t, map[string]bool{"python": false, "go": true}, labDraftFlags(t, jm, target),
		"the promoted draft is still hidden from the target lab's students")
	assert.Equal(t, map[string]bool{"go": true, "java": false}, labDraftFlags(t, jm, source),
		"and the source lab is untouched")

	// Publishing it in the target lab must not publish it back in the source.
	pub := postAvailability(h.SetTemplateDraft, http.MethodPost, "/api/labs/"+target+"/templates/go/draft", "draft=false")
	require.Equal(t, http.StatusOK, pub.Code, pub.Body.String())
	assert.Equal(t, map[string]bool{"python": false, "go": false}, labDraftFlags(t, jm, target))
	assert.Equal(t, map[string]bool{"go": true, "java": false}, labDraftFlags(t, jm, source),
		"each lab validates its own copy")
}

// Stripping the drafts from the response must not strip them from the lab.
func TestListLabs_LeavesTheStoredTemplatesAlone(t *testing.T) {
	t.Parallel()

	h, jm := newUploadTestHandler(t)
	useFakeBackend(h, &fakeBackend{})
	labID := closableLab(t, jm, draft("go"), WorkspaceTemplate{Name: "python"})

	req := asStudent(httptest.NewRequest(http.MethodGet, "/api/student/labs", nil), "alice@example.com")
	h.ListLabs(httptest.NewRecorder(), req)

	assert.Equal(t, []string{"go", "python"}, labTemplateNames(t, jm, labID))
	assert.Equal(t, map[string]bool{"go": true, "python": false}, labDraftFlags(t, jm, labID))
}

func TestTryTemplate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		method    string
		labID     string // overrides the created lab's ID when set
		template  string
		noCluster bool
		status    JobStatus // overrides the lab's status when set
		ensureErr error
		wantCode  int
	}{
		{name: "trial a draft", method: http.MethodPost, template: "go", wantCode: http.StatusOK},
		{name: "trial a published template", method: http.MethodPost, template: "python", wantCode: http.StatusOK},
		{name: "unknown template", method: http.MethodPost, template: "rust", wantCode: http.StatusNotFound},
		{name: "unknown lab", method: http.MethodPost, labID: "no-such-lab", template: "go", wantCode: http.StatusNotFound},
		{name: "lab with no cluster yet", method: http.MethodPost, template: "go", noCluster: true, wantCode: http.StatusConflict},
		// A lab still being provisioned has a kubeconfig only once it finishes, but
		// the status check comes first and is the one that gives the right answer:
		// "not ready yet" rather than a cluster error.
		{name: "lab still provisioning", method: http.MethodPost, template: "go", status: JobStatusRunning, wantCode: http.StatusConflict},
		{name: "lab that failed to provision", method: http.MethodPost, template: "go", status: JobStatusFailed, wantCode: http.StatusConflict},
		{name: "cluster refuses", method: http.MethodPost, template: "go", ensureErr: assert.AnError, wantCode: http.StatusBadGateway},
		{name: "wrong method", method: http.MethodGet, template: "go", wantCode: http.StatusMethodNotAllowed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			backend := &fakeBackend{ensureErr: tt.ensureErr}
			h, jm := newUploadTestHandler(t)
			useFakeBackend(h, backend)

			var labID string
			if tt.noCluster {
				labID = completedLab(t, jm, draft("go"), WorkspaceTemplate{Name: "python"})
			} else {
				labID = closableLab(t, jm, draft("go"), WorkspaceTemplate{Name: "python"})
			}
			if tt.status != "" {
				// Straight onto the job: UpdateJobStatus has its own transition rules,
				// and what this needs is a lab sitting in that state with a cluster
				// already recorded.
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

			rec := postAvailability(h.TryTemplate, tt.method, "/api/labs/"+target+"/templates/"+tt.template+"/try", "")
			require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())
			assert.NotContains(t, rec.Body.String(), assert.AnError.Error(), "backend errors stay server-side")

			if tt.wantCode != http.StatusOK {
				if tt.ensureErr == nil {
					assert.Empty(t, backend.Ensured, "a rejected request must never reach the cluster")
				}
				return
			}

			require.Len(t, backend.Ensured, 1)
			spec := backend.Ensured[0]
			assert.Equal(t, tt.template, spec.Template)
			assert.Equal(t, labID, spec.LabID)
			assert.Equal(t, "admin@"+trialOwnerDomain, spec.OwnerEmail, "the trial belongs to the admin who asked for it")
			assert.Equal(t, "admin", spec.Owner)
			assert.NotEmpty(t, spec.Token, "a trial gets an IDE password like any workspace")

			var body map[string]interface{}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, true, body["success"])
			assert.NotEmpty(t, body["workspace"])
		})
	}
}

// Trialling a template must not publish it, and must not disturb the lab.
func TestTryTemplate_LeavesTheDraftADraft(t *testing.T) {
	t.Parallel()

	h, jm := newUploadTestHandler(t)
	useFakeBackend(h, &fakeBackend{})
	labID := closableLab(t, jm, draft("go"), WorkspaceTemplate{Name: "python"})

	rec := postAvailability(h.TryTemplate, http.MethodPost, "/api/labs/"+labID+"/templates/go/try", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	assert.Equal(t, map[string]bool{"go": true, "python": false}, labDraftFlags(t, jm, labID))
	assert.Equal(t, []string{"go", "python"}, labTemplateNames(t, jm, labID))
}

// A trial is recorded in the lab's workspace history like any other workspace,
// which is what puts it in the lab's table with working Open and Delete. That
// history is also what studentInLab reads to decide which labs a student
// belongs to, so the owner it records must be an address no student sign-in can
// turn into a match.
func TestTryTemplate_RecordsItInTheLabsHistory(t *testing.T) {
	t.Parallel()

	h, jm := newUploadTestHandler(t)
	useFakeBackend(h, &fakeBackend{})
	labID := closableLab(t, jm, draft("go"))

	rec := postAvailability(h.TryTemplate, http.MethodPost, "/api/labs/"+labID+"/templates/go/try", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	job, ok := jm.GetJob(labID)
	require.True(t, ok)
	job.mu.RLock()
	events := append([]WorkspaceEvent(nil), job.WorkspaceEvents...)
	job.mu.RUnlock()

	require.Len(t, events, 1)
	assert.Equal(t, WorkspaceEventCreated, events[0].Action)
	assert.Equal(t, "go", events[0].Template)
	assert.Equal(t, "admin@"+trialOwnerDomain, events[0].Owner,
		"an address-shaped owner is what keeps a trial out of a student's lab list")

	// The collision this is here to prevent: an admin signed in with the shared
	// password records the bare actor "admin", which is exactly what
	// usernameFromEmail returns for any admin@… address — and student sign-in
	// accepts any address with the shared student password.
	for _, email := range []string{"admin@example.com", "ADMIN@example.com", "admin@localhost"} {
		assert.False(t, studentInLab(job, email),
			"%s must not inherit the lab through the admin's trial", email)
	}
}

// Clicking Try again is the normal way to get back into a trial. EnsureWorkspace
// is idempotent, so the second click reports the existing workspace rather than
// claiming to have made another one — and records no second creation event.
func TestTryTemplate_SecondClickReusesTheWorkspace(t *testing.T) {
	t.Parallel()

	backend := &fakeBackend{}
	h, jm := newUploadTestHandler(t)
	useFakeBackend(h, backend)
	labID := closableLab(t, jm, draft("go"))
	path := "/api/labs/" + labID + "/templates/go/try"

	first := postAvailability(h.TryTemplate, http.MethodPost, path, "")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())

	// Now the workspace exists, so the backend hands the same one back.
	existing := workspace.Workspace{ID: "ws-admin", Name: "ws-admin", Owner: "admin", Created: false, Ready: true}
	backend.getWS = &existing

	second := postAvailability(h.TryTemplate, http.MethodPost, path, "")
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &body))
	assert.Equal(t, false, body["created"], "the second click did not create anything")
	assert.Equal(t, true, body["ready"])
	assert.Equal(t, "ws-admin", body["workspace"])

	job, ok := jm.GetJob(labID)
	require.True(t, ok)
	job.mu.RLock()
	events := len(job.WorkspaceEvents)
	job.mu.RUnlock()
	assert.Equal(t, 1, events, "only the first click created a workspace")
}

// A trial left idle long enough is paused by stopIdleWorkspaces like any other
// workspace. Clicking Try again has to bring it back, or a draft becomes
// untestable after the first coffee break.
func TestTryTemplate_ResumesAPausedTrial(t *testing.T) {
	backend := &fakeBackend{getWS: &workspace.Workspace{
		ID:    "ws-admin",
		Name:  "ws-admin",
		Owner: "admin",
		Phase: workspace.PhaseStopped,
	}}
	h, jm := newUploadTestHandler(t)
	as, err := NewAuditStore(t.TempDir())
	require.NoError(t, err)
	h.SetAuditStore(as)
	useFakeBackend(h, backend)
	labID := closableLab(t, jm, draft("go"))

	rec := postAvailability(h.TryTemplate, http.MethodPost, "/api/labs/"+labID+"/templates/go/try", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	assert.Equal(t, []string{"ws-admin"}, backend.StartCalls, "a paused trial is started again")

	// TryTemplate records lab.template_try after workspace.resume, each from its
	// own goroutine (see recordAudit). Waiting only for the resume entry lets
	// that second write land after the test has returned, once t.TempDir()'s
	// cleanup has emptied the directory: AuditStore.Record opens the file with
	// O_CREATE, recreating audit.jsonl, and RemoveAll then fails the test with
	// "directory not empty". Waiting for the last entry closes that window.
	entries := waitForAuditEntry(t, as, "workspace.resume")
	waitForAuditEntry(t, as, "lab.template_try")
	require.Len(t, entries, 1)
	assert.Equal(t, "admin", entries[0].Role)
	assert.Equal(t, labID, entries[0].LabID)
}

// The point of a trial is that it reproduces what a student would get, so a
// template with a successful pre-bake must be trialled from the baked image —
// not rebuilt from source, which is a different workspace and a much slower one.
func TestTryTemplate_UsesTheBakedImage(t *testing.T) {
	t.Parallel()

	backend := &fakeBackend{}
	h, jm := newUploadTestHandler(t)
	useFakeBackend(h, backend)
	labID := closableLab(t, jm, WorkspaceTemplate{
		Name:         "go",
		Draft:        true,
		GitRepo:      "https://git.example.com/repo.git",
		Devcontainer: &DevcontainerConfig{Enabled: true, CacheRepo: "registry.example.com/cache"},
	})
	h.updateJobConfig(labID, func(c *LabConfig) {
		c.BakedImages = map[string]BakedImage{
			"go": {Image: "registry.example.com/baked:1", RemoteUser: "vscode", RepoBaked: true},
		}
	})

	rec := postAvailability(h.TryTemplate, http.MethodPost, "/api/labs/"+labID+"/templates/go/try", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Len(t, backend.Ensured, 1)
	dc := backend.Ensured[0].Devcontainer
	require.NotNil(t, dc)
	assert.Equal(t, "registry.example.com/baked:1", dc.PrebuiltImage)
	assert.Equal(t, "vscode", dc.RemoteUser)
	assert.True(t, dc.PrebuiltRepo)
}

// A trial workspace's owner is remembered in the lab's history, where
// studentInLab matches it against usernameFromEmail(<student email>) to decide
// which labs a student belongs to. A bare "admin" owner is exactly what that
// returns for anyone signed in as admin@anything — and student sign-in takes any
// address with the shared password — so a trial must not record one.
func TestTrialOwnerEmail(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		actor string
		want  string
	}{
		{name: "password sign-in has no identity to use", actor: "admin", want: "admin@" + trialOwnerDomain},
		{name: "an OIDC admin's own address is kept", actor: "ada@corp.example", want: "ada@corp.example"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := trialOwnerEmail(tt.actor)
			assert.Equal(t, tt.want, got)
			assert.Contains(t, got, "@",
				"an owner without @ can equal a usernameFromEmail result, which is the collision this avoids")
		})
	}

	// The property this function is responsible for: no address can make
	// usernameFromEmail produce the owner a trial records, because that result
	// never contains "@". studentInLab's other arm compares the owner to the
	// address itself, which this cannot speak to — see
	// TestTryTemplate_RecordsItInTheLabsHistory for the end-to-end check.
	for _, email := range []string{"admin@example.com", "ADMIN@example.com", "admin@" + trialOwnerDomain} {
		assert.NotEqual(t, trialOwnerEmail("admin"), usernameFromEmail(email))
	}
}

func TestTryTemplate_RecordsAudit(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	as, err := NewAuditStore(t.TempDir())
	require.NoError(t, err)
	h.SetAuditStore(as)
	useFakeBackend(h, &fakeBackend{})
	labID := closableLab(t, jm, draft("go"))

	rec := postAvailability(h.TryTemplate, http.MethodPost, "/api/labs/"+labID+"/templates/go/try", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	entries := waitForAuditEntry(t, as, "lab.template_try")
	require.Len(t, entries, 1)
	assert.Equal(t, "admin", entries[0].Role)
	assert.Equal(t, labID, entries[0].LabID)
	assert.Equal(t, "go", entries[0].Detail)

	// A trial is also a workspace creation, and must be audited as one: deleting
	// it records workspace.delete, so without this the log shows an admin
	// deleting a workspace nothing ever recorded anyone creating.
	created := waitForAuditEntry(t, as, "workspace.create")
	require.Len(t, created, 1)
	assert.Equal(t, "admin", created[0].Role)
	assert.Equal(t, labID, created[0].LabID)
	assert.NotEmpty(t, created[0].Detail, "the workspace it created is named")
}

// fullyPopulatedTemplate sets every field of WorkspaceTemplate to a non-zero
// value, so the mapping test below can tell "deliberately not mapped" from
// "forgotten".
func fullyPopulatedTemplate() WorkspaceTemplate {
	return WorkspaceTemplate{
		Name:             "everything",
		Description:      "a template with every field set",
		ResourceLink:     "https://slides.example.com/deck",
		Draft:            true,
		Image:            "codercom/code-server:latest",
		GitRepo:          "https://git.example.com/repo.git",
		GitBranch:        "main",
		GitFolder:        "exercises",
		GitShallow:       true,
		CPU:              "500m",
		Memory:           "1Gi",
		CPULimit:         "1",
		MemoryLimit:      "2Gi",
		DiskSize:         "5Gi",
		Env:              map[string]string{"FOO": "bar"},
		Ephemeral:        true,
		StorageClass:     "csi-cinder-high-speed",
		IDE:              workspace.IDEOpenChamber,
		HomeDir:          "/home/openchamber",
		StartupScript:    "apt-get update",
		DotfilesRepo:     "https://github.com/you/dotfiles",
		Extensions:       []string{"golang.go"},
		VSCodeSettings:   map[string]any{"editor.fontSize": 14},
		AutoRunTasks:     true,
		Sidecars:         []WorkspaceSidecar{{Name: "db", Image: "postgres:16"}},
		Mounts:           []WorkspaceMount{{Type: "configmap", Name: "cfg", Path: "/etc/cfg"}},
		ImagePullSecrets: []string{"regcred"},
		GitAuthSecret:    "gitcred",
		Devcontainer:     &DevcontainerConfig{Enabled: true, CacheRepo: "registry.example.com/cache"},
		NodeSelector:     map[string]string{"pool": "workspaces"},
		Slides:           &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", Folder: "talks/intro"},
	}
}

// specFromTemplate is what keeps the admin trial path and the student request
// path honest: a template an admin trials has to produce the very workspace a
// student would get. So every field of WorkspaceTemplate must either reach
// workspace.Spec or be listed here as deliberately not reaching it. Adding a
// field to WorkspaceTemplate fails this test until that decision is made.
func TestSpecFromTemplate_MapsEveryTemplateField(t *testing.T) {
	t.Parallel()

	notInSpec := map[string]string{
		"Name":         "reaches the spec as Template, under a different name",
		"Description":  "portal copy; the pod has no use for it",
		"ResourceLink": "shown beside the template in the portal, not in the workspace",
		"Draft":        "decides who may ask for a workspace, not what one looks like",
		// A deck is its own Deployment, built and served beside the lab's
		// workspaces rather than inside one; what reaches a student's workspace is
		// the link to it, through EffectiveResourceLink.
		"Slides": "built as a separate deck Deployment, not part of a workspace pod",
	}

	tmpl := fullyPopulatedTemplate()
	spec := specFromTemplate(workspaceRequest{
		lab: labWorkspaceSettings{
			labID:             "lab-1",
			domain:            "lab.example.com",
			dnsProvider:       "ovh",
			clusterIssuerName: "letsencrypt",
			ingressClassName:  "nginx",
			ingressNamespace:  "ingress-nginx",
			ingressService:    "ingress-nginx-controller",
		},
		template: tmpl,
		owner:    "alice",
		email:    "alice@example.com",
		token:    "a-token",
	})

	tmplValue := reflect.ValueOf(tmpl)
	tmplType := tmplValue.Type()
	specValue := reflect.ValueOf(spec)

	// A notInSpec entry for a field that no longer exists is an excuse with
	// nothing left to excuse, and would quietly cover for a real omission if a
	// field of that name ever came back.
	for name := range notInSpec {
		_, present := tmplType.FieldByName(name)
		assert.True(t, present,
			"notInSpec lists %s, which WorkspaceTemplate no longer has: drop the entry", name)
	}

	for i := 0; i < tmplType.NumField(); i++ {
		field := tmplType.Field(i)
		if !field.IsExported() {
			continue
		}
		require.False(t, tmplValue.Field(i).IsZero(),
			"fullyPopulatedTemplate must set %s, or this test cannot tell whether it is mapped", field.Name)

		if why, listed := notInSpec[field.Name]; listed {
			_, present := specValue.Type().FieldByName(field.Name)
			assert.False(t, present,
				"WorkspaceTemplate.%s is listed as not reaching the spec (%s), but workspace.Spec now has a field of that name", field.Name, why)
			continue
		}

		specField := specValue.FieldByName(field.Name)
		require.True(t, specField.IsValid(),
			"workspace.Spec has no %s: a new WorkspaceTemplate field must either be mapped in specFromTemplate or listed in notInSpec", field.Name)
		assert.False(t, specField.IsZero(), "specFromTemplate left workspace.Spec.%s unset", field.Name)
	}

	// The loop above proves every field is carried somewhere; it cannot tell
	// whether it landed in the right place, since a swap of two same-typed fields
	// leaves both non-zero. These pin the ones worth confusing: the four
	// resource strings, and the two maps.
	assert.Equal(t, tmpl.CPU, spec.CPU)
	assert.Equal(t, tmpl.Memory, spec.Memory)
	assert.Equal(t, tmpl.CPULimit, spec.CPULimit)
	assert.Equal(t, tmpl.MemoryLimit, spec.MemoryLimit)
	assert.Equal(t, tmpl.DiskSize, spec.DiskSize)
	assert.Equal(t, tmpl.Image, spec.Image)
	assert.Equal(t, tmpl.Env, spec.Env)
	assert.Equal(t, tmpl.NodeSelector, spec.NodeSelector)
	assert.Equal(t, tmpl.GitRepo, spec.GitRepo)
	assert.Equal(t, tmpl.GitBranch, spec.GitBranch)
	assert.Equal(t, tmpl.GitFolder, spec.GitFolder)
	assert.Equal(t, tmpl.HomeDir, spec.HomeDir)
	assert.Equal(t, tmpl.StartupScript, spec.StartupScript)

	// The identity and lab-level values the template itself cannot carry.
	assert.Equal(t, tmpl.Name, spec.Template)
	assert.Equal(t, "lab-1", spec.LabID)
	assert.Equal(t, "alice", spec.Owner)
	assert.Equal(t, "alice@example.com", spec.OwnerEmail)
	assert.Equal(t, "a-token", spec.Token)
	assert.Equal(t, "lab.example.com", spec.Domain)
	assert.Equal(t, "letsencrypt", spec.ClusterIssuer)
	assert.NotEmpty(t, spec.WildcardTLSSecret, "a lab with a DNS provider serves workspaces from its wildcard certificate")

	// The three ingress values come from the lab, not the template, so nothing
	// above touches them — and swapping the namespace with the service name is
	// exactly the kind of slip the non-zero check waves through.
	assert.Equal(t, "nginx", spec.IngressClass)
	assert.Equal(t, "ingress-nginx", spec.IngressNamespace)
	assert.Equal(t, "ingress-nginx-controller", spec.IngressService)
}

// The lab page's template card is the only place an admin can act on a draft,
// and a wrong field name there is a runtime error rather than a parse or
// compile one — parsing the page proves the {{if}}/{{end}} nesting and nothing
// about .Draft existing. So this renders the real page against a real view
// model and reads the card back.
func TestLabDetail_RendersDraftTemplateControls(t *testing.T) {
	t.Chdir("../..")

	h := NewHandler(NewJobManager(""), &PulumiExecutor{}, NewCredentialsManager(), nil, nil, nil)
	tmpl, err := h.getTemplate("lab-detail.html")
	require.NoError(t, err)

	data := map[string]interface{}{
		"Lab":      LabSummary{ID: "lab-1", StackName: "devoxx"},
		"Portal":   PortalDisplay{},
		"Feedback": FeedbackSummary{},
		"Workspaces": &WorkspacesViewModel{
			LabID:      "lab-1",
			DraftCount: 1,
			Templates: []TemplateStatus{
				{Name: "unreleased", Draft: true, Removable: true},
				{Name: "python", Removable: true},
			},
		},
	}

	// "base" is the root the real handler executes (see serveTemplate); the page
	// file only defines blocks.
	var buf bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&buf, "base", data))
	body := buf.String()

	// The draft is marked, and says what being one means.
	assert.Contains(t, body, `class="template-draft-badge"`)
	assert.Contains(t, body, "No student can see this template yet")
	assert.Contains(t, body, "is-draft")
	assert.Contains(t, body, "1 draft")

	// Publish is offered on the draft, unpublish on the published one, each
	// pointed at the right endpoint with the right target state. data-draft is
	// the state the button asks for, not the one the template is in, so a swap
	// would make each button a no-op — and both buttons POST to the same URL,
	// which is why the URL alone proves nothing here.
	assert.Contains(t, body, `data-url="/api/labs/lab-1/templates/unreleased/draft" data-draft="false"`,
		"Publish must ask for draft=false")
	assert.Contains(t, body, "Publish to students")
	assert.Contains(t, body, `data-url="/api/labs/lab-1/templates/python/draft" data-draft="true"`,
		"Unpublish must ask for draft=true")
	assert.Contains(t, body, "Unpublish")
	assert.Equal(t, 1, strings.Count(body, `data-draft="false"`), "one Publish button, on the draft")
	assert.Equal(t, 1, strings.Count(body, `data-draft="true"`), "one Unpublish button, on the published template")

	// Try it is offered on both — trialling a published template is useful too.
	assert.Contains(t, body, `/api/labs/lab-1/templates/unreleased/try`)
	assert.Contains(t, body, `/api/labs/lab-1/templates/python/try`)

	// "Close to new students" is meaningless on a draft, which no student sees
	// anyway, so it is offered only on the published one.
	assert.Equal(t, 1, strings.Count(body, "Close to new students"))
	assert.Contains(t, body, `/api/labs/lab-1/templates/python/availability`)
	assert.NotContains(t, body, `/api/labs/lab-1/templates/unreleased/availability`)
}

// A lab without a DNS provider has no wildcard certificate, so each workspace
// falls back to its own per-host certificate.
func TestSpecFromTemplate_NoDNSProviderMeansNoWildcard(t *testing.T) {
	t.Parallel()

	spec := specFromTemplate(workspaceRequest{
		lab:      labWorkspaceSettings{labID: "lab-1", clusterIssuerName: "letsencrypt"},
		template: WorkspaceTemplate{Name: "go"},
	})
	assert.Empty(t, spec.WildcardTLSSecret)
}
