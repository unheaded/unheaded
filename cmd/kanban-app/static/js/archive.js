/**
 * Archive/Deleted/Completed viewer for Kanban board.
 * All styles via CSS classes (CSP-compliant, no inline styles).
 */
// These pages load several <script> tags sharing one global scope; the names
// below are defined by sibling files: App, Board. The linter, which reads one
// file at a time, is told about them per file in .oxlintrc.json (overrides).

(function() {
    'use strict';

    var currentArchiveTab = 'deleted';
    var loads = 0; // only the last list asked for is drawn
    var refreshTimer = null;
    var needsLogin = false; // the list was refused: only the person asks again

    document.addEventListener('DOMContentLoaded', function() {
        // Archive toggle button
        const archBtn = document.getElementById('archiveViewBtn');
        const archView = document.getElementById('archiveView');
        if (archBtn && archView) {
            archBtn.addEventListener('click', function() {
                const visible = archView.classList.toggle('visible');
                archBtn.textContent = visible ? 'Hide Archive' : 'Archive';
                if (visible) loadArchive(currentArchiveTab);
            });
        }

        // The list is read again when the board's stream says a card changed
        // (app.js), not on a timer: each read asks the Well.
        window.addEventListener('board:changed', function() {
            clearTimeout(refreshTimer);
            refreshTimer = setTimeout(refreshArchiveIfVisible, 500);
        });

        // Tab buttons
        const tabs = {
            'archTabDeleted': 'deleted',
            'archTabArchived': 'archived',
            'archTabCompleted': 'done'
        };
        Object.entries(tabs).forEach(function(entry) {
            var id = entry[0], type = entry[1];
            var btn = document.getElementById(id);
            if (btn) btn.addEventListener('click', function() { loadArchive(type); });
        });

        // GUID click-to-select in detail modal
        var detailGuid = document.getElementById('detailGuid');
        if (detailGuid) {
            detailGuid.addEventListener('click', function() { this.select(); });
        }

        // GUID click-to-select in edit modal
        var editGuid = document.getElementById('taskGuid');
        if (editGuid) {
            editGuid.addEventListener('click', function() { this.select(); });
        }
    });

    function refreshArchiveIfVisible() {
        var archView = document.getElementById('archiveView');
        if (archView && archView.classList.contains('visible') && !needsLogin) {
            loadArchive(currentArchiveTab);
        }
    }

    async function loadArchive(type) {
        currentArchiveTab = type;
        var load = ++loads;
        var list = document.getElementById('archiveList');
        if (!list) return;
        list.innerHTML = '';
        var loading = document.createElement('div');
        loading.className = 'archive-empty';
        loading.textContent = 'Loading...';
        list.appendChild(loading);

        try {
            var url;
            if (type === 'deleted') url = 'api/v1/tasks/deleted';
            else if (type === 'archived') url = 'api/v1/tasks/archived';
            else url = 'api/v1/tasks/completed';

            var resp = await fetch(url);
            if (load !== loads) return; // a later list is on its way or shown
            needsLogin = resp.status === 401 || resp.status === 403;
            if (needsLogin) throw new Error('Log in to see ' + type + ' cards.');
            if (!resp.ok) throw new Error('Error: the list could not be read (' + resp.status + ')');
            var data = await resp.json();
            if (load !== loads) return;
            var tasks = data.tasks || [];

            list.innerHTML = '';

            if (tasks.length === 0) {
                var empty = document.createElement('div');
                empty.className = 'archive-empty';
                empty.textContent = 'No ' + type + ' tasks found.';
                list.appendChild(empty);
                return;
            }

            tasks.forEach(function(t) {
                var item = document.createElement('div');
                item.className = 'archive-item';

                var info = document.createElement('div');

                var title = document.createElement('span');
                title.className = 'archive-item-title';
                title.textContent = t.title;
                title.tabIndex = 0;
                title.role = 'button';
                title.addEventListener('click', function() {
                    if (window.App) App.openDetailModal(t);
                });
                title.addEventListener('keydown', function(e) {
                    if (e.key === 'Enter' && window.App) App.openDetailModal(t);
                });
                info.appendChild(title);

                var typeSpan = document.createElement('span');
                typeSpan.className = 'archive-item-type';
                typeSpan.textContent = t.type || 'task';
                info.appendChild(typeSpan);

                if (t.guid) {
                    var guid = document.createElement('code');
                    guid.className = 'archive-item-guid';
                    guid.textContent = t.guid.slice(0, 8) + '...';
                    guid.title = t.guid + ' (click to copy)';
                    guid.addEventListener('click', function() {
                        navigator.clipboard.writeText(t.guid);
                    });
                    info.appendChild(guid);
                }

                var actions = document.createElement('div');
                actions.className = 'archive-item-actions';

                var date = t.deleted_at || t.archived_at || t.updated_at || '';
                if (date) {
                    var dateSpan = document.createElement('span');
                    dateSpan.className = 'archive-item-date';
                    dateSpan.textContent = new Date(date).toLocaleDateString();
                    actions.appendChild(dateSpan);
                }

                if (type === 'deleted' || type === 'archived') {
                    var restoreBtn = document.createElement('button');
                    restoreBtn.className = 'archive-restore-btn';
                    restoreBtn.textContent = 'Restore';
                    restoreBtn.addEventListener('click', async function() {
                        restoreBtn.disabled = true; // one restore, not one a press
                        await restoreTask(t.id, t.updated_at);
                        restoreBtn.disabled = false;
                    });
                    actions.appendChild(restoreBtn);
                }

                item.appendChild(info);
                item.appendChild(actions);
                list.appendChild(item);
            });
        } catch (e) {
            if (load !== loads) return;
            list.innerHTML = '';
            var err = document.createElement('div');
            err.className = 'archive-error';
            err.textContent = e.message;
            list.appendChild(err);
        }
    }

    async function restoreTask(id, seen) {
        try {
            var resp = await fetch('api/v1/tasks/' + encodeURIComponent(id) + '/restore?updated_at=' + encodeURIComponent(seen), { method: 'POST' });
            if (!resp.ok) {
                var body = await resp.json().catch(function() { return {}; });
                throw new Error(body.error || 'refused (' + resp.status + ')');
            }
            if (window.Board) Board.showToast('success', 'Task restored', id);
            loadArchive(currentArchiveTab);
        } catch (e) {
            if (window.Board) Board.showToast('error', 'Restore failed', e.message);
        }
    }

    // Export for global access
    window.loadArchive = loadArchive;
    window.restoreTask = restoreTask;
})();
