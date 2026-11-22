'use strict';

const $ = id => document.getElementById(id);
const html = value => String(value ?? '').replace(/[&<>"']/g, char => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
})[char]);
const jobs = { inventory: 'Inventaire', deploy: 'Déploiement de l’agent', precopy: 'Précopie', rehearsal: 'Répétition', cutover: 'Bascule', rollback: 'Retour à la source' };
const statuses = { queued: 'En file', running: 'En cours', waiting: 'Validation requise', reconcile: 'À réconcilier', succeeded: 'Terminée', failed: 'Échec' };
const events = { requested: 'Demandée', entered: 'Étape ouverte', started: 'Démarrée', verified: 'Validée', completed: 'Terminée', failed: 'Échec', interrupted: 'Interrompue', safe_retry_confirmed: 'Reprise autorisée', abort_requested: 'Arrêt demandé', cancelled_after_cleanup: 'Annulée après arrêt de la VM de test', target_writes_never_opened: 'Écritures cible restées fermées' };
let model;
let selected = '';
let pending = false;
let refreshing = false;
let requestKeys = new Map();
let latestSnapshot = '';
let editing = '';

const allowed = role => model.role === 'admin' || model.role === role;
const date = value => new Intl.DateTimeFormat('fr-FR', { dateStyle: 'short', timeStyle: 'medium' }).format(new Date(value));
const duration = seconds => {
  const n = Math.max(0, Math.floor(seconds));
  return [Math.floor(n / 3600), Math.floor(n / 60) % 60, n % 60].map(x => String(x).padStart(2, '0')).join(':');
};
const bytes = n => {
  if (n == null) return '—';
  for (const [limit, unit] of [[2 ** 30, 'Gio'], [2 ** 20, 'Mio'], [2 ** 10, 'Kio']]) {
    if (n >= limit) return new Intl.NumberFormat('fr-FR', { maximumFractionDigits: 1 }).format(n / limit) + ' ' + unit;
  }
  return n + ' octets';
};
const badge = job => '<span class="pill ' + html(job.state) + '">' +
  html(job.kind === 'cutover' && job.state === 'succeeded' ? 'Bascule terminée' : statuses[job.state]) + '</span>';
const metric = (label, value) => '<div class="metric"><span>' + html(label) + '</span><strong>' + html(value) + '</strong></div>';
const button = (label, action, type = '', disabled = false) => '<button type="button" class="' + type +
  '" data-action="' + action + '"' + (disabled ? ' disabled' : '') + '>' + html(label) + '</button>';

async function api(path, options = {}) {
  const result = await fetch('/v1' + path, options);
  if (!result.ok) {
    const error = await result.json().catch(() => ({}));
    const failure = new Error(error.error || 'Le contrôleur ne répond pas.');
    failure.status = result.status;
    throw failure;
  }
  return result.json();
}

function error(message = '') {
  $('error').hidden = !message;
  $('error').textContent = message;
}

async function reload(force = false) {
  if (refreshing) return;
  refreshing = true;
  try {
    const next = await api('/dashboard');
    $('connection').textContent = 'Contrôleur connecté';
    const snapshot = JSON.stringify(next);
    if (force || snapshot !== latestSnapshot) {
      latestSnapshot = snapshot;
      model = next;
      if (!model.migrations.some(m => m.id === selected)) selected = model.migrations[0]?.id ?? '';
      render();
    }
  } catch (failure) {
    $('connection').textContent = 'Connexion interrompue';
    error(failure.message);
  } finally {
    refreshing = false;
  }
}

