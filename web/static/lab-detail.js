// Actions for the lab detail page (web/lab-detail.html). Also included by
// labs-list.html so its retained "Retry"/"Recreate" quick-action buttons can
// open the same choice modals and call the same network functions, without
// duplicating this logic across the two pages.

// ---------------------------------------------------------------------------
// Page-level tabs (Overview / Progress / Workspaces & Templates / Feedback /
// Lifecycle & Cleanup / Activity / Danger Zone)
// ---------------------------------------------------------------------------

function switchLabDetailTab(name) {
    document.querySelectorAll('.lab-detail-tab').forEach(function (tab) {
        var isSelected = tab.getAttribute('aria-controls') === name;
        tab.classList.toggle('is-active', isSelected);
        tab.setAttribute('aria-selected', isSelected ? 'true' : 'false');
    });
    document.querySelectorAll('.lab-detail-section').forEach(function (section) {
        section.classList.toggle('is-hidden', section.id !== name);
    });
}

document.addEventListener('DOMContentLoaded', function () {
    // Only runs on the lab detail page (labs-list.html has no .lab-detail-tab).
    if (!document.querySelector('.lab-detail-tab')) return;
    var requested = (window.location.hash || '').slice(1);
    // Land on the requested tab if it exists (e.g. the old /labs/{id}/workspaces
    // URL redirects here with #workspaces) — a lab that isn't completed yet
    // has no "workspaces" tab, so this falls back to the default Overview tab.
    if (requested && document.getElementById(requested)) {
        switchLabDetailTab(requested);
    }
});

// ---------------------------------------------------------------------------
// Progress tab (the shared job-status fragment rendered by GetJobStatus)
// ---------------------------------------------------------------------------

// The fragment's "Retry Job" button calls retryJob(); on this page retrying
// goes through the same as-is/edit choice modal as the Danger Zone button
// (admin.js defines its own retryJob for the creation wizard, and the two pages
// never load each other's script).
function retryJob(labId) {
    openRetryChoiceModal(labId);
}

(function () {
    // The fragment re-renders in full on every poll, so the deployment log would
    // snap back to its first line every 10s. Remember the reading position
    // before each swap and restore it after, following the tail when the admin
    // was already at the bottom.
    var STICK_THRESHOLD_PX = 40;
    var savedScrollTop = 0;
    var stuckToBottom = true;
    var wasInFlight = false;

    function progressLog() {
        return document.querySelector('#progress .output');
    }

    function progressStatus() {
        var badge = document.querySelector('#progress .status-badge');
        return badge ? badge.textContent.trim() : '';
    }

    // htmx reports the swapped element on evt.target, except for outerHTML swaps
    // where the detached element is replaced and the event carries the parent —
    // check both so the panel's self-refresh is recognized either way.
    function touchesProgress(evt) {
        var el = evt.target;
        if (el && el.closest && el.closest('#progress')) return true;
        var detailTarget = evt.detail && evt.detail.target;
        return !!(detailTarget && detailTarget.closest && detailTarget.closest('#progress'));
    }

    document.body.addEventListener('htmx:beforeSwap', function (evt) {
        if (!touchesProgress(evt)) return;
        var log = progressLog();
        if (!log) return;
        savedScrollTop = log.scrollTop;
        stuckToBottom = log.scrollHeight - log.scrollTop - log.clientHeight < STICK_THRESHOLD_PX;
        var status = progressStatus();
        wasInFlight = status === 'pending' || status === 'running';
    });

    document.body.addEventListener('htmx:afterSwap', function (evt) {
        if (!touchesProgress(evt)) return;
        var log = progressLog();
        if (log) {
            log.scrollTop = stuckToBottom ? log.scrollHeight : savedScrollTop;
        }
        // Tabs are rendered server-side from the lab's status, so Workspaces &
        // Templates only shows up after a reload. Reload for the admin watching
        // the deployment finish, but never under one working in another tab.
        var progress = document.getElementById('progress');
        var watching = progress && !progress.classList.contains('is-hidden');
        if (wasInFlight && watching && progressStatus() === 'completed') {
            wasInFlight = false;
            window.location.reload();
        }
    });
})();

function destroyStack(labId) {
    fetch('/api/stacks/destroy', {
        method: 'POST',
        headers: {
            'Content-Type': 'application/x-www-form-urlencoded',
        },
        body: 'job_id=' + encodeURIComponent(labId)
    })
    .then(response => {
        if (response.redirected) {
            // The server redirects to the wizard's progress view; send the admin
            // back to this lab's own detail page instead, where Progress covers it.
            window.location.href = '/labs/' + encodeURIComponent(labId);
        } else {
            console.error('Destroy failed:', response.status);
        }
    })
    .catch(error => {
        console.error('Destroy error:', error);
    });
}

