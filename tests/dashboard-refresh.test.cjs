const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

test('forced dashboard refreshes remain serialized', async () => {
  const source = fs.readFileSync(require.resolve('../internal/controller/web/app.js'), 'utf8');
  const reload = source.slice(source.indexOf('async function reload('), source.indexOf('async function refreshDashboard('));
  const pending = [];
  const context = vm.createContext({ refreshDashboard: () => new Promise(resolve => pending.push(resolve)) });
  vm.runInContext('let refreshRequest;\n' + reload + '\nthis.reload = reload;', context);
  const first = context.reload();
  const second = context.reload(true);
  const third = context.reload(true);
  const flush = () => new Promise(resolve => setImmediate(resolve));
  assert.equal(pending.length, 1);
  pending[0](); await flush();
  assert.equal(pending.length, 2);
  pending[1](); await flush();
  assert.equal(pending.length, 3);
  pending[2](); await Promise.all([first, second, third]);
});
