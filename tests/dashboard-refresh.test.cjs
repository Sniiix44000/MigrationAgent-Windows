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

test('migration list keeps the latest failure visible alongside the migration state', () => {
  const source = fs.readFileSync(require.resolve('../internal/controller/web/app.js'), 'utf8');
  const render = source.slice(source.indexOf('function renderMigrationList('), source.indexOf('function render()'));
  const elements = {
    'migration-filter': { value: '' },
    'migration-state': { value: 'attention' },
    'migration-order': { value: '' },
    'migration-count': { textContent: '' },
    list: { innerHTML: '', querySelectorAll: () => [] },
  };
  const migration = (id, fields = {}) => ({
    id, name: id, source: 'Windows', target: 'Proxmox', storage: 'SSD', ...fields,
  });
  const job = (id, migrationId, state) => ({
    id, migrationId, state, kind: 'inventory', startedAt: '2026-12-30T21:00:00Z',
  });
  const context = vm.createContext({
    model: {
      migrations: [
        migration('isolated', { sourceFenced: true }),
        migration('target', { productionOnTarget: true }),
        migration('incompatible', { inventory: { compatible: false } }),
        migration('retry', { activeJob: 'retry-active' }),
        migration('healthy'),
      ],
      jobs: [
        job('retry-active', 'retry', 'running'),
        ...['isolated', 'target', 'incompatible', 'retry'].map(id => job(id + '-failed', id, 'failed')),
      ],
    },
    $: id => elements[id],
    document: { activeElement: null },
    searchText: value => String(value ?? '').toLowerCase(),
    html: value => String(value ?? ''),
    date: value => value,
    statuses: { running: 'En cours' },
    jobs: { inventory: 'Inventaire' },
    selected: '',
    latestList: '',
    nameOrder: new Intl.Collator('fr'),
  });
  vm.runInContext(render + '\nrenderMigrationList();', context);
  const markup = elements.list.innerHTML;
  assert.match(markup, /Source isolée<\/span><small>Dernière opération en échec/);
  assert.match(markup, /En service sur la cible<\/span><small>Dernière opération en échec/);
  assert.match(markup, /Incompatible<\/span><small>Dernière opération en échec/);
  assert.doesNotMatch(markup, /data-row="retry"/);
  assert.doesNotMatch(markup, /data-row="healthy"/);

  elements['migration-state'].value = '';
  vm.runInContext('renderMigrationList();', context);
  assert.match(elements.list.innerHTML, /data-row="retry"[\s\S]*?En cours<\/span><\/td>/);
});

test('schedule controls update when server time passes a deadline without other changes', async () => {
  const source = fs.readFileSync(require.resolve('../internal/controller/web/app.js'), 'utf8');
  const refresh = source.slice(source.indexOf('async function refreshDashboard('), source.indexOf('function pollDashboard('));
  const schedule = { id: 's1', state: 'scheduled', scheduledAt: '2026-12-30T12:00:00Z' };
  const dashboard = {
    role: 'cutover',
    migrations: [],
    groupSchedules: [schedule],
    serverTime: '2026-12-30T11:59:59Z',
  };
  let next = { ...dashboard };
  let groupRenders = 0;
  let renders = 0;
  const connection = { textContent: '' };
  const context = vm.createContext({
    api: async () => next,
    AbortSignal,
    Date,
    $: () => connection,
    allowed: role => role === 'cutover',
    render: () => { renders++; },
    renderGroups: () => { groupRenders++; },
    error: message => { throw new Error(message); },
  });
  vm.runInContext(
    'let refreshFailures = 0, nextRefreshAfter = 0, serverClockOffset = 0, latestSnapshot = "", model, selected = "";\n' +
    refresh + '\nthis.refreshDashboard = refreshDashboard;', context,
  );
  await context.refreshDashboard();
  assert.equal(renders, 1);
  next = { ...dashboard, serverTime: '2026-12-30T12:00:00Z' };
  await context.refreshDashboard();
  assert.equal(groupRenders, 1);
  await context.refreshDashboard();
  assert.equal(groupRenders, 1);
  assert.equal(renders, 1);
  assert.equal(connection.textContent, 'Contrôleur connecté');
});