function render() {
  $('create').hidden = !allowed('replicate');
  $('mode').hidden = !model.simulation;
  $('example').hidden = !allowed('replicate') || model.migrations.length > 0;
  $('count').textContent = model.migrations.length;
  $('list').innerHTML = model.migrations.map(m => '<button type="button" class="item ' +
    (m.id === selected ? 'selected' : '') + '" data-select="' + html(m.id) + '">' + html(m.name) +
    '<small>' + html(m.productionOnTarget ? 'En service sur la cible' : m.activeJob ? 'Opération active' : m.generation ? 'Génération vérifiée' : 'Prête à préparer') +
    '</small></button>').join('') || '<p class="empty">Aucune migration enregistrée.</p>';
  const migration = model.migrations.find(m => m.id === selected);
  $('detail').innerHTML = migration ? detail(migration) : '<p class="empty">Créez une migration pour définir votre source Windows et votre cible Proxmox.</p>';
  const labelFor = id => model.migrations.find(m => m.id === id)?.name ?? id;
  const opened = new Set([...$('history').querySelectorAll('details[open]')].map(element => element.dataset.job));
  const operationHistory = model.jobs.slice(0, 30).map(j => {
    const label = key => model.workflows[j.kind].find(phase => phase.key === key)?.label ?? '';
    return '<div class="row"><strong>' + html(jobs[j.kind]) + '</strong><span>' + html(labelFor(j.migrationId)) + ' · ' +
      '<time datetime="' + html(j.startedAt) + '">' + html(date(j.startedAt)) + '</time></span>' + badge(j) + '</div>' +
      '<details data-job="' + html(j.id) + '"' + (opened.has(j.id) ? ' open' : '') + '><summary>Étapes et décisions</summary><ol>' +
      j.events.map(e => '<li><time>' + html(date(e.at)) + '</time> · ' + html(events[e.action] ?? e.action) +
        (e.step ? ' · ' + html(label(e.step)) : '') + ' · ' + html(e.actor) + '</li>').join('') + '</ol></details>';
  }).join('');
  const settingHistory = [...(model.audit ?? [])].reverse().map(e => '<div class="row"><strong>' +
    (e.action === 'migration_created' ? 'Migration créée' : 'Paramètres modifiés') + '</strong><span>' +
    html(labelFor(e.step)) + ' · ' + html(e.actor) + '</span><time datetime="' + html(e.at) + '">' + html(date(e.at)) + '</time></div>').join('');
  $('history').innerHTML = operationHistory + settingHistory || '<p class="empty">Les opérations et leurs validations apparaîtront ici.</p>';
  tick();
}

function detail(m) {
  const active = model.jobs.find(j => j.id === m.activeJob);
  const latest = active ?? model.jobs.find(j => j.migrationId === m.id);
  const locked = Boolean(active || m.productionOnTarget || m.sourceFenced);
  const prepared = Boolean(m.generation);
  const rehearsed = Boolean(m.lastRehearsal && m.lastRehearsal.seconds <= m.budgetSeconds);
  const actions = [
    allowed('replicate') && button('Paramètres', 'edit', '', locked),
    allowed('replicate') && button('Collecter l’inventaire', 'inventory', '', Boolean(active)),
    allowed('deploy') && button('Déployer l’agent', 'deploy', '', locked),
    allowed('replicate') && button('Lancer la précopie', 'precopy', '', locked),
    allowed('replicate') && button('Répéter', 'rehearsal', '', locked || !prepared),
    allowed('cutover') && button('Basculer la VM', 'cutover', 'primary', locked || !prepared || !rehearsed),
    allowed('cutover') && m.sourceFenced && !m.productionOnTarget && button('Retour à la source', 'rollback', 'danger', Boolean(active)),
  ].filter(Boolean).join('');
  const generation = m.generation;
  const inventory = m.inventory;
  return '<div class="detail-head"><h2>' + html(m.name) + '</h2><p>' + html(m.source) + ' → ' + html(m.target) + ' · ' +
    html(m.storage) + '</p></div><div class="metrics">' + metric('Budget de coupure', duration(m.budgetSeconds)) +
    metric('Dernière génération', generation ? date(generation.at) : 'En attente') +
    metric('Dernière répétition', m.lastRehearsal ? duration(m.lastRehearsal.seconds) : 'En attente') + '</div>' +
    (inventory ? '<div class="metrics">' + metric('Système source', inventory.windows) +
      metric('Disque Windows', bytes(inventory.diskBytes)) + metric('Compatibilité pilote', inventory.compatible ? 'Vérifiée' : 'À corriger') + '</div>' +
      (inventory.reasons?.length ? '<p class="empty">' + html(inventory.reasons.join(' ')) + '</p>' : '') : '') +
    (generation ? '<div class="metrics">' + metric('Lus', bytes(generation.metrics.bytesRead)) +
      metric('Modifiés', bytes(generation.metrics.bytesChanged)) + metric('Transmis', bytes(generation.metrics.bytesSent)) +
      (generation.metrics.bytesWritten ? metric('Écrits sur la cible', bytes(generation.metrics.bytesWritten)) : '') +
      (generation.metrics.partitionTailBytes ? metric('Fin NTFS reconstruite', bytes(generation.metrics.partitionTailBytes)) : '') + '</div>' : '') +
    (m.nextCopyAt && !m.productionOnTarget ? '<p class="empty">Précopie planifiée à ' + html(date(m.nextCopyAt)) + '</p>' : '') +
    (actions ? '<div class="actions">' + actions + '</div>' : '') + (latest ? task(latest, m) : '');
}

