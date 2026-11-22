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
let latestDetail = '';
let detailMigration = '';
let editing = '';
let deploymentRetry = null;
const batchRefusals = new Map();
let windowsProfiles = { profiles: [], defaultProfileId: '' };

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
const percent = new Intl.NumberFormat('fr-FR', { style: 'percent', maximumFractionDigits: 1 });

function volumeMetrics(metrics) {
  const { bytesRead, bytesChanged, bytesSent, bytesWritten, partitionTailBytes } = metrics;
  const volumes = [['Lus', bytesRead], ['Modifiés', bytesChanged], ['Transmis après compression', bytesSent],
    ['Écrits sur la cible', bytesWritten], ['Fin NTFS reconstruite', partitionTailBytes]];
  const counters = volumes.filter(([, value]) => value != null).map(([label, value]) => metric(label, bytes(value))).join('');
  const compression = bytesChanged > 0 && bytesSent != null ? metric('Réduction du volume transmis', percent.format(1 - bytesSent / bytesChanged)) : '';
  return counters + compression;
}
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

function showPage() {
  const journal = window.location.hash === '#journal';
  const canDeploy = Boolean(model && allowed('deploy'));
  const deployments = window.location.hash === '#deployments' && canDeploy;
  const connections = window.location.hash === '#connections' && model?.role === 'admin';
  $('page-title').textContent = connections ? 'Connexions' : deployments ? 'Déploiements' : journal ? 'Journal des opérations' : 'Migrations';
  $('workspace').hidden = journal || deployments || connections;
  $('operation-journal').hidden = !journal;
  $('deployments-view').hidden = !deployments;
  $('connections-view').hidden = !connections;
  $('nav-deployments').hidden = !canDeploy;
  $('nav-connections').hidden = model?.role !== 'admin';
  for (const [link, current] of [[$('nav-migrations'), !journal && !deployments && !connections], [$('nav-journal'), journal], [$('nav-deployments'), deployments], [$('nav-connections'), connections]]) {
    if (current) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  }
  $('create').hidden = journal || deployments || connections || !model || !allowed('replicate');
  $('example').hidden = journal || deployments || connections || !model || !allowed('replicate') || model.migrations.length > 0;
  if (connections && !$('connections-list').childElementCount) loadConnections();
}

const platformLabels = { proxmox: 'Proxmox VE', vmware: 'VMware', hyperv: 'Hyper‑V' };

async function loadConnections() {
  const list = $('connections-list');
  list.innerHTML = '<p class="empty" role="status">Chargement…</p>';
  try {
    const connections = await api('/connections');
    list.innerHTML = connections.map(connection =>
      '<div class="row"><strong>' + html(connection.name) + '</strong><span>' + html(connection.endpoint) +
      (connection.hasCredentials ? '<small>Compte enregistré</small>' : '') +
      '</span><span class="pill">' + html(platformLabels[connection.platform]) + '</span></div>'
    ).join('') || '<p class="empty">Aucune connexion enregistrée.</p>';
  } catch (failure) {
    list.innerHTML = '<p class="error" role="alert">' + html(failure.message) + '</p>';
  }
}

function deployable(migration) {
  return !migration.agentReady && !migration.activeJob && !migration.sourceFenced && !migration.productionOnTarget;
}

