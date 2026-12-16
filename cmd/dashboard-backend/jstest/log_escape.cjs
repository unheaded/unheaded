// SPDX-License-Identifier: GPL-3.0-or-later
// script: ../static/js/log-viewer.js
// L9: every field of a log line lands on the page as text, never as markup.
// Run: node log_escape.cjs ../static/js/log-viewer.js
const h = require('./harness.cjs');
const sources = [];
global.EventSource = class { constructor(url) { this.url = url; sources.push(this); } addEventListener() {} close() { this.closed = true; } };
h.run({
  routes: { '/api/v1/logs/services': () => ['<form id="x">'], '/api/v1/logs': () => [] },
  steps: async ({ check, prop }) => {
    const mark = '<form id="x">';
    sources[sources.length - 1].onmessage({ data: JSON.stringify({ id: '1', timestamp: mark, host: mark, service: mark, level: mark, message: mark, fields: { [mark]: mark } }) });
    const line = prop('log-output', 'children')[0];
    check('nothing is written as markup', String(line.innerHTML), '');
    check('all five parts are there', line.children.length, 5);
    for (const part of line.children) {
      check('a part is its text, escaped', String(part.innerHTML).includes('<form'), false);
    }
    check('the service is still shown', String(line.children[2].textContent), '[' + mark + '/' + mark + '] ');
    check('a level is no class of its own', line.className, 'log-line level-info');
    const option = prop('log-service', 'children')[0];
    check('a service in the list too', [option.textContent, String(option.innerHTML).includes('<form')].join(), mark + ',false');
  }
});
