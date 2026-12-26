/**
 * app.js - Main Application Logic
 * Orchestrates all modules and handles user interactions
 */

/**
 * Main Application for The Unheaded Kingdom's Kanban Board
 */
// These pages load several <script> tags sharing one global scope; the names
// below are defined by sibling files: API, Board, Cards, WebSocketClient. The linter, which reads one
// file at a time, is told about them per file in .oxlintrc.json (overrides).

const App = (function() {
    'use strict';

    // DOM Element references
    const elements = {
        // Header
        newTaskBtn: null,
        connectionStatus: null,

        // Task Modal (Create/Edit)
        taskModal: null,
        taskForm: null,
        taskId: null,
        taskTitle: null,
        taskDescription: null,
        taskType: null,
        taskStatus: null,
        taskAssignee: null,
        taskProgress: null,
        modalTitle: null,
        modalSubmit: null,
        modalClose: null,
        modalCancel: null,

        // Task Detail Modal
        taskDetailModal: null,
        detailTitle: null,
        detailPriority: null,
        detailDescription: null,
        detailStatus: null,
        detailType: null,
        detailAssignee: null,
        detailProgress: null,
        detailCreated: null,
        detailUpdated: null,
        detailTags: null,
        detailEdit: null,
        detailDelete: null,
        detailClose: null,

        // Delete Confirmation Modal
        deleteModal: null,
        deleteTaskTitle: null,
        deleteConfirm: null,
        deleteCancel: null,
        deleteClose: null
    };

    // Current state
    let currentTask = null;
    let isEditMode = false;
    let formStart = null; // the edit form as it was filled from currentTask
    // Counts the forms and dialogs opened and closed. A save or a delete takes
    // the number when it is sent; when its answer comes and the number is
    // another, the person has moved on, and the answer may not touch what is
    // open now.
    let opened = 0;

    /**
     * Initialize the application
     */
    async function init() {
        console.log('[App] Initializing The Unheaded Kingdom Kanban Board...');

        // Cache DOM elements
        cacheElements();

        // Initialize modules
        Board.init();

        // Set up event listeners
        setupEventListeners();

        // Connect WebSocket
        setupWebSocket();

        // Load initial data
        await Board.loadTasks();

        console.log('[App] Initialization complete');
    }

    /**
     * Cache DOM element references
     */
    function cacheElements() {
        // Header
        elements.newTaskBtn = document.getElementById('newTaskBtn');
        elements.connectionStatus = document.getElementById('connectionStatus');

        // Task Modal
        elements.taskModal = document.getElementById('taskModal');
        elements.taskForm = document.getElementById('taskForm');
        elements.taskId = document.getElementById('taskId');
        elements.taskTitle = document.getElementById('taskTitle');
        elements.taskDescription = document.getElementById('taskDescription');
        elements.taskType = document.getElementById('taskType');
        elements.taskStatus = document.getElementById('taskStatus');
        elements.taskAssignee = document.getElementById('taskAssignee');
        elements.taskProgress = document.getElementById('taskProgress');
        elements.modalTitle = document.getElementById('modalTitle');
        elements.modalSubmit = document.getElementById('modalSubmit');
        elements.modalClose = document.getElementById('modalClose');
        elements.modalCancel = document.getElementById('modalCancel');

        // Task Detail Modal
        elements.taskDetailModal = document.getElementById('taskDetailModal');
        elements.detailTitle = document.getElementById('detailTitle');
        elements.detailPriority = document.getElementById('detailPriority');
        elements.detailDescription = document.getElementById('detailDescription');
        elements.detailStatus = document.getElementById('detailStatus');
        elements.detailType = document.getElementById('detailType');
        elements.detailAssignee = document.getElementById('detailAssignee');
        elements.detailProgress = document.getElementById('detailProgress');
        elements.detailCreated = document.getElementById('detailCreated');
        elements.detailUpdated = document.getElementById('detailUpdated');
        elements.detailTags = document.getElementById('detailTags');
        elements.detailEdit = document.getElementById('detailEdit');
        elements.detailDelete = document.getElementById('detailDelete');
        elements.detailClose = document.getElementById('detailClose');

        // Delete Modal
        elements.deleteModal = document.getElementById('deleteModal');
        elements.deleteTaskTitle = document.getElementById('deleteTaskTitle');
        elements.deleteConfirm = document.getElementById('deleteConfirm');
        elements.deleteCancel = document.getElementById('deleteCancel');
        elements.deleteClose = document.getElementById('deleteClose');
    }

    /**
     * Set up event listeners
     */
    function setupEventListeners() {
        // New Task button
        elements.newTaskBtn?.addEventListener('click', openNewTaskModal);

        // Task Modal events
        elements.taskForm?.addEventListener('submit', handleTaskSubmit);
        elements.modalClose?.addEventListener('click', closeTaskModal);
        elements.modalCancel?.addEventListener('click', closeTaskModal);

        // Task Detail Modal events
        elements.detailClose?.addEventListener('click', closeDetailModal);
        elements.detailEdit?.addEventListener('click', handleDetailEdit);
        elements.detailDelete?.addEventListener('click', handleDetailDelete);

        // Delete Modal events
        elements.deleteClose?.addEventListener('click', closeDeleteModal);
        elements.deleteCancel?.addEventListener('click', closeDeleteModal);
        elements.deleteConfirm?.addEventListener('click', confirmDelete);

        // Modal overlay clicks
        elements.taskModal?.addEventListener('click', (e) => {
            if (e.target === elements.taskModal) closeTaskModal();
        });
        elements.taskDetailModal?.addEventListener('click', (e) => {
            if (e.target === elements.taskDetailModal) closeDetailModal();
        });
        elements.deleteModal?.addEventListener('click', (e) => {
            if (e.target === elements.deleteModal) closeDeleteModal();
        });

        // Keyboard shortcuts
        document.addEventListener('keydown', handleKeyboard);

        // Custom events from Cards module
        window.addEventListener('task:view', (e) => openDetailModal(e.detail.task));
        window.addEventListener('task:edit', (e) => openEditTaskModal(e.detail.task));
        window.addEventListener('task:delete', (e) => openDeleteModal(e.detail.task));
        window.addEventListener('task:move', (e) => handleTaskMove(e.detail));
        window.addEventListener('task:update', (e) => handleInlineUpdate(e.detail));
        window.addEventListener('task:review', (e) => handleReviewAction(e.detail));

        // Read-only or not, as the server says it (GET /tasks, the stream)
        window.addEventListener('board:state', (e) => showBoardState(e.detail));

        // The whole board was read: the open card may have changed with it
        window.addEventListener('board:loaded', () => {
            if (!currentTask) return;
            const now = Board.getTask(currentTask.id);
            noteOpenCard(now ? 'task.updated' : 'task.deleted', now || { id: currentTask.id });
        });

        // The open card changed: show it as it is now
        document.getElementById('detailReload')?.addEventListener('click', () => {
            const now = currentTask && Board.getTask(currentTask.id);
            if (now) openDetailModal(now);
        });
    }

    /**
     * Set up WebSocket connection
     */
    function setupWebSocket() {
        // Status change handler
        WebSocketClient.onStatusChange((state) => {
            updateConnectionStatus(state);
        });

        // Event handlers for tasks: the event types the server's stream
        // sends (TaskManager.handleMessage, wotan.go), singular "task.".
        // These listened for the Wotan topic names ("tasks.created"), which
        // no event carries, so other viewers' changes never showed.
        WebSocketClient.on('task.created', Board.handleTaskCreated);
        WebSocketClient.on('task.updated', Board.handleTaskUpdated);
        WebSocketClient.on('task.deleted', Board.handleTaskDeleted);
        ['task.created', 'task.updated', 'task.deleted', 'board.reload'].forEach(type => {
            WebSocketClient.on(type, (data) => {
                noteOpenCard(type, data);
                window.dispatchEvent(new CustomEvent('board:changed'));
            });
        });

        // Many changes at once, or one this page missed: read the board again
        WebSocketClient.on('board.reload', () => Board.loadTasks({ quiet: true }));
        WebSocketClient.on('board.state', showBoardState);

        // The stream starts with the cards. After a break they may hold what
        // the page missed; the first time, init loads the board itself.
        let started = false;
        WebSocketClient.on('tasks.loaded', () => {
            if (started) Board.loadTasks({ quiet: true });
            started = true;
        });

        // Timeline event handlers - THE META MOMENT
        WebSocketClient.on('timeline.updates', handleTimelineUpdates);
        WebSocketClient.on('timeline.updated', handleTimelineUpdated);
        WebSocketClient.on('timeline.event', handleTimelineEvent);
        WebSocketClient.on('timeline.task.created', Board.handleTaskCreated);
        WebSocketClient.on('timeline.task.updated', Board.handleTaskUpdated);
        WebSocketClient.on('timeline.task.removed', Board.handleTaskDeleted);

        // Connect
        WebSocketClient.connect().catch(error => {
            console.warn('[App] WebSocket connection failed:', error);
        });
    }

    /**
     * Handle timeline updates (legacy format)
     * @param {Object} data - Timeline update data
     */
    function handleTimelineUpdates(data) {
        console.log('[App] Timeline update received:', data);
        Board.showToast('info', 'Timeline Updated', 'New timeline data from Timeguru');
    }

    /**
     * Handle full timeline updated event
     * @param {Object} data - Timeline data with tasks
     */
    function handleTimelineUpdated(data) {
        console.log('[App] Timeline fully updated:', data);

        // Show notification
        const message = `${data.added || 0} added, ${data.updated || 0} updated, ${data.removed || 0} removed`;
        Board.showToast('success', 'Timeline Synced', message);

        // Reload tasks if we have timeline tasks
        if (data.tasks && data.tasks.length > 0) {
            // Add timeline tasks to board
            data.tasks.forEach(task => {
                if (!Board.getTask(task.id)) {
                    Board.addTask(task);
                } else {
                    Board.updateTask(task);
                }
            });
        }
    }

    /**
     * Handle timeline event notification
     * @param {Object} data - Event data
     */
    function handleTimelineEvent(data) {
        console.log('[App] Timeline event:', data.event);

        // Show a subtle notification
        switch (data.event) {
            case 'timeline_reloaded':
                Board.showToast('info', 'Timeline Reloaded', 'Timeguru detected changes to timeline.md');
                // Trigger a refresh of timeline cards
                fetchTimelineCards();
                break;
            default:
                console.log('[App] Unknown timeline event:', data.event);
        }
    }

    /**
     * Fetch timeline cards from the API
     */
    async function fetchTimelineCards() {
        try {
            const response = await fetch('api/v1/timeline/cards');
            if (!response.ok) {
                throw new Error(`HTTP ${response.status}`);
            }
            const data = await response.json();

            if (data.tasks && data.tasks.length > 0) {
                console.log('[App] Fetched timeline cards:', data.tasks.length);

                // Update board with timeline tasks
                data.tasks.forEach(task => {
                    if (!Board.getTask(task.id)) {
                        Board.addTask(task);
                    } else {
                        Board.updateTask(task);
                    }
                });

                Board.showToast('success', 'Timeline Loaded', `${data.tasks.length} items from timeline`);
            }
        } catch (error) {
            console.error('[App] Failed to fetch timeline cards:', error);
        }
    }

    /**
     * Say that the board is read-only, or that it no longer is
     * @param {Object} board - read_only, reason, as_of
     */
    function showBoardState(board) {
        const banner = document.getElementById('boardState');
        if (!banner || !board) return;
        banner.hidden = !board.read_only;
        banner.textContent = board.read_only ? (board.reason || 'read-only') +
            (board.as_of ? '. Cards as of ' + new Date(board.as_of).toLocaleTimeString() + '.' : '.') : '';
    }

    /**
     * Say in an open detail view that its card has changed. The view itself
     * stays as it was read: what is handed to Zhen there is that text.
     * @param {string} type - stream event
     * @param {Object} data - the card
     */
    function noteOpenCard(type, data) {
        const card = data?.task || data;
        if (!currentTask || !card || card.id !== currentTask.id || card.updated_at === currentTask.updated_at ||
            !elements.taskDetailModal?.classList.contains('active')) return;
        const gone = type === 'task.deleted';
        document.getElementById('detailNoticeText').textContent = gone ?
            'This card is no longer on the board.' : 'This card changed after you opened it.';
        document.getElementById('detailReload').hidden = gone;
        document.getElementById('detailNotice').hidden = false;
    }

    // Track previous connection state for notifications
    let previousConnectionState = null;

    /**
     * Update connection status indicator
     * @param {string} state - Connection state
     */
    function updateConnectionStatus(state) {
        if (!elements.connectionStatus) return;

        const statusText = elements.connectionStatus.querySelector('.status-text');

        // Remove all state classes
        elements.connectionStatus.classList.remove('connected', 'disconnected', 'connecting');

        switch (state) {
            case WebSocketClient.ConnectionState.CONNECTED:
                elements.connectionStatus.classList.add('connected');
                statusText.textContent = 'Connected';
                // Show reconnection success if we were previously disconnected/reconnecting
                if (previousConnectionState === WebSocketClient.ConnectionState.RECONNECTING ||
                    previousConnectionState === WebSocketClient.ConnectionState.DISCONNECTED ||
                    previousConnectionState === WebSocketClient.ConnectionState.ERROR) {
                    Board.showToast('success', 'Reconnected', 'Connection restored');
                    // Refresh tasks to sync any missed updates
                    Board.loadTasks();
                }
                break;
            case WebSocketClient.ConnectionState.CONNECTING:
            case WebSocketClient.ConnectionState.RECONNECTING:
                elements.connectionStatus.classList.add('connecting');
                statusText.textContent = state === WebSocketClient.ConnectionState.RECONNECTING ?
                    'Reconnecting...' : 'Connecting...';
                break;
            case WebSocketClient.ConnectionState.ERROR:
                elements.connectionStatus.classList.add('disconnected');
                statusText.textContent = 'Error';
                if (previousConnectionState === WebSocketClient.ConnectionState.CONNECTED) {
                    Board.showToast('error', 'Connection Error', 'Attempting to reconnect...');
                }
                break;
            default:
                elements.connectionStatus.classList.add('disconnected');
                statusText.textContent = 'Disconnected';
                if (previousConnectionState === WebSocketClient.ConnectionState.CONNECTED) {
                    Board.showToast('warning', 'Disconnected', 'Connection lost');
                }
        }

        previousConnectionState = state;
    }

    /**
     * Handle keyboard shortcuts
     * @param {KeyboardEvent} e - Keyboard event
     */
    function handleKeyboard(e) {
        // Escape closes modals
        if (e.key === 'Escape') {
            if (elements.deleteModal?.classList.contains('active')) {
                closeDeleteModal();
            } else if (elements.taskDetailModal?.classList.contains('active')) {
                closeDetailModal();
            } else if (elements.taskModal?.classList.contains('active')) {
                closeTaskModal();
            }
        }

        // Ctrl/Cmd + N for new task
        if ((e.ctrlKey || e.metaKey) && e.key === 'n') {
            e.preventDefault();
            openNewTaskModal();
        }
    }

    /* ============================================
       Task Modal (Create/Edit)
       ============================================ */

    /**
     * Open modal for creating a new task
     */
    function openNewTaskModal() {
        opened++;
        isEditMode = false;
        currentTask = null;
        formStart = null;
        showFormNotice([]);

        // Reset form
        elements.taskForm.reset();
        elements.taskId.value = '';

        // Hide GUID (not available for new tasks)
        const guidGroup = document.getElementById('guidGroup');
        if (guidGroup) guidGroup.hidden = true;

        // Set defaults
        elements.taskType.value = 'task';
        elements.taskStatus.value = 'backlog';
        elements.taskProgress.value = '0';

        // Update modal title and button
        elements.modalTitle.textContent = 'New Task';
        elements.modalSubmit.textContent = 'Create Task';

        // Show modal
        elements.taskModal.classList.add('active');
        elements.taskTitle.focus();
    }

    /**
     * Open modal for editing a task
     * @param {Object} task - Task to edit
     */
    function openEditTaskModal(task) {
        opened++;
        isEditMode = true;
        currentTask = task;

        // Close detail modal if open
        closeDetailModal();
        showFormNotice([]);
        fillForm(task);

        // Update modal title and button
        elements.modalTitle.textContent = 'Edit Task';
        elements.modalSubmit.textContent = 'Save Changes';

        // Show modal
        elements.taskModal.classList.add('active');
        elements.taskTitle.focus();
    }

    // The form's fields: the update's key, the element, the name in a notice
    function formFields() {
        return [
            ['title', elements.taskTitle, 'Title'],
            ['description', elements.taskDescription, 'Description'],
            ['type', elements.taskType, 'Type'],
            ['status', elements.taskStatus, 'Status'],
            ['assignee', elements.taskAssignee, 'Owner'],
            ['progress', elements.taskProgress, 'Progress']
        ];
    }

    function readForm() {
        return Object.fromEntries(formFields().map(([key, el]) => [key, el.value]));
    }

    /**
     * Fill the edit form from a card, and remember what it held
     * @param {Object} task - Task to edit
     */
    function fillForm(task) {
        // Normalize status for form
        const normalizedStatus = Cards.STATUS_MAP[task.status] || task.status;

        // Populate form
        elements.taskId.value = task.id;
        elements.taskTitle.value = task.title;
        elements.taskDescription.value = task.description || '';
        elements.taskType.value = task.type || 'task';
        elements.taskStatus.value = normalizedStatus;
        elements.taskAssignee.value = task.owner || task.assignee || '';
        elements.taskProgress.value = task.progress || 0;

        // Show GUID in edit mode (for cross-referencing)
        const guidGroup = document.getElementById('guidGroup');
        const guidInput = document.getElementById('taskGuid');
        if (task.guid && guidGroup && guidInput) {
            guidInput.value = task.guid;
            guidGroup.hidden = false;
        }
        formStart = readForm();
    }

    /**
     * Show lines above the form's buttons; none hides them
     * @param {Array<string>} lines
     */
    function showFormNotice(lines) {
        const notice = document.getElementById('taskNotice');
        if (!notice) return;
        notice.textContent = lines.join('\n');
        notice.hidden = lines.length === 0;
    }

    /**
     * Somebody else changed the card under the form. What the person typed
     * stays in the form, every other field becomes what the card holds now,
     * and the next save is made on that card.
     * @param {Object} now - the card as it is
     */
    function keepTypedOn(now) {
        const typed = readForm();
        const before = formStart;
        fillForm(now);
        currentTask = now;
        const lines = ['Someone else changed this card while you edited it. Nothing was saved, and what you typed is still here; the other fields show the card as it is now.'];
        formFields().forEach(([key, el, name]) => {
            if (typed[key] === before[key]) return;
            if (formStart[key] !== before[key]) lines.push(`${name} is now: ${formStart[key] || '(empty)'}`);
            el.value = typed[key];
        });
        lines.push('Save again to put your changes on it.');
        showFormNotice(lines);
    }

    /**
     * Whether a refused save says the card is no longer on the board. The
     * timeline's cards (tl-*) never were in the Well: a 404 is all they get.
     */
    function isGone(error, id) {
        return error.status === 409 || (error.status === 404 && !String(id).startsWith('tl-'));
    }

    /**
     * The card under the form is gone. The form stays, to be saved as a new
     * card or cancelled.
     * @param {string} how - deleted or archived
     */
    function keepTypedAsNew(how) {
        isEditMode = false;
        currentTask = null;
        formStart = null;
        const guidGroup = document.getElementById('guidGroup');
        if (guidGroup) guidGroup.hidden = true;
        elements.modalTitle.textContent = 'New Task';
        showFormNotice([`Someone else ${how} this card while you edited it. Nothing was saved, and what you typed is still here: save it as a new card, or cancel.`]);
    }

    /**
     * Close task modal
     */
    function closeTaskModal() {
        opened++;
        elements.taskModal.classList.remove('active');
        elements.taskForm.reset();
        currentTask = null;
        isEditMode = false;
        formStart = null;
        showFormNotice([]);
    }

    /**
     * Handle task form submission
     * @param {Event} e - Submit event
     */
    async function handleTaskSubmit(e) {
        e.preventDefault();

        const taskData = {
            title: elements.taskTitle.value.trim(),
            description: elements.taskDescription.value.trim(),
            type: elements.taskType.value,
            status: elements.taskStatus.value,
            assignee: elements.taskAssignee.value.trim(),
            progress: parseInt(elements.taskProgress.value, 10) || 0
        };

        // Validate
        if (!taskData.title) {
            Board.showToast('error', 'Title required', 'Please enter a task title');
            elements.taskTitle.focus();
            return;
        }

        // Disable form during submission and show loading state
        elements.modalSubmit.disabled = true;
        elements.modalCancel.disabled = true;
        let label = elements.modalSubmit.textContent;
        const sent = opened;
        const card = isEditMode ? currentTask : null;
        elements.modalSubmit.textContent = isEditMode ? 'Saving...' : 'Creating...';
        elements.modalSubmit.classList.add('loading');

        try {
            let task;

            if (card) {
                // Only what the person changed, on the card they saw
                const typed = readForm();
                const changes = Object.fromEntries(Object.entries(taskData).filter(([key]) => typed[key] !== formStart[key]));
                if (Object.keys(changes).length > 0) {
                    task = await API.tasks.update(card.id, changes, card.updated_at);
                    Board.applySaved(task);
                    Board.showToast('success', 'Task updated', task.title);
                }
            } else {
                // Create new task
                task = await API.tasks.create(taskData);
                Board.addTask(task);
                Board.showToast('success', 'Task created', task.title);
            }

            if (sent === opened) closeTaskModal();

        } catch (error) {
            console.error('[App] Task submission failed:', error);
            // Keep modal open on error so user can retry
            const found = Board.showFound(error);
            if (card && error.status === 404 && isGone(error, card.id)) Board.removeTask(card.id);
            if (sent !== opened) {
                Board.showToast('error', 'Not saved', `${taskData.title}: ${error.message || 'An unexpected error occurred'}`);
            } else if (card && found && error.data.reason === 'changed') {
                keepTypedOn(error.data.task);
            } else if (card && isGone(error, card.id)) {
                keepTypedAsNew(error.data?.reason || 'deleted');
                label = 'Save as New Card';
            } else {
                Board.showToast('error', 'Not saved', error.message || 'An unexpected error occurred');
            }
        } finally {
            elements.modalSubmit.disabled = false;
            elements.modalCancel.disabled = false;
            if (sent === opened) elements.modalSubmit.textContent = label;
            elements.modalSubmit.classList.remove('loading');
        }
    }

    /* ============================================
       Task Detail Modal
       ============================================ */

    /**
     * Open task detail modal
     * @param {Object} task - Task to display
     */
    function openDetailModal(task) {
        opened++;
        currentTask = task;
        const notice = document.getElementById('detailNotice');
        if (notice) notice.hidden = true;

        // Normalize the task
        const normalized = Cards.normalizeTask(task);
        const priority = Cards.PRIORITIES[normalized.priority] || Cards.PRIORITIES[2];

        // Update content
        elements.detailTitle.textContent = task.title;
        elements.detailPriority.textContent = priority.label;
        elements.detailPriority.className = `priority-badge ${priority.class}`;

        // Show GUID in detail view
        const guidRow = document.getElementById('detailGuidRow');
        const guidEl = document.getElementById('detailGuid');
        if (guidRow && guidEl && task.guid) {
            guidEl.value = task.guid;
            guidRow.classList.add('visible');
        } else if (guidRow) {
            guidRow.classList.remove('visible');
        }

        elements.detailDescription.textContent = task.description || 'No description provided.';
        elements.detailStatus.textContent = Cards.STATUS_NAMES[task.status] || task.status;

        if (elements.detailType) {
            elements.detailType.textContent = task.type || 'Task';
        }

        elements.detailAssignee.textContent = task.owner || task.assignee || 'Unassigned';

        if (elements.detailProgress) {
            elements.detailProgress.textContent = (task.progress || 0) + '%';
        }

        const dateOptions = {
            year: 'numeric',
            month: 'short',
            day: 'numeric',
            hour: '2-digit',
            minute: '2-digit'
        };

        elements.detailCreated.textContent = task.created_at ?
            new Date(task.created_at).toLocaleDateString('en-US', dateOptions) : '-';

        if (elements.detailUpdated) {
            elements.detailUpdated.textContent = task.updated_at ?
                new Date(task.updated_at).toLocaleDateString('en-US', dateOptions) : '-';
        }

        // Update tags
        if (task.tags && task.tags.length > 0) {
            elements.detailTags.innerHTML = task.tags
                .map(tag => `<span class="tag">${Cards.escapeHtml(tag)}</span>`)
                .join('');
        } else {
            elements.detailTags.innerHTML = '<span class="text-muted">No tags</span>';
        }

        // Show linked commits (ADR-038)
        var commitsSection = document.getElementById('detailCommitsSection');
        var commitsList = document.getElementById('detailCommits');
        if (commitsSection && commitsList) {
            var commits = [];
            // A malformed commits blob just means no commit list is shown;
            // commits stays [] and the section below is skipped.
            try { commits = JSON.parse(task.commits || '[]'); } catch { commits = []; }
            if (commits.length > 0) {
                commitsSection.hidden = false;
                commitsList.innerHTML = '';
                commits.forEach(function(c) {
                    var entry = document.createElement('div');
                    entry.className = 'commit-entry';
                    var hash = document.createElement('code');
                    hash.className = 'commit-hash';
                    hash.textContent = (c.hash || '').slice(0, 8);
                    hash.title = c.hash + ' (click to copy)';
                    hash.addEventListener('click', function() {
                        navigator.clipboard.writeText(c.hash);
                    });
                    var msg = document.createElement('span');
                    msg.className = 'commit-message';
                    msg.textContent = c.message || '';
                    var date = document.createElement('span');
                    date.className = 'commit-date';
                    date.textContent = c.date ? new Date(c.date).toLocaleDateString() : '';
                    entry.appendChild(hash);
                    entry.appendChild(msg);
                    entry.appendChild(date);
                    commitsList.appendChild(entry);
                });
            } else {
                commitsSection.hidden = true;
            }
        }

        // Runbook and agent-run blocks (runbooks.js: GET /api/v1/tasks/{id})
        if (window.RunbookView) {
            window.RunbookView.showTaskExtras(task);
        }

        // Show modal
        elements.taskDetailModal.classList.add('active');
    }

    /**
     * Close task detail modal
     */
    function closeDetailModal() {
        elements.taskDetailModal.classList.remove('active');
    }

    /**
     * Handle edit button in detail modal
     */
    function handleDetailEdit() {
        if (currentTask) {
            openEditTaskModal(currentTask);
        }
    }

    /**
     * Handle delete button in detail modal
     */
    function handleDetailDelete() {
        if (currentTask) {
            closeDetailModal();
            openDeleteModal(currentTask);
        }
    }

    /* ============================================
       Delete Confirmation Modal
       ============================================ */

    /**
     * Open delete confirmation modal
     * @param {Object} task - Task to delete
     */
    function openDeleteModal(task) {
        opened++;
        currentTask = task;
        elements.deleteTaskTitle.textContent = task.title;
        showDeleteNotice('');
        elements.deleteModal.classList.add('active');
    }

    function showDeleteNotice(text) {
        const notice = document.getElementById('deleteNotice');
        if (!notice) return;
        notice.textContent = text;
        notice.hidden = !text;
    }

    /**
     * Close delete modal
     */
    function closeDeleteModal() {
        opened++;
        elements.deleteModal.classList.remove('active');
    }

    /**
     * Confirm and execute delete
     */
    async function confirmDelete() {
        if (!currentTask) return;

        const card = currentTask;
        const taskId = card.id;
        const taskTitle = card.title;
        const sent = opened;

        elements.deleteConfirm.disabled = true;
        elements.deleteCancel.disabled = true;
        elements.deleteConfirm.textContent = 'Deleting...';
        elements.deleteConfirm.classList.add('loading');

        try {
            await API.tasks.delete(taskId, card.updated_at);
            Board.removeTask(taskId);
            Board.showToast('success', 'Task deleted', taskTitle);
            if (sent === opened) closeDeleteModal();

        } catch (error) {
            console.error('[App] Delete failed:', error);
            // Keep modal open on error
            const found = Board.showFound(error);
            if (isGone(error, taskId) && error.data?.reason !== 'changed') {
                Board.removeTask(taskId);
                Board.showToast('info', 'Already gone', `${taskTitle}: ${error.data?.reason || 'deleted'} by someone else`);
                if (sent === opened) closeDeleteModal();
            } else if (sent !== opened) {
                Board.showToast('error', 'Not deleted', `${taskTitle}: ${error.message || 'Could not delete task'}`);
            } else if (found) {
                currentTask = error.data.task;
                elements.deleteTaskTitle.textContent = currentTask.title;
                showDeleteNotice('Someone else changed this card since you opened it, and nothing was deleted. It is now in ' +
                    `${Cards.STATUS_NAMES[currentTask.status] || currentTask.status}, owner ${currentTask.owner || 'nobody'}. Delete it as it is now?`);
            } else {
                Board.showToast('error', 'Delete failed', error.message || 'Could not delete task');
            }
        } finally {
            elements.deleteConfirm.disabled = false;
            elements.deleteCancel.disabled = false;
            elements.deleteConfirm.textContent = 'Delete Task';
            elements.deleteConfirm.classList.remove('loading');
            if (currentTask === card && !elements.deleteModal.classList.contains('active')) {
                currentTask = null;
            }
        }
    }

    /* ============================================
       Drag and Drop Handling
       ============================================ */

    /**
     * Handle task move from drag and drop
     * @param {Object} detail - Move details (taskId, newStatus, cardElement)
     */

    /**
     * Handle review actions (Approve, Reject, Request Changes)
     * @param {Object} detail - Review detail (task, action)
     */
    async function handleReviewAction(detail) {
        const { task, action } = detail;

        if (!task) return;

        let newStatus;
        let successMessage;

        switch (action) {
            case 'approve':
                newStatus = 'done';
                successMessage = 'Task approved and moved to Done';
                break;
            case 'reject':
                newStatus = 'backlog';
                successMessage = 'Task rejected and moved to Backlog';
                break;
            case 'changes':
                // Request changes: back to In Progress, with a dated note
                // appended to the description (earlier text and notes kept).
                // Nobody is notified yet: a card's owner is free text with
                // no user or email behind it (ADR-139).
                try {
                    const updatedTask = await API.tasks.update(task.id, {
                        status: 'in_progress',
                        description: (task.description || '') + '\n\n[Changes requested ' + new Date().toISOString().slice(0, 10) + ']'
                    }, task.updated_at);
                    Board.applySaved(updatedTask);
                    Board.showToast('info', 'Changes requested', 'Moved back to In Progress. No one is notified yet.');
                } catch (error) {
                    console.error('[App] Failed to request changes:', error);
                    Board.showFound(error);
                    Board.showToast('error', 'Failed to request changes', error.message);
                }
                return;
            default:
                return;
        }

        // Move task to new status
        if (await Board.moveTask(task.id, newStatus)) {
            Board.showToast('success', 'Review action completed', successMessage);
        }
    }
    async function handleTaskMove(detail) {
        const { taskId, newStatus } = detail;

        const task = Board.getTask(taskId);
        if (!task || task.status === newStatus) return;

        await Board.moveTask(taskId, newStatus);
    }

    /**
     * Handle inline task update
     * @param {Object} detail - Update details (taskId, updates, seen, cardElement)
     */
    async function handleInlineUpdate(detail) {
        const { taskId, updates, seen } = detail;

        try {
            const updatedTask = await API.tasks.update(taskId, updates, seen);
            Board.applySaved(updatedTask);
            Board.showToast('success', 'Task updated');
        } catch (error) {
            console.error('[App] Inline update failed:', error);
            Board.showFound(error);
            Board.showToast('error', 'Update failed', `${error.message}. You typed: ${Object.values(updates).join(', ')}`);
            // Refresh the column to restore original state
            const task = Board.getTask(taskId);
            if (task) {
                Board.renderColumn(task.status);
            }
        }
    }

    /* ============================================
       Public API
       ============================================ */

    return {
        init,
        openNewTaskModal,
        openEditTaskModal,
        openDetailModal,
        openDeleteModal
    };
})();

// Initialize when DOM is ready
document.addEventListener('DOMContentLoaded', () => {
    App.init().catch(error => {
        console.error('[App] Initialization failed:', error);
    });
});

// Make available globally for debugging
window.App = App;