function renderDeployments() {
  $('create-batch').disabled = !model.migrations.some(deployable);
  $('manage-windows-profiles').hidden = !model.windowsProfiles || model.role !== 'admin';
  const results = $('deployment-results');
  const opened = new Set([...results.querySelectorAll('details[open]')].map(row => row.dataset.deploymentSteps));
  const latest = new Map();
  for (const job of model.jobs) {
    if (job.kind === 'deploy' && !latest.has(job.migrationId)) latest.set(job.migrationId, job);
  }
  results.innerHTML = model.migrations.map(migration => {
    const job = latest.get(migration.id);
    const progress = job ? operationProgress(job) : null;
    const status = migration.agentReady ? 'Agent enrôlé' : job ? statuses[job.state] : 'À déployer';
    const refusal = batchRefusals.get(migration.id);
    const profile = windowsProfiles.profiles.find(item => item.id === job?.windowsProfileId);
    const steps = progress ? '<details class="deployment-steps" data-deployment-steps="' + html(migration.id) + '"' +
      (opened.has(migration.id) ? ' open' : '') + '><summary>Étapes du déploiement</summary><ol class="steps">' +
      progress.phases.map(phase => phaseRow(phase, job, progress.verified.has(phase.key), phase === progress.current)).join('') +
      '</ol></details>' : '';
    return '<section class="deployment-row"><div><strong>' + html(migration.name) + '</strong><small>' + html(migration.source) +
      '</small></div><div><strong>' + html(status) + '</strong>' +
      (progress ? '<small>' + html(progress.current?.label ?? progress.summary) + '</small>' : '') +
      (migration.inventory ? '<small>Inventaire Windows reçu</small>' : '') +
      (profile ? '<small>Profil · ' + html(profile.name) + '</small>' : '') +
      (refusal || job?.failure ? '<small class="deployment-error">' + html(refusal || job.failure) + '</small>' : '') +
      '</div><button type="button" data-deployment="' + html(migration.id) + '">Voir la migration</button>' + steps + '</section>';
  }).join('') || '<p class="empty">Ajoutez une migration avec sa source Windows pour préparer un lot.</p>';
}

async function loadWindowsProfiles() {
  if (!model.windowsProfiles || !allowed('deploy')) return;
  windowsProfiles = await api('/windows-profiles');
}

function profileChoices(prefix, showProfiles) {
  const select = $(prefix + '-profile');
  const profile = windowsProfiles.profiles.find(item => item.id === windowsProfiles.defaultProfileId);
  select.innerHTML = (profile ? '<option value="default">Hériter du profil par défaut · ' + html(profile.name) + '</option>' : '') +
    '<option value="">Saisir un compte pour cette opération</option>' +
    windowsProfiles.profiles.map(item => '<option value="' + html(item.id) + '">' + html(item.name) + ' · ' + html(item.username) + '</option>').join('');
  select.value = showProfiles && profile ? 'default' : '';
  $(prefix + '-profile-choice').hidden = !showProfiles;
  $(prefix + '-manual').hidden = Boolean(select.value);
}

function selectedProfile(prefix) {
  const value = $(prefix + '-profile').value;
  return value === 'default' ? windowsProfiles.defaultProfileId : value;
}

function updateBatchAccounts() {
  if (model.simulation) return;
  const selected = selectedProfile('batch');
  const profile = windowsProfiles.profiles.find(item => item.id === selected);
  const username = $('batch-form').elements.username.value.trim();
  for (const row of $('batch-machines').querySelectorAll('[data-machine]')) {
    const label = row.querySelector('[data-effective-account]');
    if (row.querySelector('details').open) {
      const override = row.querySelector('[data-username]').value.trim();
      label.textContent = override ? 'Compte propre à la VM · ' + override : 'Compte propre à la VM à renseigner';
    } else if (profile) {
      label.textContent = 'Profil du lot · ' + profile.name + ' · ' + profile.username;
    } else {
      label.textContent = username ? 'Compte du lot · ' + username : 'Compte du lot à renseigner';
    }
  }
}

const searchText = value => value.toLocaleLowerCase('fr').normalize('NFD').replace(/\p{M}/gu, '');

function renderMigrationList() {
  const query = searchText($('migration-filter').value.trim());
  const jobsByID = new Map(model.jobs.map(job => [job.id, job]));
  const matches = model.migrations.filter(m => [m.name, m.source, m.target].some(value => searchText(value).includes(query)));
  $('migration-search').hidden = model.migrations.length < 2 && !query;
  $('list').innerHTML = matches.map(m => {
    const job = jobsByID.get(m.activeJob);
    const status = job ? jobs[job.kind] + ' · ' + statuses[job.state] :
      m.productionOnTarget ? 'En service sur la cible' : m.generation ? 'Génération vérifiée' : 'Prête à préparer';
    return '<button type="button" class="item' + (m.id === selected ? ' selected' : '') + '" aria-pressed="' + (m.id === selected) + '" data-select="' + html(m.id) +
      '">' + html(m.name) + '<small>' + html(status) + '</small></button>';
  }).join('') || '<p class="empty" role="status">' +
    (query ? 'Aucune migration ne correspond à la recherche.' : 'Aucune migration enregistrée.') + '</p>';
  return jobsByID;
}

