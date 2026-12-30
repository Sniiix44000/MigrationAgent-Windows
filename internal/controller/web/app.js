'use strict';

const $ = id => document.getElementById(id);
const html = value => String(value ?? '').replace(/[&<>"']/g, char => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
})[char]);
const jobs = { inventory: 'Inventaire', deploy: 'Déploiement de l’agent', precopy: 'Précopie', rehearsal: 'Répétition', cutover: 'Bascule', rollback: 'Retour à la source' };
const statuses = { queued: 'En file', running: 'En cours', waiting: 'Validation requise', reconcile: 'À réconcilier', succeeded: 'Terminée', failed: 'Échec' };
const events = { requested: 'Demandée', entered: 'Étape ouverte', started: 'Démarrée', verified: 'Validée', completed: 'Terminée', failed: 'Échec', interrupted: 'Interrompue', safe_retry_confirmed: 'Reprise autorisée', abort_requested: 'Arrêt demandé', cancelled_after_cleanup: 'Annulée après arrêt de la VM de test', target_writes_never_opened: 'Écritures cible restées fermées' };
let model;
let serverClockOffset = 0;
let selected = '';
let pending = false;
let refreshRequest;
let nextRefreshAfter = 0;
let refreshFailures = 0;
let requestKeys = new Map();
let latestSnapshot = '';
let latestDetail = '';
let latestList = '';
let latestToolbar = '';
let latestHistory = '';
let latestGroups = '';
let latestJournalMigrations = '';
let detailMigration = '';
const journalPageSize = 30;
let journalLimit = journalPageSize;
let editing = '';
let deploymentRetry = null;
let deploymentMigration = '';
let loadingDeploymentProfiles = false;
const batchRefusals = new Map();
let windowsProfiles = { profiles: [], defaultProfileId: '' };

const allowed = role => model.role === 'admin' || model.role === role;
const needsWindowsCredentials = (job, phase) => job.kind === 'deploy' && !model.simulation &&
  (!model.enrollment || phase.key !== 'verify_enrollment') && !job.windowsProfileId;
const date = value => new Intl.DateTimeFormat('fr-FR', { dateStyle: 'short', timeStyle: 'medium', timeZone: 'Europe/Paris' }).format(new Date(value));
const parisParts = instant => Object.fromEntries(new Intl.DateTimeFormat('en-CA', { timeZone: 'Europe/Paris', year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).formatToParts(new Date(instant)).filter(part => part.type !== 'literal').map(part => [part.type, Number(part.value)]));
function parisCandidates(value) {
  const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})$/.exec(value);
  if (!match) return [];
  const [, y, mo, d, h, mi] = match.map(Number);
  const localAsUTC = Date.UTC(y, mo - 1, d, h, mi);
  const offsets = new Set();
  for (const month of [0, 3, 6, 9]) {
    const p = parisParts(Date.UTC(y, month, 1));
    offsets.add((Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute) - Date.UTC(y, month, 1)) / 60000);
  }
  return [...offsets].map(offset => ({ instant: localAsUTC - offset * 60000, offset }))
    .filter(candidate => { const p = parisParts(candidate.instant); return p.year === y && p.month === mo && p.day === d && p.hour === h && p.minute === mi; })
    .sort((a, b) => a.instant - b.instant);
}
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
  const { bytesRead, bytesChanged, bytesSent, bytesWritten, partitionTailBytes, sha256, diskManifestSha256 } = metrics;
  const volumes = [['Lus', bytesRead], ['Modifiés', bytesChanged], ['Transmis après compression', bytesSent],
    ['Écrits sur la cible', bytesWritten], ['Fin NTFS reconstruite', partitionTailBytes]];
  const counters = volumes.filter(([, value]) => value != null).map(([label, value]) => metric(label, bytes(value))).join('');
  const compression = bytesChanged > 0 && bytesSent != null ? metric('Réduction du volume transmis', percent.format(1 - bytesSent / bytesChanged)) : '';
  const verification = (sha256 ? metric('SHA-256 vérifié', sha256) : '') +
    (diskManifestSha256 ? metric('Empreinte du manifeste disque', diskManifestSha256) : '');
  return counters + compression + verification;
}
const button = (label, action, type = '', disabled = false) => '<button type="button" class="' + type +
  '" data-action="' + action + '"' + (disabled ? ' disabled' : '') + '>' + html(label) + '</button>';
const reportURL = id => '/v1/migrations/' + encodeURIComponent(id) + '/report';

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
  while (refreshRequest) {
    await refreshRequest;
    if (!force) return;
  }
  const request = refreshDashboard(force);
  refreshRequest = request;
  try { await request; }
  finally { if (refreshRequest === request) refreshRequest = undefined; }
}

async function refreshDashboard(force) {
  try {
    const requestStartedAt = Date.now();
    const next = await api('/dashboard', { signal: AbortSignal.timeout(15000) });
    const responseReceivedAt = Date.now();
    refreshFailures = 0;
    nextRefreshAfter = 0;
    if (next.serverTime) serverClockOffset = Date.parse(next.serverTime) - (requestStartedAt + responseReceivedAt) / 2;
    $('connection').textContent = 'Contrôleur connecté';
    const dashboard = { ...next };
    delete dashboard.serverTime;
    const snapshot = JSON.stringify(dashboard);
    if (force || snapshot !== latestSnapshot) {
      model = next;
      if (!model.migrations.some(m => m.id === selected)) selected = model.migrations[0]?.id ?? '';
      render();
      latestSnapshot = snapshot;
    } else {
      const previousTime = Date.parse(model.serverTime);
      const currentTime = Date.parse(next.serverTime);
      model.serverTime = next.serverTime;
      const scheduleExpired = (model.groupSchedules ?? []).some(schedule =>
        schedule.state === 'scheduled' && Date.parse(schedule.scheduledAt) > previousTime &&
        Date.parse(schedule.scheduledAt) <= currentTime);
      if (scheduleExpired && allowed('cutover')) renderGroups();
    }
  } catch (failure) {
    latestSnapshot = '';
    refreshFailures++;
    nextRefreshAfter = Date.now() + Math.min(30000, 1600 * 2 ** Math.min(refreshFailures, 5));
    $('connection').textContent = 'Connexion interrompue · nouvelle tentative automatique';
    if (!model) error(failure.message);
  }
}

function pollDashboard() {
  if (!document.hidden && Date.now() >= nextRefreshAfter) reload();
}

function showPage() {
  const journal = window.location.hash === '#journal';
  const canDeploy = Boolean(model && allowed('deploy'));
  const deployments = window.location.hash === '#deployments' && canDeploy;
  const connections = window.location.hash === '#connections' && model?.role === 'admin';
  const groups = window.location.hash === '#groups' && Boolean(model && allowed('cutover'));
  $('page-title').textContent = groups ? 'Groupes de migration' : connections ? 'Connexions' : deployments ? 'Déploiements' : journal ? 'Journal des opérations' : 'Migrations';
  $('workspace').hidden = journal || deployments || connections || groups;
  $('operation-journal').hidden = !journal;
  $('deployments-view').hidden = !deployments;
  $('connections-view').hidden = !connections;
  $('groups-view').hidden = !groups;
  $('nav-deployments').hidden = !canDeploy;
  $('nav-connections').hidden = model?.role !== 'admin';
  $('nav-groups').hidden = !model || !allowed('cutover');
  $('create-group').hidden = !groups;
  for (const [link, current] of [[$('nav-migrations'), !journal && !deployments && !connections && !groups], [$('nav-groups'), groups], [$('nav-journal'), journal], [$('nav-deployments'), deployments], [$('nav-connections'), connections]]) {
    if (current) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  }
  $('create').hidden = journal || deployments || connections || groups || !model || !allowed('replicate');
  $('example').hidden = journal || deployments || connections || groups || !model || !allowed('replicate') || model.migrations.length > 0;
  if (connections && !$('connections-list').childElementCount) loadConnections();
}

const platformLabels = { proxmox: 'Proxmox VE', vmware: 'VMware vCenter', hyperv: 'Hyper‑V' };
const sourceLabels = { ...platformLabels, physical: 'Machine physique', other: 'Autre hyperviseur' };
const vmStates = { running: 'En marche', stopped: 'Arrêtée', POWERED_ON: 'En marche', POWERED_OFF: 'Arrêtée', SUSPENDED: 'Suspendue' };
let savedConnections = [];
let connectionsLookup;

async function loadConnections() {
  const list = $('connections-list');
  const refresh = $('connections-refresh');
  connectionsLookup?.abort();
  connectionsLookup = new AbortController();
  const { signal } = connectionsLookup;
  refresh.disabled = true;
  list.innerHTML = '<p class="empty" role="status">Chargement…</p>';
  try {
    const connections = await api('/connections', { signal });
    if (signal.aborted) return;
    savedConnections = connections;
    list.innerHTML = savedConnections.map(connection =>
      '<div class="row"><strong>' + html(connection.name) + '</strong><span>' + html(connection.endpoint) +
      (connection.hasCredentials ? '<small>Compte enregistré</small>' : '') +
      '</span><span class="pill">' + html(platformLabels[connection.platform]) + '</span>' +
      '<div class="actions">' +
      (connection.platform === 'hyperv' ? '' :
        '<button type="button" data-inventory="' + html(connection.id) + '">Lire les VM</button>' +
        (model.windowsProfiles ? '<button type="button" data-connection-credentials="' + html(connection.id) + '">Configurer l’accès</button>' : '')) +
      (connection.hasCredentials ? '<button type="button" data-remove-credentials="' + html(connection.id) + '">Retirer les identifiants</button>' : '') +
      '</div></div>'
    ).join('') || '<p class="empty">Aucune connexion enregistrée.</p>';
  } catch (failure) {
    if (!signal.aborted) list.innerHTML = '<p class="error" role="alert">' + html(failure.message) + '</p>';
  } finally {
    if (!signal.aborted) refresh.disabled = false;
  }
}

let inventoryLookup;
let inventoryConnection;

function showConnectionInventory(connection) {
  const dialog = $('inventory-dialog');
  inventoryConnection = connection;
  $('inventory-title').textContent = 'Inventaire des VM · ' + connection.name;
  $('inventory-filter').value = '';
  dialog.showModal();
  loadConnectionInventory();
}

async function loadConnectionInventory() {
  const connection = inventoryConnection;
  const dialog = $('inventory-dialog');
  const status = $('inventory-status');
  const list = $('inventory-list');
  const filter = $('inventory-filter');
  const refresh = $('inventory-refresh');
  inventoryLookup?.abort();
  const request = new AbortController();
  inventoryLookup = request;
  refresh.disabled = true;
  status.textContent = 'Lecture de l’inventaire…';
  $('inventory-filter-field').hidden = true;
  filter.oninput = null;
  list.replaceChildren();
  try {
    const machines = await api('/connections/' + encodeURIComponent(connection.id) + '/inventory', { signal: request.signal });
    if (!dialog.open || request.signal.aborted) return;
    status.textContent = machines.length ? machines.length + ' VM visibles' : 'Aucune VM visible avec ces droits.';
    list.innerHTML = machines.map((vm, index) =>
      '<div class="row"><strong>' + html(vm.name || vm.id) + '</strong><span>' + html(vm.id) +
      (vm.node ? '<small>' + html(vm.node) + '</small>' : '') +
      '</span><div>' + html(vmStates[vm.status] || vm.status) +
      (allowed('replicate') ? '<div class="actions"><button type="button" data-source-vm="' + index +
        '">Utiliser comme source</button></div>' : '') + '</div></div>'
    ).join('');
    for (const button of list.querySelectorAll('[data-source-vm]')) {
      button.addEventListener('click', () => {
        const vm = machines[Number(button.dataset.sourceVm)];
        dialog.close();
        migrationDialog(undefined, { platform: connection.platform, name: vm.name });
      });
    }
    $('inventory-filter-field').hidden = machines.length === 0;
    filter.oninput = () => {
      const query = searchText(filter.value.trim());
      let visible = 0;
      Array.from(list.children).forEach((row, index) => {
        const vm = machines[index];
        row.hidden = ![vm.name, vm.id, vm.node].some(value => value && searchText(value).includes(query));
        if (!row.hidden) visible++;
      });
      status.textContent = visible ? visible + ' VM visibles' : 'Aucune VM ne correspond à cette recherche.';
    };
    if (machines.length && filter.value) filter.oninput();
  } catch (failure) {
    if (dialog.open && !request.signal.aborted) status.textContent = failure.message;
  } finally {
    if (!request.signal.aborted) refresh.disabled = false;
  }
}

