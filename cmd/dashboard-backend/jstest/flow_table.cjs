// SPDX-License-Identifier: GPL-3.0-or-later
// Active Connections (ADR-161): names beside the addresses, and a sort on
// every column that holds when new data comes.
// Run: node flow_table.cjs ../static/dashboard.js
const h = require('./harness.cjs');
const make = document.createElement;
document.createElement = t => {
  const e = make(t);
  e.tag = t; e.attrs = {}; e.on = {};
  e.setAttribute = (k, v) => { e.attrs[k] = v; };
  e.addEventListener = (ev, fn) => { e.on[ev] = fn; };
  return e;
};
const flow = (src, dst, dp, o) => Object.assign({ key: { src_addr: src, dst_addr: dst, src_port: 45000, dst_port: dp, protocol: 6 }, bytes_in: 10, packets_in: 1, state: 'established', last_seen: 1_000_000 }, o);
const mark = '<img src=x>';
const flows = [
  flow('10.0.0.1', '172.28.1.5', 18001, { bytes_in: 900, packets_in: 10, last_seen: 1_000_000 - 120_000 }),
  flow('10.0.0.2', '172.28.1.6', 4242, { bytes_in: 10_000, packets_in: 9, state: 'closed', last_seen: 1_000_000 - 30_000 }),
  flow('8.8.8.8', '10.0.0.1', 53, { bytes_in: 70, packets_in: 100, key: { src_addr: '8.8.8.8', dst_addr: '10.0.0.1', src_port: 5, dst_port: 53, protocol: 17 } }),
  flow('10.0.0.3', '10.0.0.1', 22, { bytes_in: 1, packets_in: 2, last_seen: null }),
];
const names = { '10.0.0.1': { name: 'west', kind: 'host', source: 'hosts' }, '10.0.0.2': { name: 'east', kind: 'host', source: 'hosts' }, '10.0.0.3': { name: mark, kind: 'service', source: 'hosts' }, '172.28.1.5': { name: 'wotan', kind: 'container' } };
let answer = { source: 'ebpf', stats: {}, active_flows: flows, names, port_names: { 18001: 'wotan-grpc', 22: 'ssh' } };
const wrapOn = {};
document.getElementById('flow-table-wrapper').addEventListener = (ev, fn) => { wrapOn[ev] = fn; };
h.run({
  routes: { '/api/v1/flows': () => answer },
  steps: async ({ check, settle, prop, intervals, clickTab, text }) => {
    await settle(); clickTab('flows');
    const refresh = async () => { for (const fn of intervals.refreshFlows) fn(); await settle(); };
    await refresh();
    const rows = () => prop('flow-table-body', 'children').map(tr => tr.children.map(td => String(td.textContent)));
    const srcs = () => rows().map(r => r[0].split(':')[0].replace('10.0.0.', '')).join(',');
    const ths = () => prop('flow-table-head', 'children');
    const sort = i => ths()[i].children[0].on.click();
    const state = () => ths().map(t => t.attrs['aria-sort'][0]).join('');

    check('the headers', ths().map(t => t.children[0].textContent).join('|'), 'Source|Source name|Destination|Destination name|Protocol|Packets|Bytes|State|Age');
    check('each a button, so Enter and Space work', ths().every(t => t.children[0].tag === 'button' && t.children[0].type === 'button'), true);
    check('by bytes, most first, at the start', srcs() + ' ' + state(), '2,1,8.8.8.8,3 nnnnnndnn');
    check('a row', rows()[1].join('|'), '10.0.0.1:45000|west|172.28.1.5:18001|wotan (wotan-grpc)|TCP|10|900B|established|2m');
    check('unknown says so', rows()[0][3], 'unknown');
    check('a name is text', [rows()[3][1], String(prop('flow-table-body', 'innerHTML')).includes('<img')].join(), mark + ',false');

    const orders = { 0: '1,2,3,8.8.8.8', 1: '3,2,8.8.8.8,1', 3: '2,8.8.8.8,3,1', 4: '1,2,3,8.8.8.8', 5: '3,2,1,8.8.8.8', 6: '3,8.8.8.8,1,2', 7: '2,1,3,8.8.8.8', 8: '8.8.8.8,2,1,3' };
    for (const [i, want] of Object.entries(orders)) {
      sort(+i);
      check('column ' + i + ' up', srcs(), want);
      check('column ' + i + ' says so', state()[i] + (state().match(/n/g) || []).length, 'a8');
    }
    sort(8);
    check('again turns it round', srcs() + ' ' + state()[8], '3,1,2,8.8.8.8 d');
    // The pointer over the table holds its rows, but a header click sorts.
    wrapOn.pointerenter({ pointerType: 'mouse' });
    sort(6);
    check('a header click sorts under the pointer too', srcs(), '3,8.8.8.8,1,2');
    wrapOn.pointerleave();
    sort(5);
    answer = Object.assign({}, answer, { active_flows: [flow('10.0.0.9', '10.0.0.1', 1, { packets_in: 5 }), ...flows] });
    await refresh();
    check('new data keeps the sort', srcs(), '3,9,2,1,8.8.8.8');
    check('the headers are made once', ths().length, 9);

    answer = Object.assign({}, answer, { active_flows: Array.from({ length: 80 }, (_, i) => flow('10.1.0.' + i, '10.0.0.1', 1, { packets_in: i })) });
    await refresh();
    check('fifty, and it says of how many', rows().length + ' ' + text('flow-table-note'), '50 The first 50 of 80 in this order.');
    // The same flows in another order, as a Go map gives them: no row moves.
    const same = answer.active_flows, shown = () => rows().map(r => r[0]).join();
    for (const i of [0, 4, 7]) {
      sort(i);
      const before = shown();
      for (const turn of [a => a.slice().reverse(), a => a.slice(37).concat(a.slice(0, 37))]) {
        answer = Object.assign({}, answer, { active_flows: turn(same) });
        await refresh();
        check('column ' + i + ': equals stay where they are', shown() === before, true);
      }
    }
    answer = Object.assign({}, answer, { active_flows: flows, names: Object.assign({}, names, { '10.0.0.2': { name: 'x', kind: 'container', source: 'dns' } }) });
    await refresh(); sort(0);
    check('the kind is said', prop('flow-table-body', 'children').map(tr => tr.children[1].title).join('|'), 'host, said by undefined|container, said by dns|service, said by undefined|no source names this address'.replace(/undefined/g, 'hosts'));
    answer = { source: 'ebpf', stats: {}, active_flows: flows };
    await refresh();
    check('an answer without names', rows().every(r => r[1] === 'unknown') + ' [' + text('flow-table-note') + ']', 'true []');
  }
});
