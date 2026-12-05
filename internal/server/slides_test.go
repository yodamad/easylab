package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"easylab/internal/providers/workspace"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEffectiveResourceLink(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		template WorkspaceTemplate
		expected string
	}{
		{
			name:     "nothing set",
			template: WorkspaceTemplate{Name: "intro"},
			expected: "",
		},
		{
			name:     "a pasted link is used as-is",
			template: WorkspaceTemplate{Name: "intro", ResourceLink: "https://example.com/slides"},
			expected: "https://example.com/slides",
		},
		{
			name:     "a built deck fills in for an empty link",
			template: WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://git/talk.git", URL: "https://slides-intro.lab.example.com"}},
			expected: "https://slides-intro.lab.example.com",
		},
		{
			// The admin typing a link is an explicit override of whatever EasyLab
			// would have worked out, so it has to win.
			name: "a pasted link beats a built deck",
			template: WorkspaceTemplate{
				Name:         "intro",
				ResourceLink: "https://example.com/slides",
				Slides:       &SlidesConfig{Repo: "https://git/talk.git", URL: "https://slides-intro.lab.example.com"},
			},
			expected: "https://example.com/slides",
		},
		{
			name:     "a deck that is not up yet contributes nothing",
			template: WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://git/talk.git"}},
			expected: "",
		},
		{
			name:     "whitespace is not a link",
			template: WorkspaceTemplate{Name: "intro", ResourceLink: "   "},
			expected: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, tt.template.EffectiveResourceLink())
		})
	}
}

func TestHasSlides(t *testing.T) {
	t.Parallel()
	assert.False(t, WorkspaceTemplate{Name: "a"}.HasSlides())
	assert.False(t, WorkspaceTemplate{Name: "a", Slides: &SlidesConfig{}}.HasSlides())
	assert.False(t, WorkspaceTemplate{Name: "a", Slides: &SlidesConfig{Repo: "  "}}.HasSlides())
	assert.True(t, WorkspaceTemplate{Name: "a", Slides: &SlidesConfig{Repo: "https://git/t.git"}}.HasSlides())
}

