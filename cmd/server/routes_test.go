package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"easylab/internal/server"

	"github.com/stretchr/testify/assert"
)

func TestResolveLabRoute(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		path   string
		method string
		format string
		want   labRoute
	}{
		// Secrets. The delete case is the one that matters: "/secrets/delete" also
		// ends with "/delete", so an ordering slip sends it to DeleteLab instead.
		{
			name:   "delete a secret is not a lab deletion",
			path:   "/api/labs/job-1/secrets/delete",
			method: http.MethodPost,
			want:   routeDeleteLabSecret,
		},
		{
			name:   "save a secret",
			path:   "/api/labs/job-1/secrets",
			method: http.MethodPost,
			want:   routeSaveLabSecret,
		},
		{
			name:   "list secrets",
			path:   "/api/labs/job-1/secrets",
			method: http.MethodGet,
			want:   routeServeLabSecrets,
		},
		{
			// The /api/jobs/ prefix is kept for backward compatibility and must route
			// identically.
			name:   "secrets under the jobs prefix",
			path:   "/api/jobs/job-1/secrets/delete",
			method: http.MethodPost,
			want:   routeDeleteLabSecret,
		},

		// Notifications. Taking one down ends in "/cancel" and so collides with
		// nothing, but the plain "/notifications" cases must not swallow it.
		{
			name:   "send a notification",
			path:   "/api/labs/job-1/notifications",
			method: http.MethodPost,
			want:   routeSendLabNotification,
		},
		{
			name:   "list notifications",
			path:   "/api/labs/job-1/notifications",
			method: http.MethodGet,
			want:   routeListLabNotifications,
		},
		{
			name:   "cancel a notification is not a send",
			path:   "/api/labs/job-1/notifications/abc123/cancel",
			method: http.MethodPost,
			want:   routeCancelLabNotification,
		},

		// Lab deletion must still reach DeleteLab.
		{
			name:   "delete a lab",
			path:   "/api/labs/job-1/delete",
			method: http.MethodPost,
			want:   routeDeleteLab,
		},

		// Workspaces.
		{
			name:   "list workspaces",
			path:   "/api/labs/job-1/workspaces",
			method: http.MethodGet,
			want:   routeListWorkspaces,
		},
		{
			name:   "delete a workspace is not a lab deletion",
			path:   "/api/labs/job-1/workspaces/ws-1/delete",
			method: http.MethodPost,
			want:   routeDeleteWorkspace,
		},
		{
			name:   "open a workspace",
			path:   "/api/labs/job-1/workspaces/ws-1/open",
			method: http.MethodPost,
			want:   routeOpenWorkspace,
		},
		// A workspace name embeds the student's username, so it can contain
		// "delete"; opening it must not be taken for a deletion.
		{
			name:   "open a workspace whose name contains delete",
			path:   "/api/labs/job-1/workspaces/ws-delete-me-1a2b3c4d/open",
			method: http.MethodPost,
			want:   routeOpenWorkspace,
		},
		{
			name:   "delete a workspace whose name contains open",
			path:   "/api/labs/job-1/workspaces/ws-open-1a2b3c4d/delete",
			method: http.MethodPost,
			want:   routeDeleteWorkspace,
		},

		// The rest.
		{name: "retry", path: "/api/labs/job-1/retry", method: http.MethodPost, want: routeRetryJob},
		{
			name:   "retry with edited config",
			path:   "/api/labs/job-1/retry-with-config",
			method: http.MethodPost,
			want:   routeRetryJobWithConfig,
		},
		{
			name:   "upload a template",
			path:   "/api/labs/job-1/templates/upload",
			method: http.MethodPost,
			want:   routeUploadTemplate,
		},
		{
			name:   "remove a template",
			path:   "/api/labs/job-1/templates/go-workshop/remove",
			method: http.MethodPost,
			want:   routeRemoveTemplate,
		},
		{
			name:   "remove a template on the legacy jobs prefix",
			path:   "/api/jobs/job-1/templates/go-workshop/remove",
			method: http.MethodPost,
			want:   routeRemoveTemplate,
		},
		{
			// Template names are admin-chosen, so one can be a route word.
			name:   "remove a template named delete is not a lab deletion",
			path:   "/api/labs/job-1/templates/delete/remove",
			method: http.MethodPost,
			want:   routeRemoveTemplate,
		},
		{
			name:   "promote a template",
			path:   "/api/labs/job-1/templates/go-workshop/promote",
			method: http.MethodPost,
			want:   routePromoteTemplate,
		},
		{
			name:   "promote a template on the legacy jobs prefix",
			path:   "/api/jobs/job-1/templates/go-workshop/promote",
			method: http.MethodPost,
			want:   routePromoteTemplate,
		},
		{
			name:   "remove a template named promote is not a promotion",
			path:   "/api/labs/job-1/templates/promote/remove",
			method: http.MethodPost,
			want:   routeRemoveTemplate,
		},
		{
			name:   "promote a template named remove is not a removal",
			path:   "/api/labs/job-1/templates/remove/promote",
			method: http.MethodPost,
			want:   routePromoteTemplate,
		},
		{
			name:   "GET on template remove falls through rather than removing",
			path:   "/api/labs/job-1/templates/go-workshop/remove",
			method: http.MethodGet,
			want:   routeJobStatus,
		},
		{
			// The template form also ends with "/availability", so an ordering slip
			// would close the whole lab instead of one template.
			name:   "template availability is not lab availability",
			path:   "/api/labs/job-1/templates/go-workshop/availability",
			method: http.MethodPost,
			want:   routeSetTemplateAvailability,
		},
		{
			name:   "lab availability",
			path:   "/api/labs/job-1/availability",
			method: http.MethodPost,
			want:   routeSetLabAvailability,
		},
		{
			name:   "lab availability on the legacy jobs prefix",
			path:   "/api/jobs/job-1/availability",
			method: http.MethodPost,
			want:   routeSetLabAvailability,
		},
		{
			name:   "remove a template named availability is not an availability change",
			path:   "/api/labs/job-1/templates/availability/remove",
			method: http.MethodPost,
			want:   routeRemoveTemplate,
		},
		{
			name:   "GET on availability falls through rather than changing it",
			path:   "/api/labs/job-1/availability",
			method: http.MethodGet,
			want:   routeJobStatus,
		},
		{
			name:   "GET on template availability falls through rather than changing it",
			path:   "/api/labs/job-1/templates/go-workshop/availability",
			method: http.MethodGet,
			want:   routeJobStatus,
		},
		{
			name:   "publish or unpublish a template",
			path:   "/api/labs/job-1/templates/go-workshop/draft",
			method: http.MethodPost,
			want:   routeSetTemplateDraft,
		},
		{
			name:   "trial a template",
			path:   "/api/labs/job-1/templates/go-workshop/try",
			method: http.MethodPost,
			want:   routeTryTemplate,
		},
		{
			// bake-status must not be shadowed by the plainer /bake suffix check.
			name:   "bake a template",
			path:   "/api/labs/job-1/templates/go-workshop/bake",
			method: http.MethodPost,
			want:   routeBakeTemplate,
		},
		{
			name:   "bake status is not a bake trigger",
			path:   "/api/labs/job-1/templates/go-workshop/bake-status",
			method: http.MethodGet,
			want:   routeBakeTemplateStatus,
		},
		{
			name:   "GET on bake falls through to status",
			path:   "/api/labs/job-1/templates/go-workshop/bake",
			method: http.MethodGet,
			want:   routeJobStatus,
		},
		{
			name:   "lab endpoint info",
			path:   "/api/labs/job-1/endpoint-info",
			method: http.MethodGet,
			want:   routeLabEndpointInfo,
		},
		{name: "kubeconfig", path: "/api/labs/job-1/kubeconfig", method: http.MethodGet, want: routeKubeconfig},
		{
			name:   "update lifecycle",
			path:   "/api/labs/job-1/lifecycle",
			method: http.MethodPost,
			want:   routeUpdateLabLifecycle,
		},
		{
			name:   "GET on lifecycle falls through to status",
			path:   "/api/labs/job-1/lifecycle",
			method: http.MethodGet,
			want:   routeJobStatus,
		},

		// Fallback.
		{name: "job status", path: "/api/labs/job-1", method: http.MethodGet, want: routeJobStatus},
		{
			name:   "job status as json",
			path:   "/api/labs/job-1",
			method: http.MethodGet,
			format: "json",
			want:   routeJobStatusJSON,
		},
		{
			// A lab ID is a UUID, but nothing stops one containing a word a route
			// matches on. Suffix matching keeps that from mattering.
			name:   "a lab id ending in a route word still resolves to status",
			path:   "/api/labs/my-secrets",
			method: http.MethodGet,
			want:   routeJobStatus,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, resolveLabRoute(tt.path, tt.method, tt.format),
				"%s %s", tt.method, tt.path)
		})
	}
}

