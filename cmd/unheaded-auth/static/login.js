// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// login.js: the security key step of the issuer's sign-in page
// (S-FEDERATE Phase 1). The page carries the ticket and the options for
// navigator.credentials.get in data attributes; this asks for the touches,
// posts them to /authorize/mfa and follows the address the issuer answers
// with. No inline script, no library. The four WebAuthn helpers below are
// the same text as pkg/bff/static/auth.js's (a test holds them equal).
(function () {
  'use strict';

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

  // --- The key step ---------------------------------------------------------

  var step = document.getElementById('keystep');
  if (!step) {
    return;
  }
  var status = document.getElementById('keystatus');
  var retry = document.getElementById('keyretry');
  var d = step.dataset;
  var options;
  try {
    options = JSON.parse(d.options);
  } catch (_e) {
    status.textContent = 'The sign-in page is damaged. Go back to the application and sign in again.';
    return;
  }
  var keys = parseInt(d.keys, 10) || 1;
  var sent = false;

  function say(text) {
    status.textContent = text;
  }

  function run() {
    if (sent) {
      return;
    }
    if (!(window.PublicKeyCredential && navigator.credentials)) {
      say('This browser cannot use a security key.');
      return;
    }
    say('Waiting for the key...');
    assertions(options, keys).then(function (as) {
      sent = true;
      return fetch(d.endpoint, {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ req: d.req, csrf: d.csrf, ticket: d.ticket, assertions: as })
      });
    }).then(function (resp) {
      return resp.json().then(function (body) {
        if (resp.ok && body.redirect) {
          window.location.assign(body.redirect);
          return;
        }
        say(resp.status >= 500 ? 'The sign-in service is unavailable. Go back to the application and sign in again later.' :
          'The key was not accepted. Go back to the application and sign in again.');
      });
    }).catch(function () {
      if (!sent) {
        say('No key answered. Touch the key, or press the button to try again.');
      } else {
        say('The sign-in service did not answer. Go back to the application and sign in again.');
      }
    });
  }

  retry.addEventListener('click', run);
  run();
})();