// Show a recreate failure inline so the admin can fix their input instead of
// the request failing silently. `html` is a complete error fragment (the
// server returns an already-escaped `.error-message` div; wrap plain
// client-side messages with recreateErrorBox).
function showRecreateError(html) {
    const box = document.getElementById('recreate-credentials-error');
    if (!box) return;
    box.innerHTML = html;
    box.style.display = 'block';
    openRecreateCredentialsModal();
}

// Wrap a plain message in the same error-message box the server returns, so
// client-side and server-side errors render identically.
function recreateErrorBox(message) {
    const p = document.createElement('p');
    p.textContent = message;
    return '<div class="error-message">' + p.outerHTML + '</div>';
}

function clearRecreateError() {
    const box = document.getElementById('recreate-credentials-error');
    if (!box) return;
    box.innerHTML = '';
    box.style.display = 'none';
}

function submitRecreate(body) {
    clearRecreateError();
    fetch('/api/labs/recreate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        body: body
    })
    .then(response => {
        // Success is always a redirect to the new lab's wizard progress view;
        // send the admin to that lab's own detail page instead.
        if (response.redirected) {
            let newJobId = null;
            try {
                newJobId = new URL(response.url, window.location.origin).searchParams.get('job');
            } catch (e) { /* ignore */ }
            window.location.href = newJobId ? ('/labs/' + encodeURIComponent(newJobId)) : response.url;
            return;
        }
        return response.text().then(text => {
            showRecreateError(text.trim() || recreateErrorBox('Could not recreate the lab.'));
        });
    })
    .catch(error => {
        console.error('Recreate error:', error);
        showRecreateError(recreateErrorBox('Could not recreate the lab. Please try again.'));
    });
}

let recreateChoiceLabId = null;

// openRecreateChoiceModal presents the "rerun as-is or edit configuration
// first" choice before recreating a destroyed lab.
function openRecreateChoiceModal(labId) {
    recreateChoiceLabId = labId;
    const overlay = document.getElementById('recreate-choice-overlay');
    if (overlay) {
        overlay.classList.add('visible');
        overlay.setAttribute('aria-hidden', 'false');
    }
}

function closeRecreateChoiceModal() {
    const overlay = document.getElementById('recreate-choice-overlay');
    if (overlay) {
        overlay.classList.remove('visible');
        overlay.setAttribute('aria-hidden', 'true');
    }
}

function confirmRecreateAsIs() {
    const labId = recreateChoiceLabId;
    closeRecreateChoiceModal();
    if (labId) recreateLab(labId);
}

function confirmRecreateEdit() {
    const labId = recreateChoiceLabId;
    closeRecreateChoiceModal();
    if (labId) {
        window.location.href = '/admin?prefill_job=' + encodeURIComponent(labId) + '&prefill_action=recreate';
    }
}

function recreateLab(labId) {
    // Recreation lands on a new cluster, so any credentials the lab's templates
    // reference must be supplied again, and a lab that had a scheduled deletion
    // date needs a fresh one (the old date is in the past). The server returns a
    // prompt fragment for whatever applies; an empty fragment means recreate
    // straight away.
    fetch('/api/labs/' + encodeURIComponent(labId) + '/recreate-credentials')
        .then(response => response.ok ? response.text() : '')
        .then(rows => {
            if (rows.trim() === '') {
                submitRecreate('job_id=' + encodeURIComponent(labId));
                return;
            }
            document.getElementById('recreate-job-id').value = labId;
            document.getElementById('recreate-credentials-rows').innerHTML = rows;
            openRecreateCredentialsModal();
        })
        .catch(error => {
            console.error('Could not load credentials for recreate:', error);
            // Fall back to recreating without the prompt rather than blocking.
            submitRecreate('job_id=' + encodeURIComponent(labId));
        });
}

function openRecreateCredentialsModal() {
    const overlay = document.getElementById('recreate-credentials-overlay');
    if (overlay) {
        overlay.classList.add('visible');
        overlay.setAttribute('aria-hidden', 'false');
    }
}

function closeRecreateCredentialsModal() {
    const overlay = document.getElementById('recreate-credentials-overlay');
    if (overlay) {
        overlay.classList.remove('visible');
        overlay.setAttribute('aria-hidden', 'true');
    }
}

document.addEventListener('DOMContentLoaded', function() {
    const form = document.getElementById('recreate-credentials-form');
    if (form) {
        form.addEventListener('submit', function(event) {
            event.preventDefault();
            submitRecreate(new URLSearchParams(new FormData(form)).toString());
        });
    }
});

// ---------------------------------------------------------------------------
// Lifecycle & Cleanup inline form (was the "Edit Lifecycle" modal)
// ---------------------------------------------------------------------------

function showLifecycleFormError(message) {
    const box = document.getElementById('lifecycle-form-error');
    if (!box) return;
    box.textContent = message;
    box.className = 'error-message';
    box.style.display = 'block';
}