func TestValidateSlides(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		slides  *SlidesConfig
		wantErr string
	}{
		{name: "no block at all is fine", slides: nil},
		{name: "a repo is all it takes", slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}},
		{name: "ssh is legitimate, the clone runs in-cluster", slides: &SlidesConfig{Repo: "ssh://git@gitlab.com/me/talk.git"}},
		{name: "a folder is fine", slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", Folder: "talks/intro"}},

		{name: "an empty block has nothing to build", slides: &SlidesConfig{Branch: "main"}, wantErr: "slides.repo is required"},
		{name: "a repo that is not a URL", slides: &SlidesConfig{Repo: "not a url"}, wantErr: "not a valid URL"},
		{
			// url is EasyLab's output. Accepting one would let the YAML claim a deck
			// exists at an address nothing ever served.
			name:    "url cannot be set by the admin",
			slides:  &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", URL: "https://evil.example.com"},
			wantErr: "filled in by EasyLab",
		},
		{name: "an absolute folder", slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", Folder: "/etc"}, wantErr: "relative to the repository root"},
		{name: "a traversing folder", slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", Folder: "../../etc"}, wantErr: "stay inside the repository"},
		{name: "a nested traversing folder", slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", Folder: "talks/../../etc"}, wantErr: "stay inside the repository"},
		{
			// Basic auth is only sent over http(s); over ssh the secret would be
			// mounted, ignored, and the clone would fail on the key instead.
			name:    "a basic-auth secret needs an http(s) repo",
			slides:  &SlidesConfig{Repo: "ssh://git@gitlab.com/me/talk.git", AuthSecret: "gitcred"},
			wantErr: "needs an http(s) slides.repo",
		},
		{name: "a basic-auth secret with an https repo", slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", AuthSecret: "gitcred"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateSlides("template \"intro\"", WorkspaceTemplate{Name: "intro", Slides: tt.slides})
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// The YAML schema is the Go struct, so a slides block needs no decoder change —
// and a typo inside it is rejected for free. Both halves are worth pinning.
func TestParseWorkspaceTemplatesYAML_SlidesBlock(t *testing.T) {
	t.Parallel()

	templates, err := parseWorkspaceTemplatesYAML(`
workspace_templates:
  - name: intro
    slides:
      repo: https://gitlab.com/me/talk.git
      branch: main
      folder: talks/intro
      auth_secret: gitcred
`)
	require.NoError(t, err)
	require.Len(t, templates, 1)
	require.NotNil(t, templates[0].Slides)
	assert.Equal(t, "https://gitlab.com/me/talk.git", templates[0].Slides.Repo)
	assert.Equal(t, "main", templates[0].Slides.Branch)
	assert.Equal(t, "talks/intro", templates[0].Slides.Folder)
	assert.Equal(t, "gitcred", templates[0].Slides.AuthSecret)

	_, err = parseWorkspaceTemplatesYAML(`
workspace_templates:
  - name: intro
    slides:
      repoo: https://gitlab.com/me/talk.git
`)
	require.Error(t, err, "a typo inside the block must fail in the editor, not ship a lab with no deck")
	assert.Contains(t, err.Error(), "repoo")

	// A lab that asks for no deck must round-trip exactly as it did before the
	// field existed — no empty "slides: {}" appearing in an untouched export.
	templates, err = parseWorkspaceTemplatesYAML("workspace_templates:\n  - name: intro\n")
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Nil(t, templates[0].Slides)

	out, err := marshalWorkspaceTemplatesYAML(templates)
	require.NoError(t, err)
	assert.NotContains(t, out, "slides")
}

// Export then paste straight back has to work, which is why the export leaves
// slides.url out: the parser refuses it, so an unedited export of a lab with a
// built deck would otherwise fail to re-import.
func TestParseWorkspaceTemplatesYAML_SlidesRoundTrip(t *testing.T) {
	t.Parallel()

	live := &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", Folder: "talks/intro", URL: "https://slides-intro.lab.example.com"}
	in := []WorkspaceTemplate{{Name: "intro", Slides: live}}

	out, err := marshalWorkspaceTemplatesYAML(in)
	require.NoError(t, err)
	assert.NotContains(t, out, "url:", "the built address is output, not part of the editable document")
	assert.Contains(t, out, "repo: https://gitlab.com/me/talk.git")
	assert.Contains(t, out, "folder: talks/intro")

	back, err := parseWorkspaceTemplatesYAML(out)
	require.NoError(t, err, "an unedited export must re-import")
	require.Len(t, back, 1)
	require.NotNil(t, back[0].Slides)
	assert.Equal(t, "https://gitlab.com/me/talk.git", back[0].Slides.Repo)
	assert.Equal(t, "talks/intro", back[0].Slides.Folder)

	// Stripping the field for export must not clear the lab's own record of where
	// its deck is served — Slides is a pointer into the live LabConfig.
	assert.Equal(t, "https://slides-intro.lab.example.com", live.URL)
	assert.Equal(t, "https://slides-intro.lab.example.com", in[0].Slides.URL)

	// A hand-written url is still refused on the way in: it is output, and saying
	// so beats silently ignoring what the admin typed.
	_, err = parseWorkspaceTemplatesYAML("workspace_templates:\n  - name: intro\n    slides:\n      repo: https://gitlab.com/me/talk.git\n      url: https://slides-intro.lab.example.com\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "filled in by EasyLab")
}

// The export of a lab with no templates must not change shape: an empty slice
// marshals as "[]" where this has always emitted "null".
func TestMarshalWorkspaceTemplatesYAML_NilIsUnchangedByTheSlidesStrip(t *testing.T) {
	t.Parallel()

	out, err := marshalWorkspaceTemplatesYAML(nil)
	require.NoError(t, err)
	assert.Equal(t, "workspace_templates: null\n", out)
	assert.Nil(t, exportableTemplates(nil))
}

func TestParseSlidesFromForm(t *testing.T) {
	t.Parallel()

	form := func(values map[string]string) *http.Request {
		body := strings.Builder{}
		for k, v := range values {
			if body.Len() > 0 {
				body.WriteString("&")
			}
			body.WriteString(k + "=" + strings.ReplaceAll(v, ":", "%3A"))
		}
		req := httptest.NewRequest(http.MethodPost, "/api/labs", strings.NewReader(body.String()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		require.NoError(t, req.ParseForm())
		return req
	}

	// No repo means no block: a lab that asks for no deck must serialize exactly
	// as it did before the field existed.
	assert.Nil(t, parseSlidesFromForm(form(map[string]string{"template_0_slides_branch": "main"}), 0))
	assert.Nil(t, parseSlidesFromForm(form(map[string]string{"template_0_slides_repo": "   "}), 0))

	got := parseSlidesFromForm(form(map[string]string{
		"template_0_slides_repo":        "https%3A//gitlab.com/me/talk.git",
		"template_0_slides_branch":      "draft",
		"template_0_slides_folder":      "talks/intro",
		"template_0_slides_auth_secret": "gitcred",
	}), 0)
	require.NotNil(t, got)
	assert.Equal(t, "https://gitlab.com/me/talk.git", got.Repo)
	assert.Equal(t, "draft", got.Branch)
	assert.Equal(t, "talks/intro", got.Folder)
	assert.Equal(t, "gitcred", got.AuthSecret)
	assert.Empty(t, got.URL, "url is EasyLab's output and must never come from a request")

	// Each row reads its own index, so row 1's deck is not row 0's.
	req := form(map[string]string{
		"template_0_slides_repo": "https%3A//gitlab.com/me/zero.git",
		"template_1_slides_repo": "https%3A//gitlab.com/me/one.git",
	})
	assert.Equal(t, "https://gitlab.com/me/zero.git", parseSlidesFromForm(req, 0).Repo)
	assert.Equal(t, "https://gitlab.com/me/one.git", parseSlidesFromForm(req, 1).Repo)
}

// A url is deliberately not readable from the form, so a replayed or hand-built
// request cannot plant an address EasyLab never served.
func TestParseWorkspaceTemplatesFromForm_SlidesURLIsNotAccepted(t *testing.T) {
	t.Parallel()

	body := "template_0_name=intro&template_0_slides_repo=https%3A%2F%2Fgitlab.com%2Fme%2Ftalk.git&template_0_slides_url=https%3A%2F%2Fevil.example.com"
	req := httptest.NewRequest(http.MethodPost, "/api/labs", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	require.NoError(t, req.ParseForm())

	templates := parseWorkspaceTemplatesFromForm(req)
	require.Len(t, templates, 1)
	require.NotNil(t, templates[0].Slides)
	assert.Equal(t, "https://gitlab.com/me/talk.git", templates[0].Slides.Repo)
	assert.Empty(t, templates[0].Slides.URL)
}

func TestGitCredentialWarnings_SlidesRepo(t *testing.T) {
	t.Parallel()

	warnings := gitCredentialWarnings([]WorkspaceTemplate{{
		Name:   "intro",
		Slides: &SlidesConfig{Repo: "https://user:token@gitlab.com/me/talk.git", AuthSecret: "gitcred"},
	}})

	var keys []string
	var messages []string
	for _, w := range warnings {
		keys = append(keys, w.Key)
		messages = append(messages, w.Message)
	}
	assert.Contains(t, keys, "slides.repo", "a token in the deck's URL is as exposed as one in git_repo")
	assert.Contains(t, keys, "slides.auth_secret", "the secret is dead config when the URL carries its own credential")
	assert.Contains(t, strings.Join(messages, "\n"), "slides.auth_secret instead")

	// A clean URL warns about nothing.
	assert.Empty(t, gitCredentialWarnings([]WorkspaceTemplate{{
		Name:   "intro",
		Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"},
	}}))
}

func TestSlidesSpecsFor(t *testing.T) {
	t.Parallel()
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{
		StackName:         "test",
		Domain:            "lab.example.com",
		DNSProvider:       "ovh",
		IngressClassName:  "traefik",
		ClusterIssuerName: "letsencrypt-prod",
		WorkspaceTemplates: []WorkspaceTemplate{
			{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", Folder: "talks/intro"}},
			{Name: "no-deck"},
			{Name: "inherits-cred", GitAuthSecret: "gitcred", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/private.git"}},
			{Name: "own-cred", GitAuthSecret: "gitcred", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/other.git", AuthSecret: "slidescred"}},
		},
	})
	job, ok := jm.GetJob(id)
	require.True(t, ok)

	specs, allTemplates := slidesSpecsFor(job)

	// Every template is reported, so a prune can tell "dropped its deck" from
	// "deleted from the lab".
	assert.Equal(t, []string{"intro", "no-deck", "inherits-cred", "own-cred"}, allTemplates)

	require.Len(t, specs, 3, "only templates that name a repo get a deck")
	byTemplate := map[string]workspace.SlidesSpec{}
	for _, s := range specs {
		byTemplate[s.Template] = s
	}
	require.NotContains(t, byTemplate, "no-deck")

	intro := byTemplate["intro"]
	assert.Equal(t, id, intro.LabID)
	assert.Equal(t, "https://gitlab.com/me/talk.git", intro.Repo)
	assert.Equal(t, "talks/intro", intro.Folder)
	assert.Equal(t, "lab.example.com", intro.Domain)
	assert.Equal(t, "traefik", intro.IngressClass)
	assert.Equal(t, "letsencrypt-prod", intro.ClusterIssuer)
	assert.NotEmpty(t, intro.WildcardTLSSecret, "a lab with a DNS provider has a wildcard certificate covering the deck")

	// A deck usually lives beside the workshop content, so the template's own git
	// credential is the sensible default.
	assert.Equal(t, "gitcred", byTemplate["inherits-cred"].AuthSecret)
	assert.Equal(t, "slidescred", byTemplate["own-cred"].AuthSecret, "an explicit slides credential wins")
}

func TestSlidesSpecsFor_NoWildcardWithoutADNSProvider(t *testing.T) {
	t.Parallel()
	jm := NewJobManager("")
	id := jm.CreateJob(&LabConfig{
		StackName:          "test",
		Domain:             "lab.example.com",
		WorkspaceTemplates: []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}}},
	})
	job, ok := jm.GetJob(id)
	require.True(t, ok)

	specs, _ := slidesSpecsFor(job)
	require.Len(t, specs, 1)
	assert.Empty(t, specs[0].WildcardTLSSecret, "no DNS provider means no wildcard, so the deck gets a per-host certificate")
	assert.Equal(t, "letsencrypt-prod", specs[0].ClusterIssuer, "which needs an issuer to request it from")
}

// Same contract as renderBakeStatus: an unsettled deck polls, a settled one stops,
// and the poller targets the stable container with innerHTML so each cycle redraws
// rather than accumulating badges.
func TestRenderSlidesStatus_PollingContract(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{
		Name:   "intro",
		Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"},
	})

	// No kubeconfig, so there is no backend: the deck reports that rather than
	// pretending to build forever.
	got := h.renderSlidesStatus(id, "intro")
	assert.Contains(t, got, "status-badge")
	assert.Equal(t, 1, strings.Count(got, "status-badge"), "one badge per response")
	assert.NotContains(t, got, `hx-swap="outerHTML"`, "the poller must not swap only itself")
	assert.NotContains(t, got, "hx-get", "a deck with no backend has nothing to wait for")

	// A template with no deck has no status row to render.
	assert.Contains(t, h.renderSlidesStatus(id, "other"), "no slides")
	assert.Contains(t, h.renderSlidesStatus("job-missing", "intro"), "unknown lab")
}

func TestRenderSlidesStatus_ShowsAReconcileFailure(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{
		Name:   "intro",
		Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"},
	})
	// An error recorded by the reconcile is shown instead of a build state: it is
	// the reason there is no build to report on.
	h.setSlidesError(id, "intro", "slides host is already used by job-other/intro")

	got := h.renderSlidesStatus(id, "intro")
	assert.Contains(t, got, "status-failed")
	assert.Contains(t, got, "already used")
}

// A recorded failure must NOT stop the polling, unlike a bake: the deck reconcile
// retries every cleanup tick, so a deck that failed for a reason since fixed — a
// host freed, a cluster back — has to turn itself into a built one with no reload.
//
// This needs a backend that can build decks: without one the row is "not supported"
// and would stop polling for that reason instead, which is a different thing.
func TestRenderSlidesStatus_KeepsPollingAfterAFailure(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{
		Name:   "intro",
		Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"},
	})
	installSlidesBackend(t, h, jm, id, newFakeSlidesBackend())
	h.setSlidesError(id, "intro", "slides host is already used by job-other/intro")

	got := h.renderSlidesStatus(id, "intro")
	assert.Contains(t, got, "status-failed")
	assert.Contains(t, got, "hx-get", "a failure the next reconcile may clear must keep polling")
}

// And a deck that is actually serving outranks a remembered failure, which is also
// cleared so it does not come back on the next poll.
func TestRenderSlidesStatus_AServingDeckOutranksAStaleError(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{
		Name:   "intro",
		Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"},
	})
	fb := newFakeSlidesBackend()
	fb.statuses["intro"] = workspace.SlidesStatus{State: workspace.SlidesStateReady, URL: "https://slides-intro.lab.example.com"}
	installSlidesBackend(t, h, jm, id, fb)
	h.setSlidesError(id, "intro", "a transient API failure from the last tick")

	got := h.renderSlidesStatus(id, "intro")
	assert.Contains(t, got, "built")
	assert.NotContains(t, got, "status-failed")
	assert.NotContains(t, got, "hx-get", "a built deck is settled and stops polling")
	assert.Empty(t, h.slidesError(id, "intro"), "the stale error is cleared, not just hidden")
}

func TestSlidesStatusHandler_RejectsABadPath(t *testing.T) {
	t.Parallel()
	h, _ := newUploadTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/labs/short", nil)
	rec := httptest.NewRecorder()
	h.SlidesStatus(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestSlidesErrorBookkeeping(t *testing.T) {
	t.Parallel()
	h, _ := newUploadTestHandler(t)

	assert.Empty(t, h.slidesError("job-a", "intro"))
	h.setSlidesError("job-a", "intro", "boom")
	assert.Equal(t, "boom", h.slidesError("job-a", "intro"))
	// Keyed per template, not per lab.
	assert.Empty(t, h.slidesError("job-a", "other"))
	assert.Empty(t, h.slidesError("job-b", "intro"))
	h.setSlidesError("job-a", "intro", "")
	assert.Empty(t, h.slidesError("job-a", "intro"))
}

// recordSlidesURL must not write when nothing changed: updateJobConfig pushes the
// lab's config to its portal on every call, so recording the same address on each
// reconcile tick would re-sync every portal in the installation.
func TestRecordSlidesURL(t *testing.T) {
	t.Parallel()
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{
		Name:   "intro",
		Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"},
	})
	job, ok := jm.GetJob(id)
	require.True(t, ok)

	urlOf := func(template string) string {
		job.mu.RLock()
		defer job.mu.RUnlock()
		for _, t := range job.Config.WorkspaceTemplates {
			if t.Name == template && t.Slides != nil {
				return t.Slides.URL
			}
		}
		return ""
	}

	h.recordSlidesURL(id, "intro", "https://slides-intro.lab.example.com")
	assert.Equal(t, "https://slides-intro.lab.example.com", urlOf("intro"))

	// And the link the student is shown follows from it, with no UI of its own.
	job.mu.RLock()
	link := job.Config.WorkspaceTemplates[0].EffectiveResourceLink()
	job.mu.RUnlock()
	assert.Equal(t, "https://slides-intro.lab.example.com", link)

	// A template without a slides block is never given one.
	h.recordSlidesURL(id, "nope", "https://slides-nope.lab.example.com")
	assert.Empty(t, urlOf("nope"))

	// An unknown lab is not an error.
	h.recordSlidesURL("job-missing", "intro", "https://example.com")
}

// The deck row has to render with the values a real lab supplies, so a template
// that parses but blows up on execute is caught here rather than on the admin's
// screen. The templates panel only renders for a reachable cluster, hence the
// fake backend.
func TestLabDetailRendersTheSlidesRow(t *testing.T) {
	t.Chdir("../..")
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{
		Name:   "intro",
		Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"},
	})
	installSlidesBackend(t, h, jm, id, newFakeSlidesBackend())

	req := httptest.NewRequest(http.MethodGet, "/labs/"+id, nil)
	rec := httptest.NewRecorder()
	h.ServeLabDetail(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `id="slides-status-intro"`, "the deck's status container must be on the page")
	assert.Contains(t, body, "/templates/intro/slides-status", "and must bootstrap its own poll")
	assert.Contains(t, body, "https://gitlab.com/me/talk.git", "the admin sees which repo the deck is built from")

	// Both templates are parsed lazily, so this is also what catches a syntax error
	// in the editor's new Slides group before an admin opens the page.
	tmpl, err := h.getTemplate("lab-detail.html")
	require.NoError(t, err)
	require.NotNil(t, tmpl.Lookup("template-editor-row"), "the template editor partial must still be reachable")
}

// The poll endpoint has to answer for a deck that is building, which is the state
// it spends almost all of its life in.
func TestSlidesStatusHandler_AnswersForABuildingDeck(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}})
	fb := newFakeSlidesBackend()
	fb.statuses["intro"] = workspace.SlidesStatus{State: workspace.SlidesStateBuilding}
	installSlidesBackend(t, h, jm, id, fb)

	req := httptest.NewRequest(http.MethodGet, "/api/labs/"+id+"/templates/intro/slides-status", nil)
	rec := httptest.NewRecorder()
	h.SlidesStatus(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "building")
	assert.Contains(t, body, "hx-get", "an unsettled deck keeps polling")
}