// The secrets routes were, at one point, declared after the generic "/delete"
// case and were consequently unreachable. Nothing else catches that: the handler
// is correct, its own tests pass, and only the routing is wrong.
func TestResolveLabRoute_SecretsAreNotShadowedByDelete(t *testing.T) {
	t.Parallel()

	got := resolveLabRoute("/api/labs/job-1/secrets/delete", http.MethodPost, "")
	assert.NotEqual(t, routeDeleteLab, got,
		"deleting a credential must not resolve to the lab-deletion route")
	assert.Equal(t, routeDeleteLabSecret, got)
}

// GET on a write-only path must not fall through to the job-status handler and
// answer 200 with a lab's status.
func TestResolveLabRoute_MethodIsPartOfTheMatch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		path   string
		method string
		want   labRoute
	}{
		{
			name:   "GET on secrets/delete falls through rather than deleting",
			path:   "/api/labs/job-1/secrets/delete",
			method: http.MethodGet,
			want:   routeJobStatus,
		},
		{
			name:   "GET on delete falls through rather than deleting",
			path:   "/api/labs/job-1/delete",
			method: http.MethodGet,
			want:   routeJobStatus,
		},
		{
			name:   "GET on retry-with-config falls through to status",
			path:   "/api/labs/job-1/retry-with-config",
			method: http.MethodGet,
			want:   routeJobStatus,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, resolveLabRoute(tt.path, tt.method, ""))
		})
	}
}