test('schedule readiness refresh preserves a chosen offset for an ambiguous local time', () => {
  const source = fs.readFileSync(require.resolve('../internal/controller/web/app.js'), 'utf8');
  const update = source.slice(source.indexOf('function updateScheduleOffsets('), source.indexOf("$('schedule-form').elements.localTime.addEventListener"));
  const offset = {
    value: '',
    disabled: false,
    set innerHTML(markup) {
      this.value = markup.includes('selected disabled') ? '' : (markup.match(/value="([^"]*)"/)?.[1] ?? '');
    },
  };
  const form = { elements: { offset, localTime: { value: '2026-10-25T02:30' } } };
  const save = { disabled: false };
  const context = vm.createContext({
    $: id => id === 'schedule-form' ? form : save,
    parisCandidates: value => value ? [
      { instant: 1792888200000, offset: 120 },
      { instant: 1792891800000, offset: 60 },
    ] : [],
  });
  vm.runInContext('let scheduleReady = true, scheduleSubmitting = false;\n' + update + '\nthis.update = updateScheduleOffsets;', context);
  context.update();
  assert.equal(save.disabled, true);
  offset.value = '1792891800000';
  context.update();
  assert.equal(offset.value, '1792891800000');
  assert.equal(save.disabled, false);
  form.elements.localTime.value = '';
  context.update();
  assert.equal(offset.disabled, true);
  assert.equal(save.disabled, true);
});

test('dashboard retries rendering unchanged data after a transient rendering failure', async () => {
  const source = fs.readFileSync(require.resolve('../internal/controller/web/app.js'), 'utf8');
  const refresh = source.slice(source.indexOf('async function refreshDashboard('), source.indexOf('function pollDashboard('));
  const dashboard = { role: 'viewer', migrations: [], serverTime: '2026-12-30T12:00:00Z' };
  const connection = { textContent: '' };
  let renderCount = 0;
  const context = vm.createContext({
    api: async () => ({ ...dashboard }),
    AbortSignal,
    Date,
    $: () => connection,
    render: () => {
      renderCount++;
      if (renderCount === 1) throw new Error('Temporary rendering failure');
    },
    error: () => {},
  });
  vm.runInContext(
    'let refreshFailures = 0, nextRefreshAfter = 0, serverClockOffset = 0, latestSnapshot = "", model, selected = "";\n' +
    refresh + '\nthis.refreshDashboard = refreshDashboard;', context,
  );
  await context.refreshDashboard();
  assert.match(connection.textContent, /interrompue/);
  await context.refreshDashboard();
  assert.equal(renderCount, 2);
  assert.equal(connection.textContent, 'Contrôleur connecté');
});

test('dashboard retries after a schedule deadline update fails', async () => {
  const source = fs.readFileSync(require.resolve('../internal/controller/web/app.js'), 'utf8');
  const refresh = source.slice(source.indexOf('async function refreshDashboard('), source.indexOf('function pollDashboard('));
  const dashboard = {
    role: 'cutover',
    migrations: [],
    groupSchedules: [{ id: 's1', state: 'scheduled', scheduledAt: '2026-12-30T12:00:00Z' }],
    serverTime: '2026-12-30T11:59:59Z',
  };
  let next = { ...dashboard };
  let renders = 0;
  let groupRenders = 0;
  const connection = { textContent: '' };
  const context = vm.createContext({
    api: async () => next,
    AbortSignal,
    Date,
    $: () => connection,
    allowed: role => role === 'cutover',
    render: () => { renders++; },
    renderGroups: () => { groupRenders++; throw new Error('Temporary group rendering failure'); },
    error: () => {},
  });
  vm.runInContext(
    'let refreshFailures = 0, nextRefreshAfter = 0, serverClockOffset = 0, latestSnapshot = "", model, selected = "";\n' +
    refresh + '\nthis.refreshDashboard = refreshDashboard;', context,
  );
  await context.refreshDashboard();
  next = { ...dashboard, serverTime: '2026-12-30T12:00:00Z' };
  await context.refreshDashboard();
  assert.equal(groupRenders, 1);
  assert.match(connection.textContent, /interrompue/);
  await context.refreshDashboard();
  assert.equal(renders, 2);
  assert.equal(connection.textContent, 'Contrôleur connecté');
});
