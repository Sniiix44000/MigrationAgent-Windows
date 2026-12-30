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

test('cutover downtime compares transaction markers at millisecond precision', () => {
  const source = fs.readFileSync(require.resolve('../internal/controller/web/app.js'), 'utf8');
  const duration = source.slice(source.indexOf('const duration ='), source.indexOf('const bytes ='));
  const markup = source.slice(source.indexOf('function cutoverDowntime('), source.indexOf('function task('));
  const { cutoverDowntime } = vm.runInNewContext(duration + markup + '\n({ cutoverDowntime })');
  const job = { state: 'succeeded', sourceLastSuccess: '2026-12-30T21:00:00.000Z' };

  assert.match(cutoverDowntime(job, 120), /Interruption métier non mesurée/);
  assert.equal(cutoverDowntime({ ...job, state: 'waiting' }, 120), '');
  assert.match(cutoverDowntime({ ...job, targetFirstSuccess: '2026-12-30T21:02:00.000Z' }, 120), /00:02:00,000.*Dans le budget/);
  assert.match(cutoverDowntime({ ...job, targetFirstSuccess: '2026-12-30T21:02:00.001Z' }, 120), /00:02:00,001.*Budget dépassé/);
});