function task(j, migration) {
  const phases = model.workflows[j.kind];
  const phase = phases[j.step];
  const role = { inventory: 'replicate', deploy: 'deploy', precopy: 'replicate', rehearsal: 'replicate', cutover: 'cutover', rollback: 'cutover' }[j.kind];
  let decision = '';
  const abortLabel = j.kind === 'rehearsal' && ['boot_rehearsal', 'validate_rehearsal', 'stop_rehearsal'].includes(phase?.key)
    ? 'Annuler et arrêter la VM de test' : 'Arrêter';
  if (j.state === 'waiting' && allowed(role)) {
    const transaction = ['fence_source', 'open_traffic'].includes(phase.key);
    const procedure = migration.procedures?.[{
      fence_source: 'fence', validate_rehearsal: 'validate', validate_service: 'validate', open_traffic: 'traffic'
    }[phase.key]];
    decision = '<div class="decision"><p>' + html(phase.prompt) + '</p>' +
      (procedure ? '<p class="procedure-text">' + html(procedure) + '</p>' : '') +
      (transaction ? '<label>Heure locale de la transaction (facultatif)<input id="transaction" type="datetime-local" step="1"></label>' : '') +
      button('Confirmer', 'confirm', 'primary') +
      (phase.key === 'open_traffic' ? button('Écritures cible restées fermées', 'traffic_closed', 'danger') :
        button(abortLabel, 'abort', 'danger')) + '</div>';
  }
  if (j.state === 'reconcile' && allowed(role)) {
    decision = '<div class="decision"><p>L’exécution a été interrompue. Vérifiez l’état externe avant de relancer cette étape.</p>' +
      button('Relancer après vérification', 'retry') + button(abortLabel, 'abort', 'danger') + '</div>';
  }
  const source = j.sourceLastSuccess ? new Date(j.sourceLastSuccess) : null;
  const target = j.targetFirstSuccess ? new Date(j.targetFirstSuccess) : null;
  return '<div class="current"><div class="section-head"><h3>' + html(jobs[j.kind]) + ' ' + badge(j) +
    '</h3><time class="timer" id="timer" data-start="' + html(j.startedAt) + '" data-finish="' + html(j.finishedAt ?? '') + '"></time></div>' +
    (source && target ? '<p>Interruption observée · ' + duration((target - source) / 1000) + '</p>' : '') +
    (j.metrics.estimatedDowntimeMillis ? '<p>Interruption estimée · ' + duration(j.metrics.estimatedDowntimeMillis / 1000) + '</p>' : '') +
    (j.failure ? '<p class="error">' + html(j.failure) + '</p>' : '') +
    '<ol class="steps">' + phases.map((p, index) => {
      const current = index === j.step;
      const marks = j.events.filter(e => e.step === p.key);
      const from = marks.findLast(e => e.action === 'started') ?? marks.find(e => e.action === 'entered');
      const to = marks.findLast(e => ['verified', 'failed', 'interrupted'].includes(e.action));
      const finish = to && from && Date.parse(to.at) >= Date.parse(from.at) ? to.at : '';
      return '<li class="' + (index < j.step ? 'done' : current ? 'now' : '') + '"' + (current ? ' aria-current="step"' : '') +
        '><span aria-hidden="true">' + (index < j.step ? '✓' : current ? '●' : '○') + '</span><span>' + html(p.label) + '</span>' +
        (from ? '<time class="phase-time" data-start="' + html(from.at) + '" data-finish="' + html(finish) + '"></time>' : '') + '</li>';
    }).join('') +
    '</ol>' + decision + '</div>';
}

function tick() {
  const now = Date.now();
  for (const timer of document.querySelectorAll('time[data-start]')) {
    timer.textContent = duration(((timer.dataset.finish ? Date.parse(timer.dataset.finish) : now) - Date.parse(timer.dataset.start)) / 1000);
  }
}

function post(path, body, headers = {}) {
  return api(path, { method: 'POST', headers: { 'Content-Type': 'application/json', ...headers }, body: JSON.stringify(body) });
}