function render() {
  showPage();
  $('mode').hidden = !model.simulation;
  if (allowed('deploy')) renderDeployments();
  const jobsByID = renderMigrationList();
  const migration = model.migrations.find(m => m.id === selected);
  const active = jobsByID.get(migration?.activeJob);
  const latest = active ?? model.jobs.find(job => job.migrationId === selected);
  const operation = latest ? operationProgress(latest) : null;
  const detailMarkup = migration ? detail(migration, active, operation) : '<p class="empty">Créez une migration pour définir votre source Windows et votre cible Proxmox.</p>';
  if (detailMarkup !== latestDetail) {
    const panel = $('detail');
    const opened = detailMigration === selected ? new Set([...panel.querySelectorAll('details[open]')].map(element => element.dataset.panel)) : new Set();
    panel.innerHTML = detailMarkup;
    panel.querySelectorAll('details[data-panel]').forEach(element => { element.open = opened.has(element.dataset.panel); });
    latestDetail = detailMarkup;
    detailMigration = selected;
  }
  const announcement = operation ? [migration.name, jobs[latest.kind], statuses[latest.state], operation.summary, operation.current?.label].filter(Boolean).join(' · ') : '';
  if ($('operation-status').textContent !== announcement) $('operation-status').textContent = announcement;
  const labelFor = id => model.migrations.find(m => m.id === id)?.name ?? id;
  const opened = new Set([...$('history').querySelectorAll('details[open]')].map(element => element.dataset.job));
  const operationHistory = model.jobs.slice(0, 30).map(j => {
    const label = key => model.workflows[j.kind].find(phase => phase.key === key)?.label ?? '';
    return '<details class="journal-entry" data-job="' + html(j.id) + '"' + (opened.has(j.id) ? ' open' : '') +
      '><summary><span class="journal-operation"><strong>' + html(jobs[j.kind]) + '</strong><small>' +
      html(labelFor(j.migrationId)) + '</small></span><time datetime="' + html(j.startedAt) + '">' +
      html(date(j.startedAt)) + '</time>' + badge(j) + '</summary><div class="entry-content"><ol>' +
      j.events.map(e => '<li><time>' + html(date(e.at)) + '</time> · ' + html(events[e.action] ?? e.action) +
        (e.step ? ' · ' + html(label(e.step)) : '') + ' · ' + html(e.actor) + '</li>').join('') +
      '</ol><a href="/v1/jobs/' + encodeURIComponent(j.id) + '/log">Télécharger le journal</a></div></details>';
  }).join('');
  const settingHistory = [...(model.audit ?? [])].reverse().map(e => '<div class="row"><strong>' +
    html(({ migration_created: 'Migration créée', migration_updated: 'Paramètres modifiés',
      agent_enrolled: 'Agent enrôlé', agent_revoked: 'Enrôlement retiré' })[e.action] ?? e.action) + '</strong><span>' +
    html(labelFor(e.step)) + ' · ' + html(e.actor) + '</span><time datetime="' + html(e.at) + '">' + html(date(e.at)) + '</time></div>').join('');
  $('history').innerHTML = (operationHistory || '<p class="empty">Aucune opération enregistrée.</p>') +
    (settingHistory ? '<section class="journal-settings"><h2>Modifications des migrations et des agents</h2>' + settingHistory + '</section>' : '');
  tick();
}