// A deleted lab must not leave its bookkeeping behind: the server runs for weeks
// and labs come and go.
func TestForgetSlides(t *testing.T) {
	h, _ := newUploadTestHandler(t)
	h.setSlidesError("job-gone", "intro", "a failure worth forgetting")
	h.setSlidesError("job-kept", "intro", "a failure worth keeping")
	h.suppressSlides("job-gone")
	h.lockSlides("job-gone")()

	h.forgetSlides("job-gone")

	assert.Empty(t, h.slidesError("job-gone", "intro"))
	assert.False(t, h.slidesSuppressed("job-gone"))
	_, held := h.slidesLocks.Load("job-gone")
	assert.False(t, held, "the lab's lock goes with it")
	assert.Equal(t, "a failure worth keeping", h.slidesError("job-kept", "intro"), "another lab's state is untouched")
}

// A lab with no deck must not grow a row for one.
func TestLabDetailOmitsTheSlidesRowWithoutADeck(t *testing.T) {
	t.Chdir("../..")
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{Name: "intro"})
	installSlidesBackend(t, h, jm, id, newFakeSlidesBackend())

	req := httptest.NewRequest(http.MethodGet, "/labs/"+id, nil)
	rec := httptest.NewRecorder()
	h.ServeLabDetail(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "slides-status-intro")
}