$('inventory-refresh').addEventListener('click', loadConnectionInventory);
$('inventory-dialog').addEventListener('close', () => {
  if (!$('inventory-dialog').open) inventoryLookup?.abort();
});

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

function renderGroups() {
  const list = $('groups-list');
  const markup = (model.groups ?? []).map(group => {
    const members = group.migrationIds.map(id => model.migrations.find(m => m.id === id)).filter(Boolean);
    const schedules = (model.groupSchedules ?? []).filter(schedule => schedule.groupId === group.id).map(schedule => {
      const state = { scheduled: 'Planifiée', cancelled: 'Annulée', missed: 'Manquée', triggered: 'Déclenchée', completed: 'Terminée', failed: 'Échec', partial_failure: 'Résultat partiel' }[schedule.state] ?? schedule.state;
      const cancel = schedule.state === 'scheduled' && Date.parse(schedule.scheduledAt) > Date.parse(model.serverTime)
        ? '<button type="button" data-cancel-schedule="' + html(schedule.id) + '">Annuler</button>' : '';
      const jobs = schedule.jobIds?.length ? '<div class="group-jobs">' + schedule.jobIds.map(id => model.jobs.find(job => job.id === id)).filter(Boolean).map(job => {
        const migration = model.migrations.find(m => m.id === job.migrationId);
        const phase = model.workflows.cutover?.[job.step]?.label;
        return '<small><strong>' + html(migration?.name ?? job.migrationId) + '</strong> · ' + html(statuses[job.state] ?? job.state) +
          (phase && ['queued', 'running', 'waiting', 'reconcile'].includes(job.state) ? ' · ' + html(phase) : '') +
          (job.failure ? ' · ' + html(job.failure) + (job.failureCode ? ' [' + html(job.failureCode) + ']' : '') : '') + '</small>';
      }).join('') + '</div>' : '';
      return '<div class="group-schedule"><span><strong>' + html(state) + '</strong> · ' + html(date(schedule.scheduledAt)) + jobs + '</span>' + cancel + '</div>';
    }).join('');
    return '<section class="deployment-row group-row"><div><strong>' + html(group.name) + '</strong><small>' + members.length + ' migrations</small></div>' +
      '<div>' + members.map(m => '<span class="group-member">' + html(m.name) + '</span>').join('') + '</div>' +
      '<div class="actions"><button type="button" data-schedule-group="' + html(group.id) + '">Planifier une bascule</button><button type="button" data-edit-group="' + html(group.id) + '">Modifier</button></div>' + schedules + '</section>';
  }).join('') || '<p class="empty">Aucun groupe. Créez-en un pour réunir des migrations existantes.</p>';
  if (latestGroups === markup) return;
  const focused = list.contains(document.activeElement) ? document.activeElement : null;
  const action = focused && ['editGroup', 'scheduleGroup', 'cancelSchedule'].find(key => focused.dataset[key]);
  const id = action && focused.dataset[action];
  const groupID = focused?.closest('.group-row')?.querySelector('[data-schedule-group]')?.dataset.scheduleGroup;
  list.innerHTML = markup;
  if (id) {
    const selector = action === 'editGroup' ? '[data-edit-group]' :
      action === 'scheduleGroup' ? '[data-schedule-group]' : '[data-cancel-schedule]';
    const replacement = [...list.querySelectorAll(selector)].find(button => button.dataset[action] === id);
    const fallback = action === 'cancelSchedule' && groupID ?
      [...list.querySelectorAll('[data-schedule-group]')].find(button => button.dataset.scheduleGroup === groupID) : null;
    (replacement ?? fallback)?.focus({ preventScroll: true });
  }
  $('groups-list').querySelectorAll('[data-edit-group]').forEach(button => button.addEventListener('click', () => editGroup(button.dataset.editGroup)));
  $('groups-list').querySelectorAll('[data-schedule-group]').forEach(button => button.addEventListener('click', () => scheduleGroup(button.dataset.scheduleGroup)));
  $('groups-list').querySelectorAll('[data-cancel-schedule]').forEach(button => button.addEventListener('click', () => cancelGroupSchedule(button.dataset.cancelSchedule)));
  latestGroups = markup;
}

let scheduleReadinessLookup;
let scheduleReady = false;
let scheduleSubmitting = false;
const scheduleRequests = new Map();

async function loadScheduleReadiness() {
  scheduleReadinessLookup?.abort();
  const lookup = new AbortController();
  scheduleReadinessLookup = lookup;
  scheduleReady = false;
  updateScheduleOffsets();
  const form = $('schedule-form');
  const status = $('schedule-readiness');
  const refresh = $('schedule-readiness-refresh');
  refresh.disabled = true;
  status.textContent = 'Vérification des conditions du contrôleur…';
  try {
    const report = await api('/groups/' + encodeURIComponent(form.dataset.groupId) + '/readiness', { signal: lookup.signal });
    if (lookup.signal.aborted || !$('schedule-dialog').open) return;
    scheduleReady = report.members.length > 0 && !report.issues.length && report.members.every(member => !member.issue);
    status.innerHTML = '<ul>' + report.members.map(member => '<li>' + html(member.name) + ' · ' +
      html(member.issue || 'Conditions du contrôleur satisfaites') + '</li>').join('') + '</ul>' +
      (report.issues.length ? '<ul>' + report.issues.map(issue => '<li>' + html(issue) + '</li>').join('') + '</ul>' : '');
  } catch (failure) {
    if (!lookup.signal.aborted) status.textContent = 'Vérification indisponible. ' + failure.message;
  } finally {
    if (!lookup.signal.aborted) {
      refresh.disabled = false;
      updateScheduleOffsets();
    }
  }
}

function scheduleGroup(id) {
  const group = model.groups.find(item => item.id === id);
  $('schedule-form').dataset.groupId = id;
  $('schedule-group-name').textContent = group.name + ' · ' + group.migrationIds.length + ' migrations';
  $('schedule-form').elements.localTime.value = '';
  updateScheduleOffsets();
  $('schedule-form-error').hidden = true;
  $('schedule-dialog').showModal();
  loadScheduleReadiness();
}

$('schedule-readiness-refresh').addEventListener('click', loadScheduleReadiness);
$('schedule-dialog').addEventListener('close', () => {
  if (!$('schedule-dialog').open) scheduleReadinessLookup?.abort();
});

function updateScheduleOffsets() {
  const form = $('schedule-form');
  const select = form.elements.offset;
  const previousOffset = select.value;
  const candidates = parisCandidates(form.elements.localTime.value);
  if (!candidates.length) {
    select.innerHTML = '<option value="">' + (form.elements.localTime.value ? 'Cette heure n’existe pas à Paris' : 'Choisir une date et une heure') + '</option>';
    select.disabled = true;
    $('schedule-save').disabled = true;
    return;
  }
  const options = candidates.map(candidate => {
    const sign = candidate.offset >= 0 ? '+' : '-';
    const absolute = Math.abs(candidate.offset);
    const label = 'UTC' + sign + String(Math.floor(absolute / 60)).padStart(2, '0') + ':' + String(absolute % 60).padStart(2, '0');
    return '<option value="' + candidate.instant + '">' + label + (candidates.length > 1 ? (candidate.offset === 120 ? ' · heure d’été' : ' · heure d’hiver') : '') + '</option>';
  }).join('');
  select.innerHTML = (candidates.length > 1 ? '<option value="" selected disabled>Choisissez le décalage UTC</option>' : '') + options;
  if (candidates.some(candidate => String(candidate.instant) === previousOffset)) select.value = previousOffset;
  select.disabled = false;
  $('schedule-save').disabled = !scheduleReady || scheduleSubmitting || !select.value;
}

$('schedule-form').elements.localTime.addEventListener('input', updateScheduleOffsets);
$('schedule-form').elements.offset.addEventListener('change', () => {
  $('schedule-save').disabled = !scheduleReady || scheduleSubmitting || !$('schedule-form').elements.offset.value;
});
$('schedule-form').addEventListener('submit', async event => {
  event.preventDefault();
  if (!scheduleReady || scheduleSubmitting) return;
  const form = event.currentTarget;
  const button = $('schedule-save');
  scheduleSubmitting = true;
  button.disabled = true;
  try {
    const scheduledAt = new Date(Number(form.elements.offset.value)).toISOString();
    const request = form.dataset.groupId + '/' + scheduledAt;
    const key = scheduleRequests.get(request) ?? crypto.randomUUID();
    scheduleRequests.set(request, key);
    await post('/groups/' + encodeURIComponent(form.dataset.groupId) + '/schedules', { scheduledAt }, { 'Idempotency-Key': key });
    scheduleRequests.delete(request);
    $('schedule-dialog').close();
    await reload(true);
  } catch (failure) {
    $('schedule-form-error').textContent = failure.message;
    $('schedule-form-error').hidden = false;
  } finally { scheduleSubmitting = false; updateScheduleOffsets(); }
});

async function cancelGroupSchedule(id) {
  if (!window.confirm('Annuler cette bascule planifiée ?')) return;
  try {
    await post('/group-schedules/' + encodeURIComponent(id) + '/cancel', {});
    await reload(true);
  } catch (failure) {
    $('groups-error').textContent = failure.message;
    $('groups-error').hidden = false;
  }
}

function editGroup(id = '') {
  const group = model.groups.find(item => item.id === id);
  const form = $('group-form');
  form.dataset.groupId = id;
  $('group-dialog-title').textContent = group ? 'Modifier le groupe' : 'Créer un groupe';
  $('group-save').textContent = group ? 'Enregistrer le groupe' : 'Créer le groupe';
  form.elements.name.value = group?.name ?? '';
  $('group-members').innerHTML = model.migrations.map(migration =>
    '<label class="group-choice"><input type="checkbox" value="' + html(migration.id) + '"' +
    (group?.migrationIds.includes(migration.id) ? ' checked' : '') + '> ' + html(migration.name) + ' <small>' + html(migration.source) + '</small></label>'
  ).join('') || '<p class="empty">Créez une migration avant de composer un groupe.</p>';
  $('group-form-error').hidden = true;
  $('group-dialog').showModal();
}

