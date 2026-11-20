// My Workspaces page: renders the logged-in student's workspaces as reported by the
// server (GET /api/student/workspaces), each with its details, auto-deletion time, and
// per-workspace actions. The list follows the student's login, not the browser, so it
// is the same on every device. Shared helpers (copy, escaping) live in
// student-common.js, loaded first.

// Every workspace the server reported, keyed by the id its card is rendered under.
// This holds all of them, not just the page on screen, so "Delete all" and the
// per-card actions keep working while a filter or a later page is showing.
let _workspaces = {};

// Every workspace the server reported, in the order it reported them.
let _allWorkspaces = [];
// The template whose workspaces are listed; '' lists every template.
let _templateFilter = '';
// 1-based page within the filtered list.
let _page = 1;
// Whether the server could not reach every lab, so the list may be short.
let _incomplete = false;

// How many cards one page holds. A student has a handful of workspaces, so the
// pager stays out of the way until there are more than this.
const WORKSPACES_PER_PAGE = 10;

// What the chip row and the pager were last drawn from. Every delete re-renders
// the whole list, and rebuilding these two when nothing about them changed adds
// layout work above and below the cards for no visible difference — which can
// move a card that the student is mid-click on. '' means "not drawn yet".
let _filterSignature = '';
let _pagerSignature = '';

document.addEventListener('DOMContentLoaded', () => {
    attachWorkspaceListControls();
    loadAllWorkspaceInfos();
});

// The filter chips and pager buttons are rendered from server data, so they are
// wired once here by delegation rather than with inline handlers carrying an
// escaped template name.
function attachWorkspaceListControls() {
    const filter = document.getElementById('workspaces-filter');
    if (filter) {
        filter.addEventListener('click', event => {
            const chip = event.target.closest('[data-template-filter]');
            if (chip) setTemplateFilter(chip.dataset.templateFilter);
        });
    }

    const pager = document.getElementById('workspaces-pager');
    if (pager) {
        pager.addEventListener('click', event => {
            const button = event.target.closest('[data-page]');
            if (!button) return;
            // A non-numeric data-page would propagate NaN through the page clamp
            // and wedge the list on an empty slice until a reload.
            const page = Number(button.dataset.page);
            if (Number.isFinite(page)) goToWorkspacePage(page);
        });
    }

    // The "Show all workspaces" button in the no-match state is rendered into
    // the list itself, so it needs the same handler.
    const container = document.getElementById('workspaces-list-container');
    if (container) {
        container.addEventListener('click', event => {
            const button = event.target.closest('[data-template-filter]');
            if (button) setTemplateFilter(button.dataset.templateFilter);
        });
    }
}

// setTemplateFilter lists only the workspaces created from template name, or
// every workspace when name is ''. Filtering returns to the first page, so the
// student isn't left looking at an empty page 3.
function setTemplateFilter(name) {
    _templateFilter = name;
    _page = 1;
    renderWorkspaceList();
}

function goToWorkspacePage(page) {
    _page = page;
    renderWorkspaceList();
    const head = document.querySelector('.student-workspaces-head');
    if (head) head.scrollIntoView({ block: 'nearest' });
}

// filteredWorkspaces is the list the filter chips currently select.
function filteredWorkspaces() {
    if (!_templateFilter) return _allWorkspaces;
    return _allWorkspaces.filter(info => (info.template || '') === _templateFilter);
}

// templateCounts lists the distinct templates among the student's workspaces with
// how many came from each, in the order the server reported them. Workspaces with
// no template are left out: there is nothing to name them by.
function templateCounts(list) {
    const counts = new Map();
    list.forEach(info => {
        const name = info.template || '';
        if (!name) return;
        counts.set(name, (counts.get(name) || 0) + 1);
    });
    return Array.from(counts, ([name, count]) => ({ name, count }));
}

// workspaceKey identifies a workspace across labs; it names the card's DOM ids.
function workspaceKey(info) {
    return `${info.lab_id}_${info.workspace_name}`;
}