// fakeSlidesBackend is a fakeBackend that can also build decks, standing in for
// the cluster so the reconcile's own logic — prune, then ensure, then record —
// can be tested without one.
type fakeSlidesBackend struct {
	fakeBackend

	slidesMu sync.Mutex
	ensured  []workspace.SlidesSpec
	pruned   [][]string
	urls     map[string]string
	statuses map[string]workspace.SlidesStatus
	// calls records prune and ensure in the order they arrived, which is the only
	// way a test can tell that the prune ran first — the reason it runs first is to
	// free a renamed template's host before the new deck asks for it.
	calls []string

	ensureErr error
	pruneErr  error
}

func newFakeSlidesBackend() *fakeSlidesBackend {
	return &fakeSlidesBackend{
		fakeBackend: fakeBackend{reachable: true},
		urls:        map[string]string{},
		statuses:    map[string]workspace.SlidesStatus{},
	}
}

func (f *fakeSlidesBackend) EnsureSlides(_ context.Context, spec workspace.SlidesSpec) (string, error) {
	f.slidesMu.Lock()
	defer f.slidesMu.Unlock()
	f.ensured = append(f.ensured, spec)
	f.calls = append(f.calls, "ensure:"+spec.Template)
	if f.ensureErr != nil {
		return "", f.ensureErr
	}
	if url, ok := f.urls[spec.Template]; ok {
		return url, nil
	}
	return "https://slides-" + spec.Template + "." + spec.Domain, nil
}