function clearLifecycleFormError() {
    const box = document.getElementById('lifecycle-form-error');
    if (!box) return;
    box.textContent = '';
    box.style.display = 'none';
}

document.addEventListener('DOMContentLoaded', function() {
    const form = document.getElementById('lifecycle-form');
    if (!form) return;
    form.addEventListener('submit', function(event) {
        event.preventDefault();
        clearLifecycleFormError();
        const labId = document.getElementById('lifecycle-job-id').value;
        fetch('/api/labs/' + encodeURIComponent(labId) + '/lifecycle', {
            method: 'POST',
            headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
            body: new URLSearchParams(new FormData(form)).toString()
        })
        .then(response => response.json().then(data => ({ ok: response.ok, data: data })))
        .then(result => {
            if (result.ok) {
                showToast('Lifecycle settings saved.', 'success');
                setTimeout(function() { window.location.reload(); }, 1000);
            } else {
                showLifecycleFormError(result.data.message || 'Could not update the lab.');
            }
        })
        .catch(error => {
            console.error('Edit lifecycle error:', error);
            showLifecycleFormError('Could not update the lab. Please try again.');
        });
    });
});

function removeLab(labId) {
    if (!confirm('Remove this lab from the list? This action cannot be undone.')) return;
    fetch('/api/labs/' + encodeURIComponent(labId) + '/delete', {
        method: 'POST',
    })
    .then(response => {
        if (response.redirected) {
            window.location.href = response.url;
        } else if (response.ok) {
            window.location.href = '/labs';
        } else {
            response.text().then(text => {
                alert('Failed to remove lab: ' + text);
            });
        }
    })
    .catch(error => {
        alert('Error removing lab: ' + error.message);
    });
}

let retryChoiceLabId = null;

// openRetryChoiceModal presents the "rerun as-is or edit configuration first"
// choice before retrying a failed lab.
function openRetryChoiceModal(labId) {
    retryChoiceLabId = labId;
    const overlay = document.getElementById('retry-choice-overlay');
    if (overlay) {
        overlay.classList.add('visible');
        overlay.setAttribute('aria-hidden', 'false');
    }
}

function closeRetryChoiceModal() {
    const overlay = document.getElementById('retry-choice-overlay');
    if (overlay) {
        overlay.classList.remove('visible');
        overlay.setAttribute('aria-hidden', 'true');
    }
}

function confirmRetryAsIs() {
    const labId = retryChoiceLabId;
    closeRetryChoiceModal();
    if (labId) retryLab(labId);
}

function confirmRetryEdit() {
    const labId = retryChoiceLabId;
    closeRetryChoiceModal();
    if (labId) {
        window.location.href = '/admin?prefill_job=' + encodeURIComponent(labId) + '&prefill_action=retry';
    }
}

function retryLab(labId) {
    fetch('/api/labs/' + encodeURIComponent(labId) + '/retry', {
        method: 'POST',
        headers: {
            'Content-Type': 'application/x-www-form-urlencoded',
        }
    })
    .then(response => {
        if (response.ok) {
            window.location.href = '/labs/' + encodeURIComponent(labId);
        } else {
            response.text().then(text => {
                console.error('Retry failed:', response.status, text);
                alert('Failed to retry lab: ' + response.status);
            });
        }
    })
    .catch(error => {
        console.error('Retry error:', error);
        alert('Error retrying lab: ' + error.message);
    });
}

// ---------------------------------------------------------------------------
// Lab Endpoint Info — an inline <details> panel in the Overview section
// ---------------------------------------------------------------------------

const _loadedLabEndpointInfo = {};

function loadLabEndpointInfo(labId) {
    if (_loadedLabEndpointInfo[labId]) return;

    const loading = document.getElementById('endpoint-info-loading');
    const errorEl = document.getElementById('endpoint-info-error');
    const fields = document.getElementById('endpoint-info-fields');
    if (!loading || !errorEl || !fields) return;

    loading.style.display = 'block';
    errorEl.style.display = 'none';
    errorEl.textContent = '';
    fields.style.display = 'none';

    fetch('/api/labs/' + encodeURIComponent(labId) + '/endpoint-info')
        .then(function (response) {
            if (!response.ok) {
                if (response.status === 404) return Promise.reject('Lab not found.');
                if (response.status === 400) return Promise.reject('Lab is not completed yet.');
                return Promise.reject('Could not load endpoint info (' + response.status + ').');
            }
            return response.json();
        })
        .then(function (data) {
            _loadedLabEndpointInfo[labId] = true;
            loading.style.display = 'none';
            const urlEl = document.getElementById('endpoint-url');
            // An empty base URL means workspaces are only reachable in-cluster.
            urlEl.value = data.url || '';
            urlEl.placeholder = 'Not exposed (in-cluster only)';
            const nsEl = document.getElementById('endpoint-namespace');
            if (nsEl) nsEl.value = data.namespace || '';
            fields.style.display = 'block';
        })
        .catch(function (err) {
            loading.style.display = 'none';
            errorEl.textContent = typeof err === 'string' ? err : 'Failed to load endpoint info.';
            errorEl.style.display = 'block';
        });
}

