const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const source = fs.readFileSync(require.resolve('../internal/controller/web/app.js'), 'utf8');
const script = source.slice(source.indexOf('const html ='), source.indexOf('function volumeMetrics(')) +
  source.slice(source.indexOf('function volumeMetrics('), source.indexOf('const button =')) + '\nthis.volumeMetrics = volumeMetrics;';

function load() {
  const context = vm.createContext({});
  vm.runInContext(script, context);
  return context.volumeMetrics;
}

test('verified digests are displayed without conflating full disk and manifest', () => {
  const volumeMetrics = load();
  const digest = 'a'.repeat(64);
  const wholeDisk = volumeMetrics({ bytesRead: 2048, sha256: digest });
  assert.match(wholeDisk, /SHA-256 vérifié/);
  assert.ok(wholeDisk.includes(digest));
  assert.doesNotMatch(wholeDisk, /manifeste disque/);

  const manifest = volumeMetrics({ bytesRead: 4096, diskManifestSha256: digest });
  assert.match(manifest, /Empreinte du manifeste disque/);
  assert.doesNotMatch(manifest, /SHA-256 vérifié/);

  const empty = volumeMetrics({ bytesRead: 1024 });
  assert.doesNotMatch(empty, /SHA-256 vérifié|manifeste disque/);
});