func (f *fakeSlidesBackend) RemoveSlides(_ context.Context, _, template string) error {
	f.slidesMu.Lock()
	defer f.slidesMu.Unlock()
	f.pruned = append(f.pruned, []string{"remove:" + template})
	return nil
}

func (f *fakeSlidesBackend) PruneSlides(_ context.Context, _ string, keep []string) error {
	f.slidesMu.Lock()
	defer f.slidesMu.Unlock()
	f.pruned = append(f.pruned, keep)
	f.calls = append(f.calls, "prune")
	return f.pruneErr
}

func (f *fakeSlidesBackend) SlidesStatus(_ context.Context, _, template string) (workspace.SlidesStatus, error) {
	f.slidesMu.Lock()
	defer f.slidesMu.Unlock()
	return f.statuses[template], nil
}

// callOrder returns prune/ensure in the order they were received.
func (f *fakeSlidesBackend) callOrder() []string {
	f.slidesMu.Lock()
	defer f.slidesMu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeSlidesBackend) ensuredTemplates() []string {
	f.slidesMu.Lock()
	defer f.slidesMu.Unlock()
	var out []string
	for _, s := range f.ensured {
		out = append(out, s.Template)
	}
	return out
}

// installSlidesBackend seeds the handler's backend cache, which is what lets a
// reconcile run against a fake instead of building a client from a kubeconfig.
func installSlidesBackend(t *testing.T, h *Handler, jm *JobManager, labID string, backend workspace.Backend) {
	t.Helper()
	job, ok := jm.GetJob(labID)
	require.True(t, ok)
	job.mu.Lock()
	job.Kubeconfig = "fake-kubeconfig"
	ns := job.workspaceNamespace()
	job.mu.Unlock()

	h.workspaceBackendsMu.Lock()
	h.workspaceBackends[labID] = &cachedWorkspaceBackend{kubeconfig: "fake-kubeconfig", namespace: ns, backend: backend}
	h.workspaceBackendsMu.Unlock()
}

