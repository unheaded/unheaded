#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
"""
Zhen Web App — RAG UI for Unheaded Infrastructure
Listens on a Unix socket only (zhen_socket.py). The browser's port, 20103, and
its TLS belong to cmd/zhen-ui-front (ADR-138).

WAVE15 REWIRE (2026-05-02): backends retargeted from Mistral-7B / FAISS
to qwen-coder-7b / vor. The 1.76M-vector FAISS pipeline is retired;
retrieval flows through vor (cs serve at :20110). Inference is the same
llama-server qwen-coder-7b binary the Go agent uses (:8081). Conversation
memory still persists to The Well (zhen_memories + zhen_conversations).

Memory recall is display-only (T1 closure): a match surfaces in the
response as a side-channel ("matched_memory") and never bypasses the
live LLM call. The match is Postgres full-text search, the statement
zhen-agentd's recall runs; no embedder is loaded (2026-12-22).
/api/v1/corpus/stats and /api/v1/teach return 410-shaped deprecation
responses — vor is the substrate now, not FAISS.

Architecture spec:    ~/.claude/plans/synthetic-stirring-pudding.md
Battle plan:          docs/battle-plans/WAVE15-ZHENAI-REWIRE.md
H0 baseline:          eval/coding-gate/baseline-direct-cmd-zhen-rag-2026-05-02.md
Auxiliary roadmap:    docs/adr/ADR-056-pgvector-auxiliary-corpus-sharding.md
                      docs/adr/ADR-057-unheaded-source-code-indexing.md

Features (post-rewire):
- Local inference via llama.cpp at :8081 (qwen-coder-7b q4_k_m, ROCm GPU)
- Retrieval via vor at :20110 (1847+ Unheaded sheets, source-trust labeled)
- Conversation memory in zhen_memories (full-text recall, display-only)
- Conversation history in zhen_conversations (full-text, any-word fallback)
- Runbook execution via /api/v1/runbooks/<name>/execute (Phase 2: gates
  through cmd/zhen-agentd for Champion enforcement)
- File-read sandbox via /api/v1/champion/read
- Skills + runbook listing
"""
import hmac
import io
import ipaddress
import json
import logging
import os
import secrets
import sys
import time
import uuid
from pathlib import Path
from urllib.parse import urlsplit

import yaml
from flask import Flask, g, jsonify, request, send_file

# Add scripts dir to path for RAG import
sys.path.insert(0, str(Path(__file__).parent / 'scripts'))
import zhen_highlight
import zhen_login
import zhen_markdown
import zhen_redact
import zhen_scheduler_client
import zhen_socket
from zhen_rag import (
    AgentdGateUnavailable,
    RAGPipeline,
    agentd_headers,
    proxy_via_agentd_from_env,
    set_agentd_bearer,
)


def _http_url_from_env(var: str, default: str) -> str:
    """Read a service URL from the environment, rejecting non-HTTP schemes.

    These values are fed straight to urllib.request.urlopen, which happily
    accepts file:// and other schemes — so an operator (or anything able to set
    the environment) could turn a service probe into a local file read. The
    scheme is checked once here, at the boundary, rather than at each of the
    ~35 urlopen call sites downstream. Fails loudly rather than falling back to
    the default, matching the house rule for env-derived configuration.
    """
    value = os.environ.get(var, default)
    scheme = urlsplit(value).scheme
    if scheme not in ('http', 'https'):
        raise ValueError(
            f"{var} must be an http:// or https:// URL; got scheme {scheme!r}. "
            "urlopen would otherwise accept file:// and read local files."
        )
    return value


app = Flask(__name__, static_folder='static', static_url_path='/static')
# No CORS: the UI is served by this app (same origin) and every other surface
# only links here. CORS(app) let any page a LAN user visited read these
# responses, conversation history included (found 2026-10-27).
# No shipped default: a known key signs whatever a session cookie claims.
# Nothing here uses Flask sessions today; a per-process random key keeps it so.
app.secret_key = os.environ.get('FLASK_SECRET_KEY') or secrets.token_hex(32)

# ---------------------------------------------------------------------------
# CSRF (threat model T8; S-CLEAN-SLATE Step 120). The ambient thing a
# cross-site page can ride is the operator's browser and its login cookie.
# GET / issues a per-session random token in a SameSite=Strict cookie;
# the page echoes it in X-Zhen-CSRF on every state-changing request. A
# cross-site page can neither read the cookie nor make the browser send it.
#
# H5: every request must name a Host on the list, so a name that resolves here
# is not this origin. A state-changing request must also come from that origin
# (Origin matches Host, Sec-Fetch-Site is same-origin) and carry the token. A
# token never excuses another origin. The one exception is _SCRIPTED_ROUTES: a
# request with no browser headers at all has no browser state to ride, so curl
# and the eval scripts may log in and reach chat. None of this says who a caller
# is: that is _login_guard's job, below.
# ---------------------------------------------------------------------------
CSRF_COOKIE = 'zhen_csrf'
CSRF_HEADER = 'X-Zhen-CSRF'
_CSRF_SAFE_METHODS = frozenset({'GET', 'HEAD', 'OPTIONS'})
_SCRIPTED_ROUTES = frozenset({'/api/v1/query', '/auth/login'})


def _allowed_hosts():
    """Loopback and ZHEN_ALLOWED_HOSTS (comma list). The app binds no address
    (ADR-138): a name or address zhen-ui-front listens on past loopback goes on
    that list."""
    hosts = {'localhost', '127.0.0.1', '::1'}
    hosts.update(h.strip().lower() for h in os.environ.get('ZHEN_ALLOWED_HOSTS', '').split(',') if h.strip())
    return hosts


def _host_allowed():
    try:
        return urlsplit('//' + request.host).hostname in _allowed_hosts()
    except ValueError:
        return False


def _same_origin(origin):
    try:
        parts = urlsplit(origin)
    except ValueError:
        return False
    return parts.scheme in ('http', 'https') and parts.netloc.lower() == request.host.lower() and not parts.path


@app.before_request
def _csrf_guard():
    # This keeps a browser on another origin, or a rebound name, out. It does
    # not identify a caller: a local program can send the same headers.
    if not _host_allowed():
        return jsonify({'error': 'Host not allowed: set ZHEN_ALLOWED_HOSTS to serve this name'}), 403
    if request.method in _CSRF_SAFE_METHODS:
        return None
    origin = request.headers.get('Origin', '')
    site = request.headers.get('Sec-Fetch-Site', '')
    if not origin and not site and request.path in _SCRIPTED_ROUTES:
        return None
    cookie = request.cookies.get(CSRF_COOKIE, '')
    sent = request.headers.get(CSRF_HEADER, '')
    if _same_origin(origin) and site in ('', 'same-origin') and cookie and sent and hmac.compare_digest(cookie, sent):
        return None
    return jsonify({'error': f'CSRF check failed: send the {CSRF_COOKIE} cookie value '
                             f'in {CSRF_HEADER} from this origin (reload the page for a fresh one)'}), 403


def _with_csrf_cookie(resp):
    if not request.cookies.get(CSRF_COOKIE):
        resp.set_cookie(CSRF_COOKIE, secrets.token_urlsafe(32),
                        samesite='Strict', httponly=False, secure=request.is_secure,
                        path='/')
    return resp


# The UI holds no key into zhen-agentd. Every call goes in with the login's token
# (zhen_rag.agentd_headers), and with no login the daemon refuses it.
def _agentd_headers():
    return agentd_headers(None)

# Where the project is (D-05). Every path the app derives (runbooks, skills,
# the Champion read root, the model-switch script) comes from this one value,
# so the app can run under its own account with no home directory to read
# (deploy/systemd/unheaded-zhen-app.service sets ZHEN_PROJECT_ROOT). Unset, it
# is the checkout the app has always run from. tests/test_zhen_paths.py holds
# this function to being the only place that names a home.
def _project_root():
    root = os.environ.get('ZHEN_PROJECT_ROOT', '').strip()
    if not root:
        return os.path.expanduser('~/tmp/unheaded')
    if not os.path.isabs(root):
        # A relative root would move with the working directory: stop, loudly.
        raise RuntimeError(f'ZHEN_PROJECT_ROOT must be an absolute path, got {root!r}')
    return os.path.normpath(root)


PROJECT_ROOT = _project_root()
SKILLS_DIR = Path(PROJECT_ROOT) / 'skills'

# Initialize RAG pipeline.
#
# WAVE15 REWIRE: index_dir / corpus_file are vestigial — RAGPipeline accepts
# them as legacy positional args and ignores them. Retrieval is via vor on
# :20110; inference is qwen-coder via llama-server on :8081. Both URLs are
# overridable via env (VOR_URL, ZHEN_INFERENCE_URL); defaults match the
# Go-stack production deployment.
index_dir = Path(PROJECT_ROOT) / 'raft' / 'index'
corpus_dir = Path(PROJECT_ROOT) / 'raft' / 'corpus'
corpus_file = corpus_dir / 'ring_all.jsonl'
if not corpus_file.exists():
    corpus_file = corpus_dir / 'ring1.jsonl'  # fallback

rag = None
startup_error = None

# Validated ONCE, at module import, OUTSIDE the try below.
#
# These used to be evaluated inside that try, whose `except Exception` only
# records startup_error — so a rejected scheme did not fail loudly, it just
# left rag=None while the rest of the app carried on. And four call sites
# (health probe, model switch, system state, runbook execute) re-read
# ZHEN_AGENTD_URL raw with os.environ.get and fed it straight to urlopen, so
# ZHEN_AGENTD_URL=file:///etc/passwd still reached urlopen on those paths.
# The docstring on _http_url_from_env claimed the check happened "once here, at
# the boundary"; it does now.
#
# Deliberately not inside a try: a bad scheme in configuration should stop the
# process, not degrade it.
VOR_URL = _http_url_from_env('VOR_URL', 'http://localhost:20110')
ZHEN_INFERENCE_URL = _http_url_from_env('ZHEN_INFERENCE_URL', 'http://localhost:8081')
ZHEN_AGENTD_URL = _http_url_from_env('ZHEN_AGENTD_URL', 'http://localhost:20111')

# ---------------------------------------------------------------------------
# Login (F4, H5): zhen_login.py. Everything here is behind it but the page, the
# probe, the constant stylesheet the page shell loads, and the login routes
# themselves; a route added later is closed until it is listed. No issuer
# configured means nobody logs in, and nothing opens.
# tests/zhen_routes.golden lists every route; the gate tests and
# scripts/zhen-lan-proof.sh walk that list.
# ---------------------------------------------------------------------------
LOGIN = zhen_login.Login.from_env(ZHEN_AGENTD_URL)
_LOGIN_OPEN = frozenset({
    '/', '/health', '/auth/login', '/auth/logout', '/auth/me',
    '/api/v1/highlight.css',
})
# Where the page redeems a pending token: this origin, never the daemon's.
CONFIRM_ENDPOINT = '/api/v1/agent/confirm'
# POSTs that only read; every other write takes an operator or admin login.
_READ_POSTS = frozenset({'/api/v1/search', '/api/v1/context', '/api/v1/highlight'})


def _session_cookie_name():
    return zhen_login.SECURE_COOKIE_NAME if request.is_secure else zhen_login.COOKIE_NAME


def _current_session():
    # The front's word first: when it logs people in it keeps the session and
    # this app has none (zhen_login.front_session). Its word only: a peer the
    # kernel does not name as the front's account (zhen_socket.Fronted) names
    # nobody, whatever headers it sends.
    if request.environ.get(zhen_socket.FRONT_PEER_KEY) is True:
        fronted = zhen_login.front_session(request.headers)
        if fronted is not None:
            return fronted
    return LOGIN.sessions.get(request.cookies.get(_session_cookie_name(), ''))


@app.before_request
def _login_guard():
    if request.path in _LOGIN_OPEN or request.endpoint == 'static':
        return None
    session = _current_session()
    if session is None:
        return jsonify({'error': 'login_required', 'login': '/auth/login'}), 401
    if request.method not in _CSRF_SAFE_METHODS and request.path not in _READ_POSTS \
            and not zhen_login.can_write(session):
        return jsonify({'error': 'forbidden', 'detail': 'this needs an operator or admin login'}), 403
    g.zhen_session = session
    set_agentd_bearer(session.token)
    return None


@app.teardown_request
def _drop_agentd_bearer(_exc):
    set_agentd_bearer(None)


def _client_on_loopback():
    try:
        return ipaddress.ip_address(request.remote_addr or '').is_loopback \
            and zhen_login._loopback_host(urlsplit('//' + request.host).hostname or '')
    except ValueError:
        return False


def _set_session_cookie(resp, sid, max_age):
    resp.set_cookie(_session_cookie_name(), sid, max_age=max_age, path='/',
                    httponly=True, samesite='Strict', secure=request.is_secure)


@app.route('/auth/login', methods=['POST'])
def auth_login():
    """Log in at the issuer. The browser gets a session cookie and no token."""
    # Behind zhen-ui-front every request is https (zhen_socket.Fronted), so
    # this never fires there. It is what refuses a password if the app is ever
    # served some other way: plain http stays on this host.
    if not request.is_secure and not LOGIN.dev_plaintext and not _client_on_loopback():
        return jsonify({'error': 'login_needs_https'}), 403
    request.max_content_length = zhen_login.MAX_LOGIN_BODY
    data = request.get_json(silent=True)
    username = data.get('username') if isinstance(data, dict) else None
    password = data.get('password') if isinstance(data, dict) else None
    if not isinstance(username, str) or not isinstance(password, str) or not username or not password:
        return jsonify({'error': 'invalid_request'}), 400
    status, body, retry, sid, session = LOGIN.login(request.remote_addr or '', username, password)
    resp = jsonify(body)
    resp.status_code = status
    resp.headers['Cache-Control'] = 'no-store'
    if retry:
        resp.headers['Retry-After'] = retry
    if sid:
        # A login always gets a fresh id; a presented one is dropped, so a
        # planted cookie cannot become someone's session.
        LOGIN.sessions.delete(request.cookies.get(_session_cookie_name(), ''))
        _set_session_cookie(resp, sid, max(int(session.expires - time.time()), 1))
    return resp


