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
//   - a "Security keys" panel to enrol one (navigator.credentials.create).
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
        showLogin();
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
    panel = el('div', {
      position: 'fixed', inset: '0', background: 'rgba(0,0,0,0.6)', zIndex: '10000',
      display: 'flex', alignItems: 'center', justifyContent: 'center'
    });
    var form = el('form', {
      background: '#161b22', color: '#e6edf3', padding: '24px', borderRadius: '10px',
      width: '300px', font: '14px system-ui, sans-serif', boxShadow: '0 8px 32px rgba(0,0,0,0.5)'
    });
    form.appendChild(el('h2', { margin: '0 0 12px', fontSize: '18px' }, 'Log in'));
    var status = el('p', { color: '#f85149', minHeight: '1em', margin: '0 0 8px' }, message || '');
    var user = el('input', inputStyle);
    user.name = 'username';
    user.autocomplete = 'username';
    user.required = true;
    user.placeholder = 'username';
    var pass = el('input', inputStyle);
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
        submit.disabled = false;
        if (resp.ok) {
          return resp.json().then(function (body) {
            if (!body || !body.mfa_required) {
              location.reload();
              return;
            }
            if (!keysSupported()) {
              status.textContent = 'This account needs a security key, and this browser has no security key support.';
              return;
            }
            status.textContent = 'Touch your security key' + (body.keys_needed > 1 ? 's, one at a time.' : '.');
            return assertions(body.public_key, body.keys_needed || 1).then(function (as) {
              return postJSON('/auth/mfa', { assertions: as });
            }).then(function (r2) {
              if (r2.ok) {
                location.reload();
                return;
              }
              status.textContent = r2.status === 429 ? 'Too many attempts. Wait a minute and try again.' : 'Security key not recognised. Log in again.';
            }, function () {
              status.textContent = 'No security key answered. Log in again.';
            });
          });
        }
        if (resp.status === 401) {
          status.textContent = 'Wrong username or password.';
        } else if (resp.status === 429) {
          status.textContent = 'Too many attempts. Wait a minute and try again.';
        } else {
          status.textContent = 'Login is unavailable (HTTP ' + resp.status + ').';
        }
      }).catch(function () {
        submit.disabled = false;
        status.textContent = 'Login is unavailable (network error).';
      });
    });
    panel.appendChild(form);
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

  // showKeys is the "Security keys" panel: the password again, the host's
  // one-time code (only for an account without a key yet), and a name.
  function showKeys(me) {
    if (keysPanel) {
      keysPanel.style.display = 'flex';
      return;
    }
    var hasKey = (me.amr || []).indexOf('hwk') >= 0;
    keysPanel = el('div', {
      position: 'fixed', inset: '0', background: 'rgba(0,0,0,0.6)', zIndex: '10000',
      display: 'flex', alignItems: 'center', justifyContent: 'center'
    });
    var form = el('form', {
      background: '#161b22', color: '#e6edf3', padding: '24px', borderRadius: '10px',
      width: '320px', font: '14px system-ui, sans-serif', boxShadow: '0 8px 32px rgba(0,0,0,0.5)'
    });
    form.appendChild(el('h2', { margin: '0 0 12px', fontSize: '18px' }, 'Add a security key'));
    var status = el('p', { minHeight: '1em', margin: '0 0 8px' }, '');
    var pass = el('input', inputStyle);
    pass.type = 'password';
    pass.autocomplete = 'current-password';
    pass.required = true;
    pass.placeholder = 'password';
    var code = el('input', inputStyle);
    code.placeholder = 'one-time code from the host';
    code.autocomplete = 'off';
    var name = el('input', inputStyle);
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
    if (!hasKey) {
      form.appendChild(code);
    }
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
      var pw = pass.value;
      var begin = { password: pw };
      if (!hasKey && code.value) {
        begin.code = code.value;
      }
      postJSON('/auth/keys/begin', begin).then(function (r) {
        if (!r.ok) {
          throw new Error(r.status === 429 ? 'Too many attempts. Wait a minute.' : 'Refused: check the password and the code.');
        }
        return r.json();
      }).then(function (body) {
        if (!body.touch_required) {
          return body;
        }
        status.textContent = 'Touch a key you already have.';
        return assertions(body.public_key, 1).then(function (as) {
          return postJSON('/auth/keys/touch', { assertions: as, password: pw });
        }).then(function (r) {
          if (!r.ok) {
            throw new Error('That key was not recognised.');
          }
          return r.json();
        });
      }).then(function (body) {
        status.textContent = 'Now touch the new key.';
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
        fail('Key enrolled. It is asked for at the next login.');
      }).catch(function (e) {
        pass.value = '';
        fail(e && e.message ? e.message : 'The key was not enrolled.');
      });
    });
    keysPanel.appendChild(form);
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
  var codeFlow = false;

  function init() {
    nativeFetch(BASE + '/auth/me', { credentials: 'same-origin' }).then(function (resp) {
      if (resp.status === 404) {
        return; // auth is off on this service
      }
      if (!resp.ok) {
        return resp.json().then(function (body) {
          codeFlow = !!(body && body.login === 'code');
        }, function () { /* not JSON: the password panel */ }).then(function () { renderBadge(null); });
      }
      return resp.json().then(renderBadge);
    }).catch(function () { /* backend unreachable: the page shows its own errors */ });
  }

  window.unheadedAuth = { showLogin: showLogin, logout: logout, b64uToBuf: b64uToBuf, bufToB64u: bufToB64u };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