func TestReconcileSlides(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm,
		WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}},
		WorkspaceTemplate{Name: "no-deck"},
	)
	job := mustJob(t, h, id)
	job.mu.Lock()
	job.Config.Domain = "lab.example.com"
	job.mu.Unlock()

	fb := newFakeSlidesBackend()
	installSlidesBackend(t, h, jm, id, fb)

	h.reconcileSlides(id)

	assert.Equal(t, []string{"intro"}, fb.ensuredTemplates(), "only a template that names a repo gets a deck")

	// Prune runs before ensure, asserted on the order the backend actually saw: a
	// template renamed in place would otherwise still have its old deck holding the
	// host the new one is about to ask for, and EnsureSlides would refuse the
	// collision that is on its way out.
	assert.Equal(t, []string{"prune", "ensure:intro"}, fb.callOrder())

	fb.slidesMu.Lock()
	require.Len(t, fb.pruned, 1)
	assert.Equal(t, []string{"intro"}, fb.pruned[0], "the prune keeps exactly the templates that want a deck")
	fb.slidesMu.Unlock()

	// The address is recorded, which is what makes the student's link work.
	job.mu.RLock()
	assert.Equal(t, "https://slides-intro.lab.example.com", job.Config.WorkspaceTemplates[0].Slides.URL)
	assert.Equal(t, "https://slides-intro.lab.example.com", job.Config.WorkspaceTemplates[0].EffectiveResourceLink())
	job.mu.RUnlock()
	assert.Empty(t, h.slidesError(id, "intro"))
}

