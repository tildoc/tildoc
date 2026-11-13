// node --test: details list columns (lib/columns.js)
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { COLUMNS, DEFAULT_COLUMNS, loadView, saveView } from './columns.js';
import { setMessages } from './i18n/index.js';
import en from './i18n/locales/en-us.json' with { type: 'json' };

setMessages('en-us', en);
let store;
beforeEach(() => {
  store = new Map();
  globalThis.localStorage = { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, v) };
});

test('nothing saved: the defaults of the view, as a copy', () => {
  const v = loadView('search');
  assert.deepEqual(v.columns, DEFAULT_COLUMNS.search);
  assert.equal(v.sort, 'name');
  v.columns.push('sha');
  assert.ok(!DEFAULT_COLUMNS.search.includes('sha'));
  assert.deepEqual(loadView('unknown').columns, DEFAULT_COLUMNS.folder);
});

test('saved views come back per view', () => {
  saveView('folder', { columns: ['name', 'size'], sort: 'size', desc: true });
  const v = loadView('folder');
  assert.deepEqual(v.columns, ['name', 'size']);
  assert.equal(v.sort, 'size');
  assert.equal(v.desc, true);
  assert.deepEqual(loadView('search').columns, DEFAULT_COLUMNS.search);
});

test('damaged data falls back to the defaults', () => {
  for (const bad of ['{', 'null', '42', '"x"', '{"columns":"name"}', '{"sort":"name"}']) {
    store.set('tildoc.columns.folder', bad);
    assert.deepEqual(loadView('folder').columns, DEFAULT_COLUMNS.folder, bad);
  }
});

test('unknown columns are dropped and the name column stays', () => {
  saveView('folder', { columns: ['size', 'nonsense'], sort: 'size' });
  assert.deepEqual(loadView('folder').columns, ['name', 'size']);
});

test('inherited object keys are not columns (was: loadView tests COLUMNS[c], true for __proto__ and constructor)', () => {
  saveView('folder', { columns: ['size', '__proto__', 'constructor'], sort: 'size' });
  assert.deepEqual(loadView('folder').columns, ['name', 'size']);
});

test('storage that throws does not break the page', () => {
  globalThis.localStorage = { getItem() { throw new Error('denied'); }, setItem() { throw new Error('denied'); } };
  assert.deepEqual(loadView('folder').columns, DEFAULT_COLUMNS.folder);
  assert.doesNotThrow(() => saveView('folder', { columns: [] }));
  delete globalThis.localStorage;
  assert.deepEqual(loadView('folder').columns, DEFAULT_COLUMNS.folder);
});

test('folders show no file values, and missing values sort', () => {
  const folder = { kind: 'folder', name: 'A', mime: 'x', size: 9, version: 2, status: 'done', place_count: 3 };
  assert.equal(COLUMNS.size.value(folder), '');
  assert.equal(COLUMNS.version.value(folder), '');
  assert.equal(COLUMNS.status.value(folder), '');
  assert.equal(COLUMNS.places.value(folder), '');
  assert.equal(COLUMNS.type.sort(folder), '');
  const file = { name: 'B.txt' };
  assert.equal(COLUMNS.size.sort(file), -1);
  assert.equal(COLUMNS.version.sort(file), 0);
  assert.equal(COLUMNS.path.sort(file), '');
  assert.equal(COLUMNS.sha.value(file), '');
  assert.equal(COLUMNS.name.sort(file), 'b.txt');
});

test('a file shows its values', () => {
  const f = { name: 'a', version: 3, status: 'done', place_count: 2, sha256: 'a'.repeat(64) };
  assert.equal(COLUMNS.version.value(f), 'v3');
  assert.equal(COLUMNS.status.value(f), en.status_done);
  assert.equal(COLUMNS.status.value({ ...f, status: 'odd' }), 'odd');
  assert.equal(COLUMNS.places.value(f), 2);
  assert.equal(COLUMNS.places.value({ ...f, place_count: 0 }), '');
  assert.equal(COLUMNS.sha.value(f), `${'a'.repeat(12)}…`);
});