$('create-group').addEventListener('click', () => editGroup());
$('group-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  const button = $('group-save');
  const migrationIds = [...$('group-members').querySelectorAll('input:checked')].map(input => input.value);
  const body = { name: form.elements.name.value.trim(), migrationIds };
  button.disabled = true;
  $('group-form-error').hidden = true;
  try {
    const id = form.dataset.groupId;
    if (id) await api('/groups/' + encodeURIComponent(id), { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
    else await post('/groups', body, { 'Idempotency-Key': crypto.randomUUID() });
    $('group-dialog').close();
    await reload(true);
  } catch (failure) {
    $('group-form-error').textContent = failure.message;
    $('group-form-error').hidden = false;
  } finally { button.disabled = false; }
});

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
const nameOrder = new Intl.Collator('fr', { numeric: true, sensitivity: 'base' });

function renderMigrationList() {
  const query = searchText($('migration-filter').value.trim());
  const filter = $('migration-state').value;
  const jobsByID = new Map(model.jobs.map(job => [job.id, job]));
  const lastJobs = new Map();
  for (const job of model.jobs) {
    if (!lastJobs.has(job.migrationId)) lastJobs.set(job.migrationId, job);
  }
  const matches = model.migrations.filter(m => {
    const job = jobsByID.get(m.activeJob) ?? lastJobs.get(m.id);
    const needsAttention = (m.sourceFenced && !m.productionOnTarget) || m.inventory?.compatible === false || ['failed', 'reconcile', 'waiting'].includes(job?.state);
    const group = { active: Boolean(m.activeJob), attention: needsAttention, verified: Boolean(m.generation), target: m.productionOnTarget };
    return (!filter || group[filter]) && [m.name, m.source, m.target, m.storage].some(value => searchText(value).includes(query));
  });
  const order = $('migration-order').value;
  const nextCopy = m => (!m.productionOnTarget && !m.sourceFenced && m.nextCopyAt && Date.parse(m.nextCopyAt)) || Infinity;
  if (order === 'name') matches.sort((a, b) => nameOrder.compare(a.name, b.name));
  if (order === 'next') matches.sort((a, b) => nextCopy(a) - nextCopy(b) || nameOrder.compare(a.name, b.name));
  const count = matches.length + (matches.length === 1 ? ' migration' : ' migrations');
  if ($('migration-count').textContent !== count) $('migration-count').textContent = count;
  const rows = matches.map(m => {
    const active = jobsByID.get(m.activeJob);
    const last = active ?? lastJobs.get(m.id);
    const sourceIsolated = m.sourceFenced && !m.productionOnTarget;
    const status = active ? statuses[active.state] : sourceIsolated ? 'Source isolée' :
      m.productionOnTarget ? 'En service sur la cible' :
      m.inventory?.compatible === false ? 'Incompatible' : last?.state === 'failed' ? 'Échec' :
      m.generation ? 'Génération vérifiée' : 'À préparer';
    const state = active?.state ?? (sourceIsolated ? 'waiting' : status === 'Incompatible' || status === 'Échec' ? 'failed' :
      m.productionOnTarget || m.generation ? 'succeeded' : '');
    const selectedRow = m.id === selected;
    return '<tr class="' + (selectedRow ? 'selected' : '') + '" data-row="' + html(m.id) + '">' +
      '<th scope="row"><button type="button" class="row-name" aria-pressed="' + selectedRow + '" data-select="' + html(m.id) + '">' +
      html(m.name) + '</button></th><td>' + html(m.source) + '</td><td>' + html(m.target) +
      '<small>' + html(m.storage) + '</small></td><td><span class="pill ' + html(state) + '">' + html(status) +
      '</span>' + (!active && last?.state === 'failed' && status !== 'Échec' ?
        '<small>Dernière opération en échec</small>' : '') +
      '</td><td>' + (last ? html(jobs[last.kind]) + '<small>' + html(date(last.startedAt)) + '</small>' : '—') +
      '</td><td>' + (m.nextCopyAt && m.sourceFenced && !m.productionOnTarget ? 'Suspendue' :
        m.nextCopyAt && !m.productionOnTarget ? html(date(m.nextCopyAt)) : '—') + '</td></tr>';
  }).join('');
  const markup = rows ? '<table><thead><tr><th scope="col">Migration</th><th scope="col">Source</th><th scope="col">Cible / stockage</th>' +
    '<th scope="col">État</th><th scope="col">Dernière opération</th><th scope="col">Prochaine précopie</th></tr></thead><tbody>' + rows + '</tbody></table>' :
    '<p class="empty" role="status">' + (query || filter ? 'Aucune migration ne correspond aux filtres.' : 'Aucune migration enregistrée.') + '</p>';
  if (markup !== latestList) {
    const focusedID = document.activeElement?.dataset.select;
    $('list').innerHTML = markup;
    if (focusedID) [...$('list').querySelectorAll('[data-select]')].find(item => item.dataset.select === focusedID)?.focus({ preventScroll: true });
    latestList = markup;
  }
  return jobsByID;
}

function render() {
  showPage();
  $('mode').hidden = !model.simulation;
  if (allowed('deploy')) renderDeployments();
  if (allowed('cutover')) renderGroups();
  const jobsByID = renderMigrationList();
  const migration = model.migrations.find(m => m.id === selected);
  const active = jobsByID.get(migration?.activeJob);
  const latest = active ?? model.jobs.find(job => job.migrationId === selected);
  const operation = latest ? operationProgress(latest) : null;
  const toolbarMarkup = migration ? migrationCommands(migration, active) : '';
  $('migration-toolbar').hidden = !toolbarMarkup;
  if (toolbarMarkup !== latestToolbar) {
    const toolbar = $('migration-toolbar');
    const sameMigration = detailMigration === selected;
    const menu = toolbar.querySelector('.command-menu');
    const menuOpen = sameMigration && menu?.open;
    const focus = sameMigration && toolbar.contains(document.activeElement) ? document.activeElement : null;
    const focusedAction = focus?.dataset.action;
    const focusedSummary = focus === menu?.querySelector('summary');
    toolbar.innerHTML = toolbarMarkup;
    const newMenu = toolbar.querySelector('.command-menu');
    if (newMenu && menuOpen) newMenu.open = true;
    const replacement = focusedSummary ? newMenu?.querySelector('summary') :
      focusedAction ? [...toolbar.querySelectorAll('[data-action]')].find(item => item.dataset.action === focusedAction) : null;
    if (replacement && !replacement.disabled) replacement.focus({ preventScroll: true });
    latestToolbar = toolbarMarkup;
  }
  const detailMarkup = migration ? detail(migration, operation) : '<p class="empty">Créez une migration pour définir votre source Windows et votre cible Proxmox.</p>';
  if (detailMarkup !== latestDetail) {
    const panel = $('detail');
    const opened = detailMigration === selected ? new Set([...panel.querySelectorAll('details[open]')].map(element => element.dataset.panel)) : new Set();
    const previousTransaction = panel.querySelector('#transaction');
    const restoreTransactionFocus = document.activeElement === previousTransaction;
    panel.innerHTML = detailMarkup;
    const transaction = panel.querySelector('#transaction');
    if (transaction && previousTransaction?.dataset.decision === transaction.dataset.decision) {
      transaction.value = previousTransaction.value;
      if (restoreTransactionFocus) transaction.focus({ preventScroll: true });
    }
    panel.querySelectorAll('details[data-panel]').forEach(element => {
      if (detailMigration === selected) element.open = opened.has(element.dataset.panel);
    });
    latestDetail = detailMarkup;
    detailMigration = selected;
  }
  const announcement = operation ? [migration.name, jobs[latest.kind], statuses[latest.state], operation.summary, operation.current?.label].filter(Boolean).join(' · ') : '';
  if ($('operation-status').textContent !== announcement) $('operation-status').textContent = announcement;
  renderJournal();
  tick();
}

function renderJournal() {
  const migrationNames = new Map(model.migrations.map(m => [m.id, m.name]));
  const labelFor = id => migrationNames.get(id) ?? id;
  const migrationFilter = $('journal-migration');
  const migrationID = migrationFilter.value;
  const options = '<option value="">Toutes les migrations</option>' + model.migrations.map(m =>
    '<option value="' + html(m.id) + '">' + html(m.name) + '</option>').join('');
  if (latestJournalMigrations !== options) {
    migrationFilter.innerHTML = options;
    if (migrationNames.has(migrationID)) migrationFilter.value = migrationID;
    latestJournalMigrations = options;
  }
  const migration = migrationFilter.value;
  const report = $('journal-report');
  report.hidden = !migration;
  if (migration) report.href = reportURL(migration);
  else report.removeAttribute('href');
  const query = searchText($('journal-filter').value.trim());
  const state = $('journal-state').value;
  const kind = $('journal-kind').value;
  const filtered = Boolean(query || state || kind || migration);
  const matches = model.jobs.filter(j => (!migration || j.migrationId === migration) && (!kind || j.kind === kind) && (!state || j.state === state) &&
    [j.id, labelFor(j.migrationId), jobs[j.kind], j.failureCode, j.failure,
      ...j.events.flatMap(e => [e.code, e.message, e.actor])]
      .some(value => value && searchText(value).includes(query)));
  const opened = new Set([...$('history').querySelectorAll('details[open]')].map(element => element.dataset.job));
  const operationHistory = matches.slice(0, journalLimit).map(j => {
    const label = key => model.workflows[j.kind].find(phase => phase.key === key)?.label ?? '';
    return '<details class="journal-entry" data-job="' + html(j.id) + '"' + (opened.has(j.id) ? ' open' : '') +
      '><summary><span class="journal-operation"><strong>' + html(jobs[j.kind]) + '</strong><small>' +
      html(labelFor(j.migrationId)) + '</small></span><time datetime="' + html(j.startedAt) + '">' +
      html(date(j.startedAt)) + '</time>' + badge(j) + '</summary><div class="entry-content"><ol>' +
      j.events.map(e => '<li><time>' + html(date(e.at)) + '</time> · ' + html(events[e.action] ?? e.action) +
        (e.step ? ' · ' + html(label(e.step)) : '') + ' · ' + html(e.actor) +
        (e.code ? ' · <code>' + html(e.code) + '</code>' : '') +
        (e.message ? ' · ' + html(e.message) : '') + '</li>').join('') +
      '</ol><a href="/v1/jobs/' + encodeURIComponent(j.id) + '/log">Télécharger le journal</a></div></details>';
  }).join('');
  const empty = filtered ? 'Aucune opération ne correspond aux filtres.' : 'Aucune opération enregistrée.';
  const markup = operationHistory || '<p class="empty">' + empty + '</p>';
  if (markup !== latestHistory) {
    $('history').innerHTML = markup;
    latestHistory = markup;
  }
  $('journal-more').hidden = matches.length <= journalLimit;
  $('journal-reset').hidden = !filtered;
  const count = (matches.length > journalLimit ? journalLimit + ' sur ' : '') + matches.length +
    (matches.length === 1 ? ' opération' : ' opérations');
  if ($('journal-count').textContent !== count) $('journal-count').textContent = count;
}

const auditPanel = $('audit-panel');
const auditStatus = $('audit-status');
const auditMore = $('audit-more');
const auditRefresh = $('audit-refresh');
const auditActions = {
  migration_created: 'Migration créée', migration_updated: 'Paramètres modifiés',
  migration_group_created: 'Groupe créé', migration_group_updated: 'Groupe modifié',
  group_cutover_scheduled: 'Bascule de groupe planifiée', group_cutover_cancelled: 'Bascule de groupe annulée',
  group_cutover_triggered: 'Bascule de groupe déclenchée', group_cutover_missed: 'Bascule de groupe manquée',
  group_cutover_completed: 'Bascule de groupe terminée', group_cutover_failed: 'Résultat de bascule de groupe incomplet',
  agent_enrolled: 'Agent enrôlé', agent_revoked: 'Enrôlement retiré',
  windows_profile_created: 'Profil Windows créé', windows_profile_default_changed: 'Profil par défaut modifié'
};
let auditLookup;
let auditBefore = 0;

async function loadAudit(append = false) {
  auditLookup?.abort();
  auditLookup = new AbortController();
  const { signal } = auditLookup;
  const list = $('audit-entries');
  const query = new URLSearchParams();
  const migration = $('journal-migration').value;
  const action = $('audit-action').value;
  if (migration) query.set('migration', migration);
  if (action) query.set('action', action);
  if (append) query.set('before', auditBefore);
  else {
    list.replaceChildren();
    auditBefore = 0;
    auditMore.hidden = true;
  }
  auditRefresh.disabled = auditMore.disabled = true;
  auditStatus.textContent = 'Lecture de l’historique…';
  try {
    const page = await api('/audit?' + query, { signal });
    if (signal.aborted) return;
    list.insertAdjacentHTML('beforeend', page.entries.map(e => '<div class="row"><strong>' +
      html(auditActions[e.action] ?? e.action) + '</strong><span>' +
      html([e.groupName || e.migrationName || e.step, e.actor].filter(Boolean).join(' · ')) + '</span><time datetime="' +
      html(e.at) + '">' + html(date(e.at)) + '</time></div>').join(''));
    auditBefore = page.nextBefore ?? 0;
    auditMore.hidden = !auditBefore;
    auditStatus.textContent = list.children.length ? list.children.length + ' modifications affichées' : 'Aucune modification enregistrée.';
  } catch (failure) {
    if (!signal.aborted) auditStatus.textContent = failure.message;
  } finally {
    if (!signal.aborted) auditRefresh.disabled = auditMore.disabled = false;
  }
}

auditPanel.addEventListener('toggle', () => {
  if (auditPanel.open) loadAudit();
  else auditLookup?.abort();
});
$('audit-action').addEventListener('change', () => loadAudit());
$('journal-migration').addEventListener('change', () => { if (auditPanel.open) loadAudit(); });
auditRefresh.addEventListener('click', () => loadAudit());
auditMore.addEventListener('click', () => loadAudit(true));

function migrationCommands(m, active) {
  const locked = Boolean(active || m.productionOnTarget || m.sourceFenced);
  const incompatible = m.inventory?.compatible === false;
  const prepared = Boolean(m.generation);
  const rehearsed = Boolean(m.lastRehearsal && m.lastRehearsal.seconds <= m.budgetSeconds);
  const maintenance = [
    allowed('replicate') && button('Paramètres', 'edit', '', locked),
    allowed('replicate') && button('Collecter l’inventaire', 'inventory', '', Boolean(active)),
    allowed('deploy') && (!model.enrollment || !m.agentReady) && button('Déployer l’agent', 'deploy', '', locked),
    allowed('deploy') && model.enrollment && !m.agentReady && button('Préparer l’installation locale', 'agent-config', '', locked),
    allowed('deploy') && model.enrollment && m.agentReady && button('Retirer l’enrôlement', 'agent-revoke', '', Boolean(active)),
  ].filter(Boolean).join('');
  const actions = [
    allowed('replicate') && button('Lancer la précopie', 'precopy', prepared ? '' : 'primary', locked || incompatible),
    allowed('replicate') && button('Répéter', 'rehearsal', prepared && !rehearsed ? 'primary' : '', locked || incompatible || !prepared),
    button('Voir le journal', 'journal'),
    (allowed('replicate') || allowed('cutover')) && button('Préparation', 'readiness'),
    m.proxmoxTarget && (allowed('replicate') || allowed('cutover')) && button('Vérifier la cible', 'inspect-target'),
    allowed('cutover') && button('Basculer la VM', 'cutover', 'danger', locked || incompatible || !prepared || !rehearsed),
    allowed('cutover') && m.sourceFenced && !m.productionOnTarget && button('Retour à la source', 'rollback', 'danger', Boolean(active)),
  ].filter(Boolean).join('');
  const hint = incompatible ? m.inventory.reasons?.join(' ') || 'L’inventaire est incompatible avec le pilote.' :
    allowed('cutover') && !locked && (!prepared || !rehearsed) ?
      'Bascule disponible après une précopie vérifiée et une répétition dans le budget.' : '';
  return '<strong>' + html(m.name) + '</strong>' + (actions ? '<div class="actions">' + actions + '</div>' : '') +
    (maintenance ? '<details class="command-menu"><summary>Paramètres et agent</summary><div class="actions">' +
      maintenance + '</div></details>' : '') +
    (hint ? '<small class="command-hint">' + html(hint) + '</small>' : '');
}

function inventorySections(data) {
  if (!data) return '<p class="info-note">Les détails seront disponibles après un nouveau rapport de l’agent Windows.</p>';
  const fields = entries => '<div class="metrics">' + entries.map(([name, value]) => metric(name, value)).join('') + '</div>';
  const list = values => values?.join(', ') || '—';
  const yesNo = value => value == null ? '—' : value ? 'Oui' : 'Non';
  const row = (title, entries, nested = '') => '<div class="inventory-entry"><h4>' + html(title) + '</h4>' + fields(entries) + nested + '</div>';
  const section = (key, title, body) => '<details class="inventory-section" data-panel="inventory-' + key + '"><summary>' + title +
    '</summary>' + (body || '<p class="info-note">Aucune donnée remontée.</p>') + '</details>';
  const host = data.host || {};
  const volumes = data.volumes || [];
  const volumeName = volume => volume.driveLetter ? volume.driveLetter.replace(/:$/, '') + ':' : volume.label || volume.path || 'Volume sans lettre';
  const volumesByID = new Map(volumes.filter(volume => volume.objectId).map(volume => [volume.objectId, volumeName(volume)]));
  const network = (data.networkAdapters || []).map(adapter => row(adapter.description || 'Interface ' + adapter.interfaceIndex, [
    ['Adresse MAC', adapter.macAddress || '—'], ['Nom de connexion Windows', adapter.connectionName || '—'],
    ['Index d’interface (ifIndex)', adapter.interfaceIndex ?? '—'], ['GUID d’interface', adapter.interfaceGuid || '—'],
    ['ID de périphérique PnP', adapter.pnpDeviceId || '—'], ['IP activé', yesNo(adapter.ipEnabled)],
    ['DHCP', yesNo(adapter.dhcpEnabled)], ['Adresses IP', list(adapter.addresses)], ['Masques ou préfixes', list(adapter.subnets)],
    ['Passerelles', list(adapter.gateways)], ['Serveurs DNS', list(adapter.dnsServers)], ['Suffixe DNS', adapter.dnsSuffix || '—']
  ])).join('');
  const partitions = new Map();
  for (const partition of data.partitions || []) {
    if (!partitions.has(partition.diskNumber)) partitions.set(partition.diskNumber, []);
    partitions.get(partition.diskNumber).push(row('Partition ' + partition.number, [
      ['Taille', bytes(partition.size)], ['Décalage (octets)', partition.offset],
      ['Type', partition.gptType || (partition.mbrType ? 'MBR 0x' + partition.mbrType.toString(16) : '—')],
      ['Attributs', list([partition.isEfi && 'EFI', partition.isSystem && 'Système', partition.isBoot && 'Démarrage',
        partition.isHidden && 'Masquée', partition.isActive && 'Active'].filter(Boolean))],
      ['Points de montage', list(partition.accessPaths)],
      ['Volumes', list(partition.volumeIds?.map(id => volumesByID.get(id) || id))]
    ]));
  }
  const disks = (data.disks || []).map(disk => {
    const diskPartitions = partitions.get(disk.number) || [];
    partitions.delete(disk.number);
    return row('Disque ' + disk.number + (disk.friendlyName ? ' · ' + disk.friendlyName : ''), [
      ['Capacité', bytes(disk.size)], ['Partitionnement', { 0: 'RAW', 1: 'MBR', 2: 'GPT' }[disk.partitionStyle] || '—'],
      ['Bus', { 1: 'SCSI', 3: 'ATA', 7: 'USB', 8: 'RAID', 9: 'iSCSI', 10: 'SAS', 11: 'SATA', 14: 'Virtuel', 17: 'NVMe' }[disk.busType] || disk.busType],
      ['Secteur logique', bytes(disk.logicalSectorSize)], ['Secteur physique', bytes(disk.physicalSectorSize)],
      ['En ligne', yesNo(!disk.isOffline)], ['Lecture seule', yesNo(disk.isReadOnly)],
      ['Système', yesNo(disk.isSystem)], ['Démarrage', yesNo(disk.isBoot)]
    ], diskPartitions.length ? '<div class="inventory-partitions">' + diskPartitions.join('') + '</div>' : '');
  });
  for (const [number, entries] of partitions) {
    disks.push('<div class="inventory-entry"><h4>Disque ' + html(number) + '</h4>' + entries.join('') + '</div>');
  }
  const volumeRows = volumes.map(volume => row(volumeName(volume), [
    ['Libellé', volume.label || '—'], ['Système de fichiers', volume.fileSystem || '—'], ['Capacité', bytes(volume.size)],
    ['Espace libre', bytes(volume.sizeRemaining)]
  ])).join('');
  const issues = (data.issues || []).map(issue => '<li>' + html([issue.section, issue.code, issue.message].filter(Boolean).join(' · ')) + '</li>').join('');
  return section('host', 'Hôte Windows', fields([
    ['Version', host.windowsVersion || '—'], ['Build', host.windowsBuild || '—'],
    ['Type détecté', { physical: 'Physique', virtual: 'Virtuel', unknown: 'Indéterminé' }[host.machineType] || '—'],
    ['Constructeur', host.manufacturer || '—'], ['Modèle', host.model || '—'], ['Hyperviseur détecté', yesNo(host.hypervisorPresent)]
  ])) + section('network', 'Réseau', network) +
    section('disks', 'Disques et partitions', disks.join('')) + section('volumes', 'Volumes Windows', volumeRows) +
    (issues ? section('issues', 'Alertes de collecte', '<ul>' + issues + '</ul>') : '');
}

function detail(m, operation) {
  const generation = m.generation;
  const inventory = m.inventory;
  const operationMarkup = operation ? task(operation, m) : '';
  const inventoryDetails = inventory ? '<section class="info-group"><div class="section-head"><h3>Inventaire Windows</h3>' +
    '<a href="/v1/migrations/' + encodeURIComponent(m.id) + '/inventory">Télécharger le JSON</a></div><div class="metrics">' +
    metric('Système source', inventory.windows) + metric('Architecture', inventory.architecture || '—') +
      metric('Disque Windows', inventory.diskBytes > 0 ? bytes(inventory.diskBytes) : 'Indisponible') + metric('Taille exacte du disque', exactDiskSize(inventory.diskBytes)) + metric('Compatibilité pilote', inventory.compatible ? 'Vérifiée' : 'À corriger') +
      metric('Dernier relevé reçu', inventory.observedAt ? date(inventory.observedAt) : 'Date inconnue') + '</div>' +
      (inventory.reasons?.length ? '<p class="info-note">' + html(inventory.reasons.join(' ')) + '</p>' : '') +
      inventorySections(inventory.details) + '</section>' : '';
  const generationVolumes = generation && generation.jobId !== operation?.job.id ? volumeMetrics(generation.metrics) : '';
  const generationDetails = generationVolumes ?
    '<section class="info-group"><h3>Dernière génération vérifiée</h3><div class="metrics">' + generationVolumes + '</div></section>' : '';
  const generationAge = generation ? '<div class="metric"><span>Âge de la génération vérifiée</span><strong><time data-start="' +
    html(generation.at) + '"></time></strong></div>' : '';
  const nextCopy = m.nextCopyAt && !m.productionOnTarget ?
    '<p class="info-note">' + (m.sourceFenced ? 'Précopie suspendue pendant l’isolement de la source' :
      'Prochaine précopie le ' + html(date(m.nextCopyAt))) + '</p>' : '';
  const isolationNotice = m.sourceFenced && !m.productionOnTarget ?
    '<p class="isolation-notice" role="status"><strong>Source isolée</strong> ' +
    'La mise en service sur la cible reste à confirmer. ' +
    (m.activeJob ? 'Consultez l’opération en cours pour poursuivre la migration.' :
      allowed('cutover') ? 'Vérifiez le journal avant de demander le retour à la source.' :
        'Un opérateur habilité à la bascule doit vérifier la migration.') + '</p>' : '';
  return '<div class="detail-head"><h2>' + html(m.name) + '</h2><dl class="route">' +
    '<div><dt>Source Windows</dt><dd>' + html(m.source) +
    (m.sourcePlatform ? '<small>' + html(sourceLabels[m.sourcePlatform]) + '</small>' : '') + '</dd></div>' +
    '<div><dt>Cible Proxmox</dt><dd>' + html(m.target) + '<small>' + html(m.storage) + '</small></dd></div></dl></div>' +
    isolationNotice + operationMarkup +
    '<details class="migration-information" data-panel="information"' + (!operation && inventory ? ' open' : '') + '><summary>Informations de la migration</summary>' +
    '<p class="info-note"><a href="' + reportURL(m.id) + '">Télécharger le dossier de diagnostic JSON</a></p>' +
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

function cutoverDowntime(job, budgetSeconds) {
  const elapsed = Date.parse(job.targetFirstSuccess) - Date.parse(job.sourceLastSuccess);
  if (!Number.isFinite(elapsed) || elapsed < 0) {
    return job.state === 'succeeded' ? '<p>Interruption métier non mesurée</p>' : '';
  }
  const milliseconds = String(elapsed % 1000).padStart(3, '0');
  const overBudget = elapsed > budgetSeconds * 1000;
  return '<p>Interruption observée · ' + duration(elapsed / 1000) + ',' + milliseconds +
    ' · Budget ' + duration(budgetSeconds) + ' <span class="pill ' +
    (overBudget ? 'failed">Budget dépassé' : 'succeeded">Dans le budget') + '</span></p>';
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
      (transaction ? '<label>Heure locale de la transaction (facultatif)<input id="transaction" type="datetime-local" step="1" data-decision="' +
        html(j.id + '/' + phase.key) + '"></label>' : '') +
      button('Confirmer', 'confirm', 'primary') +
      (phase.key === 'open_traffic' ? button('Écritures cible restées fermées', 'traffic_closed', 'danger') :
        button(abortLabel, 'abort', 'danger')) + '</div>';
  }
  if (j.state === 'reconcile' && allowed(role)) {
    decision = '<div class="decision"><p>L’exécution a été interrompue. Vérifiez l’état externe avant de relancer cette étape.</p>' +
      button(needsWindowsCredentials(j, phase) ? 'Ressaisir le compte et reprendre' : 'Relancer après vérification', 'retry') +
      button(abortLabel, 'abort', 'danger') + '</div>';
  }

  const measurements = volumeMetrics(j.metrics);
  const steps = '<ol class="steps">' + phases.map(p => phaseRow(p, j, verified.has(p.key), p === phase)).join('') + '</ol>' +
    (measurements ? '<div class="metrics operation-metrics">' + measurements + '</div>' : '');
  return '<div class="current"><div class="section-head"><h3>' + html(jobs[j.kind]) + ' ' + badge(j) +
    '</h3><time class="timer" id="timer" data-start="' + html(j.startedAt) + '" data-finish="' + html(j.finishedAt ?? '') + '"></time></div>' +
    '<div class="operation-progress"><label for="phase-progress">' + html(summary) + '</label><progress id="phase-progress" max="' +
    phases.length + '" value="' + completed + '"></progress></div>' +
    (j.kind === 'cutover' ? cutoverDowntime(j, migration.budgetSeconds) : '') +
    (j.metrics.estimatedDowntimeMillis ? '<p>Interruption estimée · ' + duration(j.metrics.estimatedDowntimeMillis / 1000) + '</p>' : '') +
    (j.failure ? '<p class="error">' + html(j.failure) +
      (j.failureCode ? ' <small>[' + html(j.failureCode) + ']</small>' : '') + '</p>' : '') +
    decision + (j.finishedAt ? '<details class="operation-details" data-panel="operation-' + html(j.id) +
      '"><summary>Voir les étapes</summary>' + steps + '</details>' : steps) + '</div>';
}

function tick() {
  const now = Date.now() + serverClockOffset;
  for (const timer of document.querySelectorAll('time[data-start]')) {
    timer.textContent = duration(((timer.dataset.finish ? Date.parse(timer.dataset.finish) : now) - Date.parse(timer.dataset.start)) / 1000);
  }
}

function post(path, body, headers = {}) {
  return api(path, { method: 'POST', headers: { 'Content-Type': 'application/json', ...headers }, body: JSON.stringify(body) });
}

async function submit(action, reportFailure = error) {
  if (pending) return;
  pending = true;
  error();
  let failed = '';
  try { await action(); }
  catch (failure) { failed = failure.message; }
  finally {
    pending = false;
    await reload(true);
    if (failed) reportFailure(failed);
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

let targetLookup;

function resetTargetLookup() {
  targetLookup?.abort();
  clearPickedTarget();
  resetStorageLookup();
  $('migration-target-vm').replaceChildren(new Option('Sélectionner une VM', ''));
  $('migration-target-vm').disabled = true;
  targetLookup = new AbortController();
  return targetLookup.signal;
}

const targetPicker = $('migration-target-picker');
const targetConnection = $('migration-target-connection');
const targetVM = $('migration-target-vm');
const targetRefresh = $('migration-target-refresh');
const targetStatus = $('migration-target-status');
const targetNetwork = $('migration-target-network');
let networkLookup;
const createTarget = $('migration-target-create');
const createVMDialog = $('proxmox-create-dialog');
const createVMForm = $('proxmox-create-form');
const createVMStatus = $('proxmox-create-status');
const createVMSubmit = createVMForm.querySelector('[type="submit"]');
const createVMClose = createVMForm.querySelector('[data-close]');
const createVMFields = $('proxmox-create-fields');
const createVMCheck = $('proxmox-create-check');
const createVMNode = createVMForm.elements.node;
const createVMBridge = createVMForm.elements.bridge;
const createVMBridgeStatus = $('proxmox-create-bridge-status');
const createVMStorage = createVMForm.elements.storage;
const createVMDiskSize = createVMForm.elements.diskGiB;
const createVMStorageStatus = $('proxmox-create-storage-status');
let creationNodes;
let creationOptions;
let creationStatusLookup;
const pendingCreations = new Map();
const pendingCreationsStorageKey = 'migrationcontroller.pendingProxmoxCreations.v1';
function persistPendingCreations() {
  try {
    localStorage.setItem(pendingCreationsStorageKey, JSON.stringify([...pendingCreations]));
  } catch {
    // Storage can be unavailable in private browsing or when the quota is full.
  }
}
function restorePendingCreations() {
  try {
    const saved = JSON.parse(localStorage.getItem(pendingCreationsStorageKey) || '[]');
    if (!Array.isArray(saved)) return;
    for (const entry of saved) {
      if (!Array.isArray(entry) || entry.length !== 2) continue;
      const [connectionId, creation] = entry;
      if (typeof connectionId !== 'string' || !creation || typeof creation.task !== 'string' || !creation.vm ||
          typeof creation.vm.node !== 'string' || !Number.isInteger(creation.vm.id)) continue;
      pendingCreations.set(connectionId, creation);
    }
  } catch {
    // Ignore stale or unavailable browser storage.
  }
}
restorePendingCreations();
const targetStorage = $('migration-target-storage');
const storageRefresh = $('migration-storage-refresh');
const storageStatus = $('migration-storage-status');
const targetDisks = $('migration-target-disks');
const targetDiskLabel = $('migration-target-disk-label');
const targetDisk = $('migration-target-disk');
const migrationForm = $('migration-form');
const migrationModal = $('migration-dialog');
const migrationSubmit = $('migration-submit');
const migrationClose = migrationForm.querySelector('[data-close]');
const migrationError = $('migration-error');
const linkedTarget = $('migration-linked-target');
let storageLookup;
let diskLookup;
let diskLookupKey = '';
let targetFromPicker = '';
let storageFromPicker = '';

function selectedProxmoxTarget() {
  const option = targetVM.selectedOptions[0];
  if (model.simulation || !option?.dataset.node || !option.dataset.vmId) return null;
  return { connectionId: targetConnection.value, node: option.dataset.node, vmId: Number(option.dataset.vmId) };
}

function showLinkedTarget(target) {
  linkedTarget.hidden = !target;
  linkedTarget.textContent = target ? 'VM associée à la migration · ' + target.node + ' / VM ' + target.vmId : '';
}

function clearPickedTarget() {
  resetTargetNetwork();
  if (targetFromPicker && migrationForm.elements.target.value === targetFromPicker) {
    migrationForm.elements.target.value = '';
  }
  targetFromPicker = '';
  showLinkedTarget(null);
}

function resetTargetNetwork() {
  networkLookup?.abort();
  targetNetwork.replaceChildren();
}

async function loadTargetNetwork() {
  resetTargetNetwork();
  const target = selectedProxmoxTarget();
  if (!target) return;
  networkLookup = new AbortController();
  const { signal } = networkLookup;
  const path = '/connections/' + encodeURIComponent(target.connectionId) +
    '/nodes/' + encodeURIComponent(target.node) + '/vms/' + target.vmId + '/network';
  targetNetwork.textContent = 'Lecture du réseau configuré…';
  try {
    const network = await api(path, { signal });
    if (!signal.aborted) targetNetwork.innerHTML = '<h3>Réseau configuré</h3>' + targetNetworkMarkup(network);
  } catch (failure) {
    if (!signal.aborted) targetNetwork.textContent = 'Réseau configuré indisponible. ' + failure.message;
  }
}

function resetTargetDisks() {
  diskLookup?.abort();
  diskLookupKey = '';
  targetDisks.replaceChildren();
  targetDisk.replaceChildren();
  targetDiskLabel.hidden = true;
}

async function loadTargetDisks() {
  const target = selectedProxmoxTarget();
  const storage = migrationForm.elements.storage.value.trim();
  const key = JSON.stringify([target, storage]);
  if (key !== diskLookupKey) resetTargetDisks();
  if (!target || !/^[A-Za-z][A-Za-z0-9_.-]*$/.test(storage)) return;
  diskLookup?.abort();
  diskLookupKey = key;
  diskLookup = new AbortController();
  const { signal } = diskLookup;
  const path = '/connections/' + encodeURIComponent(target.connectionId) +
    '/nodes/' + encodeURIComponent(target.node) + '/vms/' + target.vmId +
    '/disks?storage=' + encodeURIComponent(storage);
  targetDisks.textContent = 'Lecture des disques configurés…';
  try {
    const disks = await api(path, { signal });
    if (signal.aborted) return;
    const previous = targetDisk.selectedOptions[0];
    targetDisk.replaceChildren(new Option('Association par la configuration de l’adaptateur', ''));
    for (const disk of disks) {
      const option = new Option(disk.slot + ' · ' + disk.volume, JSON.stringify(disk));
      targetDisk.add(option);
    }
    if (previous?.value && !Array.from(targetDisk.options).some(option => option.value === previous.value)) {
      previous.textContent = 'Disque sélectionné introuvable · ' + JSON.parse(previous.value).volume;
      previous.dataset.unavailable = 'true';
      targetDisk.add(previous);
    }
    targetDisk.value = previous?.value || '';
    targetDiskLabel.hidden = !disks.length && !targetDisk.value;
    targetDisks.textContent = disks.length ? '' : 'Aucun disque candidat rattaché à la VM sur le stockage sélectionné.';
  } catch (failure) {
    if (!signal.aborted) targetDisks.textContent = 'Disques configurés indisponibles. ' + failure.message;
  }
}

function resetStorageLookup() {
  storageLookup?.abort();
  resetTargetDisks();
  if (storageFromPicker && migrationForm.elements.storage.value === storageFromPicker) {
    migrationForm.elements.storage.value = '';
  }
  storageFromPicker = '';
  targetStorage.replaceChildren(new Option('Sélectionner un stockage', ''));
  targetStorage.disabled = true;
  storageRefresh.disabled = true;
  storageStatus.textContent = '';
}

async function loadTargetStorages(connection, node, refresh = false) {
  if (!refresh) resetStorageLookup();
  if (!connection || !node || model.simulation) return;
  storageLookup?.abort();
  storageLookup = new AbortController();
  const { signal } = storageLookup;
  storageRefresh.disabled = false;
  storageStatus.textContent = 'Lecture des stockages de ' + node + '…';
  try {
    const path = '/connections/' + encodeURIComponent(connection) + '/nodes/' + encodeURIComponent(node) + '/storages';
    const storages = await api(path, { signal });
    if (signal.aborted) return;
    const previous = targetStorage.value || storageFromPicker;
    targetStorage.replaceChildren(new Option('Sélectionner un stockage', ''));
    for (const storage of storages) {
      const capacity = storage.freeBytes == null ? '' : ' · ' + bytes(storage.freeBytes) + ' libres';
      targetStorage.add(new Option(storage.id + capacity, storage.id));
    }
    targetStorage.disabled = !storages.length;
    targetStorage.value = previous;
    if (previous && !targetStorage.value) {
      targetStorage.value = '';
      targetStorage.dispatchEvent(new Event('change'));
      storageStatus.textContent = 'Le stockage sélectionné ne figure plus dans la liste. Choisissez un autre stockage.';
    } else {
      storageStatus.textContent = storages.length ? '' : 'Aucun stockage actif pour les disques de VM sur ce nœud.';
      if (refresh) loadTargetDisks();
    }
  } catch (failure) {
    if (!signal.aborted) storageStatus.textContent = failure.message;
  }
}

storageRefresh.addEventListener('click', () => {
  loadTargetStorages(targetConnection.value, targetVM.selectedOptions[0]?.dataset.node, true);
});

targetStorage.addEventListener('change', () => {
  if (targetStorage.value || storageFromPicker) migrationForm.elements.storage.value = targetStorage.value;
  storageFromPicker = targetStorage.value;
  loadTargetDisks();
});
migrationForm.elements.storage.addEventListener('input', () => {
  storageFromPicker = '';
  targetStorage.value = '';
  resetTargetDisks();
});
migrationForm.elements.storage.addEventListener('change', loadTargetDisks);
targetPicker.addEventListener('toggle', async () => {
  if (!targetPicker.open || !$('migration-dialog').open || editing || !targetConnection.disabled) return;
  const signal = resetTargetLookup();
  targetConnection.replaceChildren(new Option('Sélectionner une connexion', ''));
  targetConnection.disabled = true;
  targetRefresh.disabled = true;
  createTarget.disabled = true;
  targetStatus.textContent = 'Chargement des connexions…';
  try {
    const connections = await api('/connections', { signal });
    if (signal.aborted) return;
    const available = connections.filter(connection => connection.platform === 'proxmox' && connection.hasCredentials);
    for (const connection of available) targetConnection.add(new Option(connection.name, connection.id));
    targetConnection.disabled = available.length === 0;
    targetStatus.textContent = available.length ? '' : 'Configurez un accès API Proxmox dans Connexions.';
  } catch (failure) {
    if (!signal.aborted) targetStatus.textContent = failure.message;
  }
});

function updateCreateTarget() {
  const id = targetConnection.value;
  createTarget.disabled = !id || model.simulation;
  createTarget.textContent = pendingCreations.has(id) ? 'Suivre la création de la VM' : 'Créer une VM sur cette connexion';
}

targetConnection.addEventListener('change', () => {
  const signal = resetTargetLookup();
  const id = targetConnection.value;
  updateCreateTarget();
  targetRefresh.disabled = !id;
  targetStatus.textContent = '';
  if (id) loadTargetVMs(id, signal);
});

targetRefresh.addEventListener('click', () => {
  targetLookup?.abort();
  targetLookup = new AbortController();
  loadTargetVMs(targetConnection.value, targetLookup.signal);
});

async function loadTargetVMs(id, signal) {
  targetStatus.textContent = 'Lecture de l’inventaire…';
  try {
    const machines = await api('/connections/' + encodeURIComponent(id) + '/inventory', { signal });
    if (signal.aborted) return;
    const previous = targetVM.value;
    targetVM.replaceChildren(new Option('Sélectionner une VM', ''));
    for (const vm of machines) {
      const target = (vm.node || 'Proxmox') + ' / VM ' + vm.id;
      const label = vm.name ? `${vm.name} (${target})` : target;
      const state = vmStates[vm.status];
      const option = new Option(state ? label + ' · ' + state : label, target);
      option.dataset.node = vm.node || '';
      option.dataset.vmId = vm.id;
      targetVM.add(option);
    }
    targetVM.value = previous;
    if (previous && !targetVM.value) {
      clearPickedTarget();
      resetStorageLookup();
      targetVM.value = '';
      targetStatus.textContent = 'La VM sélectionnée ne figure plus dans l’inventaire. Choisissez une autre cible.';
    } else {
      targetStatus.textContent = machines.length ? '' : 'Aucune VM visible avec ces droits.';
      if (targetVM.value) {
        loadTargetNetwork();
        loadTargetDisks();
      }
    }
    targetVM.disabled = machines.length === 0;
  } catch (failure) {
    if (!signal.aborted) targetStatus.textContent = failure.message;
  }
}

targetVM.addEventListener('change', () => {
  if (!targetVM.value) {
    clearPickedTarget();
    resetStorageLookup();
    return;
  }
  targetFromPicker = migrationForm.elements.target.value = targetVM.value;
  showLinkedTarget(selectedProxmoxTarget());
  loadTargetStorages(targetConnection.value, targetVM.selectedOptions[0].dataset.node);
  loadTargetNetwork();
  loadTargetDisks();
  targetStatus.textContent = 'Vérifiez que ce libellé correspond à la clé de cible dans la configuration de l’adaptateur.';
});

function resetCreationOptions() {
  creationOptions?.abort();
  createVMBridge.replaceChildren(new Option('Sans carte réseau', ''));
  createVMBridge.disabled = true;
  createVMBridgeStatus.textContent = '';
  createVMStorage.replaceChildren(new Option('Sans disque', ''));
  createVMStorage.disabled = true;
  resetDiskSizing();
  createVMStorageStatus.textContent = '';
}

async function loadCreationOptions() {
  resetCreationOptions();
  const node = createVMNode.value;
  if (!node) return;
  creationOptions = new AbortController();
  const { signal } = creationOptions;
  const path = '/connections/' + encodeURIComponent(targetConnection.value) +
    '/nodes/' + encodeURIComponent(node);
  const storageLookup = loadCreationStorages(path, signal);
  createVMBridgeStatus.textContent = 'Lecture des ponts réseau…';
  try {
    const bridges = await api(path + '/bridges', { signal });
    if (signal.aborted || !createVMDialog.open) return;
    for (const bridge of bridges) createVMBridge.add(new Option(bridge, bridge));
    createVMBridge.disabled = !bridges.length;
    createVMBridgeStatus.textContent = bridges.length ? '' : 'Aucun pont actif visible sur ce nœud.';
  } catch (failure) {
    if (!signal.aborted && createVMDialog.open) {
      createVMBridgeStatus.textContent = 'Liste des ponts indisponible. ' + failure.message;
    }
  }
  await storageLookup;
}

async function loadCreationStorages(path, signal) {
  createVMStorageStatus.textContent = 'Lecture des stockages LVM…';
  try {
    const storages = (await api(path + '/storages', { signal }))
      .filter(storage => storage.type === 'lvm' || storage.type === 'lvmthin');
    if (signal.aborted || !createVMDialog.open) return;
    for (const storage of storages) {
      const capacity = storage.freeBytes == null ? '' : ' · ' + bytes(storage.freeBytes) + ' libres';
      createVMStorage.add(new Option(storage.id + capacity, storage.id));
    }
    createVMStorage.disabled = !storages.length;
    createVMStorageStatus.textContent = storages.length ? '' : 'Aucun stockage LVM actif visible sur ce nœud.';
  } catch (failure) {
    if (!signal.aborted && createVMDialog.open) createVMStorageStatus.textContent = failure.message;
  }
}

const diskBytesInput = $('proxmox-disk-bytes');
const diskHint = $('proxmox-disk-hint');
const bytesPerGiB = 2 ** 30;

function resetDiskSizing() {
  const disabled = !createVMStorage.value;
  $('proxmox-disk-sizing').hidden = disabled;
  for (const input of [diskBytesInput, createVMDiskSize]) {
    input.disabled = disabled;
    input.value = '';
    input.setCustomValidity('');
  }
  diskHint.textContent = '';
}

function syncDiskSizing(event) {
  const input = event.target;
  const fromBytes = input === diskBytesInput;
  const output = fromBytes ? createVMDiskSize : diskBytesInput;
  const raw = fromBytes ? input.value.trim().replace(/[ \u00a0\u202f]/g, '') : input.value;
  output.value = '';
  output.setCustomValidity('');
  let error = '';
  if (raw) {
    const size = Number(raw);
    const gib = fromBytes ? size / bytesPerGiB : size;
    if (!/^\d+$/.test(raw) || !Number.isSafeInteger(size) || size <= 0) {
      error = 'Saisissez un nombre entier positif.';
    } else if (!Number.isInteger(gib) || gib > Number(createVMDiskSize.max)) {
      error = 'Création automatique limitée aux tailles entières de 1 à 65 536 Gio. Choisissez « Sans disque » et préparez le disque à sa taille exacte dans Proxmox.';
    } else {
      output.value = String(fromBytes ? gib : gib * bytesPerGiB);
    }
  } else if (input.value) {
    error = 'Saisissez une taille.';
  }
  input.setCustomValidity(error);
  diskHint.textContent = error;
}

diskBytesInput.addEventListener('input', syncDiskSizing);
createVMDiskSize.addEventListener('input', syncDiskSizing);
createVMStorage.addEventListener('change', () => {
  if (!createVMStorage.value || createVMDiskSize.disabled) resetDiskSizing();
});
createVMNode.addEventListener('change', loadCreationOptions);

createTarget.addEventListener('click', async () => {
  creationNodes?.abort();
  creationStatusLookup?.abort();
  const id = targetConnection.value;
  const pendingCreation = pendingCreations.get(id);
  const preferredNode = targetVM.selectedOptions[0]?.dataset.node;
  createVMForm.reset();
  resetCreationOptions();
  createVMFields.disabled = createVMSubmit.disabled = true;
  createVMFields.hidden = createVMSubmit.hidden = Boolean(pendingCreation);
  createVMCheck.hidden = !pendingCreation;
  createVMNode.replaceChildren(new Option('Sélectionner un nœud', ''));
  createVMStatus.textContent = pendingCreation
    ? pendingCreation.vm.name + ' · VM ' + pendingCreation.vm.id + ' · ' + pendingCreation.vm.node + '. Résultat à vérifier.'
    : 'Lecture des nœuds Proxmox…';
  $('proxmox-create-connection').textContent = targetConnection.selectedOptions[0].text;
  createVMDialog.showModal();
  if (pendingCreation) return;
  creationNodes = new AbortController();
  const { signal } = creationNodes;
  try {
    const nodes = await api('/connections/' + encodeURIComponent(id) + '/nodes', { signal });
    if (signal.aborted || !createVMDialog.open) return;
    for (const node of nodes) createVMNode.add(new Option(node, node));
    if (nodes.length === 1) createVMNode.value = nodes[0];
    else if (nodes.includes(preferredNode)) createVMNode.value = preferredNode;
    createVMFields.disabled = createVMSubmit.disabled = nodes.length === 0;
    createVMStatus.textContent = nodes.length ? '' : 'Aucun nœud Proxmox en ligne sur cette connexion.';
    loadCreationOptions();
  } catch (failure) {
    if (!signal.aborted && createVMDialog.open) createVMStatus.textContent = failure.message;
  }
});

createVMDialog.addEventListener('cancel', event => {
  if (createVMClose.disabled) event.preventDefault();
});
createVMDialog.addEventListener('close', () => {
  if (!createVMDialog.open) {
    creationNodes?.abort();
    resetCreationOptions();
    creationStatusLookup?.abort();
  }
});

createVMForm.addEventListener('submit', async event => {
  event.preventDefault();
  if (createVMSubmit.disabled) return;
  const vm = Object.fromEntries(new FormData(createVMForm));
  for (const field of ['id', 'cores', 'memory']) vm[field] = Number(vm[field]);
  if (vm.storage) vm.diskGiB = Number(vm.diskGiB);
  const id = targetConnection.value;
  const base = '/connections/' + encodeURIComponent(id);
  createVMSubmit.disabled = createVMFields.disabled = createVMClose.disabled = true;
  createVMStatus.textContent = 'Envoi de la demande à Proxmox…';
  try {
    const { task } = await post(base + '/vms', vm);
    pendingCreations.set(id, { vm, task });
    persistPendingCreations();
    updateCreateTarget();
  } catch (failure) {
    createVMStatus.textContent = failure.message + ' Vérifiez le VMID sur Proxmox avant de renvoyer la demande.';
    createVMSubmit.disabled = createVMFields.disabled = false;
    return;
  } finally {
    createVMClose.disabled = false;
  }
  await checkCreation();
});

createVMCheck.addEventListener('click', checkCreation);

async function checkCreation() {
  const id = targetConnection.value;
  const creation = pendingCreations.get(id);
  if (!creation) return;
  const { vm, task } = creation;
  const statusPath = '/connections/' + encodeURIComponent(id) + '/nodes/' + encodeURIComponent(vm.node) + '/tasks/' + encodeURIComponent(task);
  creationStatusLookup?.abort();
  const lookup = new AbortController();
  creationStatusLookup = lookup;
  createVMCheck.hidden = true;
  createVMStatus.textContent = 'Vérification en cours. Vous pouvez fermer cette fenêtre et reprendre le suivi plus tard.';
  try {
    const signal = AbortSignal.any([lookup.signal, AbortSignal.timeout(30000)]);
    while (!signal.aborted) {
      const { status, result } = await api(statusPath, { signal });
      if (lookup.signal.aborted || !createVMDialog.open) return;
      if (status === 'stopped') {
        if (!result) throw new Error('Le résultat de la tâche Proxmox est indisponible.');
        pendingCreations.delete(id);
        persistPendingCreations();
        updateCreateTarget();
        if (result !== 'OK') {
          if (!Array.from(createVMNode.options).some(option => option.value === vm.node)) {
            createVMNode.add(new Option(vm.node, vm.node));
          }
          createVMNode.value = vm.node;
          for (const field of ['name', 'id', 'cores', 'memory']) createVMForm.elements[field].value = vm[field];
          createVMFields.hidden = createVMSubmit.hidden = false;
          createVMFields.disabled = createVMSubmit.disabled = false;
          createVMStatus.textContent = 'La tâche Proxmox a échoué. Consultez son journal et vérifiez le VMID avant une nouvelle demande. ' + task;
          loadCreationOptions();
          return;
        }
        const label = vm.node + ' / VM ' + vm.id;
        targetLookup?.abort();
        const option = new Option(vm.name + ' (' + label + ')', label, true, true);
        option.dataset.node = vm.node;
        option.dataset.vmId = vm.id;
        for (const existing of Array.from(targetVM.options)) {
          if (existing.value === label) existing.remove();
        }
        targetVM.add(option);
        targetVM.value = label;
        targetVM.disabled = false;
        targetVM.dispatchEvent(new Event('change'));
        if (vm.storage) {
          storageFromPicker = migrationForm.elements.storage.value = vm.storage;
          loadTargetDisks();
        }
        targetStatus.textContent = vm.storage
          ? 'VM et disque vierge créés. Initialisez le disque avec la référence avant la première précopie.'
          : 'VM créée. Choisissez le stockage et vérifiez la clé de cible dans la configuration de l’adaptateur.';
        createVMDialog.close();
        return;
      }
      await new Promise(resolve => setTimeout(resolve, 1000));
    }
    throw new Error('La création est toujours en cours.');
  } catch (failure) {
    if (lookup.signal.aborted || !createVMDialog.open) return;
    const message = failure.name === 'TimeoutError' ? 'Le résultat de la création reste à vérifier.' : failure.message;
    createVMStatus.textContent = message + ' Tâche Proxmox ' + task;
    createVMCheck.hidden = false;
  }
}

migrationModal.addEventListener('cancel', event => {
  if (migrationClose.disabled) event.preventDefault();
});
migrationModal.addEventListener('close', () => {
  if (!migrationModal.open) {
    targetLookup?.abort();
    resetStorageLookup();
    resetTargetNetwork();
  }
});

function migrationDialog(m, sourceVM) {
  editing = m?.id ?? '';
  const form = $('migration-form');
  form.reset();
  migrationError.hidden = true;
  migrationError.textContent = '';
  resetTargetLookup();
  targetConnection.replaceChildren();
  targetConnection.disabled = true;
  targetRefresh.disabled = true;
  createTarget.disabled = true;
  targetPicker.open = false;
  targetPicker.hidden = Boolean(m) || model.role !== 'admin';
  $('migration-dialog-title').textContent = m ? 'Paramètres de la migration' : 'Nouvelle migration';
  $('migration-submit').textContent = m ? 'Enregistrer' : 'Créer la migration';
  for (const key of ['source', 'target', 'storage']) form.elements[key].readOnly = Boolean(m);
  if (m) {
    showLinkedTarget(m.proxmoxTarget);
    form.elements.sourcePlatform.value = m.sourcePlatform ?? '';
    for (const key of ['name', 'source', 'target', 'storage', 'budgetSeconds', 'intervalMinutes']) form.elements[key].value = m[key];
    for (const key of ['fence', 'validate', 'traffic']) form.elements[key].value = m.procedures?.[key] ?? '';
  }
  if (sourceVM) {
    form.elements.sourcePlatform.value = sourceVM.platform;
    form.elements.name.value = (sourceVM.name || '').slice(0, form.elements.name.maxLength);
  }
  $('migration-dialog').showModal();
  if (sourceVM) form.elements.source.focus();
}

$('create').addEventListener('click', () => migrationDialog());
$('example').addEventListener('click', () => submit(async () => {
  const m = await post('/migrations', { name: 'Serveur Windows de labo', source: 'windows-lab', target: 'proxmox-lab / VM 127', storage: 'LVM-thin', budgetSeconds: 1200, intervalMinutes: 0 });
  selected = m.id;
}));
document.querySelectorAll('[data-close]').forEach(close => close.addEventListener('click', () => {
  const dialog = $(close.dataset.close);
  dialog.querySelector('form')?.reset();
  dialog.close();
}));
migrationForm.addEventListener('submit', async event => {
  event.preventDefault();
  if (pending || migrationSubmit.disabled) return;
  const form = event.currentTarget;
  const input = Object.fromEntries(new FormData(form));
  const {fence, validate, traffic} = input;
  input.procedures = {fence, validate, traffic};
  delete input.fence;
  delete input.validate;
  delete input.traffic;
  input.budgetSeconds = Number(input.budgetSeconds);
  input.intervalMinutes = Number(input.intervalMinutes);
  const target = !editing && selectedProxmoxTarget();
  if (target) {
    if (targetDisk.selectedOptions[0]?.dataset.unavailable) {
      migrationError.textContent = 'Le disque système sélectionné est introuvable. Vérifiez le stockage et choisissez le disque préparé.';
      migrationError.hidden = false;
      migrationError.scrollIntoView({ block: 'nearest' });
      return;
    }
    if (targetDisk.value) target.disk = JSON.parse(targetDisk.value);
    input.proxmoxTarget = target;
  }
  migrationSubmit.disabled = migrationClose.disabled = true;
  migrationError.hidden = true;
  try {
    await submit(async () => {
      const m = editing ? await api('/migrations/' + encodeURIComponent(editing), {
        method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(input)
      }) : await post('/migrations', input);
      selected = m.id;
      form.reset();
      migrationModal.close();
    }, message => {
      migrationError.textContent = message;
      migrationError.hidden = false;
      migrationError.scrollIntoView({ block: 'nearest' });
    });
  } finally {
    migrationSubmit.disabled = migrationClose.disabled = false;
  }
});
$('deploy-form').addEventListener('submit', event => {
  event.preventDefault();
  const form = event.currentTarget;
  const credentials = Object.fromEntries(new FormData(form));
  const retry = deploymentRetry;
  const migrationID = deploymentMigration;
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
  }) : start('deploy', profile ? undefined : credentials, migrationID, profile || undefined));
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
$('migration-state').addEventListener('change', () => {
  if (model) renderMigrationList();
});
$('migration-order').addEventListener('change', () => {
  if (model) renderMigrationList();
});
for (const [kind, label] of Object.entries(jobs)) $('journal-kind').add(new Option(label, kind));
for (const [id, event] of [['journal-filter', 'input'], ['journal-state', 'change'], ['journal-kind', 'change'], ['journal-migration', 'change']]) {
  $(id).addEventListener(event, () => {
    journalLimit = journalPageSize;
    if (model) renderJournal();
  });
}
$('journal-more').addEventListener('click', () => {
  journalLimit += journalPageSize;
  renderJournal();
});
$('journal-reset').addEventListener('click', () => {
  for (const id of ['journal-filter', 'journal-state', 'journal-kind', 'journal-migration']) $(id).value = '';
  journalLimit = journalPageSize;
  renderJournal();
  if (auditPanel.open) loadAudit();
  $('journal-filter').focus();
});
$('list').addEventListener('click', event => {
  const row = event.target.closest('[data-row]');
  if (!row) return;
  selected = row.dataset.row;
  render();
});

let readinessMigration;
let readinessLookup;
async function loadReadiness() {
  readinessLookup?.abort();
  const lookup = new AbortController();
  readinessLookup = lookup;
  const refresh = $('readiness-refresh');
  const status = $('readiness-status');
  const data = $('readiness-data');
  refresh.disabled = true;
  status.textContent = 'Lecture des conditions du contrôleur…';
  data.replaceChildren();
  try {
    const report = await api('/migrations/' + encodeURIComponent(readinessMigration) + '/readiness', { signal: lookup.signal });
    if (lookup.signal.aborted || !$('readiness-dialog').open) return;
    const migration = model.migrations.find(item => item.id === readinessMigration);
    status.textContent = (migration?.name || 'Migration') + ' · ' + date(report.observedAt);
    data.innerHTML = '<ul>' + report.operations.map(operation => '<li><strong>' + html(jobs[operation.kind]) +
      '</strong> · ' + html(operation.issue || 'Conditions du contrôleur satisfaites') + '</li>').join('') + '</ul>';
  } catch (failure) {
    if (!lookup.signal.aborted) status.textContent = failure.message;
  } finally {
    if (!lookup.signal.aborted) refresh.disabled = false;
  }
}
$('readiness-refresh').addEventListener('click', loadReadiness);
$('readiness-dialog').addEventListener('close', () => {
  if (!$('readiness-dialog').open) readinessLookup?.abort();
});

const targetReportDialog = $('target-report-dialog');
const targetReportStatus = $('target-report-status');
const targetReportData = $('target-report-data');
const targetReportRefresh = $('target-report-refresh');
let targetReportLookup;
let inspectedMigration;

function targetNetworkMarkup(network) {
  if (!network.length) return '<p>Aucune interface réseau configurée.</p>';
  return '<ul>' + network.map(nic =>
    '<li><strong>' + html(nic.id) + '</strong> · ' +
    html(nic.bridge || 'Sans pont configuré') +
    (nic.vlan ? ' · VLAN ' + html(nic.vlan) : '') +
    ' · ' + (nic.linkDown ? 'Lien désactivé' : 'Lien activé') + '</li>'
  ).join('') + '</ul>';
}

function targetDiskMarkup(disks, bindingForDisk = () => '', sizes = {}) {
  if (!disks.length) return '<p>Aucun disque candidat rattaché à la VM sur le stockage sélectionné.</p>';
  return '<ul>' + disks.map(disk =>
    '<li><strong>' + html(disk.slot) + '</strong> · <code>' + html(disk.volume) +
    '</code>' + (sizes[disk.slot] ? ' · ' + html(exactDiskSize(sizes[disk.slot])) : ' · Taille inconnue') +
    bindingForDisk(disk) + '</li>').join('') + '</ul>';
}

async function loadTargetReport() {
  targetReportLookup?.abort();
  targetReportLookup = new AbortController();
  const { signal } = targetReportLookup;
  targetReportRefresh.disabled = true;
  targetReportStatus.textContent = 'Lecture de la cible enregistrée…';
  targetReportData.replaceChildren();
  try {
    const report = await api('/migrations/' + encodeURIComponent(inspectedMigration) + '/target', { signal });
    if (signal.aborted || !targetReportDialog.open) return;
    const vm = report.vm;
    const migration = model.migrations.find(item => item.id === inspectedMigration);
    const sourceSize = migration?.inventory?.diskBytes;
    const targetSize = report.selectedDisk?.slot ? report.diskSizes?.[report.selectedDisk.slot] : undefined;
    const sizeComparison = compareDiskSizes(sourceSize, targetSize, Boolean(report.selectedDisk?.slot));
    targetReportStatus.textContent = report.issues.length || report.networkIssue || report.diskIssue || report.disks?.length === 0 || sizeComparison.state !== 'match'
      ? 'Points à vérifier' : 'Tailles configurées identiques. VM arrêtée et stockage visible.';
    const networkReport = report.networkIssue ? '<p>' + html(report.networkIssue) + '</p>' :
      report.network ? targetNetworkMarkup(report.network) : '';
    let diskReport = '';
    if (report.diskIssue) diskReport = '<p>' + html(report.diskIssue) + '</p>';
    if (report.disks) {
      diskReport += targetDiskMarkup(report.disks, disk => {
        if (report.issues.length || !report.targetName || !vm) return '';
        if (report.selectedDisk?.slot && (
          disk.slot !== report.selectedDisk.slot || disk.volume !== report.selectedDisk.volume
        )) return '';
        const fields = {
          connectionId: report.connectionId,
          vmid: Number(vm.id),
          slot: disk.slot,
          volume: disk.volume
        };
        const comparison = compareDiskSizes(sourceSize, report.diskSizes?.[disk.slot], true);
        return '<p class="info-note">' + html(comparison.message) + '</p><details><summary>Paramètres pour l’adaptateur</summary>' +
          '<p>Dans <code>proxmox-disks.json</code>, reportez ces champs dans l’entrée <code>targets</code> nommée <code>' +
          html(report.targetName) + '</code>.</p><pre>' + html(JSON.stringify(fields, null, 2)) + '</pre>' +
          '<button type="button" data-copy-binding>Copier les paramètres</button><span role="status" data-copy-status></span></details>';
      }, report.diskSizes);
    }
    targetReportData.innerHTML = '<div class="metrics">' +
      (vm ? metric('VM', vm.name || vm.id) + metric('Nœud actuel', vm.node) + metric('État', vmStates[vm.status] ?? vm.status) : '') +
      (report.connectionId ? metric('Identifiant de connexion', report.connectionId) : '') +
      metric('Taille du disque source', exactDiskSize(sourceSize)) +
      metric('Taille cible configurée', exactDiskSize(targetSize)) +
      (migration?.inventory?.observedAt ? metric('Inventaire source reçu', date(migration.inventory.observedAt)) : '') +
      (report.selectedDisk?.slot ? metric('Disque système enregistré', report.selectedDisk.slot + ' · ' + report.selectedDisk.volume) : '') +
      (report.storage ? metric('Stockage', report.storage.id) + metric('Espace libre', bytes(report.storage.freeBytes)) : '') +
      metric('Heure du relevé', date(report.observedAt)) + '</div>' +
      '<p class="info-note">' + html(sizeComparison.message) + '</p>' +
      '<p class="info-note">La taille configurée est fournie par Proxmox. Le précontrôle de l’adaptateur vérifie le périphérique réel et sa GPT.</p>' +
      (report.issues.length ? '<ul>' + report.issues.map(issue => '<li>' + html(issue) + '</li>').join('') + '</ul>' : '') +
      (networkReport ? '<h3>Réseau configuré</h3>' + networkReport : '') +
      (diskReport ? '<h3>Disques sur le stockage cible</h3>' + diskReport : '');
  } catch (failure) {
    if (!signal.aborted && targetReportDialog.open) targetReportStatus.textContent = failure.message;
  } finally {
    if (!signal.aborted) targetReportRefresh.disabled = false;
  }
}

targetReportData.addEventListener('click', async event => {
  const copy = event.target.closest('[data-copy-binding]');
  if (!copy) return;
  const details = copy.closest('details');
  const preview = details.querySelector('pre');
  const status = details.querySelector('[data-copy-status]');
  try {
    await navigator.clipboard.writeText(preview.textContent);
    status.textContent = ' Paramètres copiés.';
  } catch {
    const selection = window.getSelection();
    if (selection) {
      const range = document.createRange();
      range.selectNodeContents(preview);
      selection.removeAllRanges();
      selection.addRange(range);
    }
    status.textContent = ' Copie automatique indisponible. Sélectionnez et copiez le texte affiché.';
  }
});

targetReportRefresh.addEventListener('click', loadTargetReport);
targetReportDialog.addEventListener('close', () => {
  if (!targetReportDialog.open) targetReportLookup?.abort();
});

$('workspace').addEventListener('click', async event => {
  const control = event.target.closest('[data-action]');
  if (!control || control.disabled || pending) return;
  const menu = control.closest('.command-menu');
  if (menu) menu.open = false;
  const action = control.dataset.action;
  if (action === 'readiness') {
    readinessMigration = selected;
    $('readiness-dialog').showModal();
    loadReadiness();
    return;
  }
  if (action === 'inspect-target') {
    inspectedMigration = selected;
    targetReportDialog.showModal();
    loadTargetReport();
    return;
  }
  if (action === 'journal') {
    for (const id of ['journal-filter', 'journal-state', 'journal-kind']) $(id).value = '';
    $('journal-migration').value = selected;
    journalLimit = journalPageSize;
    window.location.hash = '#journal';
    renderJournal();
    if (auditPanel.open) loadAudit();
    return;
  }
  if (action === 'edit') {
    migrationDialog(model.migrations.find(m => m.id === selected));
    return;
  }
  if (action === 'deploy' && !model.simulation) {
    if (loadingDeploymentProfiles) return;
    const migration = model.migrations.find(m => m.id === selected);
    if (!migration) return;
    loadingDeploymentProfiles = true;
    try { await loadWindowsProfiles(); }
    catch (failure) { error(failure.message); return; }
    finally { loadingDeploymentProfiles = false; }
    if (selected !== migration.id || $('workspace').hidden || document.querySelector('dialog[open]')) return;
    deploymentMigration = migration.id;
    deploymentRetry = null;
    profileChoices('deploy', model.windowsProfiles);
    $('deploy-dialog-title').textContent = 'Déployer l’agent';
    $('deploy-source').textContent = migration.name + ' · ' + migration.source;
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
  const transaction = $('transaction');
  if (action === 'confirm' && transaction && !transaction.reportValidity()) return;
  const value = transaction?.value;
  const transactionAt = action === 'confirm' && value ? new Date(value).toISOString() : undefined;
  if (action === 'retry' && needsWindowsCredentials(job, phase)) {
    deploymentRetry = { id: job.id, step: phase.key };
    profileChoices('deploy', false);
    $('deploy-dialog-title').textContent = 'Reprendre le déploiement';
    const migration = model.migrations.find(m => m.id === job.migrationId);
    $('deploy-source').textContent = migration ? migration.name + ' · ' + migration.source : job.migrationId;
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
let configuringConnection = '';
function updateConnectionExample() {
  const form = $('connection-form');
  const examples = { proxmox: 'https://pve.example:8006', vmware: 'https://vcenter.example', hyperv: 'https://hyperv.example:5986' };
  const platform = form.elements.platform.value;
  $('connection-example').textContent = examples[platform];
  $('connection-user-label').textContent = platform === 'proxmox' ? 'Identifiant du jeton API' : 'Nom d’utilisateur';
  $('connection-secret-label').textContent = platform === 'proxmox' ? 'Secret du jeton API' : 'Mot de passe';
  form.elements.username.placeholder = platform === 'proxmox' ? 'utilisateur@pve!inventaire' : '';
}
function openConnectionForm(connection) {
  const form = $('connection-form');
  form.reset();
  configuringConnection = connection?.id || '';
  $('connection-title').textContent = connection ? 'Configurer l’accès · ' + connection.name : 'Ajouter une connexion';
  for (const field of ['name', 'platform', 'endpoint']) {
    form.elements[field].closest('label').hidden = Boolean(connection);
    form.elements[field].disabled = Boolean(connection);
    if (connection) form.elements[field].value = connection[field];
  }
  form.elements.username.required = Boolean(connection);
  form.elements.password.required = Boolean(connection);
  $('connection-error').hidden = true;
  $('connection-credentials').hidden = !model.windowsProfiles;
  $('connection-key-notice').hidden = Boolean(model.windowsProfiles);
  updateConnectionExample();
  $('connection-dialog').showModal();
}
$('create-connection').addEventListener('click', () => openConnectionForm());
$('connections-refresh').addEventListener('click', loadConnections);
$('connections-list').addEventListener('click', async event => {
  const button = event.target.closest('button');
  if (!button) return;
  const { inventory, connectionCredentials, removeCredentials } = button.dataset;
  const connection = savedConnections.find(item => item.id === (inventory || connectionCredentials || removeCredentials));
  if (!connection) return;
  if (inventory) {
    showConnectionInventory(connection);
  } else if (connectionCredentials) {
    openConnectionForm(connection);
  } else if (window.confirm('Retirer les identifiants enregistrés pour « ' + connection.name + ' » ?')) {
    button.disabled = true;
    try {
      await api('/connections/' + encodeURIComponent(connection.id) + '/credentials', { method: 'DELETE' });
      await loadConnections();
    } catch (failure) {
      error(failure.message);
    } finally {
      button.disabled = false;
    }
  }
});
$('connection-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.currentTarget;
  const save = form.querySelector('button[type="submit"]');
  const close = form.querySelector('[data-close]');
  if (save.disabled) return;
  save.disabled = close.disabled = true;
  $('connection-error').hidden = true;
  try {
    const { name, endpoint, username, password } = Object.fromEntries(new FormData(form));
    const platform = form.elements.platform.value;
    const credentials = model.windowsProfiles && (username || password) ? { username, password } : undefined;
    if (credentials && (!username.trim() || !password)) {
      throw new Error('Renseignez les deux champs de la section Accès API.');
    }
    if (platform === 'proxmox' && credentials && !/^[^\s@!=]+@[^\s@!=]+![^\s@!=]+$/.test(username.trim())) {
      throw new Error('Renseignez un identifiant de jeton au format utilisateur@domaine!jeton.');
    }
    form.elements.password.value = '';
    if (configuringConnection) {
      await api('/connections/' + encodeURIComponent(configuringConnection) + '/credentials', {
        method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(credentials)
      });
    } else {
      await post('/connections', { name, platform, endpoint, credentials });
    }
    $('connection-dialog').close();
    await loadConnections();
  } catch (failure) {
    $('connection-error').textContent = failure.message;
    $('connection-error').hidden = false;
  } finally {
    save.disabled = close.disabled = false;
  }
});
$('connection-dialog').addEventListener('cancel', event => {
  if ($('connection-form').querySelector('[data-close]').disabled) event.preventDefault();
});
$('connection-dialog').addEventListener('close', () => $('connection-form').reset());
showPage();
reload();
setInterval(pollDashboard, 1600);
document.addEventListener('visibilitychange', () => { if (!document.hidden) reload(true); });
setInterval(tick, 250);
