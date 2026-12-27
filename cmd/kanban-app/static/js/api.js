/**
 * api.js - API Client for Timeguru
 * Handles all HTTP communication with the backend API
 */

/**
 * API Client for The Unheaded Kingdom's Timeguru service
 */
const API = (function() {
    'use strict';

    // Configuration
    const CONFIG = {
        baseUrl: 'api/v1',
        timeout: 30000, // 30 seconds
        retryAttempts: 3,
        retryDelay: 1000
    };

    // Request queue for offline support (future enhancement)
    const _requestQueue = [];

    /**
     * Custom error class for API errors
     */
    class APIError extends Error {
        constructor(message, status, data = null) {
            super(message);
            this.name = 'APIError';
            this.status = status;
            this.data = data;
        }
    }

    /**
     * Sleep utility for retry delays
     * @param {number} ms - Milliseconds to sleep
     * @returns {Promise}
     */
    function sleep(ms) {
        return new Promise(resolve => setTimeout(resolve, ms));
    }

    /**
     * Build URL with query parameters
     * @param {string} endpoint - API endpoint
     * @param {Object} params - Query parameters
     * @returns {string}
     */
    function buildUrl(endpoint, params = {}) {
        const url = new URL(CONFIG.baseUrl + endpoint, document.baseURI);
        Object.keys(params).forEach(key => {
            if (params[key] !== undefined && params[key] !== null) {
                url.searchParams.append(key, params[key]);
            }
        });
        return url.toString();
    }

    /**
     * Make an HTTP request with retry logic
     * @param {string} method - HTTP method
     * @param {string} endpoint - API endpoint
     * @param {Object} options - Request options
     * @returns {Promise<Object>}
     */
    async function request(method, endpoint, options = {}) {
        const { body, params, headers = {}, retry = true } = options;

        const url = buildUrl(endpoint, params);
        const fetchOptions = {
            method,
            headers: {
                'Content-Type': 'application/json',
                'Accept': 'application/json',
                ...headers
            }
        };

        if (body && method !== 'GET') {
            fetchOptions.body = JSON.stringify(body);
        }

        let lastError;
        const attempts = retry ? CONFIG.retryAttempts : 1;

        for (let attempt = 1; attempt <= attempts; attempt++) {
            try {
                const controller = new AbortController();
                const timeoutId = setTimeout(() => controller.abort(), CONFIG.timeout);
                fetchOptions.signal = controller.signal;

                const response = await fetch(url, fetchOptions);
                clearTimeout(timeoutId);

                // Parse response
                let data = null;
                const contentType = response.headers.get('Content-Type');
                if (contentType && contentType.includes('application/json')) {
                    data = await response.json();
                }

                // Handle error responses
                if (!response.ok) {
                    const errorMessage = data?.error || data?.message || `Request failed with status ${response.status}`;
                    throw new APIError(errorMessage, response.status, data);
                }

                return data;

            } catch (error) {
                lastError = error;

                // Don't retry on certain errors
                if (error instanceof APIError) {
                    if (error.status >= 400 && error.status < 500) {
                        throw error; // Client errors shouldn't be retried
                    }
                }

                if (error.name === 'AbortError') {
                    throw new APIError('Request timed out', 408);
                }

                // Log retry attempt
                if (attempt < attempts) {
                    console.warn(`[API] Request failed, retrying (${attempt}/${attempts})...`, error);
                    await sleep(CONFIG.retryDelay * attempt);
                }
            }
        }

        // All retries exhausted
        if (lastError instanceof APIError) {
            throw lastError;
        }
        throw new APIError(lastError.message || 'Network error', 0);
    }

    /**
     * Tasks API
     */
    const tasks = {
        /**
         * Get all tasks
         * @param {Object} filters - Optional filters (status, priority, assignee)
         * @returns {Promise<Array>}
         */
        async getAll(filters = {}) {
            const data = await request('GET', '/tasks', { params: filters });
            // Backend returns { tasks: [...], count: N, board: {read_only...} }
            if (data?.board) {
                window.dispatchEvent(new CustomEvent('board:state', { detail: data.board }));
            }
            const tasks = data?.tasks || data || [];
            console.log('[API] Loaded', tasks.length, 'tasks');
            return tasks;
        },

        /**
         * Get a single task by ID
         * @param {string} id - Task ID
         * @returns {Promise<Object>}
         */
        async getById(id) {
            if (!id) throw new APIError('Task ID is required', 400);
            return request('GET', `/tasks/${id}`);
        },

        /**
         * Create a new task
         * @param {Object} taskData - Task data
         * @returns {Promise<Object>}
         */
        async create(taskData) {
            if (!taskData.title) {
                throw new APIError('Task title is required', 400);
            }

            // Generate ID from title if not provided
            const id = taskData.id || taskData.title
                .toLowerCase()
                .replace(/[^a-z0-9]+/g, '-')
                .replace(/^-|-$/g, '')
                .substring(0, 50) + '-' + Date.now().toString(36);

            // Map frontend status to backend status
            const statusMap = {
                'backlog': 'todo',
                'in_progress': 'in-progress',
                'review': 'review',
                'done': 'done'
            };

            const payload = {
                id: id,
                title: taskData.title.trim(),
                description: taskData.description?.trim() || '',
                status: statusMap[taskData.status] || taskData.status || 'todo',
                type: taskData.type || 'task',
                owner: taskData.assignee?.trim() || taskData.owner?.trim() || '',
                progress: parseInt(taskData.progress, 10) || 0
            };

            try {
                const result = await request('POST', '/tasks', { body: payload });
                return result?.task || result;
            } catch (error) {
                // The answer to a create can get lost after the create: the
                // second try then finds the id, made here a moment ago, taken
                // by us. Said to have failed, it was typed again.
                if (error.status === 409 && !taskData.id) return this.getById(id);
                throw error;
            }
        },

        /**
         * Update an existing task
         * @param {string} id - Task ID
         * @param {Object} updates - Only the fields to change
         * @param {string} seen - updated_at of the card as this page showed
         *   it, the text as the server sent it. The server saves nothing if
         *   the card has changed since: APIError 409, data.task the card now,
         *   data.reason changed, deleted or archived.
         * @returns {Promise<Object>}
         */
        async update(id, updates, seen) {
            if (!id) throw new APIError('Task ID is required', 400);

            // Map frontend status to backend status
            const statusMap = {
                'backlog': 'todo',
                'in_progress': 'in-progress',
                'review': 'review',
                'done': 'done'
            };

            const payload = { id, updated_at: seen };

            // Only include fields that are being updated
            if (updates.title !== undefined) payload.title = updates.title.trim();
            if (updates.description !== undefined) payload.description = updates.description.trim();
            if (updates.status !== undefined) {
                payload.status = statusMap[updates.status] || updates.status;
            }
            if (updates.type !== undefined) payload.type = updates.type;
            if (updates.owner !== undefined) payload.owner = updates.owner.trim();
            if (updates.assignee !== undefined) payload.owner = updates.assignee.trim();
            if (updates.progress !== undefined) payload.progress = parseInt(updates.progress, 10);

            try {
                const result = await request('PUT', `/tasks/${encodeURIComponent(id)}`, { body: payload });
                return result?.task || result;
            } catch (error) {
                // The answer to a save can get lost after the save: the second
                // try then finds the card changed, by us.
                const now = error.status === 409 && error.data?.reason === 'changed' ? error.data.task : null;
                const asked = Object.keys(payload).filter(k => k !== 'id' && k !== 'updated_at');
                if (now && asked.every(k => (now[k] ?? (k === 'progress' ? 0 : '')) === payload[k])) {
                    return now;
                }
                throw error;
            }
        },

        /**
         * Delete a task
         * @param {string} id - Task ID
         * @param {string} seen - as update's
         * @returns {Promise<void>}
         */
        async delete(id, seen) {
            if (!id) throw new APIError('Task ID is required', 400);
            await request('DELETE', `/tasks/${encodeURIComponent(id)}`, { params: { updated_at: seen } });
        },

        /**
         * Move a task to a different status/column
         * @param {string} id - Task ID
         * @param {string} newStatus - New status
         * @param {string} seen - as update's
         * @returns {Promise<Object>}
         */
        async move(id, newStatus, seen) {
            return this.update(id, { status: newStatus }, seen);
        },

        /**
         * Batch update tasks
         * @param {Array} updates - Array of {id, updates, seen} objects
         * @returns {Promise<Array>}
         */
        async batchUpdate(updates) {
            const results = await Promise.allSettled(
                updates.map(({ id, updates: taskUpdates, seen }) =>
                    this.update(id, taskUpdates, seen)
                )
            );

            return results.map((result, index) => ({
                id: updates[index].id,
                success: result.status === 'fulfilled',
                data: result.status === 'fulfilled' ? result.value : null,
                error: result.status === 'rejected' ? result.reason.message : null
            }));
        }
    };

    /**
     * Timeline API
     */
    const timeline = {
        /**
         * Get timeline data
         * @param {Object} options - Query options (start, end, granularity)
         * @returns {Promise<Object>}
         */
        async get(options = {}) {
            return request('GET', '/timeline', { params: options });
        },

        /**
         * Get task history/audit log
         * @param {string} taskId - Task ID (optional, get all if not provided)
         * @returns {Promise<Array>}
         */
        async getHistory(taskId = null) {
            const endpoint = taskId ? `/timeline/tasks/${taskId}` : '/timeline/history';
            return request('GET', endpoint);
        }
    };

    /**
     * Health check
     * @returns {Promise<Object>}
     */
    async function healthCheck() {
        try {
            return await request('GET', '/health', { retry: false });
        } catch (error) {
            return { status: 'unhealthy', error: error.message };
        }
    }

    /**
     * Set configuration options
     * @param {Object} options - Configuration options
     */
    function configure(options) {
        Object.assign(CONFIG, options);
    }

    // Public API
    return {
        tasks,
        timeline,
        healthCheck,
        configure,
        APIError,

        // Expose config for debugging
        get config() {
            return { ...CONFIG };
        }
    };
})();

// Make available globally
window.API = API;