function copyEndpointToClipboard(inputId, copyBtn) {
    var input = document.getElementById(inputId);
    if (!input || !input.value) return;
    copyToClipboard(input.value, copyBtn);
}

function copyToClipboard(text, feedbackBtn) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(function () {
            showCopyFeedback(feedbackBtn);
        }).catch(function () {
            fallbackCopyToClipboard(text, feedbackBtn);
        });
    } else {
        fallbackCopyToClipboard(text, feedbackBtn);
    }
}

function fallbackCopyToClipboard(text, feedbackBtn) {
    var ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'absolute';
    ta.style.left = '-9999px';
    document.body.appendChild(ta);
    ta.select();
    try {
        document.execCommand('copy');
        showCopyFeedback(feedbackBtn);
    } catch (e) {}
    document.body.removeChild(ta);
}

function showCopyFeedback(btn) {
    if (!btn) return;
    var orig = btn.textContent;
    btn.textContent = 'Copied!';
    setTimeout(function () { btn.textContent = orig; }, 2000);
}

// ---------------------------------------------------------------------------
// Add Template drawer
//
// The drawer renders the same editor as the create-lab wizard's Step 6
// (web/partials/template-editor.html) and its behaviour comes from the same
// module (web/static/template-editor.js). Only the drawer's own chrome — opening
// it against a lab, submitting to that lab, and the post-reload toast — lives
// here.
//
// The one real difference from the wizard is credentials. The wizard's tokens are
// still in the page, so it can send them. This lab's credentials are already in
// its cluster and must stay there, so the drawer offers their names and lets the
// server resolve one for the devcontainer import's clone (hence lab_id below).
// ---------------------------------------------------------------------------

var _utLabId = null;
// Credential names for this lab, refreshed from the cluster each time the drawer
// opens. Names only — the tokens never leave the server.
var _utGitCredentials = [];
var _utRegistryCredentials = [];

function utEl(id) { return document.getElementById(id); }

// showToast renders the app's floating toast (top-right, auto-dismissed by CSS).
function showToast(message, kind) {
    var toast = document.createElement('div');
    toast.className = 'toast toast-' + (kind === 'error' ? 'error' : 'success');
    toast.innerHTML = '<span class="toast-icon">' + (kind === 'error' ? '⚠️' : '✅') +
        '</span><span>' + TemplateEditor.escapeHtml(message) + '</span>';
    document.body.appendChild(toast);
    setTimeout(function () { toast.remove(); }, 4500);
}

// utLoadCredentials fills the editor's credential pickers from the lab's own
// cluster Secrets, so a template added here can reference a private repo or
// registry. Without this the pickers would offer nothing but "None".
function utLoadCredentials(labId) {
    return fetch('/api/labs/' + encodeURIComponent(labId) + '/secrets?format=json')
        .then(function (r) { return r.ok ? r.json() : Promise.reject(new Error('secrets failed')); })
        .then(function (secrets) {
            _utGitCredentials = [];
            _utRegistryCredentials = [];
            (secrets || []).forEach(function (s) {
                if (s.type === 'git') _utGitCredentials.push(s.name);
                else _utRegistryCredentials.push(s.name);
            });
        })
        .catch(function () {
            // An unreachable cluster leaves the pickers empty rather than blocking
            // the drawer: the other two modes still work, and YAML can name a
            // credential directly.
            _utGitCredentials = [];
            _utRegistryCredentials = [];
        })
        .finally(function () { TemplateEditor.refreshCredentialOptions(); });
}