function detail(m, active, operation) {
  const locked = Boolean(active || m.productionOnTarget || m.sourceFenced);
  const prepared = Boolean(m.generation);
  const rehearsed = Boolean(m.lastRehearsal && m.lastRehearsal.seconds <= m.budgetSeconds);
  const maintenance = [
    allowed('replicate') && button('Paramètres', 'edit', '', locked),
    allowed('replicate') && button('Collecter l’inventaire', 'inventory', '', Boolean(active)),
    allowed('deploy') && button('Déployer l’agent', 'deploy', '', locked),
    allowed('deploy') && model.enrollment && !m.agentReady && button('Préparer l’installation locale', 'agent-config', '', locked),
    allowed('deploy') && model.enrollment && m.agentReady && button('Retirer l’enrôlement', 'agent-revoke', '', Boolean(active)),
  ].filter(Boolean).join('');
  const actions = [
    allowed('replicate') && button('Lancer la précopie', 'precopy', prepared ? '' : 'primary', locked),
    allowed('replicate') && button('Répéter', 'rehearsal', prepared && !rehearsed ? 'primary' : '', locked || !prepared),
    allowed('cutover') && button('Basculer la VM', 'cutover', 'danger', locked || !prepared || !rehearsed),
    allowed('cutover') && m.sourceFenced && !m.productionOnTarget && button('Retour à la source', 'rollback', 'danger', Boolean(active)),
  ].filter(Boolean).join('');
  const generation = m.generation;
  const inventory = m.inventory;
  const operationMarkup = operation ? task(operation, m) : '';
  const inventoryDetails = inventory ? '<section class="info-group"><h3>Inventaire Windows</h3><div class="metrics">' +
    metric('Système source', inventory.windows) +
      metric('Disque Windows', bytes(inventory.diskBytes)) + metric('Compatibilité pilote', inventory.compatible ? 'Vérifiée' : 'À corriger') + '</div>' +
      (inventory.reasons?.length ? '<p class="info-note">' + html(inventory.reasons.join(' ')) + '</p>' : '') + '</section>' : '';
  const generationVolumes = generation && generation.jobId !== operation?.job.id ? volumeMetrics(generation.metrics) : '';
  const generationDetails = generationVolumes ?
    '<section class="info-group"><h3>Dernière génération vérifiée</h3><div class="metrics">' + generationVolumes + '</div></section>' : '';
  const generationAge = generation ? '<div class="metric"><span>Âge de la génération vérifiée</span><strong><time data-start="' +
    html(generation.at) + '"></time></strong></div>' : '';
  const nextCopy = m.nextCopyAt && !m.productionOnTarget ? '<p class="info-note">Prochaine précopie le ' + html(date(m.nextCopyAt)) + '</p>' : '';
  const toolbar = !active && (actions || maintenance) ? '<div class="migration-commands">' +
    (actions ? '<div class="actions">' + actions + '</div>' : '') +
    (allowed('cutover') && !locked && (!prepared || !rehearsed) ?
      '<p class="info-note">La bascule requiert une précopie vérifiée et une répétition dans le budget.</p>' : '') +
    (maintenance ? '<details class="maintenance" data-panel="maintenance"><summary>Paramètres et agent</summary><div class="actions">' +
      maintenance + '</div></details>' : '') + '</div>' : '';
  return '<div class="detail-head"><h2>' + html(m.name) + '</h2><dl class="route">' +
    '<div><dt>Source Windows</dt><dd>' + html(m.source) + '</dd></div>' +
    '<div><dt>Cible Proxmox</dt><dd>' + html(m.target) + '<small>' + html(m.storage) + '</small></dd></div></dl></div>' +
    toolbar + operationMarkup +
    '<details class="migration-information" data-panel="information"><summary>Informations de la migration</summary>' +
    '<div class="metrics">' + metric('Budget de coupure', duration(m.budgetSeconds)) +
    metric('Dernière génération', generation ? date(generation.at) : 'En attente') + generationAge +
    metric('Dernière répétition', m.lastRehearsal ? duration(m.lastRehearsal.seconds) : 'En attente') + '</div>' +
    nextCopy + inventoryDetails + generationDetails + '</details>';
}

function operationProgress(j) {
  const phases = model.workflows[j.kind];
  const verified = new Set(j.events.filter(event => event.action === 'verified').map(event => event.step));
  const completed = phases.filter(phase => verified.has(phase.key)).length;
  const summary = 'Étapes validées · ' + completed + ' sur ' + phases.length;
  return { job: j, phases, verified, completed, summary, current: j.finishedAt ? null : phases[j.step] };
}