func TestReconcileSlides_SkipsALabThatIsNotUp(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := jm.CreateJob(&LabConfig{
		StackName:          "test",
		Domain:             "lab.example.com",
		WorkspaceTemplates: []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}}},
	})
	fb := newFakeSlidesBackend()
	installSlidesBackend(t, h, jm, id, fb)

	// Still provisioning: there is no cluster to serve a deck from yet.
	h.reconcileSlides(id)
	assert.Empty(t, fb.ensuredTemplates())

	require.NoError(t, jm.UpdateJobStatus(id, JobStatusCompleted))
	h.reconcileSlides(id)
	assert.Equal(t, []string{"intro"}, fb.ensuredTemplates())
}

// The executor's afterProvision callback runs before the lab's status flips to
// completed, so the eager build must not wait on the status: gating on it would
// make the first deck appear only at the cleanup tick, minutes later, on the one
// page the admin is watching.
func TestReconcileSlidesProvisioned_DoesNotWaitForTheStatusFlip(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := jm.CreateJob(&LabConfig{
		StackName:          "test",
		Domain:             "lab.example.com",
		WorkspaceTemplates: []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}}},
	})
	fb := newFakeSlidesBackend()
	installSlidesBackend(t, h, jm, id, fb)

	// Still "running", exactly as it is inside afterProvision.
	h.reconcileSlidesProvisioned(id)
	assert.Equal(t, []string{"intro"}, fb.ensuredTemplates())

	// But a destroy still wins over it.
	fb2 := newFakeSlidesBackend()
	other := completedLab(t, jm, WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}})
	installSlidesBackend(t, h, jm, other, fb2)
	h.removeSlides(other)
	h.reconcileSlidesProvisioned(other)
	assert.Empty(t, fb2.ensuredTemplates(), "suppression is not bypassed by the provisioned path")
}

func TestReconcileSlides_RecordsAFailurePerTemplate(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm,
		WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}},
		WorkspaceTemplate{Name: "advanced", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/adv.git"}},
	)
	fb := newFakeSlidesBackend()
	fb.ensureErr = fmt.Errorf("slides host is already used by job-other/intro")
	installSlidesBackend(t, h, jm, id, fb)

	h.reconcileSlides(id)

	assert.Contains(t, h.slidesError(id, "intro"), "already used")
	assert.Contains(t, h.slidesError(id, "advanced"), "already used")
	// One template failing must not stop the others being tried.
	assert.ElementsMatch(t, []string{"intro", "advanced"}, fb.ensuredTemplates())

	// And a later success clears it, so a fixed lab stops showing a stale error.
	fb.ensureErr = nil
	h.reconcileSlides(id)
	assert.Empty(t, h.slidesError(id, "intro"))
}

// A prune failure must not stop the decks being deployed: the prune is tidying,
// the ensure is the thing students need.
func TestReconcileSlides_EnsuresDespiteAPruneFailure(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}})
	fb := newFakeSlidesBackend()
	fb.pruneErr = fmt.Errorf("the API server said no")
	installSlidesBackend(t, h, jm, id, fb)

	h.reconcileSlides(id)
	assert.Equal(t, []string{"intro"}, fb.ensuredTemplates())
}

// A backend that cannot build decks must be skipped rather than erroring: the
// interface is optional, exactly like PortalDeployer.
func TestReconcileSlides_SkipsABackendThatCannotBuildDecks(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}})
	installSlidesBackend(t, h, jm, id, &fakeBackend{reachable: true})

	h.reconcileSlides(id) // must not panic
	assert.Empty(t, h.slidesError(id, "intro"))
}

// A destroy is invisible in the lab's status — DestroyStack takes the decks down
// and only marks the lab Destroyed minutes later — so without the suppression the
// cleanup ticker would put them straight back, and on a BYO cluster nothing would
// ever prune them again.
func TestRemoveSlides_StopsAReconcileResurrectingTheDecks(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}})
	fb := newFakeSlidesBackend()
	installSlidesBackend(t, h, jm, id, fb)

	h.removeSlides(id)
	// The lab still reads as Completed here, exactly as it does during a destroy.
	h.reconcileSlides(id)
	h.reconcileSlidesAll()

	assert.Empty(t, fb.ensuredTemplates(), "a destroyed lab's decks must not come back")
}