function showUploadTemplateModal(labId, labName, existingCsv) {
    _utLabId = labId;
    var overlay = utEl('upload-template-overlay');
    var form = utEl('upload-template-form');
    var errorEl = utEl('upload-template-error');

    // Context bar: which lab, and the templates it already has (so a duplicate
    // name is visible up front rather than arriving as a 409).
    var contextBar = utEl('ut-drawer-lab-context');
    if (contextBar) {
        contextBar.style.display = 'flex';
        var html = 'Targeting lab <span class="ut-drawer-lab-chip">' +
            TemplateEditor.escapeHtml(labName || labId) + '</span>';
        var existing = (existingCsv || '').trim();
        if (existing) {
            html += '<span class="ut-drawer-existing">Already on this lab: ' +
                TemplateEditor.escapeHtml(existing) + '</span>';
        }
        contextBar.innerHTML = html;
    }

    if (form) form.reset();
    if (errorEl) { errorEl.style.display = 'none'; errorEl.textContent = ''; }

    utClearFormContainers();
    var dcResult = utEl('devcontainer-import-result'); if (dcResult) dcResult.innerHTML = '';
    var yamlVal = utEl('templates-yaml-validation'); if (yamlVal) yamlVal.innerHTML = '';
    var reviewBtn = utEl('btn-devcontainer-review-yaml'); if (reviewBtn) reviewBtn.style.display = 'none';
    utResetSubmitBtn();

    // Always open on the devcontainer mode with a git devcontainer source.
    TemplateEditor.setTemplatesMode('devcontainer');
    TemplateEditor.setDevcontainerSource('git');
    TemplateEditor.setDevcontainerCacheMode('in-cluster');
    // form.reset() puts the values back but leaves the selected button alone, so
    // a drawer reopened after a deck was configured would still read "Build slides".
    TemplateEditor.resetSlidesSources();

    utLoadCredentials(labId);

    overlay.classList.add('visible');
    overlay.setAttribute('aria-hidden', 'false');
    document.body.style.overflow = 'hidden';
}

function closeUploadTemplateModal() {
    var overlay = utEl('upload-template-overlay');
    overlay.classList.remove('visible');
    overlay.setAttribute('aria-hidden', 'true');
    document.body.style.overflow = '';
    _utLabId = null;
    var contextBar = utEl('ut-drawer-lab-context');
    if (contextBar) contextBar.style.display = 'none';
}

function utClearFormContainers() {
    ['.template-variables-container', '.template-sidecars-container',
     '.template-mounts-container', '.template-nodeselector-container'].forEach(function (sel) {
        var c = document.querySelector('#templates-form-mode ' + sel);
        if (c) c.innerHTML = '';
    });
    // form.reset() clears the fields a starting point filled in, so the card that
    // filled them must stop looking chosen too.
    document.querySelectorAll('#templates-presets .ws-preset').forEach(function (card) {
        card.classList.remove('selected');
    });
}

function utResetSubmitBtn() {
    var btn = utEl('upload-template-submit-btn');
    if (!btn) return;
    btn.disabled = false;
    btn.innerHTML = '<svg xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" stroke="currentColor" aria-hidden="true"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 4v16m8-8H4" /></svg>Add Template';
}

function utShowError(msg) {
    var errorEl = utEl('upload-template-error');
    if (errorEl) { errorEl.textContent = msg; errorEl.style.display = 'flex'; }
    utResetSubmitBtn();
}

function submitUploadTemplate(event) {
    event.preventDefault();
    if (!_utLabId) return;

    var errorEl = utEl('upload-template-error');
    if (errorEl) { errorEl.style.display = 'none'; errorEl.textContent = ''; }

    var modeInput = utEl('templates_mode');
    var mode = modeInput ? modeInput.value : 'form';

    var body = new FormData();
    body.append('templates_mode', mode);

    if (mode === 'yaml') {
        var yamlArea = utEl('templates_yaml');
        if (!yamlArea || !yamlArea.value.trim()) {
            utShowError('Add some YAML, or switch to “Build with a form”.');
            return;
        }
        body.append('templates_yaml', yamlArea.value);
    } else {
        var nameEl = document.querySelector('#templates-form-mode [name="template_0_name"]');
        if (!nameEl || !nameEl.value.trim()) {
            utShowError('Template name is required.');
            return;
        }
        // This form is novalidate, so the repository input's `required` never
        // fires here the way it does in the wizard.
        var slidesPicker = document.querySelector('#templates-form-mode [data-slides-source]');
        if (!TemplateEditor.slidesSourceValid(slidesPicker)) {
            utShowError('Add the repository holding the slides, or pick another slides option.');
            return;
        }
        var formPanel = utEl('templates-form-mode');
        formPanel.querySelectorAll('[name^="template_"]').forEach(function (el) {
            if (el.type === 'file' || el.disabled) return;
            if ((el.type === 'checkbox' || el.type === 'radio') && !el.checked) return;
            body.append(el.getAttribute('name'), el.value);
        });
    }

    // Always sent, checked or not: left out, the server would fall back to the
    // lab's own setting and an unchecked box could not turn the bake off.
    var autoBake = utEl('auto_bake');
    body.append('auto_bake', autoBake && autoBake.checked ? 'true' : 'false');

    var submitBtn = utEl('upload-template-submit-btn');
    submitBtn.disabled = true;
    submitBtn.textContent = 'Adding…';

    fetch('/api/labs/' + encodeURIComponent(_utLabId) + '/templates/upload', { method: 'POST', body: body })
        .then(function (response) {
            if (!response.ok) {
                return response.text().then(function (text) { return Promise.reject(text || 'Add failed (' + response.status + ').'); });
            }
            return response.json();
        })
        .then(function (data) {
            var names = (data && data.templates) || [];
            var label = names.length > 1
                ? (names.length + ' templates added.')
                : ('Template “' + (names[0] || '') + '” added.');
            if (data && data.baking && data.baking.length) label += ' Baking its image…';
            // Queue the toast to survive the reload that refreshes the page.
            try { sessionStorage.setItem('ut-flash', JSON.stringify({ msg: label, kind: 'success' })); } catch (e) { /* ignore */ }
            closeUploadTemplateModal();
            window.location.reload();
        })
        .catch(function (err) {
            utShowError(typeof err === 'string' ? err : 'Failed to add template.');
        });
}