// formatWorkspaceDate turns an ISO timestamp into a compact "Mon DD, YYYY · HH:MM"
// label in the viewer's locale. Returns '' when the value is missing or unparseable.
function formatWorkspaceDate(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (isNaN(d.getTime())) return '';
    const date = d.toLocaleDateString(undefined, { month: 'short', day: '2-digit', year: 'numeric' });
    const time = d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', hour12: false });
    return `${date} · ${time}`;
}

function renderEmptyState() {
    return `
        <div class="student-empty-state">
            <svg xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" stroke-width="1.5" stroke="currentColor" class="student-empty-icon" aria-hidden="true">
                <path stroke-linecap="round" stroke-linejoin="round" d="M6 6.878V6a2.25 2.25 0 0 1 2.25-2.25h7.5A2.25 2.25 0 0 1 18 6v.878m-12 0c.235-.083.487-.128.75-.128h10.5c.263 0 .515.045.75.128m-12 0A2.25 2.25 0 0 0 4.5 9v.878m13.5-3A2.25 2.25 0 0 1 19.5 9v.878m0 0a2.246 2.246 0 0 0-.75-.128H5.25c-.263 0-.515.045-.75.128m15 0A2.25 2.25 0 0 1 21 12v6a2.25 2.25 0 0 1-2.25 2.25H5.25A2.25 2.25 0 0 1 3 18v-6c0-.98.626-1.813 1.5-2.122" />
            </svg>
            <h3>No workspaces yet</h3>
            <p>Request a workspace to get your development environment. It shows up here so you can reconnect anytime, from any device.</p>
            <a href="/student/dashboard" class="student-btn">Request a workspace</a>
        </div>
    `;
}

// The server skips a lab whose cluster it cannot reach rather than failing the whole
// list, so say that some workspaces may be missing.
function renderIncompleteNotice() {
    return `<div class="warning-message">Some labs could not be reached, so workspaces may be missing from this list. Please try again in a moment.</div>`;
}

async function loadAllWorkspaceInfos() {
    const container = document.getElementById('workspaces-list-container');
    const clearAllBtn = document.getElementById('clear-all-btn');
    const countEl = document.getElementById('workspaces-count');
    if (!container) return;

    let data;
    try {
        const resp = await fetch('/api/student/workspaces', { credentials: 'same-origin' });
        if (!resp.ok) throw new Error('Failed to fetch workspaces');
        data = await resp.json();
    } catch (e) {
        console.error('Failed to load workspaces:', e);
        _workspaces = {};
        _allWorkspaces = [];
        container.innerHTML = `<div class="error-message">Your workspaces could not be loaded. Please refresh the page.</div>`;
        if (clearAllBtn) clearAllBtn.style.display = 'none';
        if (countEl) countEl.textContent = '';
        hideWorkspaceListControls();
        return;
    }

    _allWorkspaces = data.workspaces || [];
    _incomplete = Boolean(data.incomplete);
    _workspaces = {};
    _allWorkspaces.forEach(info => { _workspaces[workspaceKey(info)] = info; });

    // The filtered template can disappear while it is selected — its last
    // workspace was deleted. Fall back to listing everything rather than
    // showing an empty page under a chip that is no longer offered.
    if (_templateFilter && !_allWorkspaces.some(info => (info.template || '') === _templateFilter)) {
        _templateFilter = '';
        _page = 1;
    }

    renderWorkspaceList();
}

function hideWorkspaceListControls() {
    // Forget what was drawn, so the next render rebuilds rather than seeing an
    // unchanged signature and leaving the cleared row empty.
    _filterSignature = '';
    _pagerSignature = '';
    const filter = document.getElementById('workspaces-filter');
    const pager = document.getElementById('workspaces-pager');
    if (filter) {
        filter.innerHTML = '';
        filter.classList.add('is-hidden');
    }
    if (pager) {
        pager.innerHTML = '';
        pager.classList.add('is-hidden');
    }
}