function phaseRow(phase, j, verified, current) {
  const marks = j.events.filter(event => event.step === phase.key);
  const last = marks.at(-1);
  const from = marks.findLast(event => ['entered', 'started', 'safe_retry_confirmed'].includes(event.action));
  const finish = ['verified', 'failed', 'interrupted', 'abort_requested'].includes(last?.action) ? last.at : j.finishedAt;
  const state = verified ? 'succeeded' : current ? j.state : last?.action === 'failed' ? 'failed' :
    last?.action === 'abort_requested' ? 'cancelled' : '';
  const status = state === 'succeeded' ? 'Validée' : state === 'cancelled' ? 'Annulée' : statuses[state];
  const symbol = verified ? '✓' : state === 'failed' || state === 'cancelled' ? '×' : current ? '●' : '○';
  return '<li class="' + state + '"' + (current ? ' aria-current="step"' : '') + '><span aria-hidden="true">' + symbol +
    '</span><span class="phase-label">' + html(phase.label) + '</span>' + (status ? '<span class="phase-state">' + html(status) + '</span>' : '') +
    (from ? '<time class="phase-time" data-start="' + html(from.at) + '" data-finish="' + html(finish) + '"></time>' : '') + '</li>';
}

function task(operation, migration) {
  const { job: j, current: phase, phases, verified, completed, summary } = operation;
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
      button(j.kind === 'deploy' && !model.simulation ? 'Ressaisir le compte et reprendre' : 'Relancer après vérification', 'retry') +
      button(abortLabel, 'abort', 'danger') + '</div>';
  }
  const source = j.sourceLastSuccess ? new Date(j.sourceLastSuccess) : null;
  const target = j.targetFirstSuccess ? new Date(j.targetFirstSuccess) : null;
  const measurements = volumeMetrics(j.metrics);
  const steps = '<ol class="steps">' + phases.map(p => phaseRow(p, j, verified.has(p.key), p === phase)).join('') + '</ol>' +
    (measurements ? '<div class="metrics operation-metrics">' + measurements + '</div>' : '');
  return '<div class="current"><div class="section-head"><h3>' + html(jobs[j.kind]) + ' ' + badge(j) +
    '</h3><time class="timer" id="timer" data-start="' + html(j.startedAt) + '" data-finish="' + html(j.finishedAt ?? '') + '"></time></div>' +
    '<div class="operation-progress"><label for="phase-progress">' + html(summary) + '</label><progress id="phase-progress" max="' +
    phases.length + '" value="' + completed + '"></progress></div>' +
    (source && target ? '<p>Interruption observée · ' + duration((target - source) / 1000) + '</p>' : '') +
    (j.metrics.estimatedDowntimeMillis ? '<p>Interruption estimée · ' + duration(j.metrics.estimatedDowntimeMillis / 1000) + '</p>' : '') +
    (j.failure ? '<p class="error">' + html(j.failure) +
      (j.failureCode ? ' <small>[' + html(j.failureCode) + ']</small>' : '') + '</p>' : '') +
    decision + (j.finishedAt ? '<details class="operation-details" data-panel="operation-' + html(j.id) +
      '"><summary>Voir les étapes</summary>' + steps + '</details>' : steps) + '</div>';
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