// ---------------------------------------------------------------------------
// Remove a template (Workspaces & Templates tab)
// ---------------------------------------------------------------------------

// toggleTemplateRemove opens or closes a template card's inline confirmation.
function toggleTemplateRemove(button, open) {
    var card = button.closest('.template-status-card');
    // The resize panel hides .template-remove-row too, so leaving it open would
    // mean closing this one focuses a display:none trigger. See
    // toggleTemplateResources.
    if (open) card.classList.remove('is-resizing');
    card.classList.toggle('is-confirming', open);
    var focusTarget = open
        ? card.querySelector('.template-remove-actions .btn-danger')
        : card.querySelector('.template-remove-row .template-remove-trigger');
    if (focusTarget) focusTarget.focus();
}

// toggleTemplatePromote opens or closes a template card's promote panel. The
// panel posts itself with HTMX; closing it clears the last outcome.
//
// Both of the panel's shapes pass through here. With another lab up it is the
// target-lab form; with none it is a plain div offering only the new-lab page, and
// that one has neither a result region nor a select — hence the null guards.
function toggleTemplatePromote(button, open) {
    var card = button.closest('.template-status-card');
    // See the note in toggleTemplateRemove: the resize panel hides the same row.
    if (open) card.classList.remove('is-resizing');
    card.classList.toggle('is-promoting', open);
    var result = card.querySelector('.template-promote-result');
    if (!open && result) result.textContent = '';
    var focusTarget = open
        ? card.querySelector('.template-promote-panel select, .template-promote-panel a.btn')
        : card.querySelector('.template-remove-row .template-promote-trigger');
    if (focusTarget) focusTarget.focus();
}

// toggleTemplateResources opens or closes a template card's resize panel. The
// panel posts itself with HTMX; closing it clears the last outcome.
//
// Opening closes the card's other two panels first. All three hide
// .template-remove-row, so leaving one of them open would mean closing this one
// focuses a display:none trigger and drops focus to <body>.
function toggleTemplateResources(button, open) {
    var card = button.closest('.template-status-card');
    if (open) card.classList.remove('is-promoting', 'is-confirming');
    card.classList.toggle('is-resizing', open);
    var result = card.querySelector('.template-resources-result');
    if (!open && result) result.textContent = '';
    var focusTarget = open
        ? card.querySelector('.template-resources-panel input')
        : card.querySelector('.template-remove-row .template-resources-trigger');
    if (focusTarget) focusTarget.focus();
}

// setAvailability closes a lab or a template to new students, or reopens it,
// then reloads onto this tab with the outcome as a toast. Nothing is deleted
// and the change is reversible, so there is no confirmation step.
function setAvailability(button) {
    var label = button.textContent;
    button.disabled = true;

    var body = new URLSearchParams();
    body.append('disabled', button.dataset.disabled);

    fetch(button.dataset.url, { method: 'POST', body: body })
        .then(function (response) {
            if (!response.ok) return Promise.reject(new Error('availability failed'));
            try { sessionStorage.setItem('ut-flash', JSON.stringify({ msg: button.dataset.done + '.', kind: 'success' })); } catch (e) { /* ignore */ }
            window.location.hash = 'workspaces';
            window.location.reload();
        })
        .catch(function () {
            button.disabled = false;
            button.textContent = label;
            showToast('Couldn’t save the change. Try again.', 'error');
        });
}

// setDraft hides a template from students, or publishes it to them, then
// reloads onto this tab with the outcome as a toast. Like setAvailability it
// deletes nothing — unpublishing leaves the workspaces already running on the
// template alone — so there is no confirmation step.
function setDraft(button) {
    var label = button.textContent;
    button.disabled = true;

    var body = new URLSearchParams();
    body.append('draft', button.dataset.draft);

    fetch(button.dataset.url, { method: 'POST', body: body })
        .then(function (response) {
            if (!response.ok) return Promise.reject(new Error('draft failed'));
            try { sessionStorage.setItem('ut-flash', JSON.stringify({ msg: button.dataset.done + '.', kind: 'success' })); } catch (e) { /* ignore */ }
            window.location.hash = 'workspaces';
            window.location.reload();
        })
        .catch(function () {
            button.disabled = false;
            button.textContent = label;
            showToast('Couldn’t save the change. Try again.', 'error');
        });
}

