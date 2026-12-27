/**
 * Kingdom Dashboard - Frontend JavaScript (Campaign 2.3)
 * Real-time monitoring dashboard with 4 pages:
 *   1. Overview — system metrics, eBPF stats, service health
 *   2. Flow Graph — real-time network topology canvas
 *   3. Latency — P50/P90/P99 bar charts per operation
 *   4. Events — live scrolling event stream with topic filtering
 */
(function() {
    'use strict';

    // ======================================================================
    // Configuration
    // ======================================================================
    var CONFIG = {
        wsEndpoint: '/ws',
        reconnectBaseDelay: 1000,
        reconnectMaxDelay: 30000,
        reconnectMultiplier: 1.5,
        heartbeatInterval: 30000,

        api: {
            health: '/api/v1/health',
            services: '/api/v1/services',
            metrics: '/api/v1/metrics',
            summary: '/api/v1/metrics/summary',
            events: '/api/v1/events',
            stats: '/api/v1/stats',
            flows: '/api/v1/flows',
            latency: '/api/v1/latency',
            ebpfStats: '/api/v1/ebpf/stats',
            ebpfEvents: '/api/v1/ebpf/events',
            hosts: '/api/v1/hosts',
            crypto: '/api/v1/crypto/summary',
            llmEnergy: '/api/v1/llm/energy'
        },

        refreshIntervals: {
            health: 15000,
            services: 10000,
            stats: 5000,
            flows: 3000,
            latency: 3000,
            ebpfStats: 5000,
            ebpfEvents: 2000,
            hosts: 5000,
            summary: 5000,
            crypto: 60000, // the host facts behind it change every 15 minutes
            // The backend keeps an answer for a minute (-llm-energy-cache).
            llmEnergy: 60000
        },

        charts: { maxDataPoints: 60 },
        flow: { maxNodes: 40, maxFlows: 80 },
        events: { maxItems: 800, rowsPerSec: 12 }
    };

    // ======================================================================
    // State
    // ======================================================================
    var state = {
        ws: null,
        wsConnected: false,
        reconnectAttempts: 0,
        reconnectTimeout: null,
        pollIntervals: [],
        loggedOut: false,
        lastHeartbeat: null,
        activePage: 'overview',

        services: {},
        systemHealth: null,
        stats: null,
        events: [],
        flows: [],
        flowNodes: [],
        flowsShown: [],     // the flows the graph and the table show: state.flows, unless paused
        flowSeen: {},       // address -> {at, node}: when it last had a connection
        flowNames: {},      // address -> {name, kind, source}, from /api/v1/flows
        flowPortNames: {},  // port -> name
        flowSource: 'unknown',
        latencyData: {},
        ebpfStats: {},
        ebpfEvents: [],
        ebpfActive: false,
        hosts: [],
        selectedHost: '', // the first one, until a person chooses

        eventStreamPaused: false,
        eventTopicFilter: '',
        eventTypeFilter: 'all',
        eventServiceFilter: '',
        eventHostFilter: '',

        latencyHistory: [],
        latencyP99Hist: {},
        metricsHistory: { requests: [], latency: [], timestamps: [] },
        selectedHostData: null,

        animationFrame: null,
        // Highest eBPF event seq this tab has counted (poll and WS share it).
        ebpfSeq: 0,
        // Previous /ebpf/stats total, for Events/sec as a delta over real time.
        ebpfTotalPrev: null,
        ebpfEps: null,
        // Backend start, from the ingestor's uptime_seconds; null until known.
        backendStartMs: null,
        // When the backend last answered with data; null until it has.
        lastDataMs: null
    };

    // ======================================================================
    // DOM Element Cache
    // ======================================================================
    var el = {};

    function cacheElements() {
        el.wsIndicator = document.getElementById('ws-indicator');
        el.wsStatusText = document.getElementById('ws-status-text');
        el.lastUpdate = document.getElementById('last-update');

        el.totalServices = document.getElementById('total-services');
        el.healthyServices = document.getElementById('healthy-services');
        el.degradedServices = document.getElementById('degraded-services');
        el.unhealthyServices = document.getElementById('unhealthy-services');
        el.ebpfEventsCount = document.getElementById('ebpf-events-count');
        el.activeFlowsCount = document.getElementById('active-flows-count');
        el.requestRate = document.getElementById('request-rate');
        el.requestRateCard = document.getElementById('metric-request-rate');
        el.errorRate5xx = document.getElementById('error-rate-5xx');
        el.latencyP95 = document.getElementById('latency-p95');
        el.latencyP95Card = document.getElementById('metric-p95-latency');
        el.llmEnergy = document.getElementById('llm-energy');
        el.llmEnergyDetail = document.getElementById('llm-energy-detail');
        el.llmEnergyCard = document.getElementById('metric-llm-energy');
        el.servicesGrid = document.getElementById('services-grid');
        el.cryptoCerts = document.getElementById('crypto-certs');
        el.cryptoKeys = document.getElementById('crypto-keys');
        el.cryptoLinks = document.getElementById('crypto-links');
        el.cryptoKex = document.getElementById('crypto-kex');

        el.statPackets = document.getElementById('stat-packets');
        el.statFlows = document.getElementById('stat-flows');
        el.statLatencySamples = document.getElementById('stat-latency-samples');
        el.statErrors = document.getElementById('stat-errors');
        el.statCompute = document.getElementById('stat-compute');
        el.statAnamnesis = document.getElementById('stat-anamnesis');
        el.statEps = document.getElementById('stat-eps');
        el.statUptime = document.getElementById('stat-uptime');

        el.hostSelector = document.getElementById('host-selector');
        buildGauges();

        el.flowCanvas = document.getElementById('flow-canvas');
        el.flowGraphCount = document.getElementById('flow-graph-count');
        el.flowBytesSec = document.getElementById('flow-bytes-sec');
        el.flowPktsSec = document.getElementById('flow-pkts-sec');
        el.flowTableBody = document.getElementById('flow-table-body');

        el.latencySummaryGrid = document.getElementById('latency-summary-grid');
        el.latencyHistoryCanvas = document.getElementById('latency-history-canvas');

        el.eventTopicInput = document.getElementById('event-topic-input');
        el.eventServiceSelect = document.getElementById('event-service-select');
        el.eventHostInput = document.getElementById('event-host-input');
        el.eventPauseBtn = document.getElementById('event-pause-btn');
        el.eventStreamList = document.getElementById('event-stream-list');
        el.eventStreamTotal = document.getElementById('event-stream-total');
        el.eventStreamVisible = document.getElementById('event-stream-visible');
        el.eventStreamRate = document.getElementById('event-stream-rate');

        el.sysDetailsSection = document.getElementById('section-system-details');
        el.sysHostInfo = document.getElementById('sys-host-info');
        el.sysLoad = document.getElementById('sys-load');
        el.sysSwap = document.getElementById('sys-swap');
        el.sysNetConns = document.getElementById('sys-netconns');
        el.sysProcesses = document.getElementById('sys-processes');
        el.sysUptime = document.getElementById('sys-uptime');
        el.sysDisks = document.getElementById('sys-disks');

        el.uptime = document.getElementById('uptime');
        el.serverTime = document.getElementById('server-time');
        el.toastContainer = document.getElementById('toast-container');
    }

    // ======================================================================
    // Navigation
    // ======================================================================
    // In-page tabs carry data-page; the rest are links to other pages. The
    // hash names the tab (/#latency), so the other pages' navs can link here.
    var PAGES = ['overview', 'flows', 'latency', 'events'];

    function setupNavigation() {
        document.querySelectorAll('.nav-tab[data-page]').forEach(function(tab) {
            tab.addEventListener('click', function() {
                switchPage(this.dataset.page);
                try { history.replaceState(null, '', '#' + this.dataset.page); } catch (_e) { /* file:// or sandboxed */ }
            });
        });
        var fromHash = window.location.hash.replace('#', '');
        if (PAGES.indexOf(fromHash) >= 0) switchPage(fromHash);
        window.addEventListener('hashchange', function() {
            var h = window.location.hash.replace('#', '');
            if (PAGES.indexOf(h) >= 0) switchPage(h);
        });
    }

    function switchPage(page) {
        state.activePage = page;
        document.querySelectorAll('.nav-tab[data-page]').forEach(function(tab) {
            tab.classList.toggle('active', tab.dataset.page === page);
        });
        document.querySelectorAll('.page-content').forEach(function(p) {
            p.classList.toggle('active', p.id === 'page-' + page);
        });
        if (page === 'flows') resizeFlowCanvas();
        if (page === 'latency' && state.latencyData) {
            renderLatencySummary(state.latencyData);
            renderLatencyCharts(state.latencyData);
            renderLatencyP99Trend();
        }
    }

    // ======================================================================
    // WebSocket
    // ======================================================================
    function connectWebSocket() {
        if (state.loggedOut) return;
        if (state.ws && state.ws.readyState === WebSocket.OPEN) return;
        var protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
        var wsUrl = protocol + '//' + window.location.host + CONFIG.wsEndpoint;
        updateConnectionStatus('connecting');

        try {
            state.ws = new WebSocket(wsUrl);
            state.ws.onopen = function() {
                state.wsConnected = true;
                state.reconnectAttempts = 0;
                state.lastHeartbeat = Date.now();
                updateConnectionStatus('connected');
                showToast('success', 'Connected', 'WebSocket connection established');
            };
            state.ws.onclose = function() {
                state.wsConnected = false;
                updateConnectionStatus('disconnected');
                scheduleReconnect();
            };
            state.ws.onerror = function() {
                state.wsConnected = false;
                updateConnectionStatus('disconnected');
            };
            state.ws.onmessage = handleWebSocketMessage;
        } catch {
            scheduleReconnect();
        }
    }

    function scheduleReconnect() {
        if (state.reconnectTimeout || state.loggedOut) return;
        var delay = Math.min(
            CONFIG.reconnectBaseDelay * Math.pow(CONFIG.reconnectMultiplier, state.reconnectAttempts),
            CONFIG.reconnectMaxDelay
        );
        state.reconnectAttempts++;
        state.reconnectTimeout = setTimeout(function() {
            state.reconnectTimeout = null;
            connectWebSocket();
        }, delay);
    }

    function handleWebSocketMessage(event) {
        state.lastHeartbeat = Date.now();
        state.lastDataMs = state.lastHeartbeat;
        try {
            var msg = JSON.parse(event.data);
            var type = msg.type || '';
            var data = msg.data || msg;
            // Map backend WS message types to handlers
            if (type === 'health') updateHealthData(data);
            // health_update carries one service's status change
            // ({service, old_status, new_status}), not the system counts: read
            // as counts it set Total/Healthy/Degraded/Unhealthy to 0 until the
            // next poll. Fetch the server's counts instead.
            else if (type === 'health_update') { refreshHealth(); refreshServices(); }
            else if (type === 'services') updateServicesData(data);
            else if (type === 'metrics') updateMetricsData(data);
            else if (type === 'stats') updateStatsData(data);
            // (The backend no longer sends packet_flow: each packet was pushed
            // into state.flows as if it were a flow, with invented byte counts,
            // until the next /flows poll replaced it.)
            else if (type === 'flows') updateFlowsData(data);
            else if (type === 'event' || type === 'events') addEvent(data);
            else if (type.indexOf('ebpf_') === 0) addEBPFEvent(type, data, msg.seq);
        } catch { /* ignore parse errors */ }
    }

    function updateConnectionStatus(status) {
        if (!el.wsIndicator) return;
        el.wsIndicator.className = 'connection-indicator ' + status;
        var labels = { connected: 'Connected', disconnected: 'Disconnected', connecting: 'Connecting...' };
        el.wsStatusText.textContent = labels[status] || status;
    }

    // ======================================================================
    // API Fetching
    // ======================================================================
    // onFail(status, body) hears a non-2xx answer (body is its JSON, or
    // null); without it the failure is dropped and the last values stay.
    function fetchJSON(url, callback, onFail) {
        if (state.loggedOut) return;
        fetch(url).then(function(r) {
            // 401: the session ended. Stop, once, rather than poll on.
            if (r.status === 401) { stopPolling(); return; }
            if (!r.ok) {
                if (onFail) r.json().then(function(b) { onFail(r.status, b); }, function() { onFail(r.status, null); });
                return;
            }
            return r.json().then(function(d) { state.lastDataMs = Date.now(); callback(d); });
        }).catch(function() {});
    }

    // stopPolling ends a logged-out page's work: every refresh interval, the
    // socket and its reconnect. It polled on, 401 after 401 (ADR-147, D13).
    function stopPolling() {
        if (state.loggedOut) return;
        state.loggedOut = true;
        state.pollIntervals.forEach(function(id) { clearInterval(id); });
        state.pollIntervals = [];
        if (state.reconnectTimeout) { clearTimeout(state.reconnectTimeout); state.reconnectTimeout = null; }
        if (state.ws) { state.ws.onclose = null; state.ws.onerror = null; state.ws.close(); }
        updateConnectionStatus('disconnected');
        if (el.wsStatusText) el.wsStatusText.textContent = 'Logged out: log in and reload';
    }

    function refreshHealth()     { fetchJSON(CONFIG.api.health,     updateHealthData); }
    function refreshServices()   { fetchJSON(CONFIG.api.services,   updateServicesData); }
    function refreshStats()      { fetchJSON(CONFIG.api.stats,      updateStatsData); }
    function refreshFlows()      { fetchJSON(CONFIG.api.flows,      updateFlowsData, flowsUnavailable); }
    function refreshLatency()    { fetchJSON(CONFIG.api.latency,    updateLatencyData, latencyUnavailable); }
    function refreshEBPFStats()  { fetchJSON(CONFIG.api.ebpfStats,  updateEBPFStats); }
    // limit=1000 (the server's cap): at ~70 events/s a 2 s poll is ~140 new
    // events, and the default 100 dropped the rest from the count when the WS
    // was down.
    function refreshEBPFEvents() { fetchJSON(CONFIG.api.ebpfEvents + '?limit=1000&after_seq=' + state.ebpfSeq, updateEBPFEvents); }
    function refreshHosts()      { fetchJSON(CONFIG.api.hosts,      updateHostsData); }
    function refreshSummary()    { fetchJSON(CONFIG.api.summary,    updateSummaryData, summaryUnavailable); }
    function refreshCrypto()     { fetchJSON(CONFIG.api.crypto,     updateCryptoData, cryptoUnavailable); }
    function refreshLLMEnergy()  { fetchJSON(CONFIG.api.llmEnergy,  updateLLMEnergyData, llmEnergyUnavailable); }

    // ======================================================================
    // Data Handlers
    // ======================================================================
    // null from the backend means "no data yet" (fewer than two scrapes, or
    // no requests in the window); it renders as "--", never as 0.
    function fixedOrDash(v, digits, unit) {
        return (typeof v === 'number' && isFinite(v)) ? v.toFixed(digits) + (unit || '') : '--';
    }

    function updateSummaryData(data) {
        var lat = data.latency_ms || {};
        setText(el.requestRate, fixedOrDash(data.request_rate, 1));
        setText(el.errorRate5xx, fixedOrDash(data.error_rate, 2, '%'));
        setText(el.latencyP95, fixedOrDash(lat.p95, 1, ' ms'));
        if (el.latencyP95Card) {
            el.latencyP95Card.title = 'p50 ' + fixedOrDash(lat.p50, 1, ' ms') +
                ' / p99 ' + fixedOrDash(lat.p99, 1, ' ms');
        }
        // Say what the numbers cover: a rate from 3 of 10 services is not
        // the kingdom's rate.
        if (el.requestRateCard) {
            el.requestRateCard.title = data.services_reporting > 0
                ? 'From ' + data.services_reporting + ' of ' + data.services_scraped +
                  ' scraped targets over ~' + Math.round(data.window_seconds) + 's'
                : 'No scrape pairs yet';
        }
    }

    // A 503: VictoriaMetrics is away. The header is not stale then, since the
    // other polls go on, so the last rates must not stand as today's.
    function summaryUnavailable(status, body) {
        var why = (body && body.error) || 'the figures cannot be read (HTTP ' + status + ')';
        [el.requestRate, el.errorRate5xx, el.latencyP95].forEach(function(e) { setText(e, '--'); });
        if (el.requestRateCard) el.requestRateCard.title = why;
        if (el.latencyP95Card) el.latencyP95Card.title = why;
    }

    // The crypto tile (ADR-160): four facts from /api/v1/crypto/summary, the
    // expressions of the Grafana board "Crypto". Each line is words and
    // numbers; its colour is ok, a note (warn) or bad. Nothing reported is
    // said, and reads as a note: it is not "0 over".
    var CRYPTO_ROWS = ['cryptoCerts', 'cryptoKeys', 'cryptoLinks', 'cryptoKex'];

    function plural(n, one, many) { return n + ' ' + (n === 1 ? one : many); }

    function cryptoAgo(seconds) {
        if (seconds < 3600) return plural(Math.round(seconds / 60), 'min', 'min');
        if (seconds < 172800) return Math.round(seconds / 3600) + ' h';
        return plural(Math.round(seconds / 86400), 'day', 'days');
    }

    function setCryptoRow(key, text, level) {
        var e = el[key];
        if (!e) return;
        e.textContent = text; // text only: a host or service name is never markup
        e.title = '';
        e.className = 'crypto-value crypto-' + level;
    }

    function cryptoCertsLine(c, policy) {
        var hosts = c.hosts || [];
        if (hosts.length === 0) return { text: 'no host reports its certificates', level: 'warn' };
        var level = 'ok';
        var parts = hosts.map(function(h) {
            var d = Math.round(Math.abs(h.days_left));
            if (h.state === 'expired') { level = 'bad'; return h.host + ' EXPIRED ' + (d === 0 ? 'today' : plural(d, 'day', 'days') + ' ago'); }
            var t = h.host + ' in ' + (d === 0 ? 'under a day' : plural(d, 'day', 'days'));
            if (h.state === 'urgent') { level = 'bad'; return t + ' (urgent, inside ' + policy.cert_expiring_urgent_days + ')'; }
            if (h.state === 'expiring') { if (level === 'ok') level = 'warn'; return t + ' (inside ' + policy.cert_expiring_warn_days + ')'; }
            return t;
        });
        if (c.count > hosts.length) parts.push('and ' + plural(c.count - hosts.length, 'more host', 'more hosts'));
        return { text: 'first to end: ' + parts.join(' \u00b7 '), level: level };
    }

    function cryptoKeysLine(k) {
        if (!(k.compared > 0)) return { text: 'no key with a limit is reported', level: 'warn' };
        var name = function(x) { return x.kind + ' on ' + x.host + ', ' + Math.round(x.age_days) + ' of ' + x.limit_days + ' days'; };
        var worst = k.worst || [];
        var text = k.over_limit + ' of ' + k.compared + ' over their limit';
        if (k.over_limit > 0) {
            text += ': ' + worst.filter(function(x) { return x.over; }).slice(0, 3).map(name).join('; ');
        } else if (worst.length > 0) {
            text += '; fullest: ' + name(worst[0]);
        }
        if (k.without_limit > 0) text += ' \u00b7 ' + k.without_limit + ' of a kind without a limit';
        return { text: text, level: k.over_limit > 0 ? 'bad' : 'ok' };
    }

    function cryptoLinksLine(l) {
        var checked = typeof l.checked_age_seconds === 'number';
        if (!(l.services > 0) && !checked) return { text: 'no comparison with the inventory is reported', level: 'warn' };
        var text = l.drifting_count > 0
            ? l.drifting_count + ' of ' + plural(l.services, 'service', 'services') + ' run a link the inventory does not list: ' + (l.drifting || []).join(', ')
            : 'all ' + plural(l.services, 'service', 'services') + ' run what the inventory lists';
        text += ' \u00b7 ' + (checked ? 'compared ' + cryptoAgo(l.checked_age_seconds) + ' ago' : 'never compared');
        return { text: text, level: l.drifting_count > 0 ? 'bad' : (checked ? 'ok' : 'warn') };
    }

    function cryptoKexLine(c) {
        var sshd, level = 'ok';
        if (!(c.sshd_reporting > 0)) { sshd = 'no host reports its sshd'; level = 'warn'; }
        else if (c.sshd_count > 0) { sshd = 'sshd offers a classical key exchange on ' + (c.sshd_hosts || []).join(', ') + ' (' + c.sshd_count + ' of ' + plural(c.sshd_reporting, 'host', 'hosts') + ')'; level = 'warn'; }
        else sshd = 'sshd offers none without a post-quantum part (' + plural(c.sshd_reporting, 'host', 'hosts') + ')';
        var tls;
        if (typeof c.tls_handshakes_1d !== 'number') { tls = 'no TLS handshake counted'; level = 'warn'; }
        else {
            var classical = Math.round(c.tls_classical_1d || 0);
            if (classical > 0) level = 'warn';
            tls = classical + ' of ' + formatNumber(Math.round(c.tls_handshakes_1d)) + ' TLS handshakes in 24 h without one';
        }
        return { text: sshd + ' \u00b7 ' + tls, level: level };
    }

    function updateCryptoData(data) {
        var lines = {
            cryptoCerts: cryptoCertsLine(data.certificates || {}, data.policy || {}),
            cryptoKeys: cryptoKeysLine(data.keys || {}),
            cryptoLinks: cryptoLinksLine(data.links || {}),
            cryptoKex: cryptoKexLine(data.classical || {})
        };
        CRYPTO_ROWS.forEach(function(k) { setCryptoRow(k, lines[k].text, lines[k].level); });
    }

    // /api/v1/crypto/summary answers 503 without VictoriaMetrics. The last
    // numbers do not stay: a tile that is not being fed says so.
    function cryptoUnavailable(status, body) {
        var why = (body && body.error) ? body.error : 'crypto summary unavailable (HTTP ' + status + ')';
        CRYPTO_ROWS.forEach(function(k) {
            var e = el[k];
            if (!e) return;
            e.textContent = '--';
            e.title = why;
            e.className = 'crypto-value';
        });
    }

    // ADR-120's card. A figure is a finite number that is not negative;
    // anything else from the answer is "no data", and every word goes in as
    // text. Joules are over the requests that carry an estimate, which the
    // title sets beside the number sent.
    function isFigure(v) { return typeof v === 'number' && isFinite(v) && v >= 0; }
    function joules(v) { return (v < 10 ? v.toFixed(1) : String(Math.round(v))) + ' J'; }
    function countOf(n, word) { return n + ' ' + word + (n === 1 ? '' : 's'); }
    var LLM_ENERGY_WHAT = 'Estimated (ADR-120): GPU power sampled while each local request ran.';

    function llmEnergyNoData(detail, title) {
        setText(el.llmEnergy, 'no data');
        setText(el.llmEnergyDetail, detail);
        if (el.llmEnergyCard) el.llmEnergyCard.title = title || LLM_ENERGY_WHAT;
    }

    function updateLLMEnergyData(data) {
        var t = data && data.today;
        var day = (data && typeof data.day === 'string' ? data.day : 'today') + ' (UTC)';
        var from = data && typeof data.view === 'string' ? ' View ' + data.view + '.' : '';
        if (!t) { llmEnergyNoData('no LLM request today (UTC)', LLM_ENERGY_WHAT + ' ' + day + '.' + from); return; }
        var sent = isFigure(t.requests) ? t.requests : null;
        var est = isFigure(t.requests_with_estimate) ? t.requests_with_estimate : 0;
        if (!isFigure(t.energy_joules_est) || est < 1 || !isFigure(t.joules_per_request)) {
            llmEnergyNoData(sent === null ? 'no usable figure' : countOf(sent, 'request') + ' today, none with an estimate',
                LLM_ENERGY_WHAT + ' ' + day + '.' + from);
            return;
        }
        setText(el.llmEnergy, joules(t.energy_joules_est));
        setText(el.llmEnergyDetail, 'over ' + countOf(est, 'request') + ', ' + t.joules_per_request.toFixed(1) + ' J per request');
        if (el.llmEnergyCard) {
            el.llmEnergyCard.title = LLM_ENERGY_WHAT + ' ' + est + ' of ' + (sent === null ? '?' : sent) +
                ' requests on ' + day + ' carry an estimate' +
                (isFigure(t.joules_per_1k_output_tokens) ? '; ' + t.joules_per_1k_output_tokens.toFixed(1) + ' J per 1,000 output tokens' : '') +
                '.' + from;
        }
    }

    // A 503: the Well is away or holds no view yet. The last figure goes.
    function llmEnergyUnavailable(status, body) {
        var why = body && typeof body.error === 'string' ? body.error.replace(/^no data: /, '') : 'the figure cannot be read (' + status + ')';
        llmEnergyNoData(why);
    }

    function updateHealthData(data) {
        state.systemHealth = data;
        // Backend returns healthy_count/degraded_count/unhealthy_count/total_services
        var h = data.healthy_count || data.healthy || 0;
        var d = data.degraded_count || data.degraded || 0;
        var u = data.unhealthy_count || data.unhealthy || 0;
        var total = data.total_services || data.total || (h + d + u);
        setText(el.totalServices, total);
        setText(el.healthyServices, h);
        setText(el.degradedServices, d);
        setText(el.unhealthyServices, u);
        updateTimestamp();
    }

    function updateServicesData(data) {
        var services = data.services || data;
        if (!Array.isArray(services)) return;
        state.services = {};
        services.forEach(function(s) { state.services[s.name] = s; });
        renderServicesGrid(services);
    }

    function updateStatsData(data) {
        state.stats = data;
        // Gauges are driven entirely by /api/v1/hosts (refreshHosts / the host
        // selector), not by stats WS messages.
    }

    function updateHostsData(data) {
        var hosts = data.hosts || [];
        state.hosts = hosts;
        // Populate host selector dropdown
        if (el.hostSelector && hosts.length > 0) {
            var current = el.hostSelector.value || state.selectedHost;
            el.hostSelector.innerHTML = '';
            hosts.forEach(function(h) {
                var opt = document.createElement('option');
                opt.value = h.id;
                // No "(local)": every host is read through its huginn, and
                // the dashboard runs on east as well as west.
                opt.textContent = h.id + (h.online ? '' : ' [offline]');
                el.hostSelector.appendChild(opt);
            });
            el.hostSelector.value = current;
            if (!el.hostSelector.value && hosts.length > 0) {
                el.hostSelector.value = hosts[0].id;
            }
            state.selectedHost = el.hostSelector.value;
        }
        // Update gauges from selected host
        var selected = null;
        for (var i = 0; i < hosts.length; i++) {
            if (hosts[i].id === state.selectedHost) { selected = hosts[i]; break; }
        }
        state.selectedHostData = (selected && selected.online) ? selected : null;
        updateGauges();
        renderSystemDetails(selected);
    }

    function renderSystemDetails(host) {
        if (!el.sysDetailsSection) return;
        if (!host || !host.online) {
            el.sysDetailsSection.style.display = 'none';
            return;
        }
        el.sysDetailsSection.style.display = '';

        // Host info
        var hostLines = host.hostname || host.id;
        if (host.kernel) hostLines += '\n' + host.kernel;
        if (host.addr) hostLines += '\n' + host.addr;
        setText(el.sysHostInfo, hostLines);

        // Load average — header carries the host's core count (load is per-core).
        var lh = document.getElementById('sys-load-header');
        if (lh) lh.textContent = 'Load Average (' + (host.cpu_count || '?') + ' cores)';
        var l1 = (host.load_1m || 0).toFixed(2);
        var l5 = (host.load_5m || 0).toFixed(2);
        var l15 = (host.load_15m || 0).toFixed(2);
        setText(el.sysLoad, l1 + ' / ' + l5 + ' / ' + l15 + '\n(1 / 5 / 15 min)');

        // Swap
        if (host.swap_total > 0) {
            var swapUsedH = formatBytesLong(host.swap_used || 0);
            var swapTotalH = formatBytesLong(host.swap_total);
            var swapPct = (host.swap_percent || 0).toFixed(1);
            setText(el.sysSwap, swapUsedH + ' / ' + swapTotalH + '\n' + swapPct + '% used');
        } else {
            setText(el.sysSwap, 'No swap');
        }

        // Network connections
        var nc = host.net_connections || {};
        setText(el.sysNetConns,
            'ESTAB: ' + (nc.established || 0) +
            '\nTIME_WAIT: ' + (nc.time_wait || 0) +
            '\nCLOSE_WAIT: ' + (nc.close_wait || 0));

        // Processes
        var zLabel = (host.process_zombie || 0) > 0 ? ' (' + host.process_zombie + ' zombie!)' : '';
        setText(el.sysProcesses, (host.process_total || 0) + ' total' + zLabel);

        // Uptime
        setText(el.sysUptime, formatUptime((host.uptime_seconds || 0) * 1000));

        // Disks
        if (el.sysDisks) {
            var disks = host.disks || [];
            if (disks.length === 0) {
                el.sysDisks.innerHTML = '<span style="color:#8b949e;font-size:0.75rem;">No disk data</span>';
            } else {
                var html = '';
                disks.forEach(function(d) {
                    var pct = (d.use_percent || 0).toFixed(1);
                    var color = pct > 89 ? '#ff4757' : pct > 75 ? '#ff9800' : '#00d26a';
                    html += '<div class="disk-bar-wrap">' +
                        '<span class="disk-mount">' + esc(d.mount) + '</span>' +
                        '<span class="disk-device" title="' + esc(d.filesystem || '') + '">' + esc(d.filesystem || '—') + '</span>' +
                        '<div class="disk-bar-slot"><div class="disk-bar-track"><div class="disk-bar-fill" style="width:' + pct + '%;background:' + color + ';"></div></div></div>' +
                        '<span class="disk-pct">' + pct + '%</span>' +
                        '<span style="color:#8b949e;min-width:70px;">' + formatBytesLong(d.used_bytes || 0) + '/' + formatBytesLong(d.size_bytes || 0) + '</span>' +
                        '</div>';
                });
                el.sysDisks.innerHTML = html;
            }
        }
    }

    function formatBytesLong(b) {
        if (b >= 1e12) return (b / 1e12).toFixed(1) + 'T';
        if (b >= 1e9) return (b / 1e9).toFixed(1) + 'G';
        if (b >= 1e6) return (b / 1e6).toFixed(1) + 'M';
        if (b >= 1e3) return (b / 1e3).toFixed(1) + 'K';
        return b + 'B';
    }

    function updateFlowsData(data) {
        // Backend returns {source: "ebpf"|"synthetic", active_flows: [...], stats: {...}}
        var flows = data.active_flows || data.flows || data;
        if (!Array.isArray(flows)) flows = [];
        state.flows = flows;
        state.flowNames = data.names || {};
        state.flowPortNames = data.port_names || {};
        if (state.flowError) {
            state.flowError = null;
            ['flowGraphCount', 'activeFlowsCount', 'flowBytesSec', 'flowPktsSec'].forEach(function(k) { if (el[k]) el[k].title = ''; });
        }
        state.flowSource = data.source || 'unknown';
        var stats = data.stats || {};
        // The backend exposes cumulative counters (total_packets/total_bytes) but
        // not rates. Derive Bytes/s and Packets/s from the deltas over real time,
        // updating only every >=0.75s so the value is stable regardless of how
        // often this runs (poll + WS). Guarded against counter resets (restart).
        var nowMs = Date.now();
        if (typeof stats.total_packets === 'number' && typeof stats.total_bytes === 'number') {
            var prev = state.prevFlowTotals;
            if (prev) {
                var dt = (nowMs - prev.ts) / 1000;
                if (dt >= 0.75) {
                    var dp = stats.total_packets - prev.packets;
                    var db = stats.total_bytes - prev.bytes;
                    if (dp >= 0) state.flowPktsRate = dp / dt;
                    if (db >= 0) state.flowBytesRate = db / dt;
                    state.prevFlowTotals = { ts: nowMs, packets: stats.total_packets, bytes: stats.total_bytes };
                }
            } else {
                state.prevFlowTotals = { ts: nowMs, packets: stats.total_packets, bytes: stats.total_bytes };
            }
        }
        if (state.flowBytesRate != null) stats.bytes_per_sec = state.flowBytesRate;
        if (state.flowPktsRate != null) stats.packets_per_sec = state.flowPktsRate;
        setText(el.flowGraphCount, flows.length);
        setText(el.activeFlowsCount, flows.length);
        setText(el.flowBytesSec, formatBytes(stats.bytes_per_sec || 0));
        setText(el.flowPktsSec, formatNumber(stats.packets_per_sec || 0));
        if (state.flowPaused) return; // the counters above stay live
        buildFlowNodes(flows);
        state.flowsShown = flows;
        if (state.activePage === 'flows') {
            renderFlowGraph();
            renderFlowTable();
        }
    }

    // /api/v1/flows answers 503 when no eBPF ingestor runs. The page showed
    // 0 flows, 0 B/s and "Waiting for eBPF flow data", as if eBPF were up
    // and idle; say there is no flow source instead.
    function flowsUnavailable(status, body) {
        state.flows = [];
        state.flowSource = 'unavailable';
        state.flowError = (body && body.error) ? body.error + (body.detail ? ' — ' + body.detail : '') : 'flows unavailable (HTTP ' + status + ')';
        state.prevFlowTotals = null; state.flowBytesRate = null; state.flowPktsRate = null;
        ['flowGraphCount', 'activeFlowsCount', 'flowBytesSec', 'flowPktsSec'].forEach(function(k) {
            setText(el[k], '--');
            if (el[k]) el[k].title = state.flowError;
        });
        // What was there is gone with the source: nothing lingers, and the
        // reason shows at once. A paused page keeps its picture; Resume shows it.
        state.flowSeen = {};
        updateGauges();
        if (state.flowPaused) return;
        buildFlowNodes([]);
        state.flowsShown = [];
        if (state.activePage === 'flows') { renderFlowGraph(); renderFlowTable(); }
    }

    function updateLatencyData(data) {
        // Backend returns {percentiles: {...}, stats: {...}} or {message: "...", data: null}
        // Each operation in percentiles is an ARRAY of window objects:
        //   [{window, sample_count, p50_ns, p90_ns, p99_ns, min_ns, max_ns, mean_ns}, ...]
        // The frontend expects a flat object per operation with p50/p90/p99 in ms.
        // Pick the 60s window (last entry) and convert ns → ms.
        if (data.percentiles && !data.operations) {
            var ops = {};
            Object.keys(data.percentiles).forEach(function(name) {
                var windows = data.percentiles[name];
                if (!Array.isArray(windows) || windows.length === 0) return;
                // Use the widest window (last = 60s)
                var w = windows[windows.length - 1];
                // An operation with no samples has no latency. Listed at 0 ms it
                // counted as "active", could be the hero, and put zeros in the trend.
                if (!(w.sample_count > 0)) return;
                ops[name] = {
                    p50: (w.p50_ns || 0) / 1e6,
                    p90: (w.p90_ns || 0) / 1e6,
                    p99: (w.p99_ns || 0) / 1e6,
                    min: (w.min_ns || 0) / 1e6,
                    max: (w.max_ns || 0) / 1e6,
                    mean: (w.mean_ns || 0) / 1e6,
                    sample_count: w.sample_count || 0,
                    unit: 'ms'
                };
            });
            data.operations = ops;
            // Global numbers are percentiles of all operations' samples together
            // (backend "combined"), widest window. Without it, show '--'.
            var cw = Array.isArray(data.combined) ? data.combined[data.combined.length - 1] : null;
            data.global = cw && cw.sample_count > 0
                ? { p50: cw.p50_ns / 1e6, p99: cw.p99_ns / 1e6, sample_count: cw.sample_count }
                : null;
        }
        state.latencyData = data;
        state.lastFetch = state.lastFetch || {};
        state.lastFetch.latency = Date.now();
        accumulateLatencyHistory(data); // grow the trend even when the tab is hidden
        if (state.activePage === 'latency') {
            renderLatencySummary(data);
            renderLatencyCharts(data);
            renderLatencyP99Trend();
        }
    }

    // A 503: without an eBPF ingestor the numbers are VictoriaMetrics', and it
    // is away. Say so in place of the last ones.
    function latencyUnavailable(status, body) {
        updateLatencyData({ message: (body && body.error) || 'the latency numbers cannot be read (HTTP ' + status + ')', source: 'none' });
    }

    var EBPF_COUNTERS = ['statPackets', 'statFlows', 'statLatencySamples', 'statErrors', 'statCompute',
        'statAnamnesis', 'statEps', 'statUptime', 'ebpfEventsCount', 'eventStreamTotal', 'eventStreamRate'];

    function updateEBPFStats(data) {
        // Backend returns {active: bool, stats: {...}} or {active: false, message: "..."}
        // Inactive is no eBPF data at all, not zero events: show "--" and
        // the backend's reason, not a row of 0s.
        if (data.active === false) {
            state.ebpfActive = false;
            state.ebpfStats = {};
            state.ebpfTotalPrev = null; state.ebpfEps = null;
            EBPF_COUNTERS.forEach(function(k) {
                setText(el[k], '--');
                if (el[k]) el[k].title = data.message || 'eBPF ingestor not active';
            });
            return;
        }
        EBPF_COUNTERS.forEach(function(k) { if (el[k]) el[k].title = ''; });
        var stats = data.stats || data;
        state.ebpfStats = stats;
        setText(el.statPackets, formatNumber(stats.packets_ingested || 0));
        setText(el.statFlows, formatNumber(stats.flows_ingested || 0));
        setText(el.statLatencySamples, formatNumber(stats.latency_ingested || 0));
        setText(el.statErrors, formatNumber(stats.parse_errors || 0));
        setText(el.statCompute, formatNumber(stats.compute_ingested || 0));
        setText(el.statAnamnesis, formatNumber(stats.anamnesis_ingested || 0));
        // Total ingested = sum of all *_ingested counters
        var totalIngested = (stats.packets_ingested || 0) + (stats.flows_ingested || 0) +
            (stats.latency_ingested || 0) + (stats.syscall_ingested || 0) +
            (stats.compute_ingested || 0) + (stats.anamnesis_ingested || 0);
        // Events/sec over real time between polls. (It used to divide the
        // backend's lifetime total by how long this tab had been open.)
        var nowMs = Date.now();
        var prev = state.ebpfTotalPrev;
        if (!prev || totalIngested < prev.total) {
            state.ebpfTotalPrev = { ts: nowMs, total: totalIngested }; // first poll or backend restart
        } else if (nowMs - prev.ts >= 750) {
            state.ebpfEps = (totalIngested - prev.total) / ((nowMs - prev.ts) / 1000);
            state.ebpfTotalPrev = { ts: nowMs, total: totalIngested };
        }
        setText(el.statEps, state.ebpfEps == null ? '--' : state.ebpfEps.toFixed(1));
        // The Events page shows the server's numbers, so every browser viewing
        // the dashboard reads the same. (It counted what this tab had
        // received since it opened: two tabs never agreed.)
        setText(el.eventStreamTotal, formatNumber(totalIngested));
        setText(el.eventStreamRate, state.ebpfEps == null ? '--' : state.ebpfEps.toFixed(1));
        // Uptime is the window the counters cover, not this tab's age.
        if (typeof stats.uptime_seconds === 'number') {
            state.backendStartMs = nowMs - stats.uptime_seconds * 1000;
            setText(el.statUptime, formatUptime(stats.uptime_seconds * 1000));
        } else {
            setText(el.statUptime, '--');
        }
        setText(el.ebpfEventsCount, formatNumber(totalIngested));
        // Update active flows from flow_stats if available
        var fs = stats.flow_stats || {};
        if (fs.active_flows !== undefined) {
            setText(el.activeFlowsCount, formatNumber(fs.active_flows));
        }
        // Update eBPF active indicator
        state.ebpfActive = data.active === true;
    }

    // Packet events are a firehose (they dominate the "All Services" view). We
    // show only 1 in 1000 of them in the feed while still counting every event in
    // the total/rate. Other, lower-rate event types pass through unsampled.
    var _pktSampleN = 0;
    function isPacketEvent(ev) {
        return ev.type === 'packet' || (ev.topic || '').indexOf('packet') >= 0;
    }

    function updateEBPFEvents(data) {
        // last_seq below our cursor: the backend restarted and its seqs began
        // again at 1. Start over; the next poll fetches from 0.
        if (typeof data.last_seq === 'number' && data.last_seq < state.ebpfSeq) {
            state.ebpfSeq = 0;
            return;
        }
        var events = data.events || data;
        if (!Array.isArray(events)) return;
        // Drop anything already counted (the WS may have delivered it first).
        events = events.filter(function (ev) { return !(typeof ev.seq === 'number' && ev.seq <= state.ebpfSeq); });
        if (events.length === 0) return;
        events.forEach(function (ev) { if (typeof ev.seq === 'number' && ev.seq > state.ebpfSeq) state.ebpfSeq = ev.seq; });
        // Normalize events for the event stream
        var normalized = events.map(function(ev) {
            return {
                type: ev.type || ev.event_type || 'packet',
                event_type: ev.type || ev.event_type || 'packet',
                topic: ev.topic || 'ebpf.events',
                data: ev,
                timestamp: ev.timestamp || new Date().toISOString(),
                summary: ev.message || ev.summary || JSON.stringify(ev).slice(0, 120)
            };
        });
        var shown = normalized.filter(function(ev) {
            return isPacketEvent(ev) ? (++_pktSampleN % 1000 === 0) : true;
        });
        state.ebpfEvents = shown.concat(state.ebpfEvents).slice(0, CONFIG.events.maxItems);
        if (shown.length && !state.eventStreamPaused && state.activePage === 'events') {
            appendEventStreamItems(shown);
        }
    }

    function updateMetricsData(data) {
        if (data.request_rate !== undefined) {
            state.metricsHistory.requests.push(data.request_rate);
            if (state.metricsHistory.requests.length > CONFIG.charts.maxDataPoints)
                state.metricsHistory.requests.shift();
        }
        if (data.avg_latency !== undefined) {
            state.metricsHistory.latency.push(data.avg_latency);
            if (state.metricsHistory.latency.length > CONFIG.charts.maxDataPoints)
                state.metricsHistory.latency.shift();
        }
    }

    function addEvent(data) {
        // Normalize event for stream display
        var ev = {
            type: data.type || data.event_type || 'event',
            event_type: data.type || data.event_type || 'event',
            topic: data.topic || 'system.events',
            data: data.data || data,
            timestamp: data.timestamp || new Date().toISOString(),
            summary: data.message || data.summary || JSON.stringify(data.data || data).slice(0, 120)
        };
        state.events.unshift(ev);
        if (state.events.length > CONFIG.events.maxItems) state.events.pop();
        if (!state.eventStreamPaused && state.activePage === 'events') {
            appendEventStreamItems([ev]);
        }
    }

    function addEBPFEvent(type, data, seq) {
        // eBPF events from WS — add to event stream and update counters
        if (typeof seq === 'number') {
            if (seq <= state.ebpfSeq) return; // already counted by a poll
            state.ebpfSeq = seq;
        }
        var evType = type.replace('ebpf_', '');
        // 1-in-1000 sampling of the packet firehose; other types pass through.
        if (evType === 'packet' && (++_pktSampleN % 1000 !== 0)) return;
        var ev = {
            type: evType,
            event_type: evType,
            topic: 'ebpf.' + evType + '.events',
            data: data,
            timestamp: new Date().toISOString(),
            summary: formatEBPFSummary(evType, data)
        };
        state.ebpfEvents.unshift(ev);
        if (state.ebpfEvents.length > CONFIG.events.maxItems) state.ebpfEvents.pop();
        if (!state.eventStreamPaused && state.activePage === 'events') {
            appendEventStreamItems([ev]);
        }
    }

    // The ingestor's event types (internal/ebpf/types.go): packet and flow
    // carry a nested flow_key (protocol is a number), a flow its state under
    // flow_state, latency latency_ns, a syscall syscall_nr and comm. This read
    // src_ip/state/latency_us/syscall, which no event has: every row said
    // "? → ?", "[]", "0μs".
    var PROTO_NAMES = { 1: 'ICMP', 6: 'TCP', 17: 'UDP', 58: 'ICMPv6' };
    function formatEBPFSummary(type, data) {
        if (!data) return type + ' event';
        var k = data.flow_key || {};
        var ends = (k.src_addr || '?') + ':' + (k.src_port || 0) + ' → ' + (k.dst_addr || '?') + ':' + (k.dst_port || 0);
        var proto = PROTO_NAMES[k.protocol] || (k.protocol != null ? 'proto ' + k.protocol : '');
        if (type === 'packet') return ends + ' ' + proto + ' ' + (data.packet_len || 0) + 'B';
        if (type === 'flow') return ends + ' ' + proto + ' [' + ((data.flow_state || {}).state || '') + '] ' + (data.event_type || '');
        if (type === 'latency') return (data.operation || '?') + ' ' + ((data.latency_ns || 0) / 1000).toFixed(1) + 'μs';
        if (type === 'syscall') return (data.comm || '?') + ' syscall ' + (data.syscall_nr != null ? data.syscall_nr : '?') + ' pid=' + (data.pid || 0);
        return type + ' event';
    }

    // ======================================================================
    // Overview — Service Health Grid
    // ======================================================================
    function renderServicesGrid(services) {
        if (!el.servicesGrid) return;
        el.servicesGrid.innerHTML = '';
        if (services.length === 0) {
            el.servicesGrid.innerHTML = '<div class="service-card placeholder"><div class="service-skeleton"></div></div>';
            return;
        }
        services.forEach(function(svc) {
            var status = (svc.status || 'unknown').toLowerCase();
            var card = document.createElement('div');
            card.className = 'service-card ' + status;
            // Backend returns average_latency_ms (or avg_latency_ms) and uptime_percent
            var latency = svc.average_latency_ms != null ? svc.average_latency_ms : svc.avg_latency_ms;
            var uptime = svc.uptime_percent != null ? svc.uptime_percent : null;
            card.innerHTML =
                '<div class="service-header">' +
                    '<span class="service-name">' + esc(svc.name) + '</span>' +
                    '<span class="service-status-badge ' + status + '">' + status + '</span>' +
                '</div>' +
                '<div class="service-metrics">' +
                    '<div class="service-metric">Uptime <span class="service-metric-value">' +
                        (uptime != null ? Number(uptime).toFixed(1) + '%' : '--') +
                    '</span></div>' +
                    '<div class="service-metric">Latency <span class="service-metric-value">' +
                        (latency != null ? Number(latency).toFixed(0) + 'ms' : '--') +
                    '</span></div>' +
                '</div>' +
                '<div class="service-uptime-bar"><div class="service-uptime-fill" style="width:' +
                    (uptime || 0) + '%"></div></div>';
            el.servicesGrid.appendChild(card);
        });
    }

    // ======================================================================
    // Overview — Gauges
    // ======================================================================
    // ── System Resources: 14 host gauges (2 x 7), data-driven ──────────────
    // Each def: f(host)->fraction[0,1], t(host)->value text, c(host)->color.
    // drawGauge is unchanged: bounded metrics (%) are true rings; counts/load
    // are normalized against soft caps and colored by absolute thresholds.
    function gc3(v, amber, red) { return v > red ? '#ff4757' : v > amber ? '#ff9800' : '#00d26a'; }
    function nconn(h, k) { return (h.net_connections || {})[k] || 0; }
    function busiestDisk(h) {
        var m = 0, name = '';
        (h.disks || []).forEach(function (d) { if ((d.use_percent || 0) > m) { m = d.use_percent; name = d.mount; } });
        return { pct: m, mount: name };
    }
    function rootDiskPct(h) {
        var r = (h.disks || []).filter(function (d) { return d.mount === '/'; })[0];
        return r ? (r.use_percent || 0) : 0;
    }
    // Aggregate disk usage across all of a host's mounts.
    function diskAgg(h) { var u = 0, t = 0; (h.disks || []).forEach(function (d) { u += d.used_bytes || 0; t += d.size_bytes || 0; }); return { used: u, total: t }; }
    // Healthy / total across the kingdom services (global, not host-scoped).
    function svcCounts() {
        var s = state.services, v = [];
        if (Array.isArray(s)) v = s; else if (s && typeof s === 'object') v = Object.keys(s).map(function (k) { return s[k]; });
        return { up: v.filter(function (x) { return x && x.status === 'healthy'; }).length, total: v.length };
    }
    function upShort(s) {
        s = s || 0;
        if (s >= 86400) return Math.floor(s / 86400) + 'd';
        if (s >= 3600) return Math.floor(s / 3600) + 'h';
        return Math.floor(s / 60) + 'm';
    }
    var GAUGE_DEFS = [
        { id: 'cpu',      label: 'CPU',        f: function (h) { return (h.cpu_percent || 0) / 100; },    t: function (h) { return Math.round(h.cpu_percent || 0) + '%'; },    c: function (h) { return gaugeColor(h.cpu_percent || 0); } },
        { id: 'mem',      label: 'Memory',     f: function (h) { return (h.memory_percent || 0) / 100; }, t: function (h) { return Math.round(h.memory_percent || 0) + '%'; }, c: function (h) { return gaugeColor(h.memory_percent || 0); } },
        { id: 'swap',     label: 'Swap',       f: function (h) { return (h.swap_percent || 0) / 100; },   t: function (h) { return h.swap_total ? Math.round(h.swap_percent || 0) + '%' : '—'; }, c: function (h) { return h.swap_total ? gaugeColor(h.swap_percent || 0) : '#30363d'; } },
        { id: 'flows',    label: 'Active Flows', f: function () { return Math.min((state.flows || []).length / 200, 1); }, t: function () { return state.flowError ? '--' : formatNumber((state.flows || []).length); }, c: function () { return '#4a9eff'; } },
        { id: 'services', label: 'Services Up',   f: function () { var v = svcCounts(); return v.total ? v.up / v.total : 0; }, t: function () { var v = svcCounts(); return v.up + '/' + v.total; }, c: function () { var v = svcCounts(); return v.total === 0 ? '#30363d' : v.up === v.total ? '#00d26a' : (v.up / v.total) >= 0.75 ? '#ffd700' : '#ff4757'; } },
        { id: 'storage',  label: 'Storage',       f: function (h) { var t = diskAgg(h); return t.total ? t.used / t.total : 0; }, t: function (h) { var t = diskAgg(h); return t.total ? Math.round(t.used / t.total * 100) + '%' : '--'; }, c: function (h) { var t = diskAgg(h); return gaugeColor(t.total ? t.used / t.total * 100 : 0); } },
        { id: 'diskroot', label: 'Disk /',     f: function (h) { return rootDiskPct(h) / 100; },          t: function (h) { return Math.round(rootDiskPct(h)) + '%'; },        c: function (h) { return gaugeColor(rootDiskPct(h)); } },
        { id: 'diskbusy', label: 'Disk busy',  f: function (h) { return busiestDisk(h).pct / 100; },      t: function (h) { return Math.round(busiestDisk(h).pct) + '%'; },    c: function (h) { return gaugeColor(busiestDisk(h).pct); } },
        { id: 'procs',    label: 'Processes',  f: function (h) { return Math.min((h.process_total || 0) / 1024, 1); }, t: function (h) { return formatNumber(h.process_total || 0); }, c: function (h) { return gc3(h.process_total || 0, 700, 950); } },
        { id: 'zombie',   label: 'Zombies',    f: function (h) { return Math.min((h.process_zombie || 0) / 16, 1); }, t: function (h) { return '' + (h.process_zombie || 0); }, c: function (h) { return (h.process_zombie || 0) > 0 ? '#ff4757' : '#00d26a'; } },
        { id: 'estab',    label: 'Est Conn',   f: function (h) { return Math.min(nconn(h, 'established') / 1000, 1); }, t: function (h) { return formatNumber(nconn(h, 'established')); }, c: function () { return '#4a9eff'; } },
        { id: 'timew',    label: 'TIME_WAIT',  f: function (h) { return Math.min(nconn(h, 'time_wait') / 2000, 1); },  t: function (h) { return formatNumber(nconn(h, 'time_wait')); },  c: function (h) { return gc3(nconn(h, 'time_wait'), 1500, 1900); } },
        { id: 'closew',   label: 'CLOSE_WAIT', f: function (h) { return Math.min(nconn(h, 'close_wait') / 200, 1); },  t: function (h) { return formatNumber(nconn(h, 'close_wait')); },  c: function (h) { return gc3(nconn(h, 'close_wait'), 10, 50); } },
        { id: 'uptime',   label: 'Uptime',     f: function (h) { return Math.min((h.uptime_seconds || 0) / (30 * 86400), 1); }, t: function (h) { return upShort(h.uptime_seconds); }, c: function () { return '#4a9eff'; } }
    ];

    function buildGauges() {
        var c = document.getElementById('gauges-container');
        if (!c) return;
        c.innerHTML = '';
        GAUGE_DEFS.forEach(function (g) {
            var w = document.createElement('div');
            w.className = 'gauge-wrapper';
            w.innerHTML = '<canvas id="gauge-' + g.id + '" width="120" height="120"></canvas>' +
                '<div class="gauge-label">' + g.label + '</div>' +
                '<div class="gauge-value" id="gval-' + g.id + '">--</div>';
            c.appendChild(w);
            g._c = w.querySelector('canvas');
            g._v = w.querySelector('.gauge-value');
        });
    }

    function updateGauges() {
        var h = state.selectedHostData;
        GAUGE_DEFS.forEach(function (g) {
            if (!g._c) return;
            if (!h) { drawGauge(g._c, 0, '#30363d'); setText(g._v, '--'); return; }
            var frac = g.f(h);
            frac = Math.max(0, Math.min(isFinite(frac) ? frac : 0, 1));
            drawGauge(g._c, frac, g.c(h));
            setText(g._v, g.t(h));
        });
    }

    // Render a canvas at its CSS display size x devicePixelRatio so it stays
    // crisp on hi-DPI and when CSS upscales the backing store. Returns the 2d
    // context (scaled to CSS pixels) plus the CSS width/height to draw against.
    function fitCanvas(canvas) {
        var dpr = window.devicePixelRatio || 1;
        var w = canvas.offsetWidth || canvas.width;
        var h = canvas.offsetHeight || canvas.height;
        var bw = Math.round(w * dpr), bh = Math.round(h * dpr);
        if (canvas.width !== bw) canvas.width = bw;
        if (canvas.height !== bh) canvas.height = bh;
        var ctx = canvas.getContext('2d');
        ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
        return { ctx: ctx, w: w, h: h };
    }

    function drawGauge(canvas, fraction, color) {
        if (!canvas) return;
        var _c = fitCanvas(canvas);
        var ctx = _c.ctx, w = _c.w, h = _c.h;
        var cx = w / 2, cy = h / 2, r = Math.min(w, h) / 2 - 10;
        var startA = 0.75 * Math.PI, endA = 2.25 * Math.PI;
        ctx.clearRect(0, 0, w, h);
        ctx.beginPath(); ctx.arc(cx, cy, r, startA, endA);
        ctx.strokeStyle = '#1e2746'; ctx.lineWidth = 8; ctx.lineCap = 'round'; ctx.stroke();
        var valA = startA + (endA - startA) * Math.max(0, Math.min(1, fraction));
        ctx.beginPath(); ctx.arc(cx, cy, r, startA, valA);
        ctx.strokeStyle = color; ctx.lineWidth = 8; ctx.lineCap = 'round'; ctx.stroke();
    }

    // Percentage-gauge color scale: 0-25 green, 26-50 yellow, 51-75 orange, 76-100 red.
    function gaugeColor(pct) {
        if (pct > 75) return '#ff4757'; // red
        if (pct > 50) return '#ff9800'; // orange
        if (pct > 25) return '#ffd700'; // yellow
        return '#00d26a';               // green
    }

    // ── Latency SLO thresholds + colors ────────────────────────────────────
    // Per-op [warn, crit] p99 in ms; "over SLO" = p99 >= crit.
    var LAT_SLO = { tcp_connect: [50, 200], tcp_accept: [20, 100], tcp_send: [10, 50], tcp_recv: [10, 50] };
    function latSLO(op) { return LAT_SLO[op] || [50, 200]; }
    function latColor(op, ms) { var s = latSLO(op); return ms >= s[1] ? '#ff4757' : ms >= s[0] ? '#ff9800' : ms >= s[0] / 2 ? '#ffd700' : '#00d26a'; }
    // Generic (op-less) latency health color for global figures.
    function latencyHealthColor(ms) { return ms >= 200 ? '#ff4757' : ms >= 50 ? '#ff9800' : ms >= 10 ? '#ffd700' : '#00d26a'; }
    // A latency, in the unit a person reads it in: an accept takes 2 µs, which
    // is no "0.00ms". gap stands between the number and its unit.
    function fmtLatency(ms, gap) {
        ms = ms > 0 ? ms : 0;
        gap = gap || '';
        var us = ms * 1000;
        if (us >= 999.5 || ms === 0) return ms.toFixed(2) + gap + 'ms';
        if (us < 0.05) return '<0.1' + gap + 'µs';
        return us.toFixed(us >= 9.95 ? 0 : 1) + gap + 'µs';
    }
    // The same on an axis, where the room is 40 pixels.
    function axisLatency(ms) { return ms === 0 ? '0' : ms >= 9999.5 ? (ms / 1000).toFixed(0) + 's' : ms >= 9.995 ? ms.toFixed(0) + 'ms' : fmtLatency(ms); }
    var OP_COLORS = { tcp_connect: '#4a9eff', tcp_accept: '#a78bfa', tcp_send: '#4ade80', tcp_recv: '#fbbf24' };
    function opColor(n) { return OP_COLORS[n] || '#888888'; }

    // ======================================================================
    // Flow Graph — Canvas (real eBPF data from /api/v1/flows)
    // ======================================================================
    var STATE_COLORS = {
        established: '#4a7a4a', syn_sent: '#3a5a8a', syn_recv: '#3a5a8a', syn_received: '#3a5a8a',
        fin_wait1: '#7a6a3a', fin_wait2: '#7a6a3a', close_wait: '#7a5a3a',
        last_ack: '#7a5a3a', time_wait: '#555', closing: '#7a3a3a', closed: '#6c757d'
    };
    function stateColor(s) { return STATE_COLORS[s] || '#4ecdc4'; }
    // Names come with the flows (ADR-161); an address or a port without one
    // is shown as it is.
    var UNKNOWN_NAME = { name: 'unknown', kind: 'unknown', source: '' };
    function endpointName(ip) {
        var names = state.flowNames;
        return Object.prototype.hasOwnProperty.call(names, ip) ? names[ip] : UNKNOWN_NAME;
    }
    function portName(p) {
        var names = state.flowPortNames;
        return Object.prototype.hasOwnProperty.call(names, p) ? String(names[p]) : '';
    }

    // Extract flow key fields (handles nested API format)
    function fk(f) {
        var k = f.key || {};
        return {
            src: k.src_addr || f.src_ip || f.source || '',
            dst: k.dst_addr || f.dst_ip || f.destination || '',
            sp: k.src_port || f.src_port || 0,
            dp: k.dst_port || f.dst_port || 0,
            proto: k.protocol || f.protocol || 6
        };
    }
    function fBytes(f) { return (f.bytes_in || 0) + (f.bytes_out || 0) + (f.bytes || 0); }
    function fPkts(f) { return (f.packets_in || 0) + (f.packets_out || 0) + (f.packets || 0); }

    function buildFlowNodes(flows) {
        // Group by host IP (not port) for meaningful topology
        var nodeMap = Object.create(null);
        var node = function(ip) {
            if (!nodeMap[ip]) {
                var n = endpointName(ip);
                nodeMap[ip] = { id: ip, label: n.kind === 'unknown' ? ip : n.name, kind: n.kind, source: n.source, conns: 0, bytes: 0, established: false };
            }
            return nodeMap[ip];
        };
        flows.forEach(function(f) {
            var k = fk(f);
            [k.src, k.dst].forEach(function(ip) {
                if (!ip) return;
                var n = node(ip);
                n.conns++;
                n.bytes += fBytes(f);
                if (f.state === 'established') n.established = true;
            });
        });
        // A node whose connections ended stays, faint, for FLOW_LINGER_MS: a
        // connection that comes and goes every few seconds does not move the
        // rest of the picture each time. It keeps the name it had.
        var now = Date.now(), seen = state.flowSeen;
        Object.keys(seen).forEach(function(ip) {
            if (nodeMap[ip]) return;
            if (now - seen[ip].at > FLOW_LINGER_MS) { delete seen[ip]; return; }
            var was = seen[ip].node;
            nodeMap[ip] = { id: ip, label: was.label, kind: was.kind, source: was.source, conns: 0, bytes: 0, established: false, idle: true };
        });
        // Of the addresses no source names, the graph draws those with the most
        // bytes: a scan brings hundreds, and they would leave no room for a name.
        var all = Object.values(nodeMap), nameless = all.filter(function(n) { return n.kind === 'unknown'; });
        nameless.sort(function(a, b) { return b.bytes - a.bytes || (a.id < b.id ? -1 : 1); });
        var left = Object.create(null);
        nameless.slice(MAX_NAMELESS).forEach(function(n) { left[n.id] = true; });
        state.flowNodes = all.filter(function(n) { return !left[n.id]; });
        state.flowNodesLeft = nameless.length > MAX_NAMELESS ? nameless.length - MAX_NAMELESS : 0;
        // Only a node that was drawn lingers: an address of a scan does not.
        state.flowNodes.forEach(function(n) { if (!n.idle) seen[n.id] = { at: now, node: n }; });
    }
    var MAX_NAMELESS = 24, FLOW_LINGER_MS = 30000;

    // Where each node goes: hosts on the left, everything unnamed in the
    // middle, containers and services on the right; each side sorted by name
    // and evenly spaced. A side takes as many columns as it needs, and more of
    // them, each with fewer nodes, while a column keeps room for its names.
    // All columns are equally wide: one unnamed address does not take the
    // place of twenty containers.
    function layoutFlowNodes(nodes, W, H) {
        var pos = Object.create(null), top = 34, bottom = 44, minGap = 46, minWidth = 190, edge = 0.01;
        var sides = { left: [], middle: [], right: [] }, names = Object.keys(sides);
        nodes.forEach(function(n) { sides[n.kind === 'host' ? 'left' : n.kind === 'unknown' ? 'middle' : 'right'].push(n); });
        var most = Math.max(1, Math.floor((H - top - bottom) / minGap)), per = Math.min(5, most);
        var total = function() { return names.reduce(function(sum, side) { return sum + Math.ceil(sides[side].length / per); }, 0); };
        while (per < most && W * (1 - 2 * edge) / total() < minWidth) per++;
        var w = W * (1 - 2 * edge) / Math.max(1, total()), gap = w, cols = []; // from left to right
        names.forEach(function(side) {
            var list = sides[side].sort(function(a, b) { return a.label < b.label ? -1 : a.label > b.label ? 1 : a.id < b.id ? -1 : 1; });
            if (!list.length) return;
            var columns = Math.ceil(list.length / per), rows = Math.ceil(list.length / columns), step = (H - top - bottom) / rows;
            gap = Math.min(gap, step);
            // Where there is room, the node and the two lines beneath it stand
            // in the middle of their place together, and the edges that pass
            // between two rows do not run through a name.
            var first = cols.length, lift = step >= 80 ? 12 : 0;
            for (var c = 0; c < columns; c++) cols.push({ x: W * edge + w * (cols.length + 0.5), w: w, top: top, step: step, rows: rows, lift: lift });
            list.forEach(function(n, i) {
                var col = first + Math.floor(i / rows);
                pos[n.id] = { x: cols[col].x, y: top + step * (i % rows + 0.5) - lift, w: w, col: col };
            });
        });
        return { pos: pos, cols: cols, radius: Math.max(1, Math.min(20, gap * 0.32)) };
    }

    // As much of text as w pixels hold; a monospace character is 0.6 of its
    // font's size wide. What is left out is the middle: names that differ,
    // differ at an end.
    function fitText(text, w, size) {
        var chars = Math.floor(w / (size * 0.6)) - 1;
        if (text.length <= chars) return text;
        if (chars < 4) return '';
        var head = Math.ceil((chars - 1) / 2);
        return text.slice(0, head) + '\u2026' + text.slice(text.length - (chars - 1 - head));
    }

    // What most containers' names begin with ("unheaded-"), or "": where the
    // room is small, the names go without it.
    function sharedPrefix(nodes) {
        var count = Object.create(null), named = 0, best = '';
        nodes.forEach(function(n) {
            if (n.kind !== 'container' && n.kind !== 'service') return;
            named++;
            var m = /^[^-_.]+[-_.](?=.)/.exec(n.label);
            if (m) { count[m[0]] = (count[m[0]] || 0) + 1; if (!best || count[m[0]] > count[best]) best = m[0]; }
        });
        return best && count[best] > 1 && count[best] * 2 > named ? best : '';
    }
    // Not where the rest is another one's name: "unheaded-east" is not "east".
    function nodeLabel(n, w, size, prefix) {
        var rest = prefix && n.label.indexOf(prefix) === 0 ? n.label.slice(prefix.length) : '';
        var known = Object.keys(state.flowNames).map(function(ip) { return endpointName(ip).name; }).concat((state.hosts || []).map(function(h) { return h.id; }));
        var taken = rest && known.some(function(name) { return String(name).toLowerCase() === rest.toLowerCase(); });
        return fitText(rest && !taken && n.label.length * size * 0.6 > w - size * 0.6 ? rest : n.label, w, size);
    }

    // The ways of the edges, as points, in the order given. A line over a third
    // node reads as a connection to it, so an edge keeps to where no node can
    // be: the gutters between the columns, and the channels between the rows
    // of a column it has to cross. Two edges on one line read as a connection
    // between strangers, so each stretch of an edge takes a track that no
    // other has there: the plain one if it is free, else the next beside it.
    function routeEdges(layout, edges) {
        var cols = layout.cols, r = layout.radius, taken = { across: [], down: [] };
        // The first track that is free from lo to hi; when none is, the one
        // with the fewest others. ats are the plain tracks, the best first;
        // the others lie step apart to either side of them, up to room.
        var take = function(kind, ats, room, step, lo, hi) {
            var near = taken[kind].filter(function(t) { return t.lo < hi + 6 && t.hi > lo - 6; });
            var best = ats[0], fewest = Infinity;
            ats.forEach(function(at) {
                for (var d = 0; d <= room + 0.01 && fewest > 0; d += step) {
                    [at + d, at - d].forEach(function(track) {
                        var n = fewest > 0 ? near.filter(function(t) { return Math.abs(t.at - track) < step - 0.1; }).length : Infinity;
                        if (n < fewest) { fewest = n; best = track; }
                    });
                }
            });
            taken[kind].push({ at: best, lo: lo, hi: hi });
            return best;
        };
        var start = function(c) { return r + Math.min(10, (c.w / 2 - r) / 2); };
        // Which side of its first node an edge leaves from, and which side of
        // its last one it comes to.
        var sides = function(p1, p2) {
            var dir = p1.col < p2.col ? 1 : p1.col > p2.col ? -1 : p1.col > 0 && p1.col === cols.length - 1 ? -1 : 1;
            return [dir, p1.col === p2.col ? dir : -dir];
        };
        // How many edges end at one height in one gutter, at the nodes on
        // either side of it: they share the node's height between them. And how
        // many cross each column.
        var ends = Object.create(null), crossing = cols.map(function() { return 0; });
        var place = function(p, side) { return (side > 0 ? p.col : p.col - 1) + ' ' + Math.round(p.y); };
        edges.forEach(function(e) {
            var p1 = layout.pos[e.src], p2 = layout.pos[e.dst], side = sides(p1, p2);
            [place(p1, side[0]), place(p2, side[1])].forEach(function(at) { ends[at] = (ends[at] || 0) + 1; });
            for (var k = Math.min(p1.col, p2.col) + 1; k < Math.max(p1.col, p2.col); k++) crossing[k]++;
        });
        // How far a channel reaches to either side of the line between two rows.
        var reach = function(c) { return c.lift ? Math.max(7, Math.min(24, c.step / 2 - r - 24)) : Math.max(0, Math.min(16, c.step / 2 - r - 4)); };
        // The channels of neighbouring columns meet in the gutter between, so
        // the tracks must do for both: so many to either side of each line.
        var apart = cols.map(function(c, k) {
            var wanted = (crossing[k - 1] || 0) + crossing[k] + (crossing[k + 1] || 0);
            return Math.min(5, reach(c) / Math.max(1, Math.ceil((wanted / (c.rows + 1) - 1) / 2))) || 5;
        });
        return edges.map(function(e) {
            var p1 = layout.pos[e.src], p2 = layout.pos[e.dst], dir = sides(p1, p2)[0], back = sides(p1, p2)[1];
            var c1 = cols[p1.col], c2 = cols[p2.col], half = c1.w / 2, room = Math.max(0, Math.min(60, half - start(c1) - 4));
            // The gutter beside column c. At the picture's edge there is only
            // the column's own half of one.
            var gutter = function(c, side) {
                var outer = c === (side < 0 ? cols[0] : cols[cols.length - 1]);
                return { x: c.x + side * (half - (outer ? room / 2 : 0)), room: outer ? room / 2 : room };
            };
            var g1 = gutter(c1, dir), g2 = gutter(c2, back), from = p1.x + dir * start(c1), to = p2.x + back * start(c2);
            var stepAt = function(p, side) { return Math.max(1, Math.min(5, 2 * r * 0.8 / ends[place(p, side)])); };
            var end = function(p, x, g, side) {
                var far = g.x + (g.x > x ? g.room : -g.room);
                return take('across', [p.y], r * 0.8, stepAt(p, side), Math.min(x, far), Math.max(x, far));
            };
            // Two nodes that face each other across one gutter: a straight line.
            if (Math.abs(p1.col - p2.col) === 1 && Math.abs(p1.y - p2.y) < 1) {
                var y = take('across', [p1.y], r * 0.8, stepAt(p1, dir), Math.min(from, to), Math.max(from, to));
                return [{ x: from, y: y }, { x: to, y: y }];
            }
            var y1 = end(p1, from, g1, dir), y2 = end(p2, to, g2, back);
            var points = [{ x: from, y: y1 }], last = y1;
            var down = function(g, y) {
                var x = take('down', [g.x], g.room, 5, Math.min(last, y), Math.max(last, y));
                points.push({ x: x, y: last }, { x: x, y: y });
                last = y;
            };
            for (var k = p1.col + dir; p1.col !== p2.col && k !== p2.col; k += dir) {
                var c = cols[k], straight = y1 + (y2 - y1) * (c.x - p1.x) / (p2.x - p1.x);
                var channels = [];
                for (var row = 0; row <= c.rows; row++) channels.push(c.top + c.step * row);
                channels.sort(function(a, b) { return Math.abs(a - straight) - Math.abs(b - straight) || a - b; });
                down(gutter(c, -dir), take('across', channels, reach(c), apart[k], c.x - half - room, c.x + half + room));
            }
            down(g2, y2);
            points.push({ x: to, y: y2 });
            return points;
        });
    }

    // The node under a point of the picture on screen, or null.
    function flowNodeAt(x, y) {
        var shown = state.flowShown;
        if (!shown || shown.empty) return null;
        return shown.nodes.filter(function(n) {
            return !n.leaving && Math.hypot(n.x - x, n.y - y) <= n.r + 6;
        })[0] || null;
    }

    // The canvas holds the screen's pixels, not the page's: on a screen with
    // two to a page pixel, names and lines are as sharp as the page's text.
    // Everything is drawn in page pixels (state.flowSize).
    function resizeFlowCanvas() {
        var canvas = el.flowCanvas;
        if (!canvas) return;
        var wrapper = canvas.parentElement, dpr = window.devicePixelRatio || 1;
        var w = (wrapper && wrapper.clientWidth) || 1200, h = (wrapper && wrapper.clientHeight) || 600;
        canvas.style.width = w + 'px';
        canvas.style.height = h + 'px';
        canvas.width = Math.round(w * dpr);
        canvas.height = Math.round(h * dpr);
        state.flowSize = { w: w, h: h, dpr: dpr };
        canvas.title = '';
        canvas.onmousemove = function(e) {
            state.flowPointer = { x: e.offsetX, y: e.offsetY };
            if (rehoverFlows()) repaintFlows();
        };
        canvas.onmouseleave = function() {
            state.flowPointer = null;
            if (rehoverFlows()) repaintFlows();
        };
        canvas.onclick = function(e) {
            var n = flowNodeAt(e.offsetX, e.offsetY);
            pinFlowNode(n && n.id !== state.flowPin ? n.id : null);
        };
        state.flowShown = null; // a new size is drawn at once, without a glide
        renderFlowGraph();
    }

    // What the graph shows, worked out once a refresh: where each node and
    // edge is and what is written where. Painting it (paintFlowScene) and
    // gliding to it (glideFlows) work out nothing.
    function flowScene(W, H) {
        var nodes = state.flowNodes;
        var flows = state.flowsShown || [];
        if (nodes.length === 0) {
            return { empty: state.flowError || 'Waiting for eBPF flow data...', nodes: [], edges: [] };
        }

        // Aggregate edges by host-pair + destination port
        var edges = Object.create(null);
        flows.forEach(function(f) {
            var k = fk(f);
            var ek = k.src + '->' + k.dst + ':' + k.dp;
            if (!edges[ek]) edges[ek] = { src: k.src, dst: k.dst, port: k.dp, count: 0, bytes: 0, pkts: 0, states: {} };
            var e = edges[ek];
            e.count++;
            e.bytes += fBytes(f);
            e.pkts += fPkts(f);
            e.states[f.state || 'unknown'] = (e.states[f.state || 'unknown'] || 0) + 1;
        });
        Object.keys(edges).forEach(function(k) { edges[k].key = k; });
        var edgeArr = Object.values(edges).sort(function(a, b) { return b.bytes - a.bytes || (a.key < b.key ? -1 : 1); });
        var maxEdgeBytes = Math.max(1, edgeArr.length > 0 ? edgeArr[0].bytes : 1);

        var layout = layoutFlowNodes(nodes, W, H);
        var pos = layout.pos, nodeR = layout.radius, prefix = sharedPrefix(nodes);

        // Draw the edges with the most bytes. Those that were there before are
        // routed first and in the same order, so that no line moves because
        // another one grew, and few do because one came or went.
        var shown = edgeArr.filter(function(e) { return pos[e.src] && pos[e.dst]; }).slice(0, 30), before = state.flowRouted || [];
        var rank = function(e) { var i = before.indexOf(e.key); return i < 0 ? before.length : i; };
        shown.sort(function(a, b) { return rank(a) - rank(b) || (a.key < b.key ? -1 : 1); });
        state.flowRouted = shown.map(function(e) { return e.key; });
        var paths = routeEdges(layout, shown), labels = []; // what is written already: the nodes and their two lines first
        nodes.forEach(function(n) {
            var p = pos[n.id], half = Math.min(p.w / 2, Math.max(n.label.length * 3.6, 90));
            labels.push({ x: p.x, y: p.y, half: nodeR + 3, high: nodeR + 8 }, { x: p.x, y: p.y + nodeR + 12, half: half, high: 11 }, { x: p.x, y: p.y + nodeR + 24, half: half, high: 11 });
        });
        var sceneEdges = shown.map(function(e, nth) {
            // Dominant state
            var domState = '', domCount = 0;
            for (var s in e.states) { if (e.states[s] > domCount) { domState = s; domCount = e.states[s]; } }
            var path = paths[nth];

            // Its label goes to its longest stretch, or to the next one, where
            // nothing else is written: in the middle, or beside it. With no
            // such place it stays out (the table has the port).
            var text = ':' + (portName(e.port) || e.port) + ' (' + e.count + ')', half = text.length * 3 + 3;
            var spot = path.slice(1).map(function(p, i) {
                return { a: path[i], b: p, d: Math.hypot(p.x - path[i].x, p.y - path[i].y) };
            }).sort(function(a, b) { return b.d - a.d; }).reduce(function(all, s) {
                return all.concat([0.5, 0.25, 0.75, 0.375, 0.625].map(function(f) {
                    return { x: s.a.x + (s.b.x - s.a.x) * f, y: s.a.y + (s.b.y - s.a.y) * f - 5 };
                }));
            }, []).filter(function(s) {
                return s.x - half > 0 && s.x + half < W && s.y > 8 &&
                    labels.every(function(l) { return Math.abs(l.x - s.x) > l.half + half || Math.abs(l.y - s.y) > l.high; });
            })[0] || null;
            if (spot) labels.push({ x: spot.x, y: spot.y, half: half, high: 11 });
            return {
                key: e.key, src: e.src, dst: e.dst, path: path, color: stateColor(domState),
                active: domState === 'established' || domState === 'syn_sent' || domState === 'syn_recv' || domState === 'syn_received',
                thick: 1 + 3 * (e.bytes / maxEdgeBytes), text: text, spot: spot, alpha: 1, textAlpha: 1
            };
        });
        var sceneNodes = nodes.map(function(n) {
            var p = pos[n.id], small = nodeR < 14;
            return {
                id: n.id, label: n.label, kind: n.kind, source: n.source || '', conns: n.conns, bytes: n.bytes,
                established: n.established, idle: !!n.idle, x: p.x, y: p.y, r: nodeR, w: p.w, small: small,
                name: nodeLabel(n, p.w, small ? 9 : 12, prefix),
                sub: small ? '' : fitText((n.label === n.id ? '' : n.id + ' | ') + (n.idle ? 'no connection now' : n.conns + ' flows | ' + formatBytes(n.bytes)), p.w, 9),
                alpha: n.idle ? 0.45 : 1
            };
        });
        return {
            nodes: sceneNodes, edges: sceneEdges,
            footer: 'source: ' + state.flowSource + ' | ' + flows.length + ' active flows' +
                (state.flowNodesLeft ? ' | ' + state.flowNodesLeft + ' more addresses without a name are not drawn' : '') +
                (state.flowPaused ? ' | paused at ' + state.flowPausedAt : '')
        };
    }

    // A new picture glides from the one on screen (FLOW_GLIDE_MS): a node that
    // stays moves to its new place, one that comes or goes fades, and so does
    // an edge that takes another way. With reduced motion asked for, or for
    // the first picture and a new size, it is drawn at once.
    var FLOW_GLIDE_MS = 300;
    function renderFlowGraph() {
        if (!el.flowCanvas) return;
        if (!state.flowSize) { resizeFlowCanvas(); return; }
        var target = flowScene(state.flowSize.w, state.flowSize.h), from = state.flowShown;
        var still = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        state.flowTarget = target;
        if (!from || still || from.empty || target.empty) {
            state.flowFrom = null;
            showFlowFrame(target);
            return;
        }
        state.flowFrom = from;
        state.flowGlideStart = null;
        if (!state.flowGliding) { state.flowGliding = true; window.requestAnimationFrame(glideFlows); }
    }
    function glideFlows(ts) {
        if (!state.flowFrom || state.activePage !== 'flows') { state.flowGliding = false; return; }
        if (state.flowGlideStart == null) state.flowGlideStart = ts;
        var p = Math.min(1, Math.max(0, (ts - state.flowGlideStart) / FLOW_GLIDE_MS));
        if (p < 1) {
            showFlowFrame(blendScenes(state.flowFrom, state.flowTarget, p * p * (3 - 2 * p)));
            window.requestAnimationFrame(glideFlows);
        } else {
            state.flowFrom = null;
            state.flowGliding = false;
            showFlowFrame(state.flowTarget);
        }
    }
    function showFlowFrame(scene) {
        state.flowShown = scene;
        if (scene === state.flowTarget) rehoverFlows(); // what is under a pointer that stayed still
        paintFlowScene(scene);
    }
    // The node under the pointer, from the picture on screen; true when that
    // changed.
    function rehoverFlows() {
        var p = state.flowPointer, n = p ? flowNodeAt(p.x, p.y) : null, id = n ? n.id : null;
        if (el.flowCanvas) el.flowCanvas.style.cursor = n ? 'pointer' : '';
        if (id === (state.flowHover || null)) return false;
        state.flowHover = id;
        return true;
    }
    // A hover or a click changes only the light: the picture is painted again
    // as it is. While it glides, the next frame does it.
    function repaintFlows() {
        if (state.flowShown && !state.flowGliding) paintFlowScene(state.flowShown);
    }

    // The picture p of the way from a to b (0 <= p <= 1). What is leaving in
    // a keeps leaving; a key of b that a has (not leaving) is the same thing.
    function blendScenes(a, b, p) {
        var mix = function(u, v) { return u + (v - u) * p; };
        var was = function(list, id) {
            var at = Object.create(null);
            list.forEach(function(x) { if (!x.leaving) at[x[id]] = x; });
            return at;
        };
        var going = function(x) { return Object.assign({}, x, { alpha: x.alpha * (1 - p), textAlpha: (x.textAlpha || 0) * Math.max(0, 1 - p / 0.4), leaving: true }); };
        var nodesA = was(a.nodes, 'id'), nodesB = was(b.nodes, 'id'), edgesA = was(a.edges, 'key'), edgesB = was(b.edges, 'key');
        var nodes = [], edges = [];
        a.nodes.forEach(function(n) { if (n.leaving || !nodesB[n.id]) nodes.push(going(n)); });
        b.nodes.forEach(function(n) {
            var o = nodesA[n.id];
            nodes.push(o ? Object.assign({}, n, { x: mix(o.x, n.x), y: mix(o.y, n.y), r: mix(o.r, n.r), alpha: mix(o.alpha, n.alpha) })
                : Object.assign({}, n, { alpha: n.alpha * p }));
        });
        a.edges.forEach(function(e) {
            var t = !e.leaving && edgesB[e.key];
            if (!t || t.path.length !== e.path.length) edges.push(going(e));
        });
        // The edge's label comes when it is nearly there.
        var late = Math.max(0, (p - 0.6) / 0.4);
        b.edges.forEach(function(e) {
            var o = edgesA[e.key];
            if (o && o.path.length === e.path.length) {
                // A label in the same place as before stays; one that moves
                // comes again when its line is nearly there.
                var stays = o.spot && e.spot && Math.abs(o.spot.x - e.spot.x) < 0.5 && Math.abs(o.spot.y - e.spot.y) < 0.5;
                edges.push(Object.assign({}, e, {
                    path: e.path.map(function(q, i) { return { x: mix(o.path[i].x, q.x), y: mix(o.path[i].y, q.y) }; }),
                    thick: mix(o.thick, e.thick), alpha: mix(o.alpha, e.alpha),
                    textAlpha: stays ? mix(o.textAlpha || 0, 1) : late
                }));
            } else {
                edges.push(Object.assign({}, e, { alpha: e.alpha * p, textAlpha: late }));
            }
        });
        return {
            nodes: nodes.filter(function(n) { return n.alpha > 0.01; }),
            edges: edges.filter(function(e) { return e.alpha > 0.01; }),
            footer: b.footer
        };
    }

    // Which nodes and edges stay lit while one node is hovered or chosen: it,
    // its edges and the nodes at their other ends.
    function flowLight(scene, id) {
        // A node no longer in the picture lights nothing, and dims nothing.
        if (!id || !scene.nodes.some(function(n) { return n.id === id && !n.leaving; })) return null;
        var lit = { nodes: Object.create(null), edges: Object.create(null) };
        lit.nodes[id] = true;
        scene.edges.forEach(function(e) {
            if (e.src === id || e.dst === id) { lit.edges[e.key] = true; lit.nodes[e.src] = lit.nodes[e.dst] = true; }
        });
        return lit;
    }

    function paintFlowScene(scene) {
        var canvas = el.flowCanvas, size = state.flowSize;
        if (!canvas || !size) return;
        var ctx = canvas.getContext('2d'), W = size.w, H = size.h;
        ctx.setTransform(size.dpr, 0, 0, size.dpr, 0, 0);
        ctx.clearRect(0, 0, W, H);
        if (scene.empty) {
            ctx.fillStyle = '#6c757d'; ctx.font = '14px monospace';
            ctx.textAlign = 'center';
            ctx.fillText(scene.empty, W / 2, H / 2);
            ctx.font = '11px monospace'; ctx.fillStyle = '#555';
            ctx.fillText('trace-collector -> wotan -> dashboard-backend', W / 2, H / 2 + 24);
            return;
        }
        var lit = flowLight(scene, state.flowHover || state.flowPin);
        var dim = function(on) { return lit && !on ? 0.12 : 1; };

        scene.edges.forEach(function(e) {
            var a = e.alpha * dim(lit && lit.edges[e.key]), path = e.path;
            if (a <= 0.01) return;
            var last = path[path.length - 1], turn = path[path.length - 2];
            var x2 = last.x, y2 = last.y;

            // Draw line
            ctx.save();
            ctx.beginPath(); ctx.moveTo(path[0].x, path[0].y);
            path.slice(1).forEach(function(p) { ctx.lineTo(p.x, p.y); });
            ctx.strokeStyle = e.color;
            ctx.lineWidth = e.thick;
            ctx.lineJoin = 'round';
            ctx.globalAlpha = (e.active ? 0.9 : 0.45) * a;
            if (e.active) ctx.setLineDash([8, 4]);
            ctx.stroke();
            ctx.restore();

            // Arrow
            var aLen = 8;
            var alen = Math.hypot(x2 - turn.x, y2 - turn.y) || 1;
            var ax = (x2 - turn.x) / alen, ay = (y2 - turn.y) / alen, nx = -ay, ny = ax;
            ctx.save();
            ctx.beginPath();
            ctx.moveTo(x2, y2);
            ctx.lineTo(x2 - aLen * ax + aLen * 0.4 * nx, y2 - aLen * ay + aLen * 0.4 * ny);
            ctx.lineTo(x2 - aLen * ax - aLen * 0.4 * nx, y2 - aLen * ay - aLen * 0.4 * ny);
            ctx.closePath();
            ctx.fillStyle = e.color;
            ctx.globalAlpha = (e.active ? 0.9 : 0.5) * a;
            ctx.fill();
            ctx.restore();

            if (!e.spot || e.textAlpha * a <= 0.01) return;
            ctx.save();
            ctx.font = '10px monospace';
            ctx.textAlign = 'center';
            ctx.fillStyle = '#999';
            ctx.globalAlpha = e.textAlpha * a;
            ctx.fillText(e.text, e.spot.x, e.spot.y);
            ctx.restore();
        });

        scene.nodes.forEach(function(n) {
            var a = n.alpha * dim(lit && lit.nodes[n.id]);
            if (a <= 0.01) return;
            ctx.save();
            ctx.globalAlpha = a;

            // Glow for active hosts
            if (n.established) {
                ctx.beginPath(); ctx.arc(n.x, n.y, n.r + 6, 0, 2 * Math.PI);
                ctx.fillStyle = 'rgba(74,122,74,0.15)';
                ctx.fill();
            }

            // Node circle: gold when it is the one chosen
            ctx.beginPath(); ctx.arc(n.x, n.y, n.r, 0, 2 * Math.PI);
            ctx.fillStyle = '#111'; ctx.fill();
            ctx.strokeStyle = n.id === state.flowPin ? '#d4a843' : n.established ? '#4a7a4a' : '#333';
            ctx.lineWidth = n.id === state.flowPin || n.established ? 2.5 : 1.5;
            if (n.idle) ctx.setLineDash([3, 3]);
            ctx.stroke();
            ctx.setLineDash([]);

            // Its name beneath, then its address when that says more.
            // In a narrow pane a line may pass behind it.
            var line = n.small ? 9 : 12;
            var wide = n.name.length * (n.small ? 5.4 : 7.2) + 4;
            ctx.fillStyle = 'rgba(10, 10, 10, 0.75)';
            ctx.fillRect(n.x - wide / 2, n.y + n.r + line - line / 2 - 1, wide, line + 2);
            ctx.fillStyle = '#ddd'; ctx.font = (n.small ? '9px' : 'bold 12px') + ' monospace';
            ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
            ctx.fillText(n.name, n.x, n.y + n.r + line);
            if (n.sub) {
                ctx.fillStyle = '#777'; ctx.font = '9px monospace';
                ctx.fillText(n.sub, n.x, n.y + n.r + 2 * line);
            }
            ctx.restore();
        });

        // Source indicator
        ctx.save();
        ctx.font = '10px monospace'; ctx.fillStyle = '#444'; ctx.textAlign = 'left';
        ctx.fillText(scene.footer, 10, H - 10);
        ctx.restore();

        // What the hovered node is, at once and in full, beside it.
        var hover = state.flowHover && scene.nodes.filter(function(n) { return n.id === state.flowHover && !n.leaving; })[0];
        if (hover) paintFlowTip(ctx, hover, W, H);
    }

    function paintFlowTip(ctx, n, W, H) {
        var said = n.kind === 'unknown' ? 'no source names this address' : n.kind + (n.source ? ', said by ' + n.source : '');
        var tip = [n.label, n.label === n.id ? '' : n.id, said,
            n.idle ? 'no connection now' : n.conns + ' flows | ' + formatBytes(n.bytes),
            n.id === state.flowPin ? 'click: show every connection' : 'click: only its connections'].filter(Boolean);
        var wide = Math.max.apply(null, tip.map(function(t) { return t.length; })) * 6.6 + 16, high = tip.length * 15 + 10;
        var x = n.x + n.r + 12, y = n.y - high / 2;
        if (x + wide > W - 4) x = n.x - n.r - 12 - wide;
        x = Math.max(4, x);
        y = Math.max(4, Math.min(H - high - 4, y));
        ctx.save();
        ctx.fillStyle = 'rgba(17, 17, 17, 0.95)';
        ctx.fillRect(x, y, wide, high);
        ctx.strokeStyle = '#d4a843'; ctx.lineWidth = 1;
        ctx.strokeRect(x + 0.5, y + 0.5, wide - 1, high - 1);
        ctx.font = '11px monospace'; ctx.textAlign = 'left'; ctx.textBaseline = 'middle';
        tip.forEach(function(t, i) {
            ctx.fillStyle = i === 0 ? '#eee' : i === tip.length - 1 ? '#d4a843' : '#aaa';
            ctx.fillText(t, x + 8, y + 12 + i * 15);
        });
        ctx.restore();
    }

    // One node chosen: the table shows only its connections, and the graph
    // lights them. null shows every one again.
    function pinFlowNode(id) {
        state.flowPin = id;
        var box = document.getElementById('flow-filter');
        if (box) {
            box.hidden = !id;
            var n = id && endpointName(id);
            setText(document.getElementById('flow-filter-name'), !id ? '' : n.kind === 'unknown' ? id : n.name + ' (' + id + ')');
        }
        renderFlowTable(null, true);
        repaintFlows();
    }

    // Active Connections: one row a flow, sorted by any column. A string
    // sorts by code unit, so the order is the same in every locale.
    var FLOW_ROWS = 50;
    // Which flow it is: the order among equals, the same at every refresh. The
    // answer's own order is not (a Go map's).
    function flowKey(f) {
        var k = fk(f);
        return [k.src, k.sp, k.dst, k.dp, k.proto].join(' ');
    }
    function endpointKind(ip) {
        var n = endpointName(ip);
        return n.kind === 'unknown' ? 'no source names this address' : n.kind + ', said by ' + n.source;
    }
    function endpointLabel(ip, port) {
        var n = endpointName(ip).name, p = portName(port);
        return p ? n + ' (' + p + ')' : n;
    }
    function flowAge(f) {
        if (!f.last_seen) return '--';
        var s = Math.floor((Date.now() - new Date(f.last_seen).getTime()) / 1000);
        return s < 5 ? 'now' : s < 60 ? s + 's' : Math.floor(s / 60) + 'm';
    }
    function protoName(p) { return p === 6 ? 'TCP' : p === 17 ? 'UDP' : 'P' + p; }
    var FLOW_COLUMNS = [
        { id: 'src', label: 'Source', value: function(f) { return fk(f).src + ':' + fk(f).sp; } },
        { id: 'src_name', label: 'Source name', value: function(f) { return endpointLabel(fk(f).src, fk(f).sp); }, title: function(f) { return endpointKind(fk(f).src); } },
        { id: 'dst', label: 'Destination', value: function(f) { return fk(f).dst + ':' + fk(f).dp; } },
        { id: 'dst_name', label: 'Destination name', value: function(f) { return endpointLabel(fk(f).dst, fk(f).dp); }, title: function(f) { return endpointKind(fk(f).dst); } },
        { id: 'proto', label: 'Protocol', value: function(f) { return protoName(fk(f).proto); } },
        { id: 'packets', label: 'Packets', value: fPkts, text: function(f) { return formatNumber(fPkts(f)); } },
        { id: 'bytes', label: 'Bytes', value: fBytes, text: function(f) { return formatBytes(fBytes(f)); } },
        { id: 'state', label: 'State', value: function(f) { return f.state || 'unknown'; }, color: function(f) { return stateColor(f.state || 'unknown'); } },
        // Ascending is the youngest first.
        { id: 'age', label: 'Age', value: function(f) { return f.last_seen ? -new Date(f.last_seen).getTime() : Infinity; }, text: flowAge }
    ];
    var flowSort = { id: 'bytes', desc: true };
    var flowHeaders = null;

    function buildFlowHeaders() {
        var row = document.getElementById('flow-table-head');
        flowHeaders = FLOW_COLUMNS.map(function(c) {
            var th = document.createElement('th');
            th.scope = 'col';
            var button = document.createElement('button');
            button.type = 'button';
            button.textContent = c.label;
            button.addEventListener('click', function() {
                flowSort = { id: c.id, desc: flowSort.id === c.id && !flowSort.desc };
                renderFlowTable(null, true);
            });
            th.appendChild(button);
            row.appendChild(th);
            return th;
        });
    }

    // The rows are kept and changed in place, so a refresh does not take a
    // selection or the place under the pointer. While the pointer is over
    // the table its rows stay where they are: one whose connection ended is
    // greyed, a new one goes below. A sort by a header, or a node chosen in
    // the graph (force), always puts them in order.
    function renderFlowTable(flows, force) {
        var body = el.flowTableBody;
        if (!body) return;
        if (!flowHeaders) buildFlowHeaders();
        flows = flows || state.flowsShown || [];
        var pin = state.flowPin;
        if (pin) flows = flows.filter(function(f) { var k = fk(f); return k.src === pin || k.dst === pin; });
        var col = FLOW_COLUMNS.filter(function(c) { return c.id === flowSort.id; })[0];
        FLOW_COLUMNS.forEach(function(c, i) {
            flowHeaders[i].setAttribute('aria-sort', c !== col ? 'none' : flowSort.desc ? 'descending' : 'ascending');
        });
        var keyed = flows.map(function(f) { return { f: f, v: col.value(f), k: flowKey(f) }; });
        keyed.sort(function(a, b) {
            var d = a.v < b.v ? -1 : a.v > b.v ? 1 : 0;
            return (flowSort.desc ? -d : d) || (a.k < b.k ? -1 : a.k > b.k ? 1 : 0);
        });
        var want = keyed.slice(0, FLOW_ROWS), now = Object.create(null);
        keyed.forEach(function(x) { now[x.k] = x.f; }); // every flow, in the top rows or not
        var rows = state.flowRows || (state.flowRows = Object.create(null));
        var hold = state.flowTableHold && !force, order;
        if (hold) {
            order = Array.prototype.map.call(body.children, function(tr) { return tr.flowKey; }).filter(function(k) { return rows[k]; });
            // A new one goes below, or, with no room, where the first ended one was.
            want.forEach(function(x) {
                if (order.indexOf(x.k) >= 0) return;
                if (order.length < FLOW_ROWS) { order.push(x.k); return; }
                for (var g = 0; g < order.length; g++) { if (!now[order[g]]) { order[g] = x.k; return; } }
            });
        } else {
            order = want.map(function(x) { return x.k; });
        }
        var keep = Object.create(null);
        order.forEach(function(k) { keep[k] = true; });
        // What is not a kept row goes, the page's own whitespace with it.
        Array.prototype.slice.call(body.childNodes).forEach(function(child) {
            if (!child.flowKey || !keep[child.flowKey]) body.removeChild(child);
        });
        Object.keys(rows).forEach(function(k) { if (!keep[k]) delete rows[k]; });
        order.forEach(function(k, i) {
            var tr = rows[k];
            if (!tr) {
                tr = rows[k] = document.createElement('tr');
                tr.flowKey = k;
                FLOW_COLUMNS.forEach(function() { tr.appendChild(document.createElement('td')); });
            }
            if (now[k]) fillFlowRow(tr, now[k]);
            tr.className = now[k] ? '' : 'flow-gone';
            if (body.children[i] !== tr) body.insertBefore(tr, body.children[i] || null);
        });
        var note = flows.length > FLOW_ROWS ? 'The first ' + FLOW_ROWS + ' of ' + flows.length + ' in this order.' : '';
        if (pin && !flows.length) note = 'No connection of it now.';
        if (hold) note = 'The rows stay in place while the pointer is over the table; greyed ones have ended.';
        setText(document.getElementById('flow-table-note'), note);
    }
    function fillFlowRow(tr, f) {
        FLOW_COLUMNS.forEach(function(c, i) {
            var td = tr.children[i], text = String((c.text || c.value)(f));
            if (String(td.textContent) !== text) td.textContent = text;
            if (c.color) td.style.color = c.color(f);
            if (c.title) td.title = c.title(f);
        });
    }

    // Pause keeps the graph and the table as they are; the counters above
    // them stay live. Resume shows the newest data at once.
    function setupFlowControls() {
        var pause = document.getElementById('flow-pause');
        if (pause) {
            pause.addEventListener('click', function() {
                state.flowPaused = !state.flowPaused;
                state.flowPausedAt = new Date().toLocaleTimeString();
                pause.textContent = state.flowPaused ? 'Resume' : 'Pause';
                pause.classList.toggle('on', state.flowPaused);
                if (!state.flowPaused) {
                    buildFlowNodes(state.flows);
                    state.flowsShown = state.flows;
                    renderFlowTable();
                }
                renderFlowGraph();
            });
        }
        var clear = document.getElementById('flow-filter-clear');
        if (clear) clear.addEventListener('click', function() { pinFlowNode(null); });
        var wrap = document.getElementById('flow-table-wrapper');
        if (wrap) {
            // A mouse resting on the table; a tap on a touch screen does not hold it.
            wrap.addEventListener('pointerenter', function(e) { if (e.pointerType === 'mouse') state.flowTableHold = true; });
            wrap.addEventListener('pointerleave', function() {
                if (!state.flowTableHold) return;
                state.flowTableHold = false;
                renderFlowTable();
            });
        }
        document.addEventListener('keydown', function(e) {
            if (e.key === 'Escape' && state.flowPin && state.activePage === 'flows') pinFlowNode(null);
        });
    }

    // ======================================================================
    // Latency Page
    // ======================================================================
    function kpiTile(label, value, color) {
        return '<div class="lat-kpi"><div class="lat-kpi-label">' + label + '</div>' +
               '<div class="lat-kpi-value"' + (color ? ' style="color:' + color + '"' : '') + '>' + value + '</div></div>';
    }

    // Latency Overview = a worst-op p99 hero + 5 KPI tiles. Replaces the old
    // per-op badge grid that just echoed what "Latency by Operation" shows.
    function renderLatencySummary(data) {
        var heroEl = document.getElementById('latency-hero');
        if (!el.latencySummaryGrid) return;
        // Without an eBPF ingestor the backend answers each service's HTTP
        // request latency (source "victoriametrics", over 5 minutes). Say so:
        // the page called them eBPF samples (60s).
        var fromHTTP = data.source === 'victoriametrics';
        var freshEl = document.getElementById('latency-fresh');
        if (freshEl) {
            freshEl.textContent = fromHTTP ? 'source: HTTP requests in VictoriaMetrics, 5 min window (no eBPF ingestor)'
                : (data.operations || data.percentiles) ? 'source: eBPF, 60s window' : '--';
        }
        var setHeroMsg = function(msg) {
            if (heroEl) heroEl.innerHTML = '<div class="latency-hero-empty">' + esc(msg) + '</div>';
            el.latencySummaryGrid.innerHTML = '';
        };
        if (data.message && !data.operations) { setHeroMsg(data.message); return; }
        var ops = data.operations || data;
        if (typeof ops !== 'object') return;
        var keys = Object.keys(ops).filter(function(k) { return ops[k] && typeof ops[k].p99 === 'number'; });
        if (keys.length === 0) { setHeroMsg('No latency data yet. Waiting for eBPF events…'); return; }

        var worst = { name: '', p99: -1 }, samples = 0, over = 0;
        keys.forEach(function(name) {
            var op = ops[name];
            if (op.p99 > worst.p99) worst = { name: name, p99: op.p99 };
            samples += (op.sample_count || 0);
            if (op.p99 >= latSLO(name)[1]) over++;
        });
        // Global p50/p99 come from the backend's combined percentiles. They
        // used to be a sample-weighted mean of op p50s and the largest op p99
        // (the worst op again), neither of which is a percentile.
        var g = data.global;

        if (heroEl) {
            var hc = latColor(worst.name, worst.p99);
            heroEl.style.borderLeftColor = hc;
            heroEl.innerHTML =
                '<div class="lat-hero-main">' +
                '<div class="lat-hero-label">Worst operation · p99</div>' +
                '<div class="lat-hero-value" style="color:' + hc + '">' + fmtLatency(worst.p99, ' ') + '</div>' +
                '<div class="lat-hero-op">' + esc(worst.name) + '</div></div>';
        }
        el.latencySummaryGrid.innerHTML =
            kpiTile('Ops over SLO', over + ' / ' + keys.length, over > 0 ? '#ff4757' : '#00d26a') +
            kpiTile('Global p50', g ? fmtLatency(g.p50, ' ') : '--', '') +
            kpiTile('Global p99', g ? fmtLatency(g.p99, ' ') : '--', g ? latencyHealthColor(g.p99) : '') +
            kpiTile(fromHTTP ? 'Samples (5 min)' : 'Samples (60s)', formatNumber(samples), '') +
            kpiTile('Active ops', '' + keys.length, '');
    }

    function renderLatencyCharts(data) {
        var ops = data.operations || data;
        if (typeof ops !== 'object') return;
        var mapping = {
            'tcp_connect': 'latency-chart-connect',
            'tcp_send': 'latency-chart-send',
            'tcp_recv': 'latency-chart-recv',
            'tcp_accept': 'latency-chart-accept'
        };
        Object.keys(mapping).forEach(function(opName) {
            var canvas = document.getElementById(mapping[opName]);
            if (!canvas) return;
            var card = canvas.closest ? canvas.closest('.latency-chart-card') : null;
            var op = ops[opName];
            var pEl = document.getElementById('percentiles-' + mapping[opName].split('-').pop());
            if (!op) {
                if (card) card.style.borderLeft = '';
                drawEmpty(canvas);
                if (pEl) pEl.textContent = noLatencyText(opName, data);
                return;
            }
            if (card) card.style.borderLeft = '3px solid ' + latColor(opName, op.p99 || 0);
            drawBarChart(canvas, op);
            if (pEl) {
                var lowN = (op.sample_count || 0) < 30;
                pEl.innerHTML =
                    '<span class="badge p50">P50: ' + fmtLatency(op.p50) + '</span>' +
                    '<span class="badge p90">P90: ' + fmtLatency(op.p90) + '</span>' +
                    '<span class="badge p99">P99: ' + fmtLatency(op.p99) + '</span>' +
                    '<span class="badge n' + (lowN ? ' dim' : '') + '">n=' + formatNumber(op.sample_count || 0) + '</span>' +
                    notCounted(opName, data).map(function(b) { return '<span class="badge dim" title="' + b[1] + '">' + b[0] + '</span>'; }).join('');
            }
        });
    }

    // P50/P90/P99 bars, health-colored by absolute value, with a time axis and a
    // dashed mean marker (the backend sends no histogram buckets, so we surface
    // the percentiles + mean we already have).
    function drawBarChart(canvas, op) {
        var _c = fitCanvas(canvas);
        var ctx = _c.ctx, W = _c.w, H = _c.h;
        ctx.clearRect(0, 0, W, H);

        var vals = [
            { label: 'P50', value: op.p50 || 0 },
            { label: 'P90', value: op.p90 || 0 },
            { label: 'P99', value: op.p99 || 0 }
        ];
        var maxV = Math.max.apply(null, vals.map(function(v) { return v.value; }).concat([op.mean || 0])) || 1;
        var base = H - 26, top = 22;

        // gridlines + time axis (left)
        ctx.strokeStyle = 'rgba(255,255,255,0.06)'; ctx.lineWidth = 1;
        ctx.fillStyle = '#6c757d'; ctx.font = '9px monospace'; ctx.textAlign = 'left';
        for (var g = 0; g <= 2; g++) {
            var gy = base - g * (base - top) / 2;
            ctx.beginPath(); ctx.moveTo(32, gy); ctx.lineTo(W - 6, gy); ctx.stroke();
            ctx.fillText(axisLatency(maxV * g / 2), 2, gy + 3);
        }

        var bw = (W - 42) / 7;
        vals.forEach(function(v, i) {
            var bh = (v.value / maxV) * (base - top);
            var x = 36 + (i * 2 + 0.5) * bw;
            ctx.fillStyle = latencyHealthColor(v.value);
            ctx.fillRect(x, base - bh, bw, bh);
            ctx.fillStyle = '#f8f9fa'; ctx.font = '10px monospace'; ctx.textAlign = 'center';
            ctx.fillText(fmtLatency(v.value), x + bw / 2, base - bh - 4);
            ctx.fillStyle = '#adb5bd';
            ctx.fillText(v.label, x + bw / 2, base + 12);
        });

        // dashed mean marker
        if (op.mean) {
            var my = base - (op.mean / maxV) * (base - top);
            ctx.strokeStyle = 'rgba(255,255,255,0.4)'; ctx.setLineDash([4, 3]);
            ctx.beginPath(); ctx.moveTo(32, my); ctx.lineTo(W - 6, my); ctx.stroke(); ctx.setLineDash([]);
            ctx.fillStyle = '#adb5bd'; ctx.font = '9px monospace'; ctx.textAlign = 'right';
            ctx.fillText('mean', W - 8, my - 3);
        }
    }

    // Measured calls a second that are not in the numbers, as [text, why].
    // What the probe lost has no operation: it stands at every one.
    function notCounted(op, data) {
        var out = [];
        var dropped = (data.dropped_per_second || {})[op] || 0, lost = (data.lost_per_second || {}).any || 0;
        if (dropped > 0) out.push([formatNumber(Math.ceil(dropped)) + '/s not counted', 'more than the trace collector adds up: TRACE_LATENCY_EVENTS_PER_SEC, or the groups of one window']);
        if (lost > 0) out.push([formatNumber(Math.ceil(lost)) + '/s lost, of any operation', 'the probe could not hand them to the trace collector: its ring was full']);
        return out;
    }

    // Why a panel is empty: the host cannot measure it, no call was measured
    // just now or yet, or there is no probe at all. Not "there was none": the
    // collector may be stopped, or past its cap. Never an error: a quiet host
    // accepts and connects little.
    function noLatencyText(op, data) {
        if (data.source) return 'not measured: no eBPF events reach this dashboard';
        if ((data.measured || {})[op] === 0) return op + ' is not measured on this host';
        var totals = (data.stats && data.stats.total_samples) || {};
        return ['no ' + op + ' measured ' + (totals[op] > 0 ? 'in the last 60 s' : 'since the dashboard started')]
            .concat(notCounted(op, data).map(function(b) { return b[0]; })).join('; ');
    }

    function drawEmpty(canvas) {
        var _c = fitCanvas(canvas);
        _c.ctx.clearRect(0, 0, _c.w, _c.h);
    }

    // Accumulate a per-op p99 series (runs every poll, tab open or not).
    function accumulateLatencyHistory(data) {
        var ops = data.operations || data;
        if (typeof ops !== 'object') return;
        var cap = CONFIG.charts.maxDataPoints;
        Object.keys(ops).forEach(function(name) {
            if (!ops[name] || typeof ops[name].p99 !== 'number') return;
            if (!state.latencyP99Hist[name]) state.latencyP99Hist[name] = [];
            var arr = state.latencyP99Hist[name];
            arr.push(ops[name].p99);
            if (arr.length > cap) arr.shift();
        });
    }

    function renderLatencyP99Trend() {
        if (!el.latencyHistoryCanvas) return;
        drawMultiLine(el.latencyHistoryCanvas, state.latencyP99Hist, opColor);
        var legEl = document.getElementById('latency-p99-legend');
        if (legEl) {
            legEl.innerHTML = Object.keys(state.latencyP99Hist).map(function(name) {
                var arr = state.latencyP99Hist[name];
                var cur = arr.length ? arr[arr.length - 1] : 0;
                return '<span class="chip"><span class="dot" style="background:' + opColor(name) + '"></span>' +
                       esc(name) + ' ' + fmtLatency(cur) + '</span>';
            }).join('');
        }
    }

    // One line per series on a shared y-scale, with a left time axis.
    function drawMultiLine(canvas, seriesMap, colorFn) {
        var _c = fitCanvas(canvas);
        var ctx = _c.ctx, W = _c.w, H = _c.h, pad = 24;
        ctx.clearRect(0, 0, W, H);
        var names = Object.keys(seriesMap).filter(function(n) { return seriesMap[n].length >= 2; });
        if (names.length === 0) {
            ctx.fillStyle = '#6c757d'; ctx.font = '12px sans-serif'; ctx.textAlign = 'center';
            ctx.fillText('Accumulating p99 trend…', W / 2, H / 2); return;
        }
        var maxV = 0, maxLen = 0;
        names.forEach(function(n) {
            seriesMap[n].forEach(function(v) { if (v > maxV) maxV = v; });
            if (seriesMap[n].length > maxLen) maxLen = seriesMap[n].length;
        });
        maxV = maxV || 1;
        ctx.strokeStyle = 'rgba(255,255,255,0.06)'; ctx.lineWidth = 1;
        ctx.fillStyle = '#6c757d'; ctx.font = '10px monospace'; ctx.textAlign = 'right';
        for (var g = 0; g <= 3; g++) {
            var gy = pad + g * (H - 2 * pad) / 3;
            ctx.beginPath(); ctx.moveTo(42, gy); ctx.lineTo(W - 6, gy); ctx.stroke();
            ctx.fillText(axisLatency(maxV * (3 - g) / 3), 40, gy + 3);
        }
        names.forEach(function(n) {
            var arr = seriesMap[n];
            ctx.beginPath(); ctx.strokeStyle = colorFn(n); ctx.lineWidth = 2;
            arr.forEach(function(v, i) {
                var x = 44 + (i / (maxLen - 1)) * (W - 52);
                var y = H - pad - (v / maxV) * (H - 2 * pad);
                if (i === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
            });
            ctx.stroke();
        });
    }


    // ======================================================================
    // Event Stream Page
    // ======================================================================
    function setupEventStream() {
        if (el.eventPauseBtn) {
            el.eventPauseBtn.addEventListener('click', function() {
                state.eventStreamPaused = !state.eventStreamPaused;
                this.textContent = state.eventStreamPaused ? 'Resume' : 'Pause';
                this.classList.toggle('paused', state.eventStreamPaused);
            });
        }
        if (el.eventTopicInput) {
            el.eventTopicInput.addEventListener('input', function() {
                state.eventTopicFilter = this.value.trim();
            });
        }
        if (el.eventServiceSelect) {
            el.eventServiceSelect.addEventListener('change', function() {
                state.eventServiceFilter = this.value;
            });
        }
        if (el.eventHostInput) {
            el.eventHostInput.addEventListener('input', function() {
                state.eventHostFilter = this.value.trim().toLowerCase();
            });
        }
        document.querySelectorAll('.event-type-filters button').forEach(function(btn) {
            btn.addEventListener('click', function() {
                document.querySelectorAll('.event-type-filters button').forEach(function(b) { b.classList.remove('active'); });
                this.classList.add('active');
                state.eventTypeFilter = this.dataset.type;
            });
        });
    }

    function appendEventStreamItems(events) {
        if (!el.eventStreamList) return;
        var filtered = events.filter(function(ev) {
            var type = ev.type || ev.event_type || '';
            if (state.eventTypeFilter !== 'all' && type !== state.eventTypeFilter) return false;
            if (state.eventTopicFilter && !matchTopic(state.eventTopicFilter, ev.topic || '')) return false;
            if (state.eventServiceFilter) {
                var svc = (ev.data && ev.data.service) || ev.service || '';
                if (!svc) { var parts = (ev.topic || '').split('.'); svc = parts[1] || ''; }
                if (svc !== state.eventServiceFilter) return false;
            }
            if (state.eventHostFilter) {
                var host = (ev.data && ev.data.host) || ev.host || '';
                if (host.toLowerCase().indexOf(state.eventHostFilter) === -1) return false;
            }
            return true;
        });
        // Readability cap: append at most CONFIG.events.rowsPerSec rows/sec to the
        // visible feed, no matter the ingest rate (token bucket, small burst
        // allowance). Every event is still counted in the total/rate upstream.
        var _now = Date.now();
        var _rps = CONFIG.events.rowsPerSec || 12;
        // Start with a full budget: starting at 0 and refilling from the first
        // call dropped the first batch shown after opening the page.
        if (state._feedTs == null) { state._feedTs = _now; state._feedBudget = _rps; }
        state._feedBudget = Math.min((state._feedBudget || 0) + (_now - (state._feedTs || _now)) / 1000 * _rps, _rps);
        state._feedTs = _now;
        var shown = [];
        for (var _fi = 0; _fi < filtered.length && state._feedBudget >= 1; _fi++) { shown.push(filtered[_fi]); state._feedBudget -= 1; }
        shown.forEach(function(ev) {
            var type = ev.type || ev.event_type || 'packet';
            var time = ev.timestamp ? new Date(ev.timestamp).toLocaleTimeString() : new Date().toLocaleTimeString();
            var msg = ev.message || ev.summary || JSON.stringify(ev.data || ev).slice(0, 120);
            var svc = (ev.data && ev.data.service) || ev.service || '';
            if (!svc) { var parts = (ev.topic || '').split('.'); svc = parts[1] || ''; }
            var host = (ev.data && ev.data.host) || ev.host || '';
            var item = document.createElement('div');
            item.className = 'event-stream-item type-' + type;
            item.innerHTML =
                '<span class="event-stream-time">' + time + '</span>' +
                '<span class="event-stream-type">' + esc(type) + '</span>' +
                (svc ? '<span class="event-stream-service">' + esc(svc) + '</span>' : '') +
                (host ? '<span class="event-stream-host">' + esc(host) + '</span>' : '') +
                '<span class="event-stream-message">' + esc(msg) + '</span>';
            el.eventStreamList.insertBefore(item, el.eventStreamList.firstChild);
        });
        while (el.eventStreamList.children.length > CONFIG.events.maxItems)
            el.eventStreamList.removeChild(el.eventStreamList.lastChild);
        setText(el.eventStreamVisible, el.eventStreamList.children.length);
    }

    function matchTopic(pattern, topic) {
        if (!pattern || pattern === '*') return true;
        var pp = pattern.split('.'), tp = topic.split('.');
        for (var i = 0; i < pp.length; i++) {
            if (pp[i] === '#') return true;
            if (i >= tp.length) return false;
            if (pp[i] !== '*' && pp[i] !== tp[i]) return false;
        }
        return pp.length === tp.length;
    }

    // ======================================================================
    // Toast Notifications
    // ======================================================================
    function showToast(type, title, message, duration) {
        if (!el.toastContainer) return;
        duration = duration || 3000;
        var toast = document.createElement('div');
        toast.className = 'toast ' + type;
        var icons = { success: '&#x2705;', error: '&#x274C;', warning: '&#x26A0;', info: '&#x2139;' };
        toast.innerHTML =
            '<span class="toast-icon">' + (icons[type] || icons.info) + '</span>' +
            '<div class="toast-content">' +
                '<div class="toast-title">' + esc(title) + '</div>' +
                '<div class="toast-message">' + esc(message) + '</div>' +
            '</div>' +
            '<button class="toast-close" type="button" aria-label="Close">&times;</button>';
        // No inline handler: the dashboard's CSP has script-src 'self'.
        toast.querySelector('.toast-close').addEventListener('click', function() { toast.remove(); });
        el.toastContainer.appendChild(toast);
        setTimeout(function() {
            toast.classList.add('hiding');
            setTimeout(function() { toast.remove(); }, 300);
        }, duration);
    }

    // ======================================================================
    // Utilities
    // ======================================================================
    // Safe in text and in a quoted attribute: innerHTML alone leaves quotes.
    function esc(text) {
        if (!text) return '';
        var d = document.createElement('div');
        d.textContent = String(text);
        return d.innerHTML.replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    function setText(element, value) { if (element) element.textContent = value; }

    function formatNumber(n) {
        if (n >= 1e6) return (n / 1e6).toFixed(1) + 'M';
        if (n >= 1e3) return (n / 1e3).toFixed(1) + 'K';
        return String(Math.round(n * 10) / 10); // a rate is a fraction
    }

    function formatBytes(b) {
        if (b >= 1e9) return (b / 1e9).toFixed(1) + 'GB';
        if (b >= 1e6) return (b / 1e6).toFixed(1) + 'MB';
        if (b >= 1e3) return (b / 1e3).toFixed(1) + 'KB';
        return Math.round(b) + 'B';
    }

    function formatUptime(ms) {
        var s = Math.floor(ms / 1000), m = Math.floor(s / 60), h = Math.floor(m / 60), d = Math.floor(h / 24);
        if (d > 0) return d + 'd ' + (h % 24) + 'h';
        if (h > 0) return h + 'h ' + (m % 60) + 'm';
        if (m > 0) return m + 'm ' + (s % 60) + 's';
        return s + 's';
    }


    // The header time is when the backend last answered (a poll or a WS
    // message). It used to be set to the browser's clock every second, so
    // a backend answering nothing but errors still looked current.
    var STALE_MS = 20000;
    function updateTimestamp() {
        if (el.lastUpdate) {
            var t = state.lastDataMs;
            el.lastUpdate.textContent = t == null ? '--:--:--'
                : new Date(t).toLocaleTimeString() + (Date.now() - t > STALE_MS ? ' (stale)' : '');
            el.lastUpdate.title = 'Last data from the backend';
        }
        // The browser's clock; nothing here reads the server's.
        if (el.serverTime) el.serverTime.textContent = 'Local: ' + new Date().toLocaleTimeString();
        if (el.uptime) el.uptime.textContent = 'Uptime: ' + (state.backendStartMs == null ? '--' : formatUptime(Date.now() - state.backendStartMs));
    }

    // ======================================================================
    // Init
    // ======================================================================
    function init() {
        cacheElements();
        setupNavigation();
        setupEventStream();
        setupFlowControls();
        connectWebSocket();

        // Host selector change handler
        if (el.hostSelector) {
            el.hostSelector.addEventListener('change', function() {
                state.selectedHost = this.value;
                // Re-apply gauges from cached host data
                updateHostsData({ hosts: state.hosts });
            });
        }

        refreshHealth();
        refreshServices();
        refreshStats();
        refreshFlows();
        refreshLatency();
        refreshEBPFStats();
        refreshEBPFEvents();
        refreshHosts();
        refreshSummary();
        refreshCrypto();
        refreshLLMEnergy();

        state.pollIntervals = [
            setInterval(refreshHealth, CONFIG.refreshIntervals.health),
            setInterval(refreshServices, CONFIG.refreshIntervals.services),
            setInterval(refreshStats, CONFIG.refreshIntervals.stats),
            setInterval(refreshFlows, CONFIG.refreshIntervals.flows),
            setInterval(refreshLatency, CONFIG.refreshIntervals.latency),
            setInterval(refreshEBPFStats, CONFIG.refreshIntervals.ebpfStats),
            setInterval(refreshEBPFEvents, CONFIG.refreshIntervals.ebpfEvents),
            setInterval(refreshHosts, CONFIG.refreshIntervals.hosts),
            setInterval(refreshSummary, CONFIG.refreshIntervals.summary),
            setInterval(refreshCrypto, CONFIG.refreshIntervals.crypto),
            setInterval(refreshLLMEnergy, CONFIG.refreshIntervals.llmEnergy),
            setInterval(updateTimestamp, 1000)
        ];
        // A 401 that came back before the intervals existed.
        if (state.loggedOut) { state.loggedOut = false; stopPolling(); }

        updateGauges();

        window.addEventListener('resize', function() {
            if (state.activePage === 'flows') resizeFlowCanvas();
        });

    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }

    window.addEventListener('beforeunload', function() {
        if (state.ws) state.ws.close(1000, 'Page unload');
    });

})();