async function start(kind, credentials, migrationID = selected, windowsProfileId) {
  const scope = migrationID + '/' + kind;
  const key = requestKeys.get(scope) ?? (crypto.randomUUID?.() ?? Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-'));
  requestKeys.set(scope, key);
  try {
    const job = await post('/migrations/' + encodeURIComponent(migrationID) + '/jobs', { kind, credentials, windowsProfileId }, { 'Idempotency-Key': key });
    requestKeys.delete(scope);
    return job;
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
  const retry = deploymentRetry;
  const profile = selectedProfile('deploy');
  if (!profile && (!credentials.username.trim() || !credentials.password)) {
    $('deploy-error').textContent = 'Renseignez le compte Windows et son mot de passe.';
    $('deploy-error').hidden = false;
    return;
  }
  form.reset();
  $('deploy-dialog').close();
  submit(() => retry ? post('/jobs/' + encodeURIComponent(retry.id) + '/decision', {
    action: 'retry', step: retry.step, credentials
  }) : start('deploy', profile ? undefined : credentials, selected, profile || undefined));
});
$('deploy-dialog').addEventListener('close', () => {
  $('deploy-form').reset();
  $('deploy-error').hidden = true;
});

for (const prefix of ['deploy', 'batch']) {
  $(prefix + '-profile').addEventListener('change', () => { $(prefix + '-manual').hidden = Boolean(selectedProfile(prefix)); });
}

$('create-batch').addEventListener('click', async () => {
  if (!model || !allowed('deploy') || pending) return;
  try { await loadWindowsProfiles(); }
  catch (failure) { error(failure.message); return; }
  const form = $('batch-form');
  form.reset();
  $('batch-error').hidden = true;
  $('batch-common').hidden = model.simulation;
  profileChoices('batch', model.windowsProfiles && !model.simulation);
  $('batch-machines').innerHTML = model.migrations.filter(deployable).map(migration =>
    '<div class="batch-machine" data-machine="' + html(migration.id) + '">' +
    '<label class="batch-choice"><input type="checkbox" name="machine" value="' + html(migration.id) + '"><span>' +
    html(migration.name) + '<small>' + html(migration.source) + '</small>' +
    (model.simulation ? '' : '<small data-effective-account></small>') + '</span></label>' +
    (model.simulation ? '' : '<details><summary>Utiliser un compte propre à cette VM</summary>' +
      '<label>Nom d’utilisateur<input data-username autocomplete="off" maxlength="160"></label>' +
      '<label>Mot de passe<input data-password type="password" autocomplete="off" maxlength="1024"></label></details>') +
    '</div>').join('');
  updateBatchAccounts();
  $('batch-dialog').showModal();
});

$('batch-form').addEventListener('input', updateBatchAccounts);
$('batch-machines').addEventListener('toggle', updateBatchAccounts, true);
$('batch-dialog').addEventListener('close', () => {
  $('batch-form').reset();
  $('batch-machines').replaceChildren();
});

$('batch-form').addEventListener('submit', event => {
  event.preventDefault();
  if (pending) return;
  const form = event.currentTarget;
  const profile = selectedProfile('batch');
  const shared = { username: form.elements.username.value.trim(), password: form.elements.password.value };
  const machines = [...$('batch-machines').querySelectorAll('[data-machine]')].filter(row =>
    row.querySelector('input[name="machine"]').checked);
  const requests = machines.map(row => {
    const manual = row.querySelector('details')?.open;
    const profileID = manual || model.simulation ? '' : profile;
    const credentials = model.simulation || profileID ? undefined : manual ?
      { username: row.querySelector('[data-username]').value.trim(), password: row.querySelector('[data-password]').value } : shared;
    return { id: row.dataset.machine, credentials, profileID };
  });
  if (!requests.length || requests.some(({ credentials }) => credentials && (!credentials.username || !credentials.password))) {
    $('batch-error').textContent = requests.length ? 'Renseignez le compte effectif de chaque machine sélectionnée.' : 'Sélectionnez au moins une machine.';
    $('batch-error').hidden = false;
    return;
  }
  form.reset();
  $('batch-dialog').close();
  submit(async () => {
    for (const { id, credentials, profileID } of requests) {
      batchRefusals.delete(id);
      try { await start('deploy', credentials, id, profileID || undefined); }
      catch (failure) { batchRefusals.set(id, failure.message); }
    }
    renderDeployments();
    tick();
  });
});

function showProfileError(message = '') {
  $('profile-error').textContent = message;
  $('profile-error').hidden = !message;
}

function renderProfileDefault() {
  const select = $('profile-default');
  select.innerHTML = '<option value="">Aucun profil par défaut</option>' + windowsProfiles.profiles.map(item =>
    '<option value="' + html(item.id) + '">' + html(item.name) + '</option>').join('');
  select.value = windowsProfiles.defaultProfileId;
}

$('manage-windows-profiles').addEventListener('click', async () => {
  try {
    await loadWindowsProfiles();
    renderProfileDefault();
    showProfileError();
    $('windows-profiles-dialog').showModal();
  } catch (failure) { error(failure.message); }
});
$('close-windows-profiles').addEventListener('click', () => $('windows-profiles-dialog').close());
$('windows-profiles-dialog').addEventListener('close', () => $('profile-create-form').reset());
$('profile-default-form').addEventListener('submit', async event => {
  event.preventDefault();
  showProfileError();
  try {
    const result = await api('/windows-profiles/default', { method: 'PUT', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ profileId: $('profile-default').value }) });
    windowsProfiles.defaultProfileId = result.defaultProfileId;
    renderProfileDefault();
  } catch (failure) { showProfileError(failure.message); }
});
$('profile-create-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  const profile = Object.fromEntries(new FormData(form));
  form.elements.password.value = '';
  showProfileError();
  try {
    await post('/windows-profiles', profile);
    form.reset();
    await loadWindowsProfiles();
    renderProfileDefault();
  } catch (failure) { showProfileError(failure.message); }
});