@app.route('/auth/me', methods=['GET'])
def auth_me():
    session = _current_session()
    if session is None:
        return jsonify({'error': 'no_session'}), 401
    return jsonify(zhen_login.me_body(session))


@app.route('/auth/logout', methods=['POST'])
def auth_logout():
    LOGIN.sessions.delete(request.cookies.get(_session_cookie_name(), ''))
    resp = app.response_class(status=204)
    resp.delete_cookie(_session_cookie_name(), path='/', httponly=True, samesite='Strict', secure=request.is_secure)
    return resp


try:
    # S-CLEAN-SLATE M-036 (threat model T6a): the chat path goes through
    # cmd/zhen-agentd /api/v1/agent/ask, so a tool call the model emits meets
    # pkg/champion's gate. WAVE15 Phase 2 had rolled this back to direct
    # llama-server over answer shape (eval/coding-gate results-via-webui
    # 2026-05-02); the coding gate is re-run through this path
    # (S-CLEAN-SLATE Step 123/155b). No fall-back: agentd down is a 503.
    # ZHEN_PROXY_VIA_AGENTD=0 is a debug escape only, never shipped.
    rag = RAGPipeline(
        index_dir, corpus_file,
        vor_url=VOR_URL,
        inference_url=ZHEN_INFERENCE_URL,
        agentd_url=ZHEN_AGENTD_URL,
        # Model name is metadata in the OpenAI-compat protocol — llama-server
        # serves whatever GGUF is loaded regardless of this string. Setting
        # ZHEN_MODEL keeps the response.model field accurate for the UI/logs.
        # See scripts/switch-model.sh for the canonical model-swap path.
        model_name=os.environ.get('ZHEN_MODEL', 'qwen2.5-coder-7b-instruct'),
        proxy_via_agentd=proxy_via_agentd_from_env(),
        agentd_api_key='',
    )
except Exception as e:
    startup_error = str(e)
    print(f"WARNING: RAG not ready: {e}")

# ---------------------------------------------------------------------------
# PostgreSQL — optional conversation logging (The Well)
# ---------------------------------------------------------------------------
# Module logger rather than the logging.* root convenience functions (LOG015).
# Nothing in this app calls basicConfig or configures handlers, so records reach
# the same place either way; this just stops the module from reconfiguring the
# root logger as a side effect of its first logging.info() call.

log = logging.getLogger(__name__)

pg_conn = None
_session_id = str(uuid.uuid4())

# In-memory conversation history per client session (max 10 turns per session, max 100 sessions)
_conversation_histories = {}  # session_id -> [{'role': 'user'|'assistant', 'content': '...'}, ...]
_MAX_HISTORY_TURNS = 10
_MAX_SESSIONS = 100

def _get_history(session_id):
    """Get conversation history for a session."""
    return _conversation_histories.get(session_id, [])

def _add_to_history(session_id, role, content):
    """Add a turn to conversation history, maintaining size limits."""
    if session_id not in _conversation_histories:
        # Evict oldest session if at capacity
        if len(_conversation_histories) >= _MAX_SESSIONS:
            oldest = next(iter(_conversation_histories))
            del _conversation_histories[oldest]
        _conversation_histories[session_id] = []
    history = _conversation_histories[session_id]
    history.append({'role': role, 'content': content})
    # Keep only the last N turns
    if len(history) > _MAX_HISTORY_TURNS * 2:  # *2 because user+assistant = 2 entries per turn
        _conversation_histories[session_id] = history[-_MAX_HISTORY_TURNS * 2:]

# Two connections, both as app_zhen (ADR-149, migrations 051-053): Zhen's own
# rows (zhen_memories, zhen_conversations, zhen_actions) live in unheaded_zhen
# (ZHEN_DB_NAME); the board's kanban_tasks stays in unheaded_app
# (ZHEN_BOARD_DB_NAME), read for the live Kanban context only.
def _pg_connect():
    """Connect to Zhen's own database. Returns connection or None."""
    return _connect_db(os.environ.get('ZHEN_DB_NAME', 'unheaded_zhen'), 'Zhen data')


def _board_connect():
    """Connect to the board's database for kanban_tasks reads. Returns connection or None."""
    return _connect_db(os.environ.get('ZHEN_BOARD_DB_NAME', 'unheaded_app'), 'the board')


def _connect_db(dbname, what):
    """Try connecting to Postgres. Returns connection or None."""
    try:
        import psycopg2
        conn = psycopg2.connect(
            dbname=dbname,
            user=os.environ.get('ZHEN_DB_USER', 'app_zhen'),
            password=os.environ.get('ZHEN_DB_PASSWORD', ''),
            host=os.environ.get('ZHEN_DB_HOST', 'localhost'),
            port=int(os.environ.get('ZHEN_DB_PORT', '5432')),
            sslmode=os.environ.get('ZHEN_DB_SSLMODE', 'require'),  # The Well accepts TLS only
            sslrootcert=os.environ.get('ZHEN_DB_SSLROOTCERT') or None,  # verify-full needs the CA
            connect_timeout=3,
        )
        conn.autocommit = True
        log.info(f"[zhen] Connected to The Well (PostgreSQL), {what}: {dbname}")
        return conn
    except Exception as e:
        log.warning(f"[zhen] The Well not available for {what} ({dbname}): {e}")
        return None

pg_conn = _pg_connect()
board_conn = _board_connect()

# zhen_memories comes from The Well's migrations (008, ADR-101), never from
# this app: app_zhen may read and write rows, not create tables (ERDA 3.3).
# Check the shape once so a missing table is a clear warning, not a failed
# insert later.
def _check_memories_table():
    if pg_conn is None:
        return
    try:
        cur = pg_conn.cursor()
        cur.execute("SELECT id, question, answer, source, model, created_at FROM zhen_memories LIMIT 0")
        cur.close()
    except Exception as e:
        log.warning(f"[zhen] zhen_memories missing or incomplete (run well-migrate, ADR-101): {e}")

_check_memories_table()


# Conversation text is operator-typed and can carry customer data or a
# pasted secret (retention policy v1 §3.9, §11): every row passes the shared
# redactor (pkg/zhencapture/redact_patterns.json) before it reaches the
# Well. Without the rules nothing is persisted.
try:
    _REDACT = zhen_redact.load()
except Exception as e:  # any failure means no rules: refuse to persist
    _REDACT = None
    log.warning(f"[zhen] redaction rules unavailable, conversations will not be persisted: {e}")


def _pg_log(role, content, sources='[]', model='', tokens_input=0, tokens_output=0, elapsed_ms=0):
    """Insert a conversation row, redacted. Skips if Postgres or the redaction rules are unavailable."""
    global pg_conn
    if pg_conn is None or _REDACT is None:
        return
    content, _ = zhen_redact.redact(content, _REDACT)
    sources = zhen_redact.redact_json(sources, _REDACT)
    try:
        cur = pg_conn.cursor()
        cur.execute(
            """INSERT INTO zhen_conversations
               (session_id, role, content, sources, model, tokens_input, tokens_output, elapsed_ms)
               VALUES (%s, %s, %s, %s::jsonb, %s, %s, %s, %s)""",
            (_session_id, role, content, sources, model, tokens_input, tokens_output, elapsed_ms),
        )
        cur.close()
    except Exception as e:
        log.warning(f"[zhen] Failed to log conversation: {e}")
        # Attempt reconnect on next call
        try:
            pg_conn.close()
        except Exception as close_err:
            # NOT `as e` — see the same fix in raft/scripts/action_manager.py.
            # Binding `e` here unbinds the outer `e` on block exit. Harmless
            # today only because the outer `e` is consumed at the log.warning
            # above; any future line referencing it after this point becomes an
            # UnboundLocalError on the path where Postgres is already broken.
            log.debug('[zhen] could not close the dead Postgres handle before reconnect: %s', close_err)
        pg_conn = _pg_connect()


# `recall <topic>` and `what did we decide about <topic>` first ask for the
# phrase or every word. When that finds nothing, this asks for ANY word,
# closest first: the words plainto_tsquery keeps (stemmed, stop words
# dropped), joined with OR. The question is bound as text and Postgres builds
# the query from its own parse of it, so an operator typed into the question
# is never one. An embedder ranked this fallback until 2026-12-22.
CONVERSATION_ANY_WORD_SQL = """
    WITH q AS (
        SELECT NULLIF(replace(plainto_tsquery('english', %(q)s)::text, ' & ', ' | '), '')::tsquery AS any_word
    )
    SELECT c.role, c.content, c.model, c.created_at
      FROM zhen_conversations c, q
     WHERE c.created_at > NOW() - make_interval(days => %(days)s)
       AND length(c.content) > 20
       AND c.search_vector @@ q.any_word
     ORDER BY ts_rank(c.search_vector, q.any_word) DESC, c.created_at DESC
     LIMIT %(k)s"""


def _recall_any_word(search_term, days=30, k=20):
    """Conversation rows that share any word with search_term, closest first.
    Empty when the Well is away, nothing matches or the statement fails."""
    if pg_conn is None:
        return []
    try:
        cur = pg_conn.cursor()
        cur.execute(CONVERSATION_ANY_WORD_SQL, {'q': search_term, 'days': days, 'k': k})
        rows = cur.fetchall()
        cur.close()
        return rows
    except Exception as e:
        log.warning(f"[zhen] Any-word recall failed: {e}")
        return []


def _memory_provenance(question, created_at):
    """Where a recalled memory came from (S-CHAMPION-HARDENING Step 183):
    `[memory: <topic> @ <date> via well]`. zhen-agentd's recall API carries
    the same facts as fields (source, created_at). The topic is the stored
    question, cut at 60 characters. Memories stay a side-channel on the
    response; they never enter the prompt."""
    topic = (question or '').strip().replace('\n', ' ')
    if len(topic) > 60:
        topic = topic[:60] + '…'
    date = created_at.date().isoformat() if created_at is not None else 'unknown date'
    return {
        'created_at': date if created_at is not None else None,
        'provenance': f'[memory: {topic} @ {date} via well]',
    }


# The memory match is zhen-agentd's recall, statement for statement
# (cmd/zhen-agentd/memory.go, pgMemoryStore.Recall), so this side note and
# zhen-cli's /recall rank alike: every word of the question must be in the
# stored question or answer (plainto_tsquery ANDs them), best ts_rank first,
# newest first on a tie. raft/tests/test_zhen_memory_recall.py fails when the
# two statements or the two caps differ. The app asks the Well itself, on the
# connection and role (app_zhen) it already holds, and not the daemon: no
# second service has to be up, configured with a memory store and reachable
# before a chat answer can be shown.
MEMORY_RECALL_SQL = """
    SELECT id, question, answer, COALESCE(source, ''), COALESCE(model, ''), created_at,
           ts_rank(to_tsvector('english', question || ' ' || answer), plainto_tsquery('english', %(q)s)) AS score
      FROM zhen_memories
     WHERE to_tsvector('english', question || ' ' || answer) @@ plainto_tsquery('english', %(q)s)
     ORDER BY score DESC, created_at DESC
     LIMIT %(k)s"""
# zhen-agentd refuses a longer recall query (maxRecallQueryBytes); here a
# longer question simply has no side note.
MEMORY_RECALL_MAX_QUERY_BYTES = 512


def _search_memories(question):
    """The best stored memory for question, or None. Display-only (T1): the
    caller shows it beside the live answer and never instead of it. A failure
    here is no match, never an error on the chat path."""
    q = (question or '').strip()
    if pg_conn is None or not q:
        return None
    try:
        # In the try: JSON may carry a lone surrogate, which does not encode.
        if len(q.encode('utf-8')) > MEMORY_RECALL_MAX_QUERY_BYTES:
            return None
        cur = pg_conn.cursor()
        cur.execute(MEMORY_RECALL_SQL, {'q': q, 'k': 1})
        rows = cur.fetchall()
        cur.close()
        if not rows:
            return None
        mem_id, mem_q, mem_a, mem_source, mem_model, mem_created, score = rows[0]
        return {'id': mem_id, 'question': mem_q, 'answer': mem_a, 'source': mem_source, 'model': mem_model,
                'score': float(score), **_memory_provenance(mem_q, mem_created)}
    except Exception as e:
        log.warning(f"[zhen] Memory search failed: {e}")
        return None


# ──────────────────────────────────────────────────────────────────────
# Live-state context injection.
#
# vor only indexes filesystem-resident markdown — not live PG state.
# Without injection, the model hallucinates CLI commands like
# "kanban list --status ..." when asked about kanban tasks. With
# injection, it sees the actual zhen_actions / kanban_tasks rows and
# answers from real data.
#
# Detection is keyword-based per intent. Conservative — false positives
# cost a few hundred tokens of context (negligible at max_tokens=600);
# false negatives leave the model in pre-fix hallucination mode.
# ──────────────────────────────────────────────────────────────────────

_LIVE_INTENTS = {
    'kanban':    ('kanban', 'task', 'tasks', 'in progress', 'in-progress',
                   'todo', 'to-do', 'to do', 'backlog', 'pending', 'queue',
                   'review', 'done', 'completed', 'progress', 'sprint',
                   'column', 'columns', 'board', 'how many'),
    'audit':     ('audit', 'recent action', 'recent actions', 'audit log',
                   'last action', 'who ran', 'history'),
    'runbooks':  ('runbook', 'runbooks', 'execution', 'executions', 'runbook history',
                   'health sweep', 'recent runbook'),
    'health':    ('health', 'status', 'running', 'up', 'online', 'down',
                   'reachable', 'system state', 'kingdom state'),
}


def _detect_live_intents(question):
    """Return the set of context kinds this question needs."""
    q = (question or '').lower()
    intents = set()
    for kind, keywords in _LIVE_INTENTS.items():
        for kw in keywords:
            if kw in q:
                intents.add(kind)
                break
    return intents


