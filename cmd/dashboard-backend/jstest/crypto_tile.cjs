// SPDX-License-Identifier: GPL-3.0-or-later
// The front page's crypto tile (ADR-160): four facts from
// /api/v1/crypto/summary in words and numbers. No answer is "--" with the
// reason, never a zero; nothing reported is said, not shown as "all well".
// Run: node crypto_tile.cjs ../static/dashboard.js
const h = require('./harness.cjs');
const good = {
  policy: { cert_expiring_warn_days: 30, cert_expiring_urgent_days: 7, key_max_age_days: { wireguard_psk: 8 } },
  certificates: { count: 2, hosts: [{ host: 'west', days_left: 322.8, state: 'ok' }, { host: 'east', days_left: 349.3, state: 'ok' }] },
  keys: { compared: 9, over_limit: 0, without_limit: 5, worst: [{ host: 'west', where: 'keys', kind: 'other', age_days: 298.4, limit_days: 730, over: false }] },
  links: { services: 12, drifting_count: 0, drifting: [], checked_age_seconds: 48975 },
  classical: { sshd_hosts: [], sshd_count: 0, sshd_reporting: 2, tls_classical_1d: null, tls_handshakes_1d: 14123 },
};
const bad = {
  policy: good.policy,
  certificates: { count: 14, hosts: [{ host: 'south', days_left: -1.2, state: 'expired' }, { host: 'north', days_left: 3.4, state: 'urgent' },
    { host: 'west', days_left: 20, state: 'expiring' }, { host: '<b>east</b>', days_left: 400, state: 'ok' }] },
  keys: { compared: 9, over_limit: 2, without_limit: 5, worst: [
    { host: 'west', where: 'wireguard', kind: 'wireguard_psk', age_days: 56.4, limit_days: 8, over: true },
    { host: 'east', where: 'wireguard', kind: 'wireguard_psk', age_days: 56.4, limit_days: 8, over: true },
    { host: 'west', where: 'keys', kind: 'other', age_days: 298.4, limit_days: 730, over: false }] },
  links: { services: 12, drifting_count: 2, drifting: ['akira', 'wotan'], checked_age_seconds: 300000 },
  classical: { sshd_hosts: ['west'], sshd_count: 1, sshd_reporting: 2, tls_classical_1d: 5, tls_handshakes_1d: 14123 },
};
let answer = good;
h.run({
  routes: { '/api/v1/crypto/summary': () => answer },
  steps: async ({ intervals, fetched, text, html, check, settle, prop }) => {
    check('asked at load', fetched.includes('/api/v1/crypto/summary'), true);
    check('certificates, per host, soonest first', text('crypto-certs'), 'first to end: west in 323 days · east in 349 days');
    check('keys inside their limits', text('crypto-keys'), '0 of 9 over their limit; fullest: other on west, 298 of 730 days · 5 of a kind without a limit');
    check('links as the inventory lists', text('crypto-links'), 'all 12 services run what the inventory lists · compared 14 h ago');
    check('no classical key exchange', text('crypto-kex'), 'sshd offers none without a post-quantum part (2 hosts) · 0 of 14.1K TLS handshakes in 24 h without one');
    for (const id of ['crypto-certs', 'crypto-keys', 'crypto-links', 'crypto-kex']) check(id + ' reads as fine', prop(id, 'className'), 'crypto-value crypto-ok');

    answer = bad; intervals.refreshCrypto[0](); await settle();
    check('an expired certificate leads', text('crypto-certs'), 'first to end: south EXPIRED 1 day ago · north in 3 days (urgent, inside 7) · west in 20 days (inside 30) · <b>east</b> in 400 days · and 10 more hosts');
    check('a host name is text, not markup', html('crypto-certs').includes('<b>'), false);
    check('keys over their limit, by name', text('crypto-keys'), '2 of 9 over their limit: wireguard_psk on west, 56 of 8 days; wireguard_psk on east, 56 of 8 days · 5 of a kind without a limit');
    check('links the inventory does not list', text('crypto-links'), '2 of 12 services run a link the inventory does not list: akira, wotan · compared 3 days ago');
    check('classical key exchange', text('crypto-kex'), 'sshd offers a classical key exchange on west (1 of 2 hosts) · 5 of 14.1K TLS handshakes in 24 h without one');
    check('certificates read as bad', prop('crypto-certs', 'className'), 'crypto-value crypto-bad');
    check('keys read as bad', prop('crypto-keys', 'className'), 'crypto-value crypto-bad');
    check('links read as bad', prop('crypto-links', 'className'), 'crypto-value crypto-bad');
    check('classical reads as a note', prop('crypto-kex', 'className'), 'crypto-value crypto-warn');

    // Only a warning window: amber, not red.
    answer = { ...good, certificates: { count: 1, hosts: [{ host: 'west', days_left: 20, state: 'expiring' }] } };
    intervals.refreshCrypto[0](); await settle();
    check('expiring reads as a warning', prop('crypto-certs', 'className'), 'crypto-value crypto-warn');

    // An expired one alone is red too.
    answer = { ...good, certificates: { count: 1, hosts: [{ host: 'west', days_left: -0.2, state: 'expired' }] } };
    intervals.refreshCrypto[0](); await settle();
    check('expired today', text('crypto-certs'), 'first to end: west EXPIRED today');
    check('expired reads as bad', prop('crypto-certs', 'className'), 'crypto-value crypto-bad');

    answer = { ...good, certificates: { count: 1, hosts: [{ host: 'west', days_left: 0.3, state: 'urgent' }] } };
    intervals.refreshCrypto[0](); await settle();
    check('hours left', text('crypto-certs'), 'first to end: west in under a day (urgent, inside 7)');

    // Nothing reported is said; it is not "0 over".
    answer = { policy: good.policy, certificates: { count: 0, hosts: [] }, keys: { compared: 0, over_limit: 0, without_limit: 0, worst: [] },
      links: { services: 0, drifting_count: 0, drifting: [], checked_age_seconds: null },
      classical: { sshd_hosts: [], sshd_count: 0, sshd_reporting: 0, tls_classical_1d: null, tls_handshakes_1d: null } };
    intervals.refreshCrypto[0](); await settle();
    check('no certificate reported', text('crypto-certs'), 'no host reports its certificates');
    check('no key reported', text('crypto-keys'), 'no key with a limit is reported');
    check('no comparison reported', text('crypto-links'), 'no comparison with the inventory is reported');
    check('no sshd, no handshake', text('crypto-kex'), 'no host reports its sshd · no TLS handshake counted');
    for (const id of ['crypto-certs', 'crypto-keys', 'crypto-links', 'crypto-kex']) check(id + ' reads as unknown', prop(id, 'className'), 'crypto-value crypto-warn');

    // VictoriaMetrics unreachable: dashes and the reason, not the last numbers.
    answer = good; intervals.refreshCrypto[0](); await settle();
    answer = { __status: 503, error: 'victoriametrics unavailable' };
    intervals.refreshCrypto[0](); await settle();
    for (const id of ['crypto-certs', 'crypto-keys', 'crypto-links', 'crypto-kex']) {
      check(id + ' is a dash', text(id), '--');
      check(id + ' says why', prop(id, 'title'), 'victoriametrics unavailable');
      check(id + ' has no colour', prop(id, 'className'), 'crypto-value');
    }
    answer = { __status: 500 };
    intervals.refreshCrypto[0](); await settle();
    check('a failure without a body names its status', prop('crypto-keys', 'title'), 'crypto summary unavailable (HTTP 500)');
    answer = good; intervals.refreshCrypto[0](); await settle();
    check('back: numbers', text('crypto-links'), 'all 12 services run what the inventory lists · compared 14 h ago');
    check('back: no stale reason', prop('crypto-links', 'title'), '');
  }
});
