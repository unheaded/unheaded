// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.
//
// Revert one executor write with a touch of a security key (ADR-157
// section 3; S-KEY-GATE Step 146). Asks zhen-agentd (through this
// dashboard) for a challenge bound to that one revert, asks the browser for
// the key over it, and posts the assertion back. auth.js supplies the
// base64url helpers and adds X-Requested-With to the fetches.
(function () {
  'use strict';

  var form = document.getElementById('ex-form');
  var input = document.getElementById('ex-id');
  var button = document.getElementById('ex-go');
  var status = document.getElementById('ex-status');
  var auth = window.unheadedAuth || {};

  function say(text) {
    status.textContent = text;
  }

  function readJSON(r) {
    return r.json().catch(function () { return {}; }).then(function (body) {
      if (!r.ok) {
        var e = new Error((body && body.error) || ('HTTP ' + r.status));
        e.status = r.status;
        throw e;
      }
      return body;
    });
  }

  function getOptions(pk) {
    var o = Object.assign({}, pk);
    o.challenge = auth.b64uToBuf(pk.challenge);
    o.allowCredentials = (pk.allowCredentials || []).map(function (c) {
      return { type: c.type, id: auth.b64uToBuf(c.id) };
    });
    return { publicKey: o };
  }

  form.addEventListener('submit', function (ev) {
    ev.preventDefault();
    var id = input.value.trim();
    if (!/^[0-9]+$/.test(id)) {
      say('The action id is a number.');
      return;
    }
    if (!window.PublicKeyCredential || !navigator.credentials || !auth.b64uToBuf) {
      say('This browser has no security key support.');
      return;
    }
    button.disabled = true;
    var base = '/api/v1/executor/actions/' + id;
    var nonce = '';
    var sent = false; // once the revert is asked for, no answer is not "no"
    fetch(base + '/revert-challenge', { credentials: 'same-origin' }).then(readJSON).then(function (c) {
      nonce = c.nonce;
      say('Reverting ' + c.path + '. Touch your security key.');
      return navigator.credentials.get(getOptions(c.public_key));
    }).then(function (cred) {
      sent = true;
      return fetch(base + '/revert', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          nonce: nonce,
          assertion: {
            id: cred.id,
            client_data_json: auth.bufToB64u(cred.response.clientDataJSON),
            authenticator_data: auth.bufToB64u(cred.response.authenticatorData),
            signature: auth.bufToB64u(cred.response.signature)
          }
        })
      });
    }).then(readJSON).then(function (done) {
      say('Reverted ' + done.path + ' (key ' + done.credential + ').');
    }).catch(function (e) {
      var why = e && e.message ? e.message : 'no key answered';
      if (sent && (!e.status || e.status === 502 || e.status === 504)) {
        say('No answer to the revert (' + why + '): it may have been done. Look at the file before trying again.');
        return;
      }
      say('Not reverted: ' + why);
    }).finally(function () {
      button.disabled = false;
    });
  });
})();