// tryTemplate brings up a workspace on one template, owned by this admin, so a
// draft can be worked in and validated before any student sees it. The request
// only returns once the workspace has been provisioned, so the button says what
// it is doing. Asking twice is harmless: the same workspace comes back, resumed
// if it had been paused for inactivity.
function tryTemplate(button) {
    var label = button.textContent;
    button.disabled = true;
    button.textContent = button.dataset.busy;

    fetch(button.dataset.url, { method: 'POST' })
        .then(function (response) {
            if (!response.ok) {
                return response.json().then(
                    function (data) { return Promise.reject(data && data.message); },
                    function () { return Promise.reject(); }
                );
            }
            return response.json();
        })
        .then(function (data) {
            var name = (data && data.workspace) || 'the trial workspace';
            var verb = data && data.created ? 'is starting' : 'is already running';
            var flash = { msg: name + ' ' + verb + '. Open it from the workspaces table below.', kind: 'success' };
            try { sessionStorage.setItem('ut-flash', JSON.stringify(flash)); } catch (e) { /* ignore */ }
            window.location.hash = 'workspaces';
            window.location.reload();
        })
        .catch(function (message) {
            button.disabled = false;
            button.textContent = label;
            showToast(typeof message === 'string' && message ? message : 'Couldn’t start the trial workspace. Try again.', 'error');
        });
}

// setLabPortal deploys, redeploys or removes the lab's own student portal, then
// reloads the overview with the outcome as a toast. The request only returns
// once the deployment has been attempted, so the button says what it is doing.
function setLabPortal(button) {
    var label = button.textContent;
    button.disabled = true;
    button.textContent = button.dataset.busy;

    var body = new URLSearchParams();
    body.append('enabled', button.dataset.enabled);

    fetch(button.dataset.url, { method: 'POST', body: body })
        .then(function (response) {
            if (!response.ok) {
                return response.json().then(
                    function (data) { return Promise.reject(data && data.message); },
                    function () { return Promise.reject(); }
                );
            }
            try { sessionStorage.setItem('ut-flash', JSON.stringify({ msg: button.dataset.done + '.', kind: 'success' })); } catch (e) { /* ignore */ }
            window.location.hash = 'overview';
            window.location.reload();
        })
        .catch(function (message) {
            button.disabled = false;
            button.textContent = label;
            showToast(typeof message === 'string' && message ? message : 'Couldn’t update the student portal. Try again.', 'error');
        });
}

// removeTemplate takes the template off the lab (the server also deletes its
// workspaces), then reloads onto this tab with the outcome as a toast.
function removeTemplate(button) {
    var labId = button.dataset.labId;
    var name = button.dataset.template;
    var label = button.textContent;
    button.disabled = true;
    button.textContent = 'Removing…';

    fetch('/api/labs/' + encodeURIComponent(labId) + '/templates/' + encodeURIComponent(name) + '/remove', { method: 'POST' })
        .then(function (response) {
            if (!response.ok) {
                return response.text().then(function (text) { return Promise.reject(text || 'Remove failed (' + response.status + ').'); });
            }
            return response.json();
        })
        .then(function (data) {
            var flash = { msg: 'Template “' + name + '” removed.', kind: 'success' };
            if (data.cleanup_failed) {
                flash = { kind: 'error', msg: 'Template “' + name + '” removed, but the lab cluster couldn’t be reached. Delete its workspaces from the list below once it’s back.' };
            } else if (data.failed > 0) {
                flash = { kind: 'error', msg: 'Template “' + name + '” removed, but ' + data.failed + ' workspace(s) couldn’t be deleted. Delete them from the list below.' };
            } else if (data.deleted > 0) {
                flash.msg = 'Template “' + name + '” removed and ' + data.deleted + ' workspace(s) deleted.';
            }
            try { sessionStorage.setItem('ut-flash', JSON.stringify(flash)); } catch (e) { /* ignore */ }
            window.location.hash = 'workspaces';
            window.location.reload();
        })
        .catch(function (err) {
            button.disabled = false;
            button.textContent = label;
            showToast(typeof err === 'string' ? err : 'Failed to remove template.', 'error');
        });
}

document.addEventListener('DOMContentLoaded', function () {
    TemplateEditor.init({
        multi: false,
        gitCredentialNames: function () { return _utGitCredentials; },
        registryCredentialNames: function () { return _utRegistryCredentials; },
        // No token to send: this lab's credentials live in its cluster. The name
        // goes up instead and the server reads the Secret to do the import clone.
        gitCredentialAuth: function () { return { username: '', token: '' }; },
        decorateImport: function (body) {
            if (_utLabId) body.append('lab_id', _utLabId);
        },
    });

    // Show a toast queued before a reload (e.g. after a template was added).
    try {
        var flash = sessionStorage.getItem('ut-flash');
        if (flash) {
            sessionStorage.removeItem('ut-flash');
            var f = JSON.parse(flash);
            showToast(f.msg, f.kind);
        }
    } catch (e) { /* ignore */ }
});