// renderWorkspaceList draws the filter chips, the cards for the current page of
// the current filter, and the pager. It works from the already-fetched list, so
// filtering and paging never wait on the network.
function renderWorkspaceList() {
    const container = document.getElementById('workspaces-list-container');
    const clearAllBtn = document.getElementById('clear-all-btn');
    const countEl = document.getElementById('workspaces-count');
    if (!container) return;

    const notice = _incomplete ? renderIncompleteNotice() : '';

    if (_allWorkspaces.length === 0) {
        container.innerHTML = notice + renderEmptyState();
        if (clearAllBtn) clearAllBtn.style.display = 'none';
        if (countEl) countEl.textContent = '';
        hideWorkspaceListControls();
        return;
    }

    if (clearAllBtn) clearAllBtn.style.display = '';

    const visible = filteredWorkspaces();
    const totalPages = Math.max(1, Math.ceil(visible.length / WORKSPACES_PER_PAGE));
    _page = Math.min(Math.max(_page, 1), totalPages);
    const start = (_page - 1) * WORKSPACES_PER_PAGE;
    const pageItems = visible.slice(start, start + WORKSPACES_PER_PAGE);

    if (countEl) countEl.textContent = workspaceCountLabel(visible.length, _allWorkspaces.length);

    // The chip row sits above the list, so it is drawn first: inserting it
    // after the cards would shift every card down within the same frame and
    // move anything mid-interaction (an expanding card's buttons) under the
    // pointer. The pager is below the list and cannot shift it.
    renderTemplateFilter();

    container.innerHTML = notice + (pageItems.length === 0
        ? renderNoMatchState()
        : pageItems.map(info => renderWorkspaceCard(info, workspaceKey(info))).join(''));

    renderWorkspacePager(visible.length, totalPages, start);

    setTimeout(() => attachCopyButtonListeners(), 10);
}

// workspaceCountLabel reads "4 workspaces" unfiltered, and "2 of 7 workspaces"
// while a template chip is selected.
function workspaceCountLabel(shown, total) {
    if (shown === total) return total === 1 ? '1 workspace' : `${total} workspaces`;
    return `${shown} of ${total} workspaces`;
}

// The chips are offered only when there is a choice to make: a student whose
// workspaces all come from one template gets no filter row.
function renderTemplateFilter() {
    const filter = document.getElementById('workspaces-filter');
    if (!filter) return;

    const templates = templateCounts(_allWorkspaces);
    const signature = JSON.stringify([_templateFilter, _allWorkspaces.length, templates]);
    if (signature === _filterSignature) return;
    _filterSignature = signature;

    if (templates.length < 2) {
        filter.innerHTML = '';
        filter.classList.add('is-hidden');
        return;
    }

    // Built through the DOM rather than interpolated into HTML: a template name
    // is admin-supplied, and escapeHtml() leaves double quotes alone, which
    // would break out of a data-template-filter="..." attribute.
    const chip = (name, label, count) => {
        const button = document.createElement('button');
        button.type = 'button';
        button.className = 'workspace-filter-chip';
        if (name === _templateFilter) button.classList.add('is-selected');
        button.dataset.templateFilter = name;
        button.setAttribute('aria-pressed', String(name === _templateFilter));
        button.appendChild(document.createTextNode(label));
        const countEl = document.createElement('span');
        countEl.className = 'workspace-filter-chip-count';
        countEl.textContent = String(count);
        button.appendChild(countEl);
        return button;
    };

    filter.replaceChildren(
        chip('', 'All', _allWorkspaces.length),
        ...templates.map(t => chip(t.name, t.name, t.count)),
    );
    filter.classList.remove('is-hidden');
}

function renderNoMatchState() {
    return `
        <div class="student-empty-state">
            <h3>No workspaces from this template</h3>
            <p>Pick another template, or show all of your workspaces.</p>
            <button type="button" class="student-btn" data-template-filter="">Show all workspaces</button>
        </div>
    `;
}