// And a recreated lab does get them back: provisioning is what lifts the mark.
func TestAllowSlides_LetsARecreatedLabBuildAgain(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}})
	fb := newFakeSlidesBackend()
	installSlidesBackend(t, h, jm, id, fb)

	h.removeSlides(id)
	h.allowSlides(id)
	h.reconcileSlides(id)

	assert.Equal(t, []string{"intro"}, fb.ensuredTemplates())
}

// The whole cleanup tick runs one lab after another, so an unreachable cluster has
// to be skipped rather than waited on: a few of them would otherwise push the tick
// past its interval and stop workspace expiry running at all.
func TestReconcileSlidesAll_SkipsAnUnreachableCluster(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}})
	fb := newFakeSlidesBackend()
	fb.reachable = false
	installSlidesBackend(t, h, jm, id, fb)

	h.reconcileSlidesAll()
	assert.Empty(t, fb.ensuredTemplates(), "an unreachable lab is skipped, not waited on")

	fb.reachable = true
	h.reconcileSlidesAll()
	assert.Equal(t, []string{"intro"}, fb.ensuredTemplates(), "and picked up once it answers again")
}

func TestCarryForwardSlidesURLs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		next     []WorkspaceTemplate
		previous []WorkspaceTemplate
		expected string
	}{
		{
			name:     "the recorded address survives an edit that cannot carry it",
			next:     []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}}},
			previous: []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", URL: "https://slides-intro.lab.example.com"}}},
			expected: "https://slides-intro.lab.example.com",
		},
		{
			name:     "a different repo keeps the address, which is derived from the name",
			next:     []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/other.git"}}},
			previous: []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", URL: "https://slides-intro.lab.example.com"}}},
			expected: "https://slides-intro.lab.example.com",
		},
		{
			name:     "a renamed template starts out with no address of its own",
			next:     []WorkspaceTemplate{{Name: "advanced", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}}},
			previous: []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", URL: "https://slides-intro.lab.example.com"}}},
			expected: "",
		},
		{
			name:     "nothing to carry forward from",
			next:     []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}}},
			previous: nil,
			expected: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			carryForwardSlidesURLs(tt.next, tt.previous)
			require.NotNil(t, tt.next[0].Slides)
			assert.Equal(t, tt.expected, tt.next[0].Slides.URL)
		})
	}
}

// Dropping the slides block must not resurrect the address through the carry.
func TestCarryForwardSlidesURLs_IgnoresATemplateThatDroppedItsDeck(t *testing.T) {
	t.Parallel()
	next := []WorkspaceTemplate{{Name: "intro"}}
	previous := []WorkspaceTemplate{{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", URL: "https://slides-intro.lab.example.com"}}}

	carryForwardSlidesURLs(next, previous)
	assert.Nil(t, next[0].Slides, "a template with no slides block stays without one")
}

func TestRemoveSlides_PrunesEverything(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm, WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git"}})
	fb := newFakeSlidesBackend()
	installSlidesBackend(t, h, jm, id, fb)

	h.removeSlides(id)

	fb.slidesMu.Lock()
	require.Len(t, fb.pruned, 1)
	assert.Empty(t, fb.pruned[0], "keeping nothing is how a destroyed lab's decks go")
	fb.slidesMu.Unlock()
}

func TestSlidesDisplaysFor(t *testing.T) {
	h, jm := newUploadTestHandler(t)
	id := completedLab(t, jm,
		WorkspaceTemplate{Name: "intro", Slides: &SlidesConfig{Repo: "https://gitlab.com/me/talk.git", Folder: "talks/intro"}},
		WorkspaceTemplate{Name: "no-deck"},
	)
	fb := newFakeSlidesBackend()
	fb.statuses["intro"] = workspace.SlidesStatus{State: workspace.SlidesStateReady, URL: "https://slides-intro.lab.example.com"}
	installSlidesBackend(t, h, jm, id, fb)

	displays := h.slidesDisplaysFor(context.Background(), mustJob(t, h, id))
	require.Len(t, displays, 1, "a template with no deck has no row")
	assert.Equal(t, "intro", displays[0].Template)
	assert.True(t, displays[0].Supported)
	assert.Equal(t, string(workspace.SlidesStateReady), displays[0].State)
	assert.Equal(t, "https://slides-intro.lab.example.com", displays[0].URL)
	assert.Equal(t, "talks/intro", displays[0].Folder)
	assert.Equal(t, "https://gitlab.com/me/talk.git", displays[0].Repo)

	// A reconcile failure is shown in preference to the cluster's own state: it is
	// the reason there is no build to report on.
	h.setSlidesError(id, "intro", "host already used")
	displays = h.slidesDisplaysFor(context.Background(), mustJob(t, h, id))
	require.Len(t, displays, 1)
	assert.Equal(t, "host already used", displays[0].Error)
}
