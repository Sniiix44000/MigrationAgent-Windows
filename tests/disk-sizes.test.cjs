const test = require('node:test');
const assert = require('node:assert/strict');
const { exactDiskSize, compareDiskSizes } = require('../internal/controller/web/disk-sizes.js');

test('requires a selected disk and valid sizes', () => {
  assert.equal(compareDiskSizes(1024, 1024, false).state, 'unassigned');
  for (const invalid of [undefined, null, 0, -1, NaN, 1.5, Number.MAX_SAFE_INTEGER + 1]) {
    assert.equal(compareDiskSizes(invalid, 1024, true).state, 'unknown');
    assert.equal(compareDiskSizes(1024, invalid, true).state, 'unknown');
  }
  assert.equal(exactDiskSize(undefined), 'Indisponible');
});

test('compares exact byte counts and reports the direction of the difference', () => {
  const size = 80 * 2 ** 30;
  assert.equal(compareDiskSizes(size, size, true).state, 'match');
  const smaller = compareDiskSizes(size, size - 512, true);
  assert.equal(smaller.state, 'mismatch');
  assert.match(smaller.message, /plus petit.*512 octets/);
  const larger = compareDiskSizes(size, size + 512, true);
  assert.equal(larger.state, 'mismatch');
  assert.match(larger.message, /plus grand.*512 octets/);
});