def _build_live_context(question, max_chars=4096):
    """Pre-fetch live system state matching the question's intent.

    Returns a string suitable for prepending to the LLM's user message,
    or None when no live intent is detected. Capped at `max_chars` so
    we don't blow the context window on a bulk dump.
    """
    intents = _detect_live_intents(question)
    if not intents:
        return None

    parts = []

    if 'kanban' in intents and board_conn is not None:
        try:
            cur = board_conn.cursor()
            cur.execute("""
                SELECT status, COUNT(*) FROM kanban_tasks
                 WHERE deleted_at IS NULL AND archived_at IS NULL
                 GROUP BY status ORDER BY status
            """)
            counts = dict(cur.fetchall())
            # Per-status listings (top N by recency) so the model never has to
            # infer counts from a truncated cross-status sample.
            status_lists = {}
            for status_key in counts:
                cur.execute("""
                    SELECT id, title, owner, progress
                      FROM kanban_tasks
                     WHERE deleted_at IS NULL AND archived_at IS NULL
                       AND status = %s
                     ORDER BY updated_at DESC NULLS LAST
                     LIMIT 12
                """, (status_key,))
                status_lists[status_key] = cur.fetchall()
            cur.close()
            total_active = sum(counts.values())
            status_keys_csv = ', '.join(f"'{s}'" for s in sorted(counts.keys()))
            lines = [
                '## Kanban tasks (live from PG, AUTHORITATIVE)',
                f'Total active (excludes deleted/archived): {total_active}',
                (
                    f'Canonical status vocabulary on this board: {status_keys_csv}.'
                    ' (There is no separate "backlog" column — unstarted work lives'
                    ' in `todo`. "Completed" maps to `done`.)'
                ),
                '',
                (
                    'EXACT COUNTS BY STATUS (use these numbers — the per-status'
                    ' listings below are samples, not the full set):'
                ),
            ]
            for s in sorted(counts.keys()):
                lines.append(f'  - {s}: {counts[s]}')
            lines.append('')
            for s in sorted(counts.keys()):
                rows = status_lists.get(s, [])
                lines.append(f'### {s} ({counts[s]} total, showing up to 12 most recent)')
                for tid, title, owner, progress in rows:
                    lines.append(f'  - {tid}: {title}'
                                 + (f' (owner: {owner})' if owner else '')
                                 + (f' [{progress}%]' if progress else ''))
                if counts[s] > len(rows):
                    lines.append(f'  ... and {counts[s] - len(rows)} more in {s}')
                lines.append('')
            parts.append('\n'.join(lines).rstrip())
        except Exception as e:
            parts.append(f'## Kanban tasks: unavailable ({e})')

    if 'audit' in intents and pg_conn is not None:
        try:
            cur = pg_conn.cursor()
            cur.execute("""
                SELECT id, action_type, status, intent, triggered_by,
                       to_char(planned_at, 'YYYY-MM-DD HH24:MI:SS')
                  FROM zhen_actions
                 ORDER BY id DESC LIMIT 15
            """)
            rows = cur.fetchall()
            cur.close()
            lines = ['## Recent audit (zhen_actions, live from PG)']
            for r in rows:
                lines.append(f'  #{r[0]} [{r[5]}] {r[1]} → {r[2]}'
                             + (f' (by {r[4]})' if r[4] else '')
                             + (f': {r[3]}' if r[3] else ''))
            parts.append('\n'.join(lines))
        except Exception as e:
            parts.append(f'## Recent audit: unavailable ({e})')

    if 'runbooks' in intents:
        # Two parts: list of available runbooks (cached static) +
        # recent executions (live from PG).
        try:
            import glob as g
            rb_files = sorted(
                g.glob(os.path.join(RUNBOOKS_DIR, '**', '*.yaml'),
                       recursive=True))
            names = [os.path.relpath(f, RUNBOOKS_DIR).replace('.yaml', '')
                     for f in rb_files]
            lines = [f'## Runbooks available ({len(names)} total)']
            for n in names[:25]:
                lines.append(f'  - {n}')
            if len(names) > 25:
                lines.append(f'  ... and {len(names) - 25} more')
            parts.append('\n'.join(lines))
        except Exception as e:
            log.debug('[zhen] kanban name list omitted from context: %s', e)

        if pg_conn is not None:
            try:
                cur = pg_conn.cursor()
                cur.execute("""
                    SELECT id, status, intent, elapsed_ms,
                           to_char(planned_at, 'YYYY-MM-DD HH24:MI:SS')
                      FROM zhen_actions
                     WHERE action_type = 'runbook.execute'
                     ORDER BY id DESC LIMIT 10
                """)
                rows = cur.fetchall()
                cur.close()
                if rows:
                    lines = ['## Recent runbook executions (live from PG)']
                    for r in rows:
                        rid, status, intent, elapsed_ms, planned = r
                        lines.append(f'  #{rid} [{planned}] {status} '
                                     f'({elapsed_ms or 0}ms): {intent or ""}')
                    parts.append('\n'.join(lines))
            except Exception as e:
                log.debug('[zhen] recent-runs list omitted from context: %s', e)

    if 'health' in intents:
        # Quick probes; same shape as /api/v1/system/state.
        import urllib.request as _ur
        probes = []
        for label, url in [
            ('vor (retrieval)',     f'{rag.vor_url}/api/health' if rag else ''),
            ('llama-server (LLM)',  f'{rag.inference_url}/health' if rag else ''),
            ('zhen-agentd (gate)',  ZHEN_AGENTD_URL + '/health'),
            ('kanban-app',          'http://127.0.0.1:20001/health'),
            ('wiki',                'http://127.0.0.1:20002/health'),
            ('dashboard-backend',   'http://127.0.0.1:20000/health'),
            ('wotan (msg-bus)',     'http://127.0.0.1:18000/health'),
        ]:
            if not url:
                continue
            try:
                with _ur.urlopen(url, timeout=2) as r:
                    probes.append(f'  - {label}: ok')
            except Exception:
                probes.append(f'  - {label}: DOWN')
        if pg_conn is not None:
            probes.append('  - the well (PG): connected')
        else:
            probes.append('  - the well (PG): disconnected')
        parts.append('## Backend health (live)\n' + '\n'.join(probes))

    if not parts:
        return None
    blob = '\n\n'.join(parts)
    if len(blob) > max_chars:
        blob = blob[:max_chars] + '\n\n[...live context truncated]'
    return blob


@app.route('/health', methods=['GET'])
def health():
    return jsonify({
        'status': 'ok' if rag else 'degraded',
        'rag_ready': rag is not None,
        'well_connected': pg_conn is not None,
        # Open before login: a fixed word, never the reason. The text is on
        # /api/v1/system/state, behind the login.
        'error': 'startup_failed' if startup_error else None,
    })