// ---------------------------------------------------------------------------
// Student portal password — the password this lab's students type on the lab's
// own portal. One password per portal: it opens this lab and no other. Fetched
// when the modal opens rather than rendered into the page, so the server audits
// each read (see GetLabPortalPassword).
// ---------------------------------------------------------------------------

// portalPasswordLabId is the lab whose password the open modal is showing, kept
// from the button that opened it so the save/rotate calls know where to post.
var portalPasswordLabId = null;

function openPortalPasswordModal(button) {
    var overlay = document.getElementById('portal-password-overlay');
    var loading = document.getElementById('portal-password-loading');
    var errorEl = document.getElementById('portal-password-error');
    var fields = document.getElementById('portal-password-fields');
    var unset = document.getElementById('portal-password-unset');
    if (!overlay || !loading || !errorEl || !fields || !unset) return;

    portalPasswordLabId = button && button.dataset ? button.dataset.labId : null;
    if (!portalPasswordLabId) return;

    overlay.classList.add('visible');
    overlay.setAttribute('aria-hidden', 'false');
    loading.style.display = 'block';
    errorEl.style.display = 'none';
    errorEl.textContent = '';
    fields.style.display = 'none';
    unset.style.display = 'none';

    fetch('/api/labs/' + encodeURIComponent(portalPasswordLabId) + '/portal/password')
        .then(function (response) {
            if (!response.ok) return Promise.reject('Could not load the password (' + response.status + ').');
            return response.json();
        })
        .then(function (data) {
            loading.style.display = 'none';
            showPortalPassword(data.set ? data.password : '');
        })
        .catch(function (err) {
            loading.style.display = 'none';
            errorEl.textContent = typeof err === 'string' ? err : 'Could not load the password.';
            errorEl.style.display = 'block';
        });
}

// showPortalPassword switches the modal between "here it is" and "there isn't
// one yet". An empty password shows the explanation instead of a blank field.
function showPortalPassword(password) {
    var fields = document.getElementById('portal-password-fields');
    var unset = document.getElementById('portal-password-unset');
    var valueEl = document.getElementById('portal-password-value');
    if (!fields || !unset) return;

    if (valueEl) valueEl.value = password || '';
    fields.style.display = password ? 'block' : 'none';
    unset.style.display = password ? 'none' : 'block';
}

function closePortalPasswordModal() {
    var overlay = document.getElementById('portal-password-overlay');
    if (!overlay) return;
    overlay.classList.remove('visible');
    overlay.setAttribute('aria-hidden', 'true');
    portalPasswordLabId = null;
    var valueEl = document.getElementById('portal-password-value');
    if (valueEl) valueEl.value = '';
    var newEl = document.getElementById('portal-password-new');
    if (newEl) newEl.value = '';
}

function savePortalPassword(button) {
    var input = document.getElementById('portal-password-new');
    if (!input) return;
    var password = input.value.trim();
    if (!password) {
        showToast('Type a password first, or use “Generate a new one”.', 'error');
        return;
    }
    postPortalPassword(button, password, 'Saved the portal password.');
}

function rotatePortalPassword(button) {
    // No password in the body: the server generates one.
    postPortalPassword(button, '', 'Generated a new portal password.');
}

// postPortalPassword sets or rotates the password and leaves the modal showing
// the new value, so an admin can copy it straight away.
function postPortalPassword(button, password, doneMessage) {
    if (!portalPasswordLabId) return;
    var label = button.textContent;
    button.disabled = true;
    button.textContent = 'Saving…';

    var body = new URLSearchParams();
    body.append('password', password);

    fetch('/api/labs/' + encodeURIComponent(portalPasswordLabId) + '/portal/password', { method: 'POST', body: body })
        .then(function (response) {
            if (!response.ok) {
                return response.json().then(
                    function (data) { return Promise.reject(data && data.message); },
                    function () { return Promise.reject(); }
                );
            }
            return response.json();
        })
        .then(function (data) {
            button.disabled = false;
            button.textContent = label;
            var newEl = document.getElementById('portal-password-new');
            if (newEl) newEl.value = '';
            showPortalPassword(data.password || '');
            showToast(doneMessage, 'success');
        })
        .catch(function (message) {
            button.disabled = false;
            button.textContent = label;
            showToast(typeof message === 'string' && message ? message : 'Couldn’t change the portal password. Try again.', 'error');
        });
}