// "/retry-with-config" also ends with "-config", not "/retry" — but it's worth
// guarding explicitly, the same way the secrets/delete overlap is guarded above,
// since both routes are matched by HasSuffix on the same base word.
func TestResolveLabRoute_RetryWithConfigIsNotShadowedByRetry(t *testing.T) {
	t.Parallel()

	got := resolveLabRoute("/api/labs/job-1/retry-with-config", http.MethodPost, "")
	assert.NotEqual(t, routeRetryJob, got,
		"an edited retry must not resolve to the plain retry route")
	assert.Equal(t, routeRetryJobWithConfig, got)
}

// "/portal" is matched by suffix like its neighbours, and sits below every
// workspace and template route: a workspace or template that happens to be called
// "portal" must keep resolving to what it always did.
func TestResolveLabRoute_StudentPortal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		path   string
		method string
		want   labRoute
	}{
		{name: "set the lab's portal", path: "/api/labs/job-1/portal", method: http.MethodPost, want: routeSetLabPortal},
		{name: "legacy jobs prefix", path: "/api/jobs/job-1/portal", method: http.MethodPost, want: routeSetLabPortal},
		{name: "GET is not the portal route", path: "/api/labs/job-1/portal", method: http.MethodGet, want: routeJobStatus},
		{name: "workspace named portal: open", path: "/api/labs/job-1/workspaces/portal/open", method: http.MethodPost, want: routeOpenWorkspace},
		{name: "workspace named portal: delete", path: "/api/labs/job-1/workspaces/portal/delete", method: http.MethodPost, want: routeDeleteWorkspace},
		{name: "template named portal: availability", path: "/api/labs/job-1/templates/portal/availability", method: http.MethodPost, want: routeSetTemplateAvailability},
		{name: "template named portal: remove", path: "/api/labs/job-1/templates/portal/remove", method: http.MethodPost, want: routeRemoveTemplate},
		{name: "deeper path ending in portal", path: "/api/labs/job-1/templates/portal", method: http.MethodPost, want: routeJobStatus},
		{name: "a lab called portal still resolves to status", path: "/api/labs/portal", method: http.MethodPost, want: routeJobStatus},
		{name: "read the portal's password", path: "/api/labs/job-1/portal/password", method: http.MethodGet, want: routeGetPortalPassword},
		{name: "set the portal's password", path: "/api/labs/job-1/portal/password", method: http.MethodPost, want: routeSetPortalPassword},
		{name: "portal password on the legacy jobs prefix", path: "/api/jobs/job-1/portal/password", method: http.MethodGet, want: routeGetPortalPassword},
		// The password route must not swallow the portal route it sits above.
		{name: "the portal itself is still its own route", path: "/api/labs/job-1/portal", method: http.MethodPost, want: routeSetLabPortal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, resolveLabRoute(tt.path, tt.method, ""), "%s %s", tt.method, tt.path)
		})
	}
}