def _try_command(question):
    """Check if question is a direct command Zhenai can handle without LLM inference.
    Returns (response_dict, True) if handled, (None, False) if not a command."""
    q = question.lower().strip()

    # Help — list all commands
    if q in ('help', 'commands', 'list commands', '?'):
        return {'answer': """**Zhenai Commands** (no LLM needed):

**Operations:**
- `kingdom status` — full dashboard (services, memory, disk, GPU, training, EAST)
- `health` / `status` — service health sweep
- `drift check` / `bailiff` — compare desired vs actual state
- `trust level` — show current trust level

**Runbooks:**
- `list runbooks` — show all 51 runbooks by category
- To run one: `zhen-cli`, `/runbook exec <name>`, then `/confirm <token>`

**Scheduling** (zhen-agentd -scheduler; approved runbooks only):
- `list schedules` — show all scheduled jobs and their last run
- `emergency stop` — pause the scheduler at once
- To change the schedule or resume: `zhen-cli`, `/schedule add`, `/schedule remove` or `/schedule resume`, then `/confirm <token>`

**Memory:**
- `recall <topic>` — search past conversations
- `what did we decide about <X>` — find decisions

**Config:**
- `generate nginx|systemd|haproxy <service> [port]` — generate config templates

Type anything else to ask Zhenai via RAG + Mistral-7B inference.""", 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # Kingdom Status — comprehensive dashboard
    if q in ('kingdom status', 'kingdom', 'full status', 'dashboard'):
        import subprocess as sp
        import urllib.request as ur
        lines = ['**Kingdom Status Report**\n']

        # Services
        services = {
            'wotan': 18000, 'timeguru': 19000,
            'dashboard': 20000, 'kanban': 16668,
            'zhenai': 20103, 'inference': 20100, 'akira': 16699,
        }
        healthy = 0
        for name, port in services.items():
            try:
                ur.urlopen(f'http://localhost:{port}/health', timeout=2)
                healthy += 1
            except Exception as e:
                log.debug('[zhen] health probe failed for %s:%s: %s', name, port, e)
        lines.append(f'**Services:** {healthy}/{len(services)} healthy')

        # Memory
        try:
            with open('/proc/meminfo') as f:
                mem = {}
                for line in f:
                    parts = line.split()
                    if len(parts) >= 2: mem[parts[0].rstrip(':')] = int(parts[1])
            total = mem.get('MemTotal', 0) // 1024
            avail = mem.get('MemAvailable', 0) // 1024
            swap_used = (mem.get('SwapTotal', 0) - mem.get('SwapFree', 0)) // 1024
            lines.append(f'**Memory:** {total - avail}MB / {total}MB (swap: {swap_used}MB)')
        except Exception as e:
            log.debug('[zhen] memory stat unavailable: %s', e)

        # Disk
        try:
            result = sp.run(['df', '-h', '/'], capture_output=True, text=True, timeout=5, check=False)
            for line in result.stdout.strip().split('\n')[1:]:
                parts = line.split()
                lines.append(f'**Disk /:** {parts[2]} used / {parts[1]} ({parts[4]})')
        except Exception as e:
            log.debug('[zhen] disk stat unavailable: %s', e)

        # GPU
        try:
            result = sp.run(['rocm-smi'], capture_output=True, text=True, timeout=5, check=False)
            for line in result.stdout.split('\n'):
                if 'Temp' in line and '°C' in line:
                    lines.append(f'**GPU:** {line.strip()}')
                    break
        except Exception as e:
            log.debug('[zhen] GPU stat unavailable: %s', e)

        # Training
        try:
            # scripts/forge-train.sh writes this log (ADR-092); logpath.sh is
            # the one place that decides where it lives.
            forge_log = sp.run(
                [str(Path(__file__).resolve().parent.parent / 'scripts' / 'lib' / 'logpath.sh'),
                 'forge', 'forge-train.log'],
                capture_output=True, text=True, timeout=5, check=True,
            ).stdout.strip()
            with open(forge_log) as f:
                last = [l for l in f if 'Loss' in l]
                if last:
                    lines.append(f'**Training:** {last[-1].strip()}')
        except Exception as e:
            log.debug('[zhen] training log unavailable: %s', e)

        # Packages
        try:
            result = sp.run(['dpkg', '-l'], capture_output=True, text=True, timeout=5, check=False)
            pkg_count = len([l for l in result.stdout.split('\n') if 'unheaded' in l])
            lines.append(f'**Packages:** {pkg_count} installed')
        except Exception as e:
            log.debug('[zhen] package count unavailable: %s', e)

        # EAST
        try:
            result = sp.run(['ssh', 'govan@east', 'uptime'], capture_output=True, text=True, timeout=5, check=False)
            if result.returncode == 0:
                lines.append(f'**EAST:** {result.stdout.strip()}')
            else:
                lines.append('**EAST:** unreachable')
        except Exception as e:
            log.debug('[zhen] EAST probe failed: %s', e)
            lines.append('**EAST:** unreachable')

        return {'answer': '\n'.join(lines), 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # Runbook commands
    if q in ('list runbooks', 'show runbooks', 'runbooks'):
        import glob as g
        rbs = sorted(g.glob(os.path.join(RUNBOOKS_DIR, '**', '*.yaml'), recursive=True))
        lines = [f"**{len(rbs)} runbooks available:**\n"]
        by_cat = {}
        for rb in rbs:
            rel = os.path.relpath(rb, RUNBOOKS_DIR)
            cat = rel.split(os.sep)[0]
            name = os.path.splitext(os.path.basename(rb))[0]
            by_cat.setdefault(cat, []).append(name)
        for cat in sorted(by_cat):
            lines.append(f"\n**{cat}/** ({len(by_cat[cat])})")
            for name in sorted(by_cat[cat]):
                lines.append(f"  - {name}")
        lines.append("\nTo run one: `zhen-cli`, `/runbook exec <name>`")
        return {'answer': '\n'.join(lines), 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # A runbook does not run from chat: a live run answers to a person at the
    # Champion gate, and this path has no gate. Only a listed name is a
    # command; any other "run ..." is an ordinary question.
    if q.startswith(('run ', 'execute ')):
        name = q.split()[-1]
        if _runbook_path(name):
            return {'answer': f'Runbooks do not run from chat. Use `zhen-cli`: `/runbook exec {name}`, then `/confirm <token>`.',
                    'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # Service health
    if q in ('health', 'service health', 'check health', 'status'):
        import urllib.request as ur
        services = {
            'wotan': 18000, 'timeguru': 19000,
            'dashboard': 20000, 'kanban': 16668,
            'zhenai': 20103, 'inference': 20100,
        }
        lines = ['**Kingdom Service Health:**\n']
        healthy = 0
        for name, port in services.items():
            try:
                ur.urlopen(f'http://localhost:{port}/health', timeout=2)
                lines.append(f'  ✓ {name} (:{port})')
                healthy += 1
            except Exception:
                lines.append(f'  ✗ {name} (:{port})')
        lines.append(f'\n**{healthy}/{len(services)} healthy**')
        return {'answer': '\n'.join(lines), 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # Bailiff — drift detection: compare desired state vs actual state
    if q in ('drift check', 'bailiff', 'check drift', 'drift'):
        import urllib.request as ur
        desired_services = {
            'wotan': 18000, 'timeguru': 19000,
            'dashboard': 20000, 'kanban': 16668,
            'zhenai': 20103, 'inference': 20100, 'akira': 16699,
        }
        lines = ['**Bailiff Drift Report:**\n']
        drifts = 0
        for name, port in desired_services.items():
            try:
                ur.urlopen(f'http://localhost:{port}/health', timeout=2)
                lines.append(f'  ✓ {name} (:{port}) — running')
            except Exception:
                lines.append(f'  ✗ {name} (:{port}) — **DRIFT: should be running but is DOWN**')
                drifts += 1

        # Check systemd units
        import subprocess as sp
        try:
            result = sp.run(['systemctl', 'list-units', '--type=service', '--state=failed', '--no-pager', '-q'],
                          capture_output=True, text=True, timeout=5, check=False)
            failed_units = [l.strip().split()[0] for l in result.stdout.strip().split('\n') if l.strip() and 'unheaded' in l]
            for unit in failed_units:
                lines.append(f'  ⚠ {unit} — **DRIFT: systemd unit FAILED**')
                drifts += 1
        except Exception as e:
            log.debug('[zhen] systemd drift check skipped: %s', e)

        if drifts == 0:
            lines.append('\n**No drift detected.** All services aligned with desired state.')
        else:
            lines.append(f'\n**{drifts} drift(s) detected.** The service-health-sweep runbook has the details.')

        return {'answer': '\n'.join(lines), 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # Config generation: generate nginx|systemd|haproxy <service> <port>
    if q.startswith('generate '):
        parts = q.split()
        if len(parts) < 3:
            return {'answer': 'Usage: `generate nginx|systemd|haproxy <service> [port]`', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

        config_type = parts[1]
        svc_name = parts[2]
        port = int(parts[3]) if len(parts) > 3 else 8080

        if config_type == 'nginx':
            config = f"""# Generated by Zhenai — nginx config for {svc_name}
upstream {svc_name}_backend {{
    server 127.0.0.1:{port};
}}

server {{
    listen 80;
    server_name {svc_name}.unheaded.local;

    location / {{
        proxy_pass http://{svc_name}_backend;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }}

    location /health {{
        proxy_pass http://{svc_name}_backend/health;
    }}
}}"""
        elif config_type == 'systemd':
            config = f"""# Generated by Zhenai — systemd unit for {svc_name}
[Unit]
Description=Unheaded {svc_name}
After=network.target unheaded-wotan.service
Wants=unheaded-wotan.service

[Service]
Type=simple
User=unheaded
Group=unheaded
ExecStart=/opt/unheaded/bin/{svc_name}
Restart=always
RestartSec=5
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/unheaded /var/log/unheaded
Environment=PORT={port}

[Install]
WantedBy=multi-user.target"""
        elif config_type == 'haproxy':
            config = f"""# Generated by Zhenai — haproxy backend for {svc_name}
backend {svc_name}_back
    mode http
    balance roundrobin
    option httpchk GET /health
    http-check expect status 200
    server {svc_name}1 127.0.0.1:{port} check inter 10s fall 3 rise 2"""
        else:
            return {'answer': f'Unknown config type: `{config_type}`. Use nginx, systemd, or haproxy.', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

        fence = {'nginx': 'nginx', 'systemd': 'systemd'}.get(config_type, '')
        return {'answer': f'**Generated {config_type} config for {svc_name} (port {port}):**\n\n```{fence}\n{config}\n```', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # Schedule commands: zhen-agentd -scheduler (raft/zhen_scheduler.py is
    # retired, ADR-028 superseded). Changes go through the Champion gate as
    # schedule_update with this typed command as the direct-user action.
    if q.startswith('schedule ') and 'every' in q:
        # schedule service-health-sweep every 30m
        parts = q.split()
        name = parts[1] if len(parts) > 1 else ''
        interval = parts[-1] if len(parts) > 3 else '30m'
        code, body = zhen_scheduler_client.call(ZHEN_AGENTD_URL, _agentd_headers(), 'add', {'name': name, 'every': interval})
        if code == 200:
            job = body.get('result') or {}
            return {'answer': f'Scheduled `{job.get("name", name)}` (`{job.get("runbook", "?")}`) every {interval}; next run {job.get("next_due", "?")}.', 'model': 'command', 'tokens_used': 0, 'sources': []}, True
        return {'answer': f'Schedule error ({code}): {zhen_scheduler_client.reason(body)}', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    if q.startswith('unschedule '):
        name = q.split(None, 1)[1].strip() if len(q.split()) > 1 else ''
        code, body = zhen_scheduler_client.call(ZHEN_AGENTD_URL, _agentd_headers(), 'remove', {'name': name})
        if code == 200:
            return {'answer': f'Unscheduled `{name}`.', 'model': 'command', 'tokens_used': 0, 'sources': []}, True
        return {'answer': f'Unschedule error ({code}): {zhen_scheduler_client.reason(body)}', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    if q in ('list schedules', 'schedules', 'show schedules'):
        code, body = zhen_scheduler_client.call(ZHEN_AGENTD_URL, _agentd_headers(), 'list')
        if code == 200:
            return {'answer': zhen_scheduler_client.format_list(body), 'model': 'command', 'tokens_used': 0, 'sources': []}, True
        return {'answer': f'Schedule list error ({code}): {zhen_scheduler_client.reason(body)}', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    if q in ('resume schedules', 'resume scheduler'):
        code, body = zhen_scheduler_client.call(ZHEN_AGENTD_URL, _agentd_headers(), 'pause', {'paused': False})
        if code == 200:
            return {'answer': 'Scheduler resumed: due jobs start on the next tick.', 'model': 'command', 'tokens_used': 0, 'sources': []}, True
        return {'answer': f'Resume error ({code}): {zhen_scheduler_client.reason(body)}', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # Emergency stop: pause the scheduler through the gate (no pkill: the
    # daemon is another user's process). A run in flight finishes; nothing
    # new starts until a person resumes it from zhen-cli.
    if q in ('emergency stop', 'stop all', 'kill all'):
        code, body = zhen_scheduler_client.call(ZHEN_AGENTD_URL, _agentd_headers(), 'pause', {'paused': True})
        if code == 200:
            return {'answer': '**EMERGENCY STOP**: the scheduler is paused; no scheduled runbook starts until you resume it: `/schedule resume` in `zhen-cli`, then `/confirm <token>`. A run already in flight finishes (zhen-agentd caps it at 10 minutes).', 'model': 'command', 'tokens_used': 0, 'sources': []}, True
        return {'answer': f'**EMERGENCY STOP FAILED** ({code}): {zhen_scheduler_client.reason(body)}', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # Trust level
    if 'trust level' in q or 'trust' == q:
        return {'answer': f'**Zhenai Trust Level: {TRUST_LEVEL}**\n\nLevel 1: Read-only\nLevel 2: Write (high/critical need approval) ← current\nLevel 3: Autonomous', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # Recall — search past conversations
    if q.startswith('recall '):
        search_term = question[7:].strip()
        if not search_term:
            return {'answer': 'Usage: `recall <topic>` or `recall last week`', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

        # Handle time-based recalls
        days = 30
        if 'last week' in search_term:
            days = 7
            search_term = search_term.replace('last week', '').strip() or 'conversation'
        elif 'yesterday' in search_term:
            days = 1
            search_term = search_term.replace('yesterday', '').strip() or 'conversation'
        elif 'last month' in search_term:
            days = 30
            search_term = search_term.replace('last month', '').strip() or 'conversation'

        if pg_conn is None:
            return {'answer': 'The Well is not connected — conversation history unavailable.', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

        try:
            cur = pg_conn.cursor()
            # Try full-text search first
            cur.execute(
                """SELECT role, content, model, created_at
                   FROM zhen_conversations
                   WHERE created_at > NOW() - INTERVAL '%s days'
                     AND (content ILIKE %s OR
                          (search_vector IS NOT NULL AND search_vector @@ websearch_to_tsquery('english', %s)))
                   ORDER BY created_at DESC
                   LIMIT 20""",
                (days, f'%{search_term}%', search_term),
            )
            rows = cur.fetchall()
            cur.close()

            if not rows:
                # Fallback: any word of the topic, closest first.
                rows = _recall_any_word(search_term, days)
                if not rows:
                    return {'answer': f'No conversations found matching "{search_term}" in the last {days} days.', 'model': 'command', 'tokens_used': 0, 'sources': []}, True
                lines = [f'**Found {len(rows)} messages matching any word of "{search_term}" (last {days} days):**\n']
            else:
                lines = [f'**Found {len(rows)} messages matching "{search_term}" (last {days} days):**\n']

            for role, content, model, created_at in rows:
                ts = created_at.strftime('%Y-%m-%d %H:%M') if created_at else '?'
                prefix = '**You:**' if role == 'user' else f'**Zhenai ({model or "?"}):**'
                lines.append(f'`{ts}` {prefix} {content[:200]}{"..." if len(content) > 200 else ""}\n')

            return {'answer': '\n'.join(lines), 'model': 'command', 'tokens_used': 0, 'sources': []}, True
        except Exception as e:
            return {'answer': f'Recall search error: {e}', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    # "what did we decide about X" — search conversation history for decisions
    if q.startswith(('what did we decide', 'what was decided')):
        topic = q.split('about', 1)[-1].strip().strip('?') if 'about' in q else q.split('decide', 1)[-1].strip().strip('?')
        if not topic:
            return {'answer': 'Usage: `what did we decide about <topic>?`', 'model': 'command', 'tokens_used': 0, 'sources': []}, True
        if pg_conn is None:
            return {'answer': 'The Well is not connected — conversation history unavailable.', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

        try:
            cur = pg_conn.cursor()
            # Search for decision-like patterns in conversations
            cur.execute(
                """SELECT role, content, model, created_at
                   FROM zhen_conversations
                   WHERE (content ILIKE %s OR
                          (search_vector IS NOT NULL AND search_vector @@ websearch_to_tsquery('english', %s)))
                     AND (content ILIKE '%%decided%%' OR content ILIKE '%%decision%%' OR content ILIKE '%%chose%%'
                          OR content ILIKE '%%accepted%%' OR content ILIKE '%%approved%%' OR content ILIKE '%%agreed%%'
                          OR role = 'assistant')
                   ORDER BY created_at DESC
                   LIMIT 10""",
                (f'%{topic}%', topic),
            )
            rows = cur.fetchall()
            cur.close()

            if not rows:
                # Fallback: any word of the topic, closest first.
                rows = _recall_any_word(f"decided {topic}", days=90, k=10)
                if not rows:
                    return {'answer': f'No decisions found about "{topic}" in conversation history.\n\nTry `recall {topic}` for a broader search.', 'model': 'command', 'tokens_used': 0, 'sources': []}, True
                lines = [f'**Decisions about "{topic}" (matching any word):**\n']
            else:
                lines = [f'**Decisions about "{topic}":**\n']
            for role, content, model, created_at in rows:
                ts = created_at.strftime('%Y-%m-%d %H:%M') if created_at else '?'
                prefix = '**You:**' if role == 'user' else '**Zhenai:**'
                lines.append(f'`{ts}` {prefix} {content[:300]}{"..." if len(content) > 300 else ""}\n')

            return {'answer': '\n'.join(lines), 'model': 'command', 'tokens_used': 0, 'sources': []}, True
        except Exception as e:
            return {'answer': f'Decision search error: {e}', 'model': 'command', 'tokens_used': 0, 'sources': []}, True

    return None, False


@app.route('/api/v1/query', methods=['POST'])
def query():
    if not rag:
        return jsonify({'error': f'RAG not initialized: {startup_error}'}), 503

    data = request.json
    question = data.get('question', '').strip()
    if not question:
        return jsonify({'error': 'Question required'}), 400

    # Try direct command handling first (no LLM needed)
    cmd_result, handled = _try_command(question)
    if handled:
        return jsonify({
            'question': question,
            **cmd_result,
            'elapsed_seconds': 0.0,
            'from_command': True,
        })

    file_content = data.get('file_content', None)
    client_session = data.get('session_id', 'default')

    try:
        # WAVE15: memory recall is DISPLAY-ONLY (T1 closure).
        #
        # Pre-rewire behavior: a close enough match returned the cached
        # answer and BYPASSED the live LLM. That was T1 (stored prompt
        # injection via memory replay) by construction — a poisoned prior
        # turn could be cached and replayed without going through the gate.
        #
        # Post-rewire behavior: cached match is fetched as a side-channel
        # ("matched_memory" field on the response), but rag.query() ALWAYS
        # runs the full RAG path. The UI can render the matched memory next
        # to the live answer; it never replaces it.
        memory = _search_memories(question)

        history = _get_history(client_session)

        # Live-state context injection: if the question asks about live
        # system data (kanban tasks, runbook history, audit feed, daemon
        # health), pre-fetch the relevant authoritative state and pass
        # it to the LLM. Without this, the model hallucinates CLI commands
        # ("kanban list --status ...") instead of reading actual rows.
        live_ctx = _build_live_context(question)

        # Identity block — ALWAYS prepended, regardless of question
        # intent. Without this, the model hallucinates "I'm Claude" when
        # asked what model it is (qwen-coder is fine-tuned on a lot of
        # Anthropic-style text). The system prompt instructs the model
        # to read inference_model from the LIVE SYSTEM STATE block;
        # this is what populates that key. Cheap to compute (single
        # /v1/models call) and small (~50 chars), so unconditional.
        identity_block = ''
        try:
            import urllib.request as _ur
            with _ur.urlopen(f'{rag.inference_url}/v1/models', timeout=2) as _r:
                _data = json.loads(_r.read().decode())
                _loaded = (_data.get('data') or [{}])[0].get('id', '')
                if _loaded:
                    _loaded = _loaded.removesuffix('.gguf')
                    identity_block = (
                        f"## Identity (authoritative)\n"
                        f"inference_model: {_loaded}\n"
                        f"served_by: local llama-server on AMD RX 7700 XT (ROCm)\n"
                        f"persona: zhen (真爱), chat surface of the Unheaded Kingdom\n"
                    )
        except Exception as e:
            log.debug('[zhen] inference metadata omitted from context: %s', e)
        if identity_block:
            live_ctx = identity_block + ('\n\n' + live_ctx if live_ctx else '')

        start = time.time()
        try:
            result = rag.query(question, file_content=file_content, history=history,
                               live_context=live_ctx)
        except AgentdGateUnavailable as gate_err:
            # The gate is required: never answer around it.
            return jsonify({'error': str(gate_err), 'gate': 'zhen-agentd'}), 503
        elapsed = time.time() - start
        elapsed_ms = int(elapsed * 1000)

        sources_list = [
            {
                'id': c['id'],
                'source': c['source'],
                'type': c['type'],
                'preview': c['content'][:200],
                'distance': c['distance'],
            }
            for c in result['retrieved'][:5]
        ]

        result_model = result.get('model', 'qwen2.5-coder-7b-instruct')

        # Track conversation history for follow-ups
        _add_to_history(client_session, 'user', question)
        _add_to_history(client_session, 'assistant', result['answer'])

        # Log to The Well (optional)
        _pg_log('user', question)
        _pg_log('assistant', result['answer'],
                sources=json.dumps(sources_list),
                model=result_model,
                tokens_output=result['tokens_used'],
                elapsed_ms=elapsed_ms)

        return jsonify({
            'question': result['question'],
            'answer': result['answer'],
            'sources': sources_list,
            'tokens_used': result['tokens_used'],
            'elapsed_seconds': round(elapsed, 2),
            'model': result_model,
            # WAVE15 side-channel: matched memory shown in the UI alongside
            # the live answer; never replaces it. None when no match.
            'matched_memory': memory,
        })
    except Exception as e:
        return jsonify({'error': str(e)}), 500


@app.route('/api/v1/search', methods=['POST'])
def search():
    """Semantic search only — no generation"""
    if not rag:
        return jsonify({'error': 'RAG not initialized'}), 503

    data = request.json
    query_text = data.get('query', '').strip()
    k = min(data.get('k', 10), 50)

    if not query_text:
        return jsonify({'error': 'Query required'}), 400

    results = rag.retrieve(query_text, k=k)
    return jsonify({
        'query': query_text,
        'results': [
            {
                'id': r['id'],
                'source': r['source'],
                'type': r['type'],
                'content': r['content'][:500],
                'distance': r['distance'],
            }
            for r in results
        ],
        'total': len(results),
    })


# ──────────────────────────────────────────────────────────────────────
# /api/v1/models — list + switch (ADR-060)
#
# GET  /api/v1/models           → list allowlisted model keys (parsed
#                                  once at boot from scripts/switch-model.sh
#                                  MODEL_FILE entries; cached in process)
# POST /api/v1/models/switch    → proxy to cmd/zhen-agentd /api/v1/tool/exec
#                                  with tool=model_switch + direct-user
#                                  justification. The daemon's
#                                  pkg/champion ModelSwap enforces:
#                                    - allowlist (defense-in-depth here too)
#                                    - single-flight (T13)
#                                    - script-hash TOCTOU (T15)
#                                    - 6-min subprocess cap (T19)
#                                  Returns the daemon's body verbatim plus
#                                  status code, so the UI can surface
#                                  exactly what happened.
# ──────────────────────────────────────────────────────────────────────


_MODEL_KEYS_CACHE = None
_MODEL_FILE_TO_KEY_CACHE = None


def _load_model_keys():
    """Parse scripts/switch-model.sh once and cache MODEL_FILE keys + filename map.

    Returns the keys in declaration order. Also populates
    _MODEL_FILE_TO_KEY_CACHE: gguf-basename → key, so we can back-map
    llama-server's /v1/models response to a canonical sidebar-dropdown
    key (the key the UI just sent in the swap request).

    Mirrors the Go-side parseModelKeys() in pkg/champion/modelswap.go.
    """
    global _MODEL_KEYS_CACHE, _MODEL_FILE_TO_KEY_CACHE
    if _MODEL_KEYS_CACHE is not None:
        return _MODEL_KEYS_CACHE

    project_root = os.environ.get('UNHEADED_ROOT', PROJECT_ROOT)
    script_path = os.path.join(project_root, 'scripts', 'switch-model.sh')
    keys = []
    file_to_key = {}
    seen = set()
    try:
        import re as _re
        key_re = _re.compile(r'^MODEL_FILE\[([a-z0-9][a-z0-9-]*)\]="([^"]+)"')
        with open(script_path, 'r') as f:
            for line in f:
                m = key_re.match(line)
                if m and m.group(1) not in seen:
                    key = m.group(1)
                    fname = m.group(2)
                    keys.append(key)
                    seen.add(key)
                    # Index both with and without .gguf extension for
                    # tolerant matching against llama-server output
                    # (which sometimes strips, sometimes keeps the .gguf).
                    file_to_key[fname] = key
                    if fname.endswith('.gguf'):
                        file_to_key[fname[:-5]] = key
    except Exception as e:
        app.logger.warning(f'load_model_keys: {e}')
        keys = []

    _MODEL_KEYS_CACHE = keys
    _MODEL_FILE_TO_KEY_CACHE = file_to_key
    return keys


def _live_loaded_key():
    """Return the dropdown key that matches llama-server's currently-loaded
    model file, or None if llama-server is unreachable / serving an
    unregistered file. Source-of-truth for the UI dropdown's "current"
    label after a swap.
    """
    _load_model_keys()  # populate _MODEL_FILE_TO_KEY_CACHE if needed
    if not rag:
        return None
    try:
        import urllib.request as _ur
        with _ur.urlopen(f'{rag.inference_url}/v1/models', timeout=2) as resp:
            data = json.loads(resp.read().decode())
            loaded = (data.get('data') or [{}])[0].get('id', '')
            return _MODEL_FILE_TO_KEY_CACHE.get(loaded)
    except Exception:
        return None


@app.route('/api/v1/models', methods=['GET'])
def list_models():
    """List the allowlisted model keys the operator can swap to.

    The keys come from scripts/switch-model.sh (MODEL_FILE bash array).
    The daemon's pkg/champion enforces the same allowlist, so this list
    can be trusted to drive the UI dropdown.
    """
    keys = _load_model_keys()
    # `current` is the *sidebar key* (e.g. "qwen-coder-14b") matching
    # what llama-server is actually serving, NOT rag.model_name (which
    # is the env-set display label captured at boot). Sidebar dropdown
    # checks current === selected to decide when a swap is complete.
    current_key = _live_loaded_key()
    return jsonify({
        'keys':    keys,
        'current': current_key,
        # Display label for the sidebar status line — convenience for UIs
        # that want to render the friendly name. Comes from llama-server
        # fresh; stale env value is the fallback.
        'current_label': rag.model_name if (rag and current_key is None) else None,
        'count':   len(keys),
    })


@app.route('/api/v1/models/switch', methods=['POST'])
def switch_model():
    """Proxy to cmd/zhen-agentd /api/v1/tool/exec with tool=model_switch.

    Body: {"key": "<allowlisted-key>"}
    Returns the daemon's body verbatim with the same HTTP status. UI
    polls /api/v1/stats for the model name to update once the swap
    completes (45s-3min depending on which model).
    """
    if not request.is_json:
        return jsonify({'error': 'expected JSON body'}), 400

    body = request.get_json(silent=True) or {}
    key = body.get('key', '').strip()
    if not key:
        return jsonify({'error': 'missing required field: key'}), 400

    # Defense in depth: pre-allowlist check on the Python side too. The
    # daemon will reject if we miss something, but failing fast here
    # gives the UI a tighter loop.
    keys = _load_model_keys()
    if key not in keys:
        return jsonify({
            'error':   f'unknown model key: {key}',
            'allowed': keys,
        }), 400

    import urllib.error as _ue
    import urllib.request as _ur
    agentd_url = ZHEN_AGENTD_URL
    payload = {
        'tool': 'model_switch',
        'args': {'key': key},
        'session_id':    f'modelswap-{key}-{int(time.time())}',
        'emitted_by':    'zhen-web-ui',
        'justification': [{
            'topic':        'user-clicked-model-switch',
            'category':     'user-action',
            'source_kind':  'user-action',
            'source_trust': 'direct-user',
            'source_label': '/api/v1/models/switch',
        }],
    }
    req_body = json.dumps(payload).encode('utf-8')
    req = _ur.Request(
        f'{agentd_url}/api/v1/tool/exec',
        data=req_body,
        headers=_agentd_headers(),
        method='POST',
    )
    # 7-minute cap matches the daemon's 6-min subprocess limit + buffer
    # for round-trip + chat-template init on cold-cache loads. A swap is held
    # for the person: the answer carries a pending_token to redeem here.
    try:
        with _ur.urlopen(req, timeout=420) as resp:
            return jsonify(json.loads(resp.read().decode('utf-8'))), resp.status
    except _ue.HTTPError as e:
        try:
            held = json.loads(e.read().decode('utf-8'))
        except Exception:
            return jsonify({'status': 'error', 'reason': str(e)}), e.code or 502
        if isinstance(held, dict) and held.get('pending_token'):
            held['confirm_endpoint'] = CONFIRM_ENDPOINT
        return jsonify(held), e.code
    except _ue.URLError as e:
        return jsonify({
            'status': 'error',
            'error':  f'zhen-agentd unreachable at {agentd_url}: {e}',
            'note':   'Start the daemon: `sudo systemctl start zhen-agentd`, or `raft/start-zhen.sh -gated` (it runs bin/release/zhen-agentd).',
        }), 503
    except Exception as e:
        return jsonify({'status': 'error', 'error': str(e)}), 500


@app.route('/api/v1/stats', methods=['GET'])
def stats():
    """Backend and memory-match stats — WAVE15 rewire shape.

    Pre-rewire reported FAISS index size and per-ring chunk counts.
    Post-rewire vor is the substrate and the app keeps no index or model
    of its own: the memory match is a full-text query in the Well.
    """
    if not rag:
        return jsonify({'error': 'RAG not initialized'}), 503

    # Probe vor for canonical retrieval-index size (best-effort — vor
    # may not always answer in time; treat the stats endpoint as
    # informational, not gating).
    vor_health = None
    try:
        import urllib.request as _ur
        with _ur.urlopen(f'{rag.vor_url}/api/health', timeout=2) as resp:
            vor_health = json.loads(resp.read().decode())
    except Exception:
        vor_health = None

    # Live model name from llama-server's /v1/models — this is the source
    # of truth after a swap (ADR-060). rag.model_name is the env-set
    # display label captured at boot; if Stevie swaps via the sidebar
    # dropdown, llama-server moves to the new GGUF but rag.model_name
    # would otherwise stay stale, causing the UI's poll-after-swap to
    # never confirm completion. Read live; fall back to the env label
    # when llama-server is unreachable.
    inference_model = rag.model_name
    try:
        import urllib.request as _ur
        with _ur.urlopen(f'{rag.inference_url}/v1/models', timeout=2) as resp:
            data = json.loads(resp.read().decode())
            loaded = (data.get('data') or [{}])[0].get('id', '')
            if loaded:
                # llama-server returns the GGUF basename (e.g.
                # "Qwen2.5-Coder-14B-Instruct-Q4_K_M.gguf"). Strip the
                # .gguf suffix to get a friendlier label without losing
                # the file-identity match the UI poll needs.
                loaded = loaded.removesuffix('.gguf')
                inference_model = loaded
    except Exception as e:
        log.debug('[zhen] could not resolve the loaded model label: %s', e)

    return jsonify({
        'backend':           'vor',
        'vor_url':           rag.vor_url,
        'vor_health':        vor_health,
        'inference_url':     rag.inference_url,
        'inference_model':   inference_model,
        'memory_match':      'postgres full-text (english)',
        'local_max_tokens':  rag.local_max_tokens,
        'memory_recall':     'display-only (T1 closed)',
    })


@app.route('/api/v1/corpus/stats', methods=['GET'])
def corpus_stats():
    """Corpus statistics — DEPRECATED post-WAVE15 rewire.

    Pre-rewire this scanned every JSONL file in raft/corpus/ counting lines.
    The scan over the 2.3 GB ring_all.jsonl was the proximate cause of the
    Werkzeug dev-server deadlock observed 2026-05-02 (one request held the
    GIL for 6+ minutes while subsequent requests piled up in CLOSE-WAIT).

    Post-rewire vor is the retrieval substrate; per-ring chunk counts no
    longer exist as a concept. Refer the caller to vor's /api/health for
    the canonical index size.
    """
    return jsonify({
        'status':       'deprecated',
        'reason':       'WAVE15 rewire: vor is now the retrieval substrate; per-ring chunk counts no longer apply.',
        'backend':      'vor',
        'vor_health':   f'{rag.vor_url if rag else "?"}/api/health',
        'note':         'see docs/battle-plans/WAVE15-ZHENAI-REWIRE.md §Phase 1 step 1.5',
    })


# ──────────────────────────────────────────────────────────────────────
# Operator interaction surface (post-WAVE15) — endpoints that drive the
# inline-action / dashboard / sidebar UI views. All read-only here;
# mutations go through cmd/zhen-agentd /api/v1/tool/exec (Champion gate).
# ──────────────────────────────────────────────────────────────────────


@app.route('/api/v1/system/state', methods=['GET'])
def system_state():
    """Live aggregator: backend health + counts for the operator views.

    Returned shape is intentionally flat + JSON-friendly so the UI can
    render any subset without conditional unpacking. Each backend probe
    is bounded by a 2 s timeout; if a backend is down its slot is null
    and the operator sees that clearly in the UI.
    """
    import urllib.request as _ur
    state = {
        'timestamp': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'webui':     {'status': 'ok', 'rag_ready': rag is not None,
                      'well_connected': pg_conn is not None,
                      'startup_error': startup_error},
    }

    # vor
    try:
        with _ur.urlopen(f'{rag.vor_url}/api/health' if rag else '', timeout=2) as r:
            state['vor'] = json.loads(r.read())
    except Exception:
        state['vor'] = None

    # llama-server inference
    try:
        with _ur.urlopen(f'{rag.inference_url}/v1/models' if rag else '', timeout=2) as r:
            d = json.loads(r.read())
            models = d.get('models') or d.get('data') or []
            state['llama_server'] = {
                'status': 'ok',
                'model':  (models[0].get('name') or models[0].get('id') if models else None),
            }
    except Exception:
        state['llama_server'] = None

    # zhen-agentd (mutation gate)
    try:
        agentd_url = ZHEN_AGENTD_URL
        with _ur.urlopen(f'{agentd_url}/health', timeout=2) as r:
            state['agentd'] = {'status': 'ok', 'url': agentd_url}
    except Exception:
        state['agentd'] = None

    # kanban-app (operator front-door)
    try:
        with _ur.urlopen('http://127.0.0.1:20001/health', timeout=2) as r:
            d = json.loads(r.read())
            state['kanban'] = {
                'status':         d.get('status'),
                'wotan_enabled':  d.get('wotan_enabled'),
                'url':            'http://localhost:20001',
            }
    except Exception:
        state['kanban'] = None

    # wiki (read-only)
    try:
        with _ur.urlopen('http://127.0.0.1:20002/health', timeout=2) as r:
            state['wiki'] = {'status': 'ok', 'url': 'http://localhost:20002'}
    except Exception:
        state['wiki'] = None

    # dashboard-backend (Prometheus + WebSocket metrics surface)
    try:
        with _ur.urlopen('http://127.0.0.1:20000/health', timeout=2) as r:
            d = json.loads(r.read())
            state['dashboard'] = {
                'status': d.get('status', 'ok'),
                'url':    'http://localhost:20000',
            }
    except Exception:
        state['dashboard'] = None

    # wotan (message bus — HTTP control + gRPC streaming)
    try:
        with _ur.urlopen('http://127.0.0.1:18000/health', timeout=2) as r:
            d = json.loads(r.read())
            state['wotan'] = {
                'status':         d.get('status', 'ok'),
                'rooms':          d.get('rooms', 0),
                'total_members':  d.get('total_members', 0),
                'url':            'http://localhost:18000',
                'grpc':           'localhost:18001',
            }
    except Exception:
        state['wotan'] = None

    return jsonify(state)


@app.route('/api/v1/audit/recent', methods=['GET'])
def audit_recent():
    """Recent zhen_actions audit rows. Operator-visible audit trail.

    Query params:
      limit (int, default 25, max 200) — how many rows to return
      action_type (optional) — filter by action_type prefix (e.g. 'runbook')
    """
    limit = min(int(request.args.get('limit', 25)), 200)
    action_type_filter = request.args.get('action_type', '').strip()

    if pg_conn is None:
        return jsonify({'rows': [], 'error': 'The Well not connected'}), 503
    try:
        cur = pg_conn.cursor()
        if action_type_filter:
            cur.execute("""
                SELECT id, action_type, status, intent, parameters, result_summary,
                       error, triggered_by, planned_at, completed_at, elapsed_ms
                  FROM zhen_actions
                 WHERE action_type LIKE %s
                 ORDER BY id DESC
                 LIMIT %s
            """, (action_type_filter + '%', limit))
        else:
            cur.execute("""
                SELECT id, action_type, status, intent, parameters, result_summary,
                       error, triggered_by, planned_at, completed_at, elapsed_ms
                  FROM zhen_actions
                 ORDER BY id DESC
                 LIMIT %s
            """, (limit,))
        rows = []
        for r in cur.fetchall():
            rows.append({
                'id':              r[0],
                'action_type':     r[1],
                'status':          r[2],
                'intent':          r[3],
                'parameters':      r[4],
                'result_summary':  r[5],
                'error':           r[6],
                'triggered_by':    r[7],
                'planned_at':      r[8].isoformat() if r[8] else None,
                'completed_at':    r[9].isoformat() if r[9] else None,
                'elapsed_ms':      r[10],
            })
        cur.close()
        return jsonify({'rows': rows, 'limit': limit})
    except Exception as e:
        return jsonify({'rows': [], 'error': str(e)}), 500


@app.route('/api/v1/kanban/summary', methods=['GET'])
def kanban_summary():
    """Per-column kanban task counts + a sample of recent task titles.

    Reads directly from `unheaded_app.kanban_tasks` — the store cmd/kanban-app
    writes to (WELL_DB). Avoids an HTTP round-trip to kanban-app's own /api
    endpoint and keeps this responsive even when kanban-app is restarting.
    """
    if pg_conn is None:
        return jsonify({'error': 'The Well not connected'}), 503
    try:
        cur = pg_conn.cursor()
        cur.execute("""
            SELECT status, COUNT(*)
              FROM kanban_tasks
             WHERE deleted_at IS NULL AND archived_at IS NULL
             GROUP BY status
             ORDER BY status
        """)
        counts = {row[0]: row[1] for row in cur.fetchall()}
        cur.execute("""
            SELECT id, title, status, owner, progress, updated_at
              FROM kanban_tasks
             WHERE deleted_at IS NULL AND archived_at IS NULL
             ORDER BY updated_at DESC NULLS LAST
             LIMIT 10
        """)
        recent = [
            {
                'id':          r[0],
                'title':       r[1],
                'status':      r[2],
                'owner':       r[3],
                'progress':    r[4],
                'updated_at':  r[5].isoformat() if r[5] else None,
            }
            for r in cur.fetchall()
        ]
        cur.close()
        return jsonify({
            'counts':          counts,
            'total':           sum(counts.values()),
            'recent_tasks':    recent,
            'kanban_url':      'http://localhost:20001',
        })
    except Exception as e:
        return jsonify({'error': str(e)}), 500


@app.route('/api/v1/runbooks/recent', methods=['GET'])
def runbooks_recent():
    """Recent runbook executions from zhen_actions audit.

    Filters action_type='runbook.execute' and returns last N. Used by the
    dashboard tab + sidebar's "Recent runbook outputs" surface.
    """
    limit = min(int(request.args.get('limit', 10)), 50)
    if pg_conn is None:
        return jsonify({'rows': [], 'error': 'The Well not connected'}), 503
    try:
        cur = pg_conn.cursor()
        cur.execute("""
            SELECT id, status, intent, parameters, result_summary,
                   error, planned_at, completed_at, elapsed_ms
              FROM zhen_actions
             WHERE action_type = 'runbook.execute'
             ORDER BY id DESC
             LIMIT %s
        """, (limit,))
        rows = []
        for r in cur.fetchall():
            rows.append({
                'id':              r[0],
                'status':          r[1],
                'intent':          r[2],
                'parameters':      r[3],
                'result_summary':  r[4],
                'error':           r[5],
                'planned_at':      r[6].isoformat() if r[6] else None,
                'completed_at':    r[7].isoformat() if r[7] else None,
                'elapsed_ms':      r[8],
            })
        cur.close()
        return jsonify({'rows': rows})
    except Exception as e:
        return jsonify({'rows': [], 'error': str(e)}), 500


# ──────────────────────────────────────────────────────────────────────
# end operator interaction surface
# ──────────────────────────────────────────────────────────────────────


@app.route('/api/v1/context', methods=['POST'])
def get_context():
    """Claude Code calls this to get relevant context before working on a task."""
    if not rag:
        return jsonify({'error': f'RAG not initialized: {startup_error}'}), 503

    data = request.json or {}
    task = data.get('task', '').strip()
    if not task:
        return jsonify({'error': 'task is required'}), 400

    k = min(data.get('k', 10), 50)

    try:
        results = rag.retrieve(task, k=k)
        max_dist = max((r['distance'] for r in results), default=1.0) or 1.0
        context = []
        for r in results:
            context.append({
                'source': r['source'],
                'type': r['type'],
                'content': r['content'],
                'relevance': round(1.0 - (r['distance'] / (max_dist * 1.5)), 4),
            })
        return jsonify({'task': task, 'k': k, 'context': context})
    except Exception as e:
        return jsonify({'error': str(e)}), 500


@app.route('/api/v1/skills', methods=['GET'])
def list_skills():
    """List all Kingdom skills Zhen knows about."""
    skills_dir = SKILLS_DIR
    skills = []

    for skill_file in sorted(skills_dir.glob('*.skill')):
        name = skill_file.stem
        description = ""
        triggers = []
        try:
            import zipfile
            with zipfile.ZipFile(skill_file, 'r') as zf:
                for zname in zf.namelist():
                    if zname.endswith('SKILL.md'):
                        text = zf.read(zname).decode('utf-8', errors='ignore')
                        if text.startswith('---'):
                            end = text.find('---', 3)
                            if end > 0:
                                front = text[3:end]
                                in_desc = False
                                desc_lines = []
                                for line in front.split('\n'):
                                    if line.strip().startswith('description:'):
                                        val = line.split(':', 1)[1].strip()
                                        if val and val != '|':
                                            desc_lines.append(val)
                                        in_desc = True
                                    elif in_desc and line.startswith(('  ', '\t')):
                                        desc_lines.append(line.strip())
                                    elif in_desc:
                                        in_desc = False
                                    if 'Triggers:' in line or 'triggers:' in line.lower():
                                        trig_text = line.split(':', 1)[1].strip() if ':' in line else ''
                                        triggers = [t.strip().rstrip('.') for t in trig_text.split(',') if t.strip()]
                                description = ' '.join(desc_lines).strip()
                        break
        except Exception as e:
            log.debug('[zhen] runbook description parse failed: %s', e)

        skills.append({
            'name': name,
            'description': description[:300] if description else f"Kingdom skill: {name}",
            'triggers': triggers[:20],
            'file': str(skill_file.name),
        })

    return jsonify({'skills': skills, 'total': len(skills)})


@app.route('/api/v1/skill/<name>', methods=['GET'])
def get_skill(name):
    """Return the full content of a specific skill."""
    skills_dir = SKILLS_DIR

    skill_zip = skills_dir / f'{name}.skill'
    if skill_zip.exists():
        try:
            import zipfile
            with zipfile.ZipFile(skill_zip, 'r') as zf:
                for zname in zf.namelist():
                    if zname.endswith('SKILL.md'):
                        content = zf.read(zname).decode('utf-8', errors='ignore')
                        return jsonify({
                            'name': name,
                            'source': f'skills/{name}.skill',
                            'content': content,
                            'size': len(content),
                        })
        except Exception as e:
            return jsonify({'error': f'Failed to read skill zip: {e}'}), 500

    skill_dir = skills_dir / name
    skill_md = skill_dir / 'SKILL.md'
    if skill_md.exists():
        content = skill_md.read_text(encoding='utf-8', errors='ignore')
        return jsonify({
            'name': name,
            'source': f'skills/{name}/SKILL.md',
            'content': content,
            'size': len(content),
        })

    files_zip = skill_dir / 'files.zip'
    if files_zip.exists():
        try:
            import zipfile
            with zipfile.ZipFile(files_zip, 'r') as zf:
                for zname in zf.namelist():
                    if zname.endswith('SKILL.md'):
                        content = zf.read(zname).decode('utf-8', errors='ignore')
                        return jsonify({
                            'name': name,
                            'source': f'skills/{name}/files.zip:SKILL.md',
                            'content': content,
                            'size': len(content),
                        })
        except Exception as e:
            return jsonify({'error': f'Failed to read files.zip: {e}'}), 500

    return jsonify({'error': f'Skill not found: {name}'}), 404


@app.route('/api/v1/conversations', methods=['GET'])
def list_conversations():
    """List recent conversations from The Well."""
    if pg_conn is None:
        return jsonify({'error': 'The Well is not connected', 'conversations': []}), 200

    limit = min(int(request.args.get('limit', 50)), 200)
    try:
        cur = pg_conn.cursor()
        cur.execute(
            """SELECT id, session_id, role, content, sources, model,
                      tokens_input, tokens_output, elapsed_ms, created_at
               FROM zhen_conversations
               ORDER BY created_at DESC
               LIMIT %s""",
            (limit,),
        )
        rows = cur.fetchall()
        cur.close()
        conversations = []
        for r in rows:
            conversations.append({
                'id': r[0],
                'session_id': r[1],
                'role': r[2],
                'content': r[3],
                'sources': r[4] if r[4] else [],
                'model': r[5],
                'tokens_input': r[6],
                'tokens_output': r[7],
                'elapsed_ms': r[8],
                'created_at': r[9].isoformat() if r[9] else None,
            })
        return jsonify({'conversations': conversations, 'total': len(conversations)})
    except Exception as e:
        log.warning(f"[zhen] Failed to list conversations: {e}")
        return jsonify({'error': str(e), 'conversations': []}), 500


@app.route('/api/v1/conversations/search', methods=['GET'])
def search_conversations():
    """Full-text search over conversations using PostgreSQL tsvector."""
    if pg_conn is None:
        return jsonify({'error': 'The Well is not connected', 'results': []}), 200

    q = request.args.get('q', '').strip()
    if not q:
        return jsonify({'error': 'q parameter required', 'results': []}), 400

    limit = min(int(request.args.get('limit', 20)), 100)
    try:
        cur = pg_conn.cursor()
        cur.execute(
            """SELECT id, session_id, role, content, sources, model,
                      tokens_input, tokens_output, elapsed_ms, created_at,
                      ts_rank(search_vector, websearch_to_tsquery('english', %s)) AS rank
               FROM zhen_conversations
               WHERE search_vector @@ websearch_to_tsquery('english', %s)
               ORDER BY rank DESC, created_at DESC
               LIMIT %s""",
            (q, q, limit),
        )
        rows = cur.fetchall()
        cur.close()
        results = []
        for r in rows:
            results.append({
                'id': r[0],
                'session_id': r[1],
                'role': r[2],
                'content': r[3],
                'sources': r[4] if r[4] else [],
                'model': r[5],
                'tokens_input': r[6],
                'tokens_output': r[7],
                'elapsed_ms': r[8],
                'created_at': r[9].isoformat() if r[9] else None,
                'rank': float(r[10]),
            })
        return jsonify({'query': q, 'results': results, 'total': len(results)})
    except Exception as e:
        log.warning(f"[zhen] Failed to search conversations: {e}")
        return jsonify({'error': str(e), 'results': []}), 500


# ---------------------------------------------------------------------------
# New endpoints: Remember, Forget, Teach, Generate-File
# ---------------------------------------------------------------------------

@app.route('/api/v1/remember', methods=['POST'])
def remember():
    """Mark an answer as worth remembering for future queries."""
    if pg_conn is None:
        return jsonify({'error': 'The Well is not connected — cannot persist memories'}), 503

    data = request.json or {}
    question = data.get('question', '').strip()
    answer = data.get('answer', '').strip()
    model = data.get('model', '')

    if not question or not answer:
        return jsonify({'error': 'question and answer required'}), 400

    try:
        # No embedding is written (2026-12-22): recall reads question and
        # answer. The column stays, NULL in new rows.
        cur = pg_conn.cursor()
        cur.execute(
            """INSERT INTO zhen_memories (question, answer, source, model)
               VALUES (%s, %s, 'user', %s)
               RETURNING id""",
            (question, answer, model),
        )
        mem_id = cur.fetchone()[0]
        cur.close()

        return jsonify({'status': 'remembered', 'memory_id': mem_id})
    except Exception as e:
        log.warning(f"[zhen] Failed to remember: {e}")
        return jsonify({'error': str(e)}), 500


@app.route('/api/v1/forget', methods=['POST'])
def forget():
    """Remove a memory by ID."""
    if pg_conn is None:
        return jsonify({'error': 'The Well is not connected'}), 503

    data = request.json or {}
    memory_id = data.get('memory_id')
    if not memory_id:
        return jsonify({'error': 'memory_id required'}), 400

    try:
        cur = pg_conn.cursor()
        cur.execute("DELETE FROM zhen_memories WHERE id = %s", (memory_id,))
        cur.close()
        return jsonify({'status': 'forgotten', 'memory_id': memory_id})
    except Exception as e:
        return jsonify({'error': str(e)}), 500


@app.route('/api/v1/teach', methods=['POST'])
def teach():
    """Submit text for Zhen to learn — DEPRECATED post-WAVE15 rewire.

    Pre-rewire this appended chunks to the live FAISS index + ring_all.jsonl.
    Teaching now goes through zhen-cli `/teach <title> | <text>`: zhen-agentd
    queues a teach_write, and `zhen-claude confirm approve` is the only writer
    of /var/zhen/projects/zhen-taught (DP-309). This web UI has no route to it.

    Returning HTTP 410 (Gone) so callers know to migrate.
    """
    return jsonify({
        'status': 'deprecated',
        'reason': 'WAVE15 rewire: live-index teaching is no longer wired. Drop a markdown file under ~/.config/vor/sources/<your-source>/ and vor will index it.',
        'note':   'see docs/battle-plans/WAVE15-ZHENAI-REWIRE.md §Phase 1 step 1.5',
    }), 410


@app.route('/api/v1/generate-file', methods=['POST'])
def generate_file():
    """Generate a downloadable file from content.

    Request: {"filename": "hello.go", "content": "package main..."}
    Response: file download
    """
    data = request.json or {}
    filename = data.get('filename', 'output.txt').strip()
    content = data.get('content', '')

    if not content:
        return jsonify({'error': 'content required'}), 400

    # Sanitize filename (no path traversal)
    filename = Path(filename).name
    if not filename:
        filename = 'output.txt'

    buf = io.BytesIO(content.encode('utf-8'))
    buf.seek(0)

    return send_file(
        buf,
        as_attachment=True,
        download_name=filename,
        mimetype='text/plain',
    )


# ──────────────────────────────────────────────────────────────────────
# Champion API — Trust Level 1 (read-only operations, all audited)
# ADR-019: Zhen Champion Agent
# ──────────────────────────────────────────────────────────────────────

CHAMPION_ALLOWED = [
    PROJECT_ROOT + os.sep,
    '/var/zhen/',
]
CHAMPION_DENIED = ['.ssh', '.env', 'credentials', 'secrets', 'shadow', 'id_rsa', 'id_ed25519']
CHAMPION_DENIED_SUFFIXES = ('.key', '.pem')


def _champion_denied(path):
    """The denied pattern in path, or None. Key material goes by file suffix,
    and .git is a path component, so .gitignore stays readable."""
    for denied in CHAMPION_DENIED:
        if denied in path:
            return denied
    if path.lower().endswith(CHAMPION_DENIED_SUFFIXES):
        return os.path.splitext(path)[1]
    if '.git' in path.split(os.sep):
        return '.git'
    return None


def champion_validate_path(path):
    """Validate path is within sandbox, as given and as resolved, so a link
    cannot lead a read out of it. Returns (real_path, error)."""
    if '..' in path:
        return None, 'Path traversal blocked'
    abs_path = os.path.abspath(os.path.expanduser(path))
    real_path = os.path.realpath(abs_path)
    for candidate in (abs_path, real_path):
        denied = _champion_denied(candidate)
        if denied:
            return None, f'Path contains denied pattern: {denied}'
    for allowed in CHAMPION_ALLOWED:
        root = os.path.realpath(os.path.expanduser(allowed))
        if real_path.startswith(root + os.sep):
            return real_path, None
    return None, 'Path outside sandbox'


@app.route('/api/v1/champion/read', methods=['POST'])
def champion_read():
    """Read a file within the sandbox. Logged to action history."""
    data = request.get_json(force=True)
    path = data.get('path', '')
    if not path:
        return jsonify({'error': 'path required'}), 400

    abs_path, err = champion_validate_path(path)
    if err:
        return jsonify({'error': err, 'path': path}), 403

    try:
        with open(abs_path, 'r', errors='replace') as f:
            content = f.read(1_000_000)  # 1MB limit
        return jsonify({
            'path': abs_path,
            'content': content,
            'size': len(content),
        })
    except FileNotFoundError:
        return jsonify({'error': 'File not found', 'path': abs_path}), 404
    except Exception as e:
        return jsonify({'error': str(e)}), 500


@app.route('/api/v1/champion/health', methods=['GET'])
def champion_health():
    """Check health of all Kingdom services."""
    import urllib.request
    services = {
        'wotan': 18000, 'timeguru': 19000,
        'dashboard': 20000, 'kanban': 16668,
        'zhen': 20103, 'inference': 20100,
    }
    results = []
    for name, port in services.items():
        try:
            req = urllib.request.Request(f'http://localhost:{port}/health', method='GET')
            with urllib.request.urlopen(req, timeout=2) as resp:
                results.append({'name': name, 'port': port, 'status': 'healthy', 'code': resp.status})
        except Exception:
            results.append({'name': name, 'port': port, 'status': 'unhealthy', 'code': 0})
    return jsonify({'services': results, 'healthy': sum(1 for r in results if r['status'] == 'healthy'), 'total': len(results)})


# ──────────────────────────────────────────────────────────────────────
# Runbook API — Standalone execution (no Claude Code needed)
# ADR-024: Zhen Runbook Automation
# ──────────────────────────────────────────────────────────────────────

RUNBOOKS_DIR = os.path.join(PROJECT_ROOT, 'runbooks')

# Trust levels — controls what Zhenai can do autonomously vs what needs approval
# Mirrors real NOC/sysadmin permission model:
#   Level 1: Read — always allowed (health checks, file reads, corpus search)
#   Level 2: Write with snapshot — allowed for low-risk runbooks (dry-run always allowed)
#   Level 3: Destructive/sudo — requires human approval (high/critical risk runbooks)
TRUST_LEVEL = int(os.environ.get('ZHENAI_TRUST_LEVEL', '2'))

# Risk levels that require approval at each trust level
RISK_REQUIRES_APPROVAL = {
    1: ['low', 'medium', 'high', 'critical'],  # Level 1: everything needs approval except reads
    2: ['high', 'critical'],                      # Level 2: high/critical need approval
    3: ['critical'],                               # Level 3: only critical needs approval
}

def _runbook_path(name):
    """The file of a listed runbook, or None. A name is looked up, never put
    into a pattern or a path, and a link out of the tree is not listed."""
    import glob as g
    root = os.path.realpath(RUNBOOKS_DIR)
    for path in sorted(g.glob(os.path.join(g.escape(RUNBOOKS_DIR), '**', '*.yaml'), recursive=True)):
        if os.path.splitext(os.path.basename(path))[0] == name:
            return path if os.path.realpath(path).startswith(root + os.sep) else None
    return None


@app.route('/api/v1/runbooks', methods=['GET'])
def list_runbooks():
    """List all available runbooks."""
    import glob as g
    runbooks = sorted(g.glob(os.path.join(RUNBOOKS_DIR, '**', '*.yaml'), recursive=True))
    result = []
    for rb in runbooks:
        rel = os.path.relpath(rb, RUNBOOKS_DIR)
        try:
            with open(rb) as f:
                data = yaml.safe_load(f) if 'yaml' in sys.modules else {}
            meta = data.get('metadata', {}) if data else {}
            result.append({
                'name': meta.get('name', os.path.splitext(os.path.basename(rb))[0]),
                'path': rel,
                'description': meta.get('description', ''),
                'risk': meta.get('risk', 'unknown'),
                'estimated_duration': meta.get('estimated_duration', '?'),
            })
        except Exception:
            result.append({'name': os.path.basename(rb), 'path': rel, 'description': 'parse error'})
    return jsonify({'runbooks': result, 'total': len(result)})


@app.route('/api/v1/runbooks/<name>', methods=['GET'])
def get_runbook(name):
    """Get runbook details by name."""
    rb_path = _runbook_path(name)
    if not rb_path:
        return jsonify({'error': f'Runbook not found: {name}'}), 404
    with open(rb_path) as f:
        content = f.read()
    try:
        data = yaml.safe_load(content) if 'yaml' in sys.modules else {}
    except Exception:
        data = {}
    return jsonify({'name': name, 'path': rb_path, 'content': content, 'parsed': data})


@app.route('/api/v1/trust', methods=['GET'])
def get_trust_level():
    """Show current Zhenai trust level and what it controls."""
    return jsonify({
        'trust_level': TRUST_LEVEL,
        'description': {
            1: 'Read-only — all executions require approval',
            2: 'Write with snapshot — high/critical risk require approval',
            3: 'Autonomous — only critical risk requires approval',
        }.get(TRUST_LEVEL, 'Unknown'),
        'requires_approval': RISK_REQUIRES_APPROVAL.get(TRUST_LEVEL, []),
    })


@app.route('/api/v1/runbooks/<name>/execute', methods=['POST'])
def execute_runbook(name):
    """Execute a runbook through cmd/zhen-agentd's gate (WAVE15 Phase 2b).

    Pre-rewire this subprocessed scripts/run-runbook.py directly. Post-
    rewire the request flows: web UI → zhen-agentd /api/v1/tool/exec
    → pkg/champion.Dispatch (3 rules + audit) → Champion.RunbookExecute
    → subprocess. Closes T6 for the kingdom-mutation surface — every
    runbook execution now produces a row in zhen_actions and is gated
    by Champion's trust + destructive-verb rules.

    Pass {"dry_run": true} for validation only. The local trust-level
    check (ZHENAI_TRUST_LEVEL) is preserved as a courtesy gate BEFORE
    the daemon call so the user gets a clear "approval required"
    message without round-tripping. Champion's gate is the
    authoritative defense; this front-end check just shapes UX.

    Returns the daemon's tool-exec response shape:
        status:        "ok" | "denied" | "pending_confirmation" | "error"
        result:        runbook execution output (when status=ok)
        reason:        explanation (when not-ok)
        pending_token: redeem at this UI's /api/v1/agent/confirm (when pending)
    """
    import urllib.error as _ue
    import urllib.request as _ur

    data = request.get_json(force=True) if request.is_json else {}
    dry_run = bool(data.get('dry_run', False))
    force = bool(data.get('force', False))

    rb_path = _runbook_path(name)
    if not rb_path:
        return jsonify({'error': f'Runbook not found: {name}'}), 404

    # Front-end trust-level check (UX shaping; Champion is the real gate).
    if not dry_run and not force:
        try:
            with open(rb_path) as f:
                rb_data = yaml.safe_load(f)
            risk = rb_data.get('metadata', {}).get('risk', 'medium')
            needs_approval = RISK_REQUIRES_APPROVAL.get(TRUST_LEVEL, [])
            if risk in needs_approval:
                return jsonify({
                    'error': f'Runbook "{name}" has risk level "{risk}" which requires approval at trust level {TRUST_LEVEL}',
                    'action': 'Set force=true to execute with explicit approval, or increase ZHENAI_TRUST_LEVEL',
                    'trust_level': TRUST_LEVEL,
                    'risk': risk,
                }), 403
        except Exception as e:
            log.debug('[zhen] risk-gate parse failed; the daemon gate decides: %s', e)

    # Compute the runbook name argument the way Champion.RunbookExecute
    # expects it: "<category>/<runbook>" relative to the runbooks/ dir,
    # without the .yaml extension. e.g. "observe/service-health-sweep".
    runbooks_root = os.path.realpath(RUNBOOKS_DIR)
    rb_real = os.path.realpath(rb_path)
    if not rb_real.startswith(runbooks_root + os.sep):
        return jsonify({'error': 'Runbook path escapes runbooks/ tree'}), 400
    rel = os.path.relpath(rb_real, runbooks_root)
    rel = rel.removesuffix('.yaml')

    # Hit the daemon's /api/v1/tool/exec endpoint as the person logged in. The
    # justification is direct-user (they clicked this in the browser). A dry
    # run passes on it; a live run is held whatever it says, and the daemon
    # answers with a pending_token for that person, redeemed at
    # /api/v1/agent/confirm here. Rules 1 (path) + 3 (destructive verb) still
    # apply: Champion rejects runbook names with ".." or absolute paths.
    agentd_url = ZHEN_AGENTD_URL
    payload = {
        'tool': 'runbook_execute',
        'args': {
            'name':    rel,
            'dry_run': dry_run,
        },
        'session_id': f'runbook-{name}-{int(time.time())}',
        'emitted_by': 'zhen-web-ui',
        'justification': [{
            'topic':        'user-clicked-runbook-execute',
            'category':     'user-action',
            'source_kind':  'user-action',
            'source_trust': 'direct-user',
            'source_label': '/api/v1/runbooks/<name>/execute',
        }],
    }
    body = json.dumps(payload).encode('utf-8')
    req = _ur.Request(
        f'{agentd_url}/api/v1/tool/exec',
        data=body,
        headers=_agentd_headers(),
        method='POST',
    )

    # Match the daemon's RunbookExecute 10-min subprocess cap, plus a
    # small buffer for round-trip + agent-loop overhead.
    try:
        with _ur.urlopen(req, timeout=620) as resp:
            status_code = resp.status
            daemon_body = json.loads(resp.read().decode('utf-8'))
    except _ue.HTTPError as e:
        # Daemon returned a non-2xx: read body and surface (gate refusals
        # come back as 403; runbook subprocess failure as 500).
        try:
            daemon_body = json.loads(e.read().decode('utf-8'))
        except Exception:
            daemon_body = {'status': 'error', 'reason': str(e)}
        status_code = e.code
    except _ue.URLError as e:
        return jsonify({
            'name':   name,
            'status': 'error',
            'error':  f'zhen-agentd unreachable at {agentd_url}: {e}',
            'note':   'WAVE15 Phase 2b requires the daemon. Start it: `sudo systemctl start zhen-agentd`, or `raft/start-zhen.sh -gated`.',
        }), 503
    except Exception as e:
        return jsonify({'name': name, 'status': 'error', 'error': str(e)}), 500

    # Surface the daemon's response shape, augmented with our metadata.
    daemon_status = daemon_body.get('status', 'unknown')
    out = {
        'name':    name,
        'dry_run': dry_run,
        'status':  daemon_status,
        'gated_via': 'cmd/zhen-agentd /api/v1/tool/exec (Champion gate)',
    }
    if 'result' in daemon_body:
        out['result'] = daemon_body['result']
    if 'reason' in daemon_body:
        out['reason'] = daemon_body['reason']
    if daemon_body.get('pending_token'):
        out['pending_token'] = daemon_body['pending_token']
        out['confirm_endpoint'] = CONFIRM_ENDPOINT
    return jsonify(out), status_code


@app.route(CONFIRM_ENDPOINT, methods=['POST'])
def agent_confirm():
    """Redeem a pending token as the person logged in.

    The daemon binds a token to the principal that caused it, and that is this
    person, so only they can redeem it here. Body: {"token": "..."}. Returns the
    daemon's body and status. The cap matches a live runbook's.
    """
    import urllib.error as _ue
    import urllib.request as _ur
    data = request.get_json(silent=True)
    token = data.get('token') if isinstance(data, dict) else None
    if not isinstance(token, str) or not token.strip():
        return jsonify({'status': 'error', 'error': 'missing required field: token'}), 400
    req = _ur.Request(
        f'{ZHEN_AGENTD_URL}/api/v1/agent/confirm',
        data=json.dumps({'token': token.strip()}).encode('utf-8'),
        headers=_agentd_headers(),
        method='POST',
    )
    try:
        with _ur.urlopen(req, timeout=620) as resp:
            return jsonify(json.loads(resp.read().decode('utf-8'))), resp.status
    except _ue.HTTPError as e:
        try:
            return jsonify(json.loads(e.read().decode('utf-8'))), e.code
        except Exception:
            return jsonify({'status': 'error', 'reason': str(e)}), e.code or 502
    except _ue.URLError as e:
        return jsonify({'status': 'error', 'error': f'zhen-agentd unreachable at {ZHEN_AGENTD_URL}: {e}'}), 503


# ──────────────────────────────────────────────────────────────────────
# Approval Queue — pending high-risk operations awaiting human approval
# ──────────────────────────────────────────────────────────────────────

_approval_queue = []  # In-memory for now; The Well integration later
_approval_counter = 0

@app.route('/api/v1/approvals', methods=['GET'])
def list_approvals():
    """List pending approval requests."""
    pending = [a for a in _approval_queue if a['status'] == 'pending']
    return jsonify({'approvals': pending, 'total': len(pending)})


@app.route('/api/v1/approvals', methods=['POST'])
def request_approval():
    """Submit an operation for approval."""
    global _approval_counter
    data = request.get_json(force=True)
    _approval_counter += 1
    approval = {
        'id': _approval_counter,
        'operation': data.get('operation', ''),
        'runbook': data.get('runbook', ''),
        'risk': data.get('risk', 'high'),
        'reason': data.get('reason', ''),
        'status': 'pending',
        'requested_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()),
        'decided_at': None,
        'decided_by': None,
    }
    _approval_queue.append(approval)
    return jsonify(approval), 201


@app.route('/api/v1/approvals/<int:approval_id>/approve', methods=['POST'])
def approve_request(approval_id):
    """Approve a pending request (human operator action)."""
    for a in _approval_queue:
        if a['id'] == approval_id and a['status'] == 'pending':
            a['status'] = 'approved'
            a['decided_at'] = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
            a['decided_by'] = g.zhen_session.subject
            return jsonify(a)
    return jsonify({'error': 'Approval not found or already decided'}), 404


@app.route('/api/v1/approvals/<int:approval_id>/deny', methods=['POST'])
def deny_request(approval_id):
    """Deny a pending request."""
    for a in _approval_queue:
        if a['id'] == approval_id and a['status'] == 'pending':
            a['status'] = 'denied'
            a['decided_at'] = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
            a['decided_by'] = g.zhen_session.subject
            return jsonify(a)
    return jsonify({'error': 'Approval not found or already decided'}), 404


# ──────────────────────────────────────────────────────────────────────
# Source Viewer — view full source content in a new tab
# ──────────────────────────────────────────────────────────────────────

def _is_topic(t, name):
    """True when vor's answer is the topic that was asked for. vor answers an
    unknown id with the nearest sheet (its own fix is D-11); the viewer shows
    a sheet only under the name it was asked by."""
    return isinstance(t, dict) and isinstance(t.get('name'), str) and t['name'] == name and name != ''


def _source_payload(topic_id, source, t):
    """What /api/v1/source answers for one vor topic: the raw text, and the
    same text rendered for the viewer (raft/zhen_markdown.py). `html` is None
    when the sheet is too large to render; the page then shows it raw."""
    content = t.get('content', '')
    if not isinstance(content, str):
        content = ''
    trust = t.get('source_trust', 'canonical')
    try:
        # Code in a sheet from an `external` source is shown plain: Pygments is
        # not run on text the kingdom did not write (D-06). The renderer's time
        # budget is checked between blocks, not inside one lexer call.
        rendered = zhen_markdown.render(content, highlight=(trust != 'external'))
    except Exception:  # a renderer bug must not make a sheet unreadable
        log.exception('source viewer: render failed for %r', topic_id)
        rendered = {'html': None, 'outline': [],
                    'notes': ['This sheet could not be rendered. The raw text is shown.']}
    return {
        'id':       topic_id,
        'source':   source,
        'type':     t.get('source_kind', ''),
        'trust':    trust,
        'label':    t.get('source_label', ''),
        'title':    t.get('title', ''),
        'category': t.get('category', ''),
        'content':  content,
        'html':     rendered['html'],
        'outline':  rendered['outline'],
        'notes':    rendered['notes'],
        'total_matches': 1,
    }


@app.route('/api/v1/source', methods=['GET'])
def view_source():
    """Retrieve full content of a vor topic by ID or source path.

    Pre-rewire this iterated rag.corpus (the in-memory corpus dict).
    Post-rewire vor is the substrate; we look up the topic via vor's
    /api/topics/<id> endpoint. Source-path lookups use the search API
    and filter by the returned source_path field.
    """
    source_id = request.args.get('id', '').strip()
    source_path = request.args.get('path', '').strip()

    if not rag:
        return jsonify({'error': 'RAG not initialized'}), 503
    if not (source_id or source_path):
        return jsonify({'error': 'id or path required'}), 400

    import urllib.parse as _up
    import urllib.request as _ur

    # Direct topic lookup by ID is the fast path.
    if source_id:
        try:
            url = f'{rag.vor_url}/api/topics/{_up.quote(source_id, safe="")}'
            with _ur.urlopen(url, timeout=5) as resp:
                t = json.loads(resp.read().decode())
        except Exception as exc:
            return jsonify({'error': f'vor topic lookup failed: {exc}'}), 404
        if not _is_topic(t, source_id):
            return jsonify({'error': 'no such topic'}), 404
        return jsonify(_source_payload(source_id, t.get('source_path', ''), t))

    # Path-based lookup: search vor and filter by source_path.
    try:
        url = f'{rag.vor_url}/api/search?{_up.urlencode({"q": source_path})}'
        with _ur.urlopen(url, timeout=5) as resp:
            hits = json.loads(resp.read().decode())
        for h in hits:
            if h.get('source_path') == source_path:
                # Fetch full content for the matching topic.
                topic = h.get('topic', '')
                if not topic:
                    continue
                turl = f'{rag.vor_url}/api/topics/{_up.quote(topic, safe="")}'
                with _ur.urlopen(turl, timeout=5) as tr:
                    t = json.loads(tr.read().decode())
                # The topic fetched must be the one the search hit named.
                if not _is_topic(t, topic):
                    return jsonify({'error': 'no such topic'}), 404
                return jsonify(_source_payload(topic, source_path, t))
        return jsonify({'error': f'Source not found: {source_path}'}), 404
    except Exception as exc:
        return jsonify({'error': f'vor search failed: {exc}'}), 500


# The two pages show text that can come from a model or an `external` source.
# The viewer's renderer emits a fixed set of tags and its page checks them
# again; the chat page escapes what it shows. This policy is the layer under
# both: no inline script, style or handler, nothing loaded but this origin's
# own scripts and stylesheets, no image, no font (the pages use the system's),
# no form target (the login form is sent by script), no framing. It names no
# other host. raft/tests/test_zhen_page_policy.py holds the pages to it.
_PAGE_CSP = (
    "default-src 'none'; script-src 'self'; style-src 'self'; "
    "connect-src 'self'; img-src 'none'; base-uri 'none'; "
    "form-action 'none'; frame-ancestors 'none'"
)
# Every other response (JSON, a stylesheet, a script, an error): nothing is
# allowed if a browser is ever made to render it as a document.
_CLOSED_CSP = "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"


@app.after_request
def _security_headers(resp):
    """The headers every response carries; a page sets its own policy first.

    nosniff matters for /static: the pages' policy lets the browser run this
    origin's scripts, and it must refuse a file that is not served as one."""
    resp.headers.setdefault('Content-Security-Policy', _CLOSED_CSP)
    resp.headers.setdefault('X-Content-Type-Options', 'nosniff')
    resp.headers.setdefault('Referrer-Policy', 'no-referrer')
    resp.headers.setdefault('X-Frame-Options', 'DENY')
    return resp


def _page_response(page):
    """A constant page with the pages' policy. Pages live in pages/, outside
    static/, so they are only ever served through here, with these headers."""
    resp = app.response_class(page, mimetype='text/html')
    resp.headers['Content-Security-Policy'] = _PAGE_CSP
    resp.headers['Cache-Control'] = 'no-cache'
    return resp


_PAGES_DIR = Path(__file__).resolve().parent / 'pages'
_SOURCE_VIEW_PAGE = (_PAGES_DIR / 'source-view.html').read_bytes()
_CHAT_PAGE = (_PAGES_DIR / 'chat.html').read_bytes()


@app.route('/view/source')
def source_viewer_page():
    """The source viewer, opened in a new tab from an answer's Sources line.

    A constant page (pages/source-view.html): nothing from the request is
    written into it, so there is nothing to reflect. Its script reads ?id= or
    ?path= and asks /api/v1/source. The file is kept out of static/ so the
    page is only ever served here, with these headers."""
    return _page_response(_SOURCE_VIEW_PAGE)


@app.route('/api/v1/highlight', methods=['POST'])
def highlight_code():
    """Syntax-highlight an answer's fenced blocks (raft/zhen_highlight.py).

    Body: {"blocks": [{"lang": "go", "code": "..."}, ...]}. Returns
    {"html": [...]}, one entry per block, null where it stays plain. Read-only:
    nothing is stored or executed, so it needs no Champion gate.
    """
    data = request.get_json(silent=True)
    # A JSON list or string body has no .get(); treat it like a missing list.
    blocks = data.get('blocks') if isinstance(data, dict) else None
    if not isinstance(blocks, list):
        return jsonify({'error': 'blocks must be a list'}), 400
    return jsonify({'html': zhen_highlight.highlight_blocks(blocks)})


# One stylesheet for both places highlighted code appears: Zhen's answers and
# the source viewer's rendered sheets.
_HIGHLIGHT_CSS = zhen_highlight.stylesheet() + '\n' + zhen_highlight.stylesheet('.md-body pre code')


@app.route('/api/v1/highlight.css', methods=['GET'])
def highlight_css():
    return app.response_class(_HIGHLIGHT_CSS, mimetype='text/css')


@app.route('/')
def index():
    """The chat page: a constant page (pages/chat.html), like the viewer.
    Nothing from the request is written into it; its script and styles are
    static/chat.js and static/chat.css."""
    return _with_csrf_cookie(_page_response(_CHAT_PAGE))


@app.route('/api/v1/kanban/create', methods=['POST'])
def kanban_create():
    """Create a Kanban card through zhen-agentd's gate (tool kanban_create).

    The page used to POST to the daemon's :20111 directly, which cannot carry
    a credential (a browser must never hold one) or a justification.
    The UI states the direct-user justification here, like runbook execute.
    Body: {"task": {...}} (the kanban_create args.task object).
    """
    data = request.get_json(silent=True)
    task = data.get('task') if isinstance(data, dict) else None
    if not isinstance(task, dict) or not task.get('id'):
        return jsonify({'status': 'error', 'error': 'task object with an id required'}), 400

    import urllib.error as _ue
    import urllib.request as _ur
    agentd_url = ZHEN_AGENTD_URL
    payload = {
        'tool':       'kanban_create',
        'args':       {'task': task},
        'session_id': f'zhen-ui-{int(time.time() * 1000)}',
        'emitted_by': 'zhen-web-ui',
        'justification': [{
            'topic':        'user-clicked-kanban-create',
            'category':     'user-action',
            'source_kind':  'user-action',
            'source_trust': 'direct-user',
            'source_label': '/api/v1/kanban/create',
        }],
    }
    req = _ur.Request(
        f'{agentd_url}/api/v1/tool/exec',
        data=json.dumps(payload).encode('utf-8'),
        headers=_agentd_headers(),
        method='POST',
    )
    try:
        with _ur.urlopen(req, timeout=60) as resp:
            return jsonify(json.loads(resp.read().decode('utf-8'))), resp.status
    except _ue.HTTPError as e:
        try:
            return jsonify(json.loads(e.read().decode('utf-8'))), e.code
        except Exception:
            return jsonify({'status': 'error', 'reason': str(e)}), e.code or 502
    except _ue.URLError as e:
        return jsonify({
            'status': 'error',
            'error':  f'zhen-agentd unreachable at {agentd_url}: {e}',
        }), 503


if __name__ == '__main__':
    print("Zhen Web UI starting...")
    print(f"RAG status: {'ready' if rag else 'NOT READY — ' + str(startup_error)}")
    print(f"Local context window: {rag.local_max_tokens if rag else 'N/A'} tokens")
    # A Unix socket and nothing else: no TCP port, no TLS of its own (ADR-138).
    zhen_socket.serve(app)