// The pager appears only once the filtered list runs past one page.
function renderWorkspacePager(total, totalPages, start) {
    const pager = document.getElementById('workspaces-pager');
    if (!pager) return;

    const signature = JSON.stringify([_page, totalPages, total, start]);
    if (signature === _pagerSignature) return;
    _pagerSignature = signature;

    if (totalPages < 2) {
        pager.innerHTML = '';
        pager.classList.add('is-hidden');
        return;
    }

    const from = start + 1;
    const to = Math.min(start + WORKSPACES_PER_PAGE, total);

    pager.innerHTML = `
        <button type="button" class="workspace-pager-btn" data-page="${_page - 1}"${_page <= 1 ? ' disabled' : ''}>
            <svg xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" stroke-width="2" stroke="currentColor" class="workspace-pager-icon" aria-hidden="true">
                <path stroke-linecap="round" stroke-linejoin="round" d="M15 19l-7-7 7-7" />
            </svg>
            Previous
        </button>
        <span class="workspace-pager-status">Showing ${from}–${to} of ${total}</span>
        <button type="button" class="workspace-pager-btn" data-page="${_page + 1}"${_page >= totalPages ? ' disabled' : ''}>
            Next
            <svg xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" stroke-width="2" stroke="currentColor" class="workspace-pager-icon" aria-hidden="true">
                <path stroke-linecap="round" stroke-linejoin="round" d="M9 5l7 7-7 7" />
            </svg>
        </button>
    `;
    pager.classList.remove('is-hidden');
}

// Toggle a single workspace card between collapsed (name + lab/template + expiry only)
// and expanded (full details). Triggered from the card header and chevron.
function toggleWorkspaceCard(labId) {
    const card = document.getElementById(`workspace-card-${labId}`);
    if (!card) return;
    card.classList.toggle('collapsed');
    const toggle = card.querySelector('.collapsible-toggle');
    if (toggle) toggle.setAttribute('aria-expanded', String(!card.classList.contains('collapsed')));
}