// Both draft routes are template-scoped: unlike "/availability" there is no
// lab-wide draft or trial, so a path ending in "/draft" or "/try" that names no
// template must fall through rather than becoming a lab-wide action. And a
// template may legitimately be called "draft" or "try", which must not turn one
// of its other actions into a publish or a trial.
func TestResolveLabRoute_DraftAndTry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		path   string
		method string
		want   labRoute
	}{
		{name: "publish a template", path: "/api/labs/job-1/templates/go/draft", method: http.MethodPost, want: routeSetTemplateDraft},
		{name: "trial a template", path: "/api/labs/job-1/templates/go/try", method: http.MethodPost, want: routeTryTemplate},
		{name: "draft on the legacy jobs prefix", path: "/api/jobs/job-1/templates/go/draft", method: http.MethodPost, want: routeSetTemplateDraft},
		{name: "try on the legacy jobs prefix", path: "/api/jobs/job-1/templates/go/try", method: http.MethodPost, want: routeTryTemplate},

		// GET must not reach a write-only endpoint.
		{name: "GET on draft falls through rather than publishing", path: "/api/labs/job-1/templates/go/draft", method: http.MethodGet, want: routeJobStatus},
		{name: "GET on try falls through rather than trialling", path: "/api/labs/job-1/templates/go/try", method: http.MethodGet, want: routeJobStatus},

		// There is no lab-wide draft or trial.
		{name: "draft on a lab is not a route", path: "/api/labs/job-1/draft", method: http.MethodPost, want: routeJobStatus},
		{name: "try on a lab is not a route", path: "/api/labs/job-1/try", method: http.MethodPost, want: routeJobStatus},
		{name: "a lab called draft still resolves to status", path: "/api/labs/draft", method: http.MethodGet, want: routeJobStatus},
		{name: "a lab called try still resolves to status", path: "/api/labs/try", method: http.MethodGet, want: routeJobStatus},

		// A template named after one of the actions.
		{name: "template named draft: remove", path: "/api/labs/job-1/templates/draft/remove", method: http.MethodPost, want: routeRemoveTemplate},
		{name: "template named draft: availability", path: "/api/labs/job-1/templates/draft/availability", method: http.MethodPost, want: routeSetTemplateAvailability},
		{name: "template named draft: trial it", path: "/api/labs/job-1/templates/draft/try", method: http.MethodPost, want: routeTryTemplate},
		{name: "template named try: remove", path: "/api/labs/job-1/templates/try/remove", method: http.MethodPost, want: routeRemoveTemplate},
		{name: "template named try: publish it", path: "/api/labs/job-1/templates/try/draft", method: http.MethodPost, want: routeSetTemplateDraft},
		{name: "template named try: promote", path: "/api/labs/job-1/templates/try/promote", method: http.MethodPost, want: routePromoteTemplate},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, resolveLabRoute(tt.path, tt.method, ""), "%s %s", tt.method, tt.path)
		})
	}
}

// resolveLabRoute returning the right constant is only half of it: the switch in
// labRequestRouter has to send that constant to the matching handler. A missing
// case there is silent — the request falls through to the lab-status handler and
// answers 200 instead of doing anything.
func TestLabRequestRouter_DispatchesDraftAndTry(t *testing.T) {
	t.Parallel()

	router := labRequestRouter(server.NewHandler(server.NewJobManager(""), nil, nil, nil, nil, nil))

	// The job manager is empty, so each handler refuses with its own "Lab not
	// found" JSON. That body is the proof of arrival: the status handler this
	// would otherwise fall through to answers with something else entirely, which
	// the final case pins down rather than assuming.
	post := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router(rec, httptest.NewRequest(http.MethodPost, path, nil))
		return rec
	}

	for _, path := range []string{
		"/api/labs/job-1/templates/go/draft",
		"/api/labs/job-1/templates/go/try",
	} {
		rec := post(path)
		assert.Equal(t, http.StatusNotFound, rec.Code, path)
		assert.Contains(t, rec.Body.String(), "Lab not found", path)
	}

	fellThrough := post("/api/labs/job-1")
	assert.NotContains(t, fellThrough.Body.String(), "Lab not found",
		"the fall-through route must be distinguishable from the two handlers above, or this test proves nothing")
}

