// SPDX-License-Identifier: GPL-3.0-or-later
// The UPC console page's own script: a socket let go must not take the next
// one with it. Run: node console.cjs ../../../dashboard/upc-console.html
const fs = require('fs');
const vm = require('vm');

const html = fs.readFileSync(process.argv[2], 'utf8');
const script = html.slice(html.lastIndexOf('<script>') + 8, html.lastIndexOf('</script>'));

const els = {};
const el = id => (els[id] = els[id] || { value: '222', textContent: '', className: '', on: {}, addEventListener(ev, fn) { this.on[ev] = fn; } });
const socks = [];
class WebSocket {
  constructor(url) { this.url = url; this.sent = []; this.readyState = 0; socks.push(this); }
  open() { this.readyState = 1; this.onopen(); }
  send(d) { this.sent.push(d); }
  close() { this.readyState = 2; } // the close event comes later
}
WebSocket.OPEN = 1;
let type;
const written = [];
class Terminal { loadAddon() {} open() {} writeln() {} write(d) { written.push(d); } onData(fn) { type = fn; } }
vm.runInNewContext(script, {
  WebSocket, Terminal, FitAddon: { FitAddon: class { fit() {} } }, TextEncoder, ArrayBuffer, Uint8Array,
  window: { addEventListener() {} }, document: { getElementById: el }, location: { protocol: 'http:', host: 'h' },
});

let failed = 0;
const check = (what, got, want) => { if (got !== want) { failed++; console.log(`FAIL ${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`); } };
const click = () => el('connect').on.click();

click(); socks[0].open();
check('connected', el('connect').textContent, 'disconnect');
click(); // disconnect; the close event is still to come
check('let go: says so at once', [el('status').textContent, el('connect').textContent].join(), 'disconnected,connect');
click(); socks[1].open();
socks[0].onmessage({ data: 'late' });
socks[0].onclose();
check('the old close leaves the new status', el('status').textContent, 'connected → instance 222');
check('the old socket writes nothing', written.length, 0);
type('x');
check('keys reach the new socket', socks[1].sent.length, 1);
socks[1].onclose();
check('its own close is said', [el('status').textContent, el('connect').textContent].join(), 'disconnected,connect');
process.exit(failed ? 1 : 0);