function renderWorkspaceCard(info, labId) {
    const createdAt = formatWorkspaceDate(info.created_at);
    const deletionAt = formatWorkspaceDate(info.deletion_at);
    const teacherAccessedAt = formatWorkspaceDate(info.teacher_accessed_at);
    // safeLab is embedded inside single-quoted onclick="fn('...')" handlers
    // below, so it needs quote-safe escaping, not just HTML-text escaping.
    const safeLab = escapeHtmlAttr(labId);
    const safeUrl = escapeHtml(info.workspace_url || '');
    // Only render as a clickable link when the scheme is http(s) — otherwise
    // (e.g. a javascript: URL) show it as inert text instead of a link.
    const workspaceLinkHref = /^https?:\/\//i.test(info.workspace_url || '') ? escapeHtmlAttr(info.workspace_url) : null;
    const safeEmail = escapeHtml(info.email || '');
    const safeName = escapeHtml(info.workspace_name);
    const labDisplay = escapeHtml(info.lab_name || info.lab_id || '');

    const resourceHref = safeHttpURL(info.template_resource_link);
    const slidesButton = resourceHref
        ? `<a class="student-btn student-btn-small workspace-card-slides" href="${escapeHtmlAttr(resourceHref)}" target="_blank" rel="noopener noreferrer" title="Open the slides (${escapeHtmlAttr(resourceHostname(resourceHref))})" onclick="event.stopPropagation()">${slidesIconSvg}<span>Open slides</span></a>`
        : '';
    const slidesField = resourceHref
        ? `<div class="student-credential-item">
                            <label>Slides:</label>
                            <div class="student-credential-item-value">
                                <a href="${escapeHtmlAttr(resourceHref)}" target="_blank" rel="noopener noreferrer">${escapeHtml(resourceHref)}</a>
                            </div>
                        </div>`
        : '';
    const labChip = labDisplay
        ? `<span class="workspace-card-chip"><span class="workspace-card-chip-key">Lab</span>${labDisplay}</span>`
        : '';
    const templateChip = (info.template
        ? `<span class="workspace-card-chip"><span class="workspace-card-chip-key">Template</span>${escapeHtml(info.template)}</span>`
        : '');

    // The button reads the same for every IDE; its tooltip names the IDE the
    // workspace actually runs. "ide" is absent for a workspace listed by an older
    // server, which means code-server.
    const openLabel = 'Open workspace';
    const openTitle = info.ide === 'openchamber' ? 'Open OpenChamber' : 'Open code-server';
    const safeOpenLabel = escapeHtml(openLabel);
    const safeOpenTitle = escapeHtmlAttr(openTitle);

    const pausedChip = info.paused
        ? `<span class="workspace-card-chip workspace-card-chip--paused" title="Paused after inactivity. Open it to resume — your files are kept.">⏸ Paused</span>`
        : '';

    const expiryPill = deletionAt ? `
                <div class="workspace-expiry-pill" title="This workspace is deleted automatically">
                    <svg xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" stroke="currentColor" class="workspace-expiry-icon" aria-hidden="true">
                        <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 6v6h4.5m4.5 0a9 9 0 11-18 0 9 9 0 0118 0z" />
                    </svg>
                    <span class="workspace-expiry-label">Auto-deletes</span>
                    <span class="workspace-expiry-date">${escapeHtml(deletionAt)}</span>
                </div>` : '';

    const teacherNote = teacherAccessedAt
        ? `<div class="workspace-teacher-access-note">A teacher opened this workspace on ${escapeHtml(teacherAccessedAt)}</div>`
        : '';

    return `
        <div class="workspace-card collapsed" id="workspace-card-${safeLab}">
            <div class="workspace-card-header" onclick="toggleWorkspaceCard('${safeLab}')">
                <div class="workspace-card-heading">
                    <h3 class="workspace-card-title">${safeName}</h3>
                    <div class="workspace-card-subtitle">${labChip}${templateChip}${pausedChip}</div>
                </div>
                <div class="workspace-card-header-actions">
                    ${slidesButton}
                    <button onclick="event.stopPropagation(); openCodeServer('${escapeHtmlAttr(info.lab_id)}', '${escapeHtmlAttr(info.workspace_name)}')" class="student-btn student-btn-small workspace-card-open" title="${safeOpenTitle}">${safeOpenLabel}</button>
                    <button class="collapsible-toggle" type="button" aria-label="Toggle workspace details" aria-expanded="false">
                        <svg xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24" stroke="currentColor" class="chevron-icon">
                            <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 9l-7 7-7-7" />
                        </svg>
                    </button>
                </div>
            </div>
            ${expiryPill}
            ${teacherNote}
            <div class="workspace-card-collapsible">
                <div class="workspace-card-collapsible-inner">
                    <div class="workspace-card-details">
                        <div class="student-credential-item">
                            <label>Workspace URL:</label>
                            <div class="student-credential-item-value credential-with-copy">
                                ${workspaceLinkHref
                                    ? `<a href="${workspaceLinkHref}" target="_blank" rel="noopener noreferrer">${safeUrl}</a>`
                                    : `<span>${safeUrl}</span>`}
                                <button class="copy-btn" data-copy-text="${safeUrl}" title="Copy URL">${copyIconSvg}</button>
                            </div>
                        </div>
                        ${slidesField}
                        <div class="student-credential-item">
                            <label>Email:</label>
                            <div class="student-credential-item-value credential-with-copy">
                                <span>${safeEmail}</span>
                                <button class="copy-btn" data-copy-text="${safeEmail}" title="Copy Email">${copyIconSvg}</button>
                            </div>
                        </div>
                        <div class="student-credential-item">
                            <label>Created At:</label>
                            <div class="student-credential-item-value">${escapeHtml(createdAt)}</div>
                        </div>
                    </div>
                    <div class="workspace-card-footer-actions">
                        <button onclick="clearWorkspaceInfo('${safeLab}')" class="student-btn student-btn-small student-btn-outline-danger" title="Delete this workspace">Delete workspace</button>
                    </div>
                </div>
            </div>
        </div>
    `;
}