async function submit(action) {
  if (pending) return;
  pending = true;
  error();
  let failed = '';
  try { await action(); }
  catch (failure) { failed = failure.message; }
  finally {
    pending = false;
    await reload(true);
    if (failed) error(failed);
  }
}

async function start(kind, credentials) {
  const scope = selected + '/' + kind;
  const key = requestKeys.get(scope) ?? (crypto.randomUUID?.() ?? Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-'));
  requestKeys.set(scope, key);
  try {
    await post('/migrations/' + encodeURIComponent(selected) + '/jobs', { kind, credentials }, { 'Idempotency-Key': key });
    requestKeys.delete(scope);
  } catch (failure) {
    if (failure.status >= 400 && failure.status < 500) requestKeys.delete(scope);
    throw failure;
  }
}

function migrationDialog(m) {
  editing = m?.id ?? '';
  const form = $('migration-form');
  form.reset();
  $('migration-dialog-title').textContent = m ? 'Paramètres de la migration' : 'Nouvelle migration';
  $('migration-submit').textContent = m ? 'Enregistrer' : 'Créer la migration';
  for (const key of ['source', 'target', 'storage']) form.elements[key].readOnly = Boolean(m);
  if (m) {
    for (const key of ['name', 'source', 'target', 'storage', 'budgetSeconds', 'intervalMinutes']) form.elements[key].value = m[key];
    for (const key of ['fence', 'validate', 'traffic']) form.elements[key].value = m.procedures?.[key] ?? '';
  }
  $('migration-dialog').showModal();
}

$('create').addEventListener('click', () => migrationDialog());
$('example').addEventListener('click', () => submit(async () => {
  const m = await post('/migrations', { name: 'Serveur Windows de labo', source: 'windows-lab', target: 'proxmox-lab / VM 127', storage: 'LVM-thin', budgetSeconds: 1200, intervalMinutes: 0 });
  selected = m.id;
}));
document.querySelectorAll('[data-close]').forEach(close => close.addEventListener('click', () => {
  const dialog = $(close.dataset.close);
  dialog.querySelector('form').reset();
  dialog.close();
}));
$('migration-form').addEventListener('submit', event => {
  event.preventDefault();
  const form = event.currentTarget;
  const input = Object.fromEntries(new FormData(form));
  const {fence, validate, traffic} = input;
  input.procedures = {fence, validate, traffic};
  delete input.fence;
  delete input.validate;
  delete input.traffic;
  input.budgetSeconds = Number(input.budgetSeconds);
  input.intervalMinutes = Number(input.intervalMinutes);
  submit(async () => {
    const m = editing ? await api('/migrations/' + encodeURIComponent(editing), {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(input)
    }) : await post('/migrations', input);
    selected = m.id;
    form.reset();
    $('migration-dialog').close();
  });
});
$('deploy-form').addEventListener('submit', event => {
  event.preventDefault();
  const form = event.currentTarget;
  const credentials = Object.fromEntries(new FormData(form));
  form.reset();
  $('deploy-dialog').close();
  submit(() => start('deploy', credentials));
});
$('deploy-dialog').addEventListener('close', () => $('deploy-form').reset());

$('list').addEventListener('click', event => {
  const button = event.target.closest('[data-select]');
  if (!button) return;
  selected = button.dataset.select;
  render();
});
$('detail').addEventListener('click', event => {
  const control = event.target.closest('[data-action]');
  if (!control || control.disabled || pending) return;
  const action = control.dataset.action;
  if (action === 'edit') {
    migrationDialog(model.migrations.find(m => m.id === selected));
    return;
  }
  if (action === 'deploy' && !model.simulation) {
    $('deploy-dialog').showModal();
    return;
  }
  if (action in jobs) {
    if (action === 'rollback' && !window.confirm('Demander l’isolement de la cible et le retour à la source ?')) return;
    submit(() => start(action));
    return;
  }
  const jobID = model.migrations.find(m => m.id === selected)?.activeJob;
  const job = model.jobs.find(j => j.id === jobID);
  if (!job) return;
  const phase = model.workflows[job.kind][job.step];
  const value = $('transaction')?.value;
  const transactionAt = action === 'confirm' && value ? new Date(value).toISOString() : undefined;
  if (['retry', 'abort', 'traffic_closed'].includes(action) && !window.confirm(control.textContent + ' ?')) return;
  submit(() => post('/jobs/' + encodeURIComponent(job.id) + '/decision', { action, step: phase.key, transactionAt }));
});
reload();
setInterval(reload, 1600);
setInterval(tick, 250);