$('deployment-results').addEventListener('click', event => {
  const migration = event.target.closest('[data-deployment]');
  if (!migration) return;
  selected = migration.dataset.deployment;
  window.location.hash = '#migrations';
  render();
});

$('migration-filter').addEventListener('input', () => {
  if (model) renderMigrationList();
});
$('list').addEventListener('click', event => {
  const button = event.target.closest('[data-select]');
  if (!button) return;
  selected = button.dataset.select;
  render();
});
$('detail').addEventListener('click', async event => {
  const control = event.target.closest('[data-action]');
  if (!control || control.disabled || pending) return;
  const action = control.dataset.action;
  if (action === 'edit') {
    migrationDialog(model.migrations.find(m => m.id === selected));
    return;
  }
  if (action === 'deploy' && !model.simulation) {
    try { await loadWindowsProfiles(); }
    catch (failure) { error(failure.message); return; }
    deploymentRetry = null;
    profileChoices('deploy', model.windowsProfiles);
    $('deploy-dialog-title').textContent = 'Déployer l’agent';
    $('deploy-submit').textContent = 'Démarrer le déploiement';
    $('deploy-dialog').showModal();
    return;
  }
  if (action === 'agent-config' || action === 'agent-revoke') {
    const path = '/migrations/' + encodeURIComponent(selected) + '/agent-enrollment';
    if (action === 'agent-revoke') {
      if (window.confirm('Retirer l’accès de cet agent au contrôleur ?')) {
        submit(() => api(path, { method: 'DELETE' }));
      }
      return;
    }
    submit(async () => {
      const config = await post(path, {});
      const url = URL.createObjectURL(new Blob([JSON.stringify(config, null, 2)], { type: 'application/json' }));
      const link = document.createElement('a');
      link.href = url;
      link.download = 'enrollment.json';
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 30000);
    });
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
  if (action === 'retry' && job.kind === 'deploy' && !model.simulation && !job.windowsProfileId) {
    deploymentRetry = { id: job.id, step: phase.key };
    profileChoices('deploy', false);
    $('deploy-dialog-title').textContent = 'Reprendre le déploiement';
    $('deploy-submit').textContent = 'Confirmer et reprendre';
    $('deploy-dialog').showModal();
    return;
  }
  if (['retry', 'abort', 'traffic_closed'].includes(action) && !window.confirm(control.textContent + ' ?')) return;
  submit(() => post('/jobs/' + encodeURIComponent(job.id) + '/decision', { action, step: phase.key, transactionAt }));
});
window.addEventListener('hashchange', () => {
  if (window.location.hash === '#connections') $('connections-list').replaceChildren();
  showPage();
  window.scrollTo(0, 0);
});
$('connection-form').elements.platform.addEventListener('change', updateConnectionExample);
function updateConnectionExample() {
  const form = $('connection-form');
  const examples = { proxmox: 'https://pve.example:8006', vmware: 'https://vcenter.example', hyperv: 'https://hyperv.example:5986' };
  $('connection-example').textContent = examples[form.elements.platform.value];
}
$('create-connection').addEventListener('click', () => {
  $('connection-form').reset();
  $('connection-error').hidden = true;
  $('connection-credentials').hidden = !model.windowsProfiles;
  $('connection-key-notice').hidden = Boolean(model.windowsProfiles);
  updateConnectionExample();
  $('connection-dialog').showModal();
});
$('connection-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  const save = form.querySelector('button[type="submit"]');
  save.disabled = true;
  $('connection-error').hidden = true;
  try {
    const { name, platform, endpoint, username, password } = Object.fromEntries(new FormData(form));
    const credentials = model.windowsProfiles && (username || password) ? { username, password } : undefined;
    form.elements.password.value = '';
    await post('/connections', { name, platform, endpoint, credentials });
    $('connection-dialog').close();
    await loadConnections();
  } catch (failure) {
    $('connection-error').textContent = failure.message;
    $('connection-error').hidden = false;
  } finally {
    save.disabled = false;
  }
});
$('connection-dialog').addEventListener('close', () => $('connection-form').reset());
showPage();
reload();
setInterval(reload, 1600);
setInterval(tick, 250);