// The resize route is template-scoped and POST-only, and sits above "/try" and
// below "/draft" in resolveLabRoute. A template may be called "resources", which
// must not turn one of its other actions into a resize: its own /draft and
// /remove paths have to keep resolving to their own routes.
func TestResolveLabRoute_TemplateResources(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		path   string
		method string
		want   labRoute
	}{
		{name: "resize a template", path: "/api/labs/job-1/templates/go/resources", method: http.MethodPost, want: routeSetTemplateResources},
		{name: "resize on the legacy jobs prefix", path: "/api/jobs/job-1/templates/go/resources", method: http.MethodPost, want: routeSetTemplateResources},

		// GET must not reach a write-only endpoint.
		{name: "GET falls through rather than resizing", path: "/api/labs/job-1/templates/go/resources", method: http.MethodGet, want: routeJobStatus},

		// There is no lab-wide resize.
		{name: "resources on a lab is not a route", path: "/api/labs/job-1/resources", method: http.MethodPost, want: routeJobStatus},

		// Precedence: a template literally named "resources".
		{name: "template named resources: publish it", path: "/api/labs/job-1/templates/resources/draft", method: http.MethodPost, want: routeSetTemplateDraft},
		{name: "template named resources: remove", path: "/api/labs/job-1/templates/resources/remove", method: http.MethodPost, want: routeRemoveTemplate},
		{name: "template named resources: availability", path: "/api/labs/job-1/templates/resources/availability", method: http.MethodPost, want: routeSetTemplateAvailability},
		{name: "template named resources: trial it", path: "/api/labs/job-1/templates/resources/try", method: http.MethodPost, want: routeTryTemplate},
		{name: "template named resources: resize it", path: "/api/labs/job-1/templates/resources/resources", method: http.MethodPost, want: routeSetTemplateResources},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, resolveLabRoute(tt.path, tt.method, ""), "%s %s", tt.method, tt.path)
		})
	}
}

// A missing case in labRequestRouter's switch is silent: the request falls
// through to the lab-status handler. See TestLabRequestRouter_DispatchesDraftAndTry.
func TestLabRequestRouter_DispatchesTemplateResources(t *testing.T) {
	t.Parallel()

	router := labRequestRouter(server.NewHandler(server.NewJobManager(""), nil, nil, nil, nil, nil))

	post := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router(rec, httptest.NewRequest(http.MethodPost, path, nil))
		return rec
	}

	// SetTemplateResources answers an unknown lab with a 200 error toast rather
	// than a 404, because HTMX does not swap a non-2xx response. That toast is
	// what identifies the route here.
	for _, path := range []string{
		"/api/labs/job-1/templates/go/resources",
		"/api/jobs/job-1/templates/go/resources",
	} {
		rec := post(path)
		assert.Equal(t, http.StatusOK, rec.Code, path)
		assert.Contains(t, rec.Body.String(), "no longer exists", path)
	}

	fellThrough := post("/api/labs/job-1")
	assert.NotContains(t, fellThrough.Body.String(), "no longer exists",
		"the fall-through route must be distinguishable from the handler above, or this test proves nothing")
}

// noStoreByDefault makes "not cacheable" the default for every response, so an
// endpoint that forgets its own cache headers cannot be heuristically cached by a
// browser — the trap that kept fixed bugs alive in users' sessions.
func TestNoStoreByDefault(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{
			name:    "handler that sets nothing gets no-store",
			handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) },
			want:    "no-store",
		},
		{
			name: "handler keeps its own directive",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				w.WriteHeader(http.StatusOK)
			},
			want: "public, max-age=31536000, immutable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			noStoreByDefault(tt.handler).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

			assert.Equal(t, tt.want, rec.Header().Get("Cache-Control"))
		})
	}
}

// Help requests are addressed by form fields on their own /api/admin routes, not
// by a path under /api/labs/, so the lab route table is exactly what it was: a
// path that merely looks like one falls through to the status handler, and the
// routes next to it keep resolving as before.
func TestResolveLabRoute_HelpRequestsAddNoLabRoutes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		path   string
		method string
		want   labRoute
	}{
		{name: "help-requests under a lab is not a route", path: "/api/labs/job-1/help-requests", method: http.MethodPost, want: routeJobStatus},
		{name: "help-requests/ack under a lab is not a route", path: "/api/labs/job-1/help-requests/ack", method: http.MethodPost, want: routeJobStatus},
		{name: "help-requests/resolve under a lab is not a route", path: "/api/labs/job-1/help-requests/resolve", method: http.MethodPost, want: routeJobStatus},
		{name: "help under a lab is not a route", path: "/api/labs/job-1/help", method: http.MethodPost, want: routeJobStatus},
		{name: "a lab called help still resolves to status", path: "/api/labs/help", method: http.MethodGet, want: routeJobStatus},
		// What the help queue's "Open workspace" button posts to is the existing route.
		{name: "open a workspace", path: "/api/labs/job-1/workspaces/ws-alice/open", method: http.MethodPost, want: routeOpenWorkspace},
		{name: "notifications are unchanged", path: "/api/labs/job-1/notifications", method: http.MethodPost, want: routeSendLabNotification},
		{name: "delete a lab is unchanged", path: "/api/labs/job-1/delete", method: http.MethodPost, want: routeDeleteLab},
		{name: "job status is unchanged", path: "/api/labs/job-1", method: http.MethodGet, want: routeJobStatus},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, resolveLabRoute(tt.path, tt.method, ""), "%s %s", tt.method, tt.path)
		})
	}
}