// openCodeServer opens a workspace of any IDE — the name predates there being
// more than one, and is kept because it is referenced from inline onclick
// handlers. It reads the status partial and follows its open link, which the
// server points at the entry page appropriate to that workspace's IDE.
async function openCodeServer(labId, workspaceName) {
    const statusUrl = `/api/student/workspace/status?lab_id=${encodeURIComponent(labId)}&workspace_name=${encodeURIComponent(workspaceName)}`;
    try {
        const resp = await fetch(statusUrl, { credentials: 'same-origin' });
        if (!resp.ok) throw new Error('Failed to fetch workspace status');
        const html = await resp.text();
        const tmp = document.createElement('div');
        tmp.innerHTML = html;
        const link = tmp.querySelector('a.btn-workspace-connect');
        const paused = tmp.querySelector('[data-resume-url]');
        if (link) {
            window.open(link.href, '_blank');
        } else if (paused) {
            // Paused for inactivity: start it again. It takes a moment to come
            // back, so the student opens it with a second click rather than
            // through a window opened later, which browsers block as a pop-up.
            const resumed = await resumeWorkspace(paused.getAttribute('data-resume-url'));
            if (resumed) {
                alert('This workspace was paused after a period of inactivity. It is starting again with all your files — open it again in a moment.');
                loadAllWorkspaceInfos();
            } else {
                alert('The workspace could not be resumed. Please try again.');
            }
        } else {
            alert('Workspace is not ready yet. Please wait for it to start and try again.');
        }
    } catch (e) {
        console.error('Failed to open code-server:', e);
        alert('Failed to check workspace status. Please try again.');
    }
}

// deleteWorkspaceFromCluster asks the server to delete the workspace itself (its pod
// and storage). Resolves to true when the workspace is gone from the cluster —
// including when it had already been deleted.
async function deleteWorkspaceFromCluster(info) {
    const body = new URLSearchParams({
        lab_id: info.lab_id || '',
        workspace_name: info.workspace_name || ''
    });
    try {
        const resp = await fetch('/api/student/workspace/delete', { method: 'POST', credentials: 'same-origin', body });
        return resp.ok;
    } catch (e) {
        console.error('Failed to delete workspace:', e);
        return false;
    }
}

async function clearWorkspaceInfo(labId) {
    const info = _workspaces[labId];
    if (!info) return;

    if (!confirm('Are you sure you want to delete this workspace? It will be deleted from the lab, along with everything saved in it.')) return;

    const deleted = await deleteWorkspaceFromCluster(info);
    await loadAllWorkspaceInfos();
    if (!deleted) {
        alert('The workspace could not be deleted from the lab. Please try again.');
    }
}

// clearAllWorkspaceInfos deletes every workspace, not just the ones a template
// chip is showing. The count beside the button reads "2 of 7" while a chip is
// selected, so when some are filtered out of view the confirmation says how many
// are really going — the button must not quietly take more than it appears to.
async function clearAllWorkspaceInfos() {
    const hidden = _allWorkspaces.length - filteredWorkspaces().length;
    const question = hidden > 0
        ? `Are you sure you want to delete all ${_allWorkspaces.length} of your workspaces? That includes ${hidden} not shown by the current template filter. They will be deleted from their labs, along with everything saved in them.`
        : 'Are you sure you want to delete all your workspaces? They will be deleted from their labs, along with everything saved in them.';
    if (!confirm(question)) return;
    const clearAllBtn = document.getElementById('clear-all-btn');
    if (clearAllBtn) clearAllBtn.disabled = true;

    const results = await Promise.all(Object.values(_workspaces).map(deleteWorkspaceFromCluster));

    if (clearAllBtn) clearAllBtn.disabled = false;
    await loadAllWorkspaceInfos();
    const failed = results.filter(ok => !ok).length;
    if (failed > 0) {
        alert(`${failed} workspace(s) could not be deleted from their lab and are still in your list. Please try again.`);
    }
}
