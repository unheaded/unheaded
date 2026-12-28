// SPDX-License-Identifier: GPL-3.0-or-later
// The infrastructure panel shows what the backend says and '--' or 'unknown'
// for what it does not say, before the first answer and after it.
// Run: node infra_panel.cjs ../../../dashboard/panels/infrastructure.html
const fs = require('fs');
const vm = require('vm');
const html = fs.readFileSync(process.argv[2], 'utf8');
const script = html.slice(html.lastIndexOf('<script>') + 8, html.lastIndexOf('</script>'));
const ids = ['network-protocol', 'network-status', 'network-mtu', 'bgp-peer-count', 'bgp-route-count', 'bgp-uptime', 'cluster-nodes', 'pod-cidr', 'service-cidr'];
let bad = 0;
function check(what, got, want) {
  if (JSON.stringify(got) !== JSON.stringify(want)) { bad++; console.log(what + ': ' + JSON.stringify(got) + ', want ' + JSON.stringify(want)); }
}
const nothing = ids.map((id) => (id === 'network-status' ? 'unknown' : '--'));

check('the page before an answer', ids.map((id) => (html.match(new RegExp('id="' + id + '">([^<]*)<')) || [])[1]), nothing);

async function shown(answer) {
  const els = {};
  const node = () => ({
    textContent: '', innerHTML: '', className: '', style: {}, classList: { add() {}, remove() {} }, addEventListener() {}, appendChild() {},
    querySelector: node, content: { cloneNode: node },
  });
  const document = { readyState: 'complete', getElementById: (id) => (els[id] = els[id] || node()), addEventListener: (_, f) => f() };
  vm.runInNewContext(script, {
    document, window: { addEventListener() {} }, setInterval() {}, clearInterval() {}, console: { log() {}, error() {} },
    fetch: async () => ({ ok: true, json: async () => answer }),
  });
  for (let i = 0; i < 10; i++) await new Promise((r) => setImmediate(r));
  return { net: ids.map((id) => els[id].textContent), runtimes: els['runtimes-grid'].innerHTML, iac: els['iac-grid'].innerHTML, runtime: els['summary-runtime'].textContent };
}

(async () => {
  const none = await shown({ total_services: 3, healthy_services: 2, tier_breakdown: {} });
  check('nothing said of the network', none.net, nothing);
  check('nor of a runtime', none.runtime, '--');
  check('no runtime is called missing', /No container runtime reported/.test(none.runtimes), true);
  check('no backend is called missing', /No IaC backend reported/.test(none.iac), true);
  const some = await shown({ runtime: 'docker', network: { protocol: 'GRE', mtu: 1400, operational: true, bgp_peers: 0, nodes: 2 } });
  check('what is said', some.net, ['GRE', 'operational', '1400 bytes', 0, '--', '--', 2, '--', '--'].map(String));
  check('a degraded one', (await shown({ network: { operational: false } })).net[1], 'degraded');
  process.exit(bad ? 1 : 0);
})();
