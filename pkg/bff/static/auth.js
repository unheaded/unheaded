// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.
//
// Browser half of the backend-for-frontend login (ADR-103 §4, pkg/bff).
// Served by the backend at /auth/auth.js; one copy for every page that
// loads it (dashboard, kanban, the wiki).
//
// The page never sees a bearer token: the backend keeps it and the browser
// holds only an HttpOnly session cookie that JS cannot read. This file:
//   - adds "X-Requested-With: unheaded" to every same-origin fetch (the
//     backend refuses a cookie-authenticated write without it: CSRF);
//   - shows a login panel when an API call answers 401;
//   - shows who is logged in, with a logout button (from /auth/me);
//   - when the login needs a security key (ADR-157), asks the browser for
//     it (navigator.credentials.get) and posts the result to /auth/mfa;
//   - a "Security keys" panel to enrol one (navigator.credentials.create),
//     which says the steps and where the one-time code comes from.
// /auth/me answering 404 means auth is off on this service: nothing shows.
(function () {
  'use strict';

  var HEADER = 'X-Requested-With';
  var VALUE = 'unheaded';
  var nativeFetch = window.fetch.bind(window);

  // The path this script was loaded under, without /auth/auth.js: '' at the
  // root, '/kanban' on a page a proxy serves under /kanban/. Anything else
  // (another origin, another name) is the root.
  var BASE = (function () {
    var s = document.currentScript;
    try {
      var u = new URL(s.src);
      var i = u.pathname.length - '/auth/auth.js'.length;
      if (u.origin === location.origin && i >= 0 && u.pathname.slice(i) === '/auth/auth.js') {
        return u.pathname.slice(0, i);
      }
    } catch (_e) { /* no script element, or no URL: the root */ }
    return '';
  })();

  function sameOrigin(input) {
    var raw = typeof input === 'string' ? input : (input && input.url) || String(input);
    try {
      return new URL(raw, document.baseURI).origin === location.origin;
    } catch (_e) {
      return false;
    }
  }

  function pathOf(input) {
    var raw = typeof input === 'string' ? input : (input && input.url) || String(input);
    try {
      return new URL(raw, document.baseURI).pathname;
    } catch (_e) {
      return '';
    }
  }

  function authFetch(input, init) {
    if (!sameOrigin(input)) {
      return nativeFetch(input, init);
    }
    var opts = Object.assign({}, init || {});
    var headers = new Headers(opts.headers || (input && input.headers) || undefined);
    if (!headers.has(HEADER)) {
      headers.set(HEADER, VALUE);
    }
    opts.headers = headers;
    if (!opts.credentials) {
      opts.credentials = 'same-origin';
    }
    return nativeFetch(input, opts).then(function (resp) {
      if (resp.status === 401 && pathOf(input).indexOf(BASE + '/api/') === 0) {
        toLogin();
      }
      return resp;
    });
  }
  window.fetch = authFetch;

  // --- WebAuthn: base64url to ArrayBuffer and back, no library ------------

  function b64uToBuf(s) {
    var b64 = String(s).replace(/-/g, '+').replace(/_/g, '/');
    while (b64.length % 4) {
      b64 += '=';
    }
    var bin = atob(b64);
    var out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) {
      out[i] = bin.charCodeAt(i);
    }
    return out.buffer;
  }

  function bufToB64u(buf) {
    var bytes = new Uint8Array(buf);
    var bin = '';
    for (var i = 0; i < bytes.length; i++) {
      bin += String.fromCharCode(bytes[i]);
    }
    return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }

  function keysSupported() {
    return !!(window.PublicKeyCredential && navigator.credentials);
  }

  // getOptions turns the issuer's options into what credentials.get takes;
  // skip lists credential ids already used in this login.
  function getOptions(pk, skip) {
    var o = Object.assign({}, pk);
    o.challenge = b64uToBuf(pk.challenge);
    o.allowCredentials = (pk.allowCredentials || []).filter(function (c) {
      return skip.indexOf(c.id) < 0;
    }).map(function (c) {
      return { type: c.type, id: b64uToBuf(c.id) };
    });
    return { publicKey: o };
  }

  function createOptions(pk) {
    var o = Object.assign({}, pk);
    o.challenge = b64uToBuf(pk.challenge);
    o.user = Object.assign({}, pk.user, { id: b64uToBuf(pk.user.id) });
    o.excludeCredentials = (pk.excludeCredentials || []).map(function (c) {
      return { type: c.type, id: b64uToBuf(c.id) };
    });
    return { publicKey: o };
  }

  // assertions asks for n touches of different keys.
  function assertions(pk, n) {
    var got = [];
    var used = [];
    function next() {
      if (got.length >= n) {
        return Promise.resolve(got);
      }
      return navigator.credentials.get(getOptions(pk, used)).then(function (c) {
        used.push(c.id);
        got.push({
          id: c.id,
          client_data_json: bufToB64u(c.response.clientDataJSON),
          authenticator_data: bufToB64u(c.response.authenticatorData),
          signature: bufToB64u(c.response.signature)
        });
        return next();
      });
    }
    return next();
  }

  function postJSON(path, body) {
    return nativeFetch(BASE + path, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-Requested-With': VALUE },
      body: JSON.stringify(body)
    });
  }

  // --- UI (built with DOM calls and textContent only) ----------------------

  var panel = null;
  var badge = null;

  function el(tag, style, text) {
    var n = document.createElement(tag);
    if (style) {
      Object.keys(style).forEach(function (k) { n.style[k] = style[k]; });
    }
    if (text) {
      n.textContent = text;
    }
    return n;
  }

  // named gives an element without a visible label its name for a screen
  // reader (role is for the ones that are not what their tag says).
  function named(n, label, role) {
    n.ariaLabel = label;
    if (role) {
      n.role = role;
    }
    return n;
  }

  var overlayStyle = {
    position: 'fixed', inset: '0', background: 'rgba(0,0,0,0.6)', zIndex: '10000',
    display: 'flex', alignItems: 'center', justifyContent: 'center'
  };
  var inputStyle = {
    display: 'block', width: '100%', boxSizing: 'border-box', margin: '6px 0 12px',
    padding: '8px', borderRadius: '6px', border: '1px solid #556', background: '#0d1117', color: '#e6edf3'
  };
  var buttonStyle = {
    padding: '6px 14px', borderRadius: '6px', border: '1px solid #556',
    background: '#1f6feb', color: '#fff', cursor: 'pointer', font: 'inherit'
  };

  // returnHash is the page's fragment when it is one a link to an item can
  // hold (/#item=<id> with the id percent-encoded, as the pages write it),
  // else nothing: the fragment never reaches a server, so the page has to
  // carry it across the issuer's login itself. No slash: the front's
  // redirect cleans slashes as a path. A percent sign only as %XX: a bare
  // one fails the front's check and would lose the whole return path.
  function returnHash() {
    var h = String(location.hash || '');
    return h.length <= 201 && /^#(?:[A-Za-z0-9._~:@=-]|%[0-9A-Fa-f]{2})+$/.test(h) ? h : '';
  }

  // toLogin answers a 401 of the API. A page that was logged in when it
  // loaded was not told how this front logs in (/auth/me says so only
  // without a session), so it asks before it shows anything: the password
  // panel on a front in code mode can only fail.
  var asking = false;
  function toLogin() {
    if (flowKnown) {
      needLogin();
      return;
    }
    if (asking) {
      return;
    }
    asking = true;
    askMe().then(function (me) {
      asking = false;
      // No answer, or a session after all: the next 401 asks again.
      if (me === null) {
        needLogin();
      }
    });
  }

  // needLogin: a page whose session ended while it was open may hold text a
  // person typed, so it does not leave for the issuer's page by itself.
  var hadSession = false;
  var ended = null;
  function needLogin() {
    if (!codeFlow || !hadSession) {
      showLogin();
      return;
    }
    if (ended) {
      return; // said once: a page that polls would open it again and again
    }
    ended = named(el('div', overlayStyle), 'Session ended', 'dialog');
    ended.ariaModal = 'true';
    var box = el('div', {
      background: '#161b22', color: '#e6edf3', padding: '24px', borderRadius: '10px',
      width: '300px', font: '14px system-ui, sans-serif', boxShadow: '0 8px 32px rgba(0,0,0,0.5)'
    });
    box.appendChild(el('h2', { margin: '0 0 12px', fontSize: '18px' }, 'Session ended'));
    box.appendChild(el('p', { margin: '0 0 12px' }, 'Log in again to go on. What you typed on this page and did not save is lost then: Close, and copy it first.'));
    var row = el('div', { display: 'flex', gap: '8px', justifyContent: 'flex-end' });
    var close = el('button', Object.assign({}, buttonStyle, { background: 'transparent' }), 'Close');
    close.type = 'button';
    close.addEventListener('click', function () { ended.style.display = 'none'; });
    var go = el('button', buttonStyle, 'Log in');
    go.type = 'button';
    go.addEventListener('click', function () { showLogin(); });
    row.appendChild(close);
    row.appendChild(go);
    box.appendChild(row);
    ended.appendChild(box);
    document.body.appendChild(ended);
    go.focus();
  }

  function showLogin(message) {
    if (codeFlow) {
      // The issuer's own page takes the password (AUTH_BFF_FLOW=code).
      window.location.assign(BASE + '/auth/start?return=' + encodeURIComponent(location.pathname + location.search + returnHash()));
      return;
    }
    if (panel) {
      panel.style.display = 'flex';
      return;
    }
    panel = el('div', overlayStyle);
    var form = el('form', {
      background: '#161b22', color: '#e6edf3', padding: '24px', borderRadius: '10px',
      width: '300px', font: '14px system-ui, sans-serif', boxShadow: '0 8px 32px rgba(0,0,0,0.5)'
    });
    form.appendChild(el('h2', { margin: '0 0 12px', fontSize: '18px' }, 'Log in'));
    var status = el('p', { color: '#f85149', minHeight: '1em', margin: '0 0 8px' }, message || roadLine);
    status.role = 'alert';
    var user = named(el('input', inputStyle), 'Username');
    user.name = 'username';
    user.autocomplete = 'username';
    user.required = true;
    user.placeholder = 'username';
    var pass = named(el('input', inputStyle), 'Password');
    pass.type = 'password';
    pass.name = 'password';
    pass.autocomplete = 'current-password';
    pass.required = true;
    pass.placeholder = 'password';
    var row = el('div', { display: 'flex', gap: '8px', justifyContent: 'flex-end' });
    var cancel = el('button', Object.assign({}, buttonStyle, { background: 'transparent' }), 'Cancel');
    cancel.type = 'button';
    cancel.addEventListener('click', function () { panel.style.display = 'none'; });
    var submit = el('button', buttonStyle, 'Log in');
    submit.type = 'submit';
    row.appendChild(cancel);
    row.appendChild(submit);
    form.appendChild(status);
    form.appendChild(user);
    form.appendChild(pass);
    form.appendChild(row);
    form.addEventListener('submit', function (ev) {
      ev.preventDefault();
      submit.disabled = true;
      status.textContent = '';
      var body = JSON.stringify({ username: user.value, password: pass.value });
      pass.value = '';
      nativeFetch(BASE + '/auth/login', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-Requested-With': VALUE },
        body: body
      }).then(function (resp) {
        if (resp.ok) {
          return resp.json().then(function (body) {
            if (!body || !body.mfa_required) {
              location.reload();
              return;
            }
            if (!keysSupported()) {
              submit.disabled = false;
              status.textContent = 'This account needs a security key, and this browser has no security key support.';
              return;
            }
            status.textContent = 'Touch your security key' + (body.keys_needed > 1 ? 's, one at a time.' : '.');
            return assertions(body.public_key, body.keys_needed || 1).then(function (as) {
              return postJSON('/auth/mfa', { assertions: as }).catch(function () { return { ok: false, status: 0 }; });
            }).then(function (r2) {
              if (r2.ok) {
                location.reload();
                return;
              }
              submit.disabled = false;
              status.textContent = r2.status === 429 ? 'Too many attempts. Wait a minute and try again.' :
                r2.status === 0 || r2.status >= 500 ? 'Login is unavailable. Log in again.' : 'Security key not recognised. Log in again.';
            }, function () {
              submit.disabled = false;
              status.textContent = 'No security key answered. Log in again.';
            });
          });
        }
        submit.disabled = false;
        if (resp.status === 401) {
          status.textContent = 'Wrong username or password.';
        } else if (resp.status === 429) {
          status.textContent = 'Too many attempts. Wait a minute and try again.';
        } else if (resp.status === 403) {
          return resp.json().catch(function () { return null; }).then(function (body) {
            status.textContent = (body && body.error === 'unknown_proxy' && lineOf(body)) || 'Login is unavailable (HTTP 403).';
          });
        } else {
          status.textContent = 'Login is unavailable (HTTP ' + resp.status + ').';
        }
      }).catch(function () {
        submit.disabled = false;
        status.textContent = 'Login is unavailable (network error).';
      });
    });
    panel.ariaModal = 'true';
    named(panel, 'Log in', 'dialog').appendChild(form);
    document.body.appendChild(panel);
    user.focus();
  }

  function logout() {
    nativeFetch(BASE + '/auth/logout', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'X-Requested-With': VALUE }
    }).then(function (resp) {
      if (resp.status === 503) {
        // The browser's cookie is gone; the server could not end the
        // session on its side (its session store is unreachable).
        window.alert('Logged out of this browser, but the server could not end the session (HTTP 503). ' +
          'It ends by itself when idle; an operator can revoke it sooner.');
      }
    }).catch(function () { /* the reload below shows what is left */ })
      .finally(function () { location.reload(); });
  }

  var keysPanel = null;

  // enrolCommand is what an operator runs on the host for a one-time code.
  // The user's name goes in only when it is a plain local name. The users
  // file differs from one deployment to the next and is not known here.
  function enrolCommand(sub) {
    var u = /^[a-z0-9][a-z0-9._@-]{0,63}$/.test(String(sub || '')) ? String(sub) : '<user>';
    return 'sudo docker exec unheaded-auth /app/unheaded-auth user key enrol-code ' + u +
      ' --users-file <the deployment\'s users file>';
  }

  // keyNames is the server's list of enrolled key names, or null when it
  // sent none. The names are shown with textContent only.
  function keyNames(body) {
    if (!body || !Array.isArray(body.keys)) {
      return null;
    }
    return body.keys.filter(function (k) { return typeof k === 'string' && k.length > 0 && k.length <= 32; }).slice(0, 8);
  }

  function enrolledText(names) {
    if (names.length === 0) {
      return 'Keys enrolled for this account: none yet.';
    }
    return 'Keys enrolled for this account: ' + names.join(', ') + '.';
  }

  // showKeys is the "Add a security key" window: what to do, where the
  // one-time code comes from, which keys are enrolled (the server says so
  // only after the password), then the password, the code and a name.
  function showKeys(me) {
    if (keysPanel) {
      keysPanel.style.display = 'flex';
      return;
    }
    var hasKey = (me.amr || []).indexOf('hwk') >= 0;
    keysPanel = el('div', overlayStyle);
    var form = el('form', {
      background: '#161b22', color: '#e6edf3', padding: '24px', borderRadius: '10px',
      width: '460px', maxWidth: '92vw', maxHeight: '90vh', overflowY: 'auto', boxSizing: 'border-box',
      font: '14px system-ui, sans-serif', boxShadow: '0 8px 32px rgba(0,0,0,0.5)'
    });
    form.appendChild(el('h2', { margin: '0 0 12px', fontSize: '18px' }, 'Add a security key'));
    var para = { margin: '0 0 8px', lineHeight: '1.4' };
    var steps = el('ol', { margin: '0 0 12px', paddingLeft: '20px', lineHeight: '1.4' });
    [
      'Type your password.',
      'If this account has no key yet, type the one-time code. See below for where it comes from.',
      'Give the new key a name, for example yubikey-1. No spaces, 32 characters at most.',
      'Press Add key.',
      'If a key is already enrolled, the browser asks for that key first. Touch it.',
      'The browser then asks for the new key. Plug it in and touch it.'
    ].forEach(function (t) { steps.appendChild(el('li', null, t)); });
    form.appendChild(steps);
    form.appendChild(el('p', para, 'The one-time code comes from the host. An operator runs this there:'));
    form.appendChild(el('pre', {
      margin: '0 0 8px', padding: '8px', borderRadius: '6px', background: '#0d1117',
      whiteSpace: 'pre-wrap', wordBreak: 'break-all', font: '12px ui-monospace, monospace'
    }, enrolCommand(me.sub)));
    form.appendChild(el('p', para, 'The users file is the one the issuer was started with. ' +
      'If the issuer does not run in a container, run unheaded-auth itself with the same arguments. ' +
      'The command prints a code that is good for 10 minutes and for one key.'));
    form.appendChild(el('p', para, 'Adding a second key needs a touch of the first. ' +
      'Enrol one key, then press Add key again with the first key at hand. No code is needed then.'));
    var enrolled = el('p', para, hasKey ?
      'You logged in with a security key, so at least one is enrolled. The names appear here after you type your password.' :
      'The names of the keys already enrolled appear here after you type your password.');
    form.appendChild(enrolled);
    var status = el('p', { minHeight: '1em', margin: '0 0 8px', fontWeight: '600' }, '');
    status.role = 'status';
    var pass = named(el('input', inputStyle), 'Password');
    pass.type = 'password';
    pass.autocomplete = 'current-password';
    pass.required = true;
    pass.placeholder = 'password';
    var code = named(el('input', inputStyle), 'One-time code from the host, for the first key only');
    code.placeholder = 'one-time code from the host (first key only)';
    code.autocomplete = 'off';
    var name = named(el('input', inputStyle), 'A name for this key');
    name.placeholder = 'a name for this key';
    name.required = true;
    name.maxLength = 32;
    var row = el('div', { display: 'flex', gap: '8px', justifyContent: 'flex-end' });
    var cancel = el('button', Object.assign({}, buttonStyle, { background: 'transparent' }), 'Close');
    cancel.type = 'button';
    cancel.addEventListener('click', function () { keysPanel.style.display = 'none'; });
    var submit = el('button', buttonStyle, 'Add key');
    submit.type = 'submit';
    row.appendChild(cancel);
    row.appendChild(submit);
    form.appendChild(status);
    form.appendChild(pass);
    form.appendChild(code);
    form.appendChild(name);
    form.appendChild(row);
    function fail(text) {
      submit.disabled = false;
      status.textContent = text;
    }
    form.addEventListener('submit', function (ev) {
      ev.preventDefault();
      if (!keysSupported()) {
        fail('This browser has no security key support.');
        return;
      }
      submit.disabled = true;
      status.textContent = '';
      var pw = pass.value;
      var begin = { password: pw };
      if (code.value) {
        begin.code = code.value;
      }
      var known = null;
      postJSON('/auth/keys/begin', begin).then(function (r) {
        if (!r.ok) {
          throw new Error(r.status === 429 ? 'Too many attempts. Wait a minute.' :
            'Refused. Check the password. A first key also needs a fresh one-time code.');
        }
        return r.json();
      }).then(function (body) {
        known = keyNames(body);
        if (known) {
          enrolled.textContent = enrolledText(known);
        }
        if (!body.touch_required) {
          return body;
        }
        status.textContent = known && known.length === 1 ? 'Touch the key that is already enrolled.' :
          'Touch a key that is already enrolled.';
        return assertions(body.public_key, 1).then(function (as) {
          return postJSON('/auth/keys/touch', { assertions: as, password: pw });
        }).then(function (r) {
          if (!r.ok) {
            throw new Error(r.status >= 500 ? 'Login is unavailable. Try again later.' : 'That key was not recognised.');
          }
          return r.json();
        });
      }).then(function (body) {
        status.textContent = 'Now plug in the new key and touch it.';
        return navigator.credentials.create(createOptions(body.public_key));
      }).then(function (c) {
        return postJSON('/auth/keys/finish', {
          name: name.value,
          client_data_json: bufToB64u(c.response.clientDataJSON),
          attestation_object: bufToB64u(c.response.attestationObject)
        });
      }).then(function (r) {
        pass.value = '';
        if (!r.ok) {
          throw new Error('The key was not enrolled.');
        }
        return r.json();
      }).then(function (body) {
        var added = body && typeof body.enrolled === 'string' ? body.enrolled : name.value;
        if (known) {
          enrolled.textContent = enrolledText(known.concat([added]));
        }
        code.value = '';
        name.value = '';
        fail('Key enrolled. It is asked for at the next login. To add another, type your password and press Add key again.');
      }).catch(function (e) {
        pass.value = '';
        fail(e && e.message ? e.message : 'The key was not enrolled.');
      });
    });
    keysPanel.ariaModal = 'true';
    named(keysPanel, 'Add a security key', 'dialog').appendChild(form);
    document.body.appendChild(keysPanel);
    pass.focus();
  }

  function renderBadge(me) {
    if (!badge) {
      badge = el('div', {
        // Bottom right: at the top it sat on each page's header and toasts.
        position: 'fixed', bottom: '8px', right: '8px', zIndex: '9999', display: 'flex', gap: '8px',
        alignItems: 'center', padding: '4px 10px', borderRadius: '8px', background: 'rgba(22,27,34,0.85)',
        color: '#e6edf3', font: '12px system-ui, sans-serif'
      });
      document.body.appendChild(badge);
    }
    while (badge.firstChild) {
      badge.removeChild(badge.firstChild);
    }
    if (me) {
      badge.appendChild(el('span', null, me.sub + ' (' + (me.roles || []).join(', ') + ')'));
      var out = el('button', Object.assign({}, buttonStyle, { padding: '2px 8px' }), 'Log out');
      out.type = 'button';
      out.addEventListener('click', logout);
      var keys = el('button', Object.assign({}, buttonStyle, { padding: '2px 8px', background: 'transparent' }), 'Security keys');
      keys.type = 'button';
      keys.addEventListener('click', function () { showKeys(me); });
      badge.appendChild(keys);
      badge.appendChild(out);
    } else {
      var login = el('button', Object.assign({}, buttonStyle, { padding: '2px 8px' }), 'Log in');
      login.type = 'button';
      login.addEventListener('click', function () { showLogin(); });
      badge.appendChild(login);
    }
  }

  // codeFlow: this front logs in at the issuer's page (S-FEDERATE Phase 2);
  // /auth/me says so with "login":"code" when there is no session.
  // flowKnown: it has said so, or that it is not.
  var codeFlow = false;
  var flowKnown = false;

  // roadLine: why nobody can sign in on this road (a proxy the host does not
  // know), in the server's words; '' when it said nothing.
  var roadLine = '';
  function lineOf(body) {
    return body && typeof body.message === 'string' ? body.message : '';
  }

  // askMe asks who is logged in and shows it. It resolves to the person, to
  // null without a session, and to undefined when there is no answer or auth
  // is off.
  function askMe() {
    return nativeFetch(BASE + '/auth/me', { credentials: 'same-origin' }).then(function (resp) {
      if (resp.status === 404) {
        return; // auth is off on this service
      }
      if (!resp.ok) {
        return resp.json().then(function (body) {
          codeFlow = !!(body && body.login === 'code');
          roadLine = lineOf(body);
        }, function () { /* not JSON: the password panel */ }).then(function () {
          renderBadge(null);
          if (resp.status !== 401) {
            return; // the front is in trouble: it has not said
          }
          flowKnown = true;
          return null;
        });
      }
      return resp.json().then(function (me) {
        hadSession = true;
        renderBadge(me);
        return me;
      });
    }).catch(function () { /* backend unreachable: the page shows its own errors */ });
  }

  window.unheadedAuth = { showLogin: showLogin, logout: logout, b64uToBuf: b64uToBuf, bufToB64u: bufToB64u };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', askMe);
  } else {
    askMe();
  }
})();
