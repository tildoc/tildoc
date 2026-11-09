// node --test: formatting helpers (lib/format.js)
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { size, date, shortType, iconFor, textVariant, variantName, shownVersion, extOf, opensInOffice, hasVariant, statusLabel } from './format.js';
import { setMessages } from './i18n/index.js';
import en from './i18n/locales/en-us.json' with { type: 'json' };

setMessages('en-us', en);
const norm = (s) => s.replace(/[.,\s  ](?=\d{3}\b)/g, '').replace(',', '.');

test('size: boundaries between units', () => {
  assert.equal(size(null), '');
  assert.equal(size(undefined), '');
  assert.equal(size(0), '0 B');
  assert.equal(size(1023), '1023 B');
  assert.equal(norm(size(1024)), '1.0 KB');
  assert.equal(norm(size(1536)), '1.5 KB');
  assert.equal(norm(size(10 * 1024)), '10 KB');
  assert.equal(norm(size(1024 ** 2)), '1.0 MB');
  assert.equal(norm(size(1024 ** 4)), '1.0 TB');
});

test('size: never runs out of units', () => {
  assert.equal(norm(size(1024 ** 5)), '1024 TB');
});

test('date: empty stays empty, a value is formatted', () => {
  assert.equal(date(null), '');
  assert.equal(date(''), '');
  assert.match(date('2026-01-02T03:04:05Z'), /2026/);
});

test('shortType: known, parameters, extension, subtype', () => {
  assert.equal(shortType(''), '');
  assert.equal(shortType('application/pdf'), 'PDF');
  assert.equal(shortType('application/pdf; x=1'), 'PDF');
  assert.equal(shortType('application/x-foo', 'a.tar.gz'), 'GZ');
  assert.equal(shortType('application/x-foo', 'noext'), 'x-foo');
});

test('iconFor picks by kind and type', () => {
  assert.equal(iconFor({ kind: 'folder', mime: 'application/pdf' }), 'folder');
  assert.equal(iconFor({ mime: 'application/pdf' }), 'pdf');
  assert.equal(iconFor({ mime: 'image/png' }), 'image');
  assert.equal(iconFor({ mime: 'text/plain' }), 'text');
  assert.equal(iconFor({ mime: 'application/json' }), 'text');
  assert.equal(iconFor({ mime: 'application/zip' }), 'file');
  assert.equal(iconFor({}), 'file');
});

test('textVariant: the variant with search text, else the original', () => {
  assert.equal(textVariant({ variants: [{ kind: 'a' }, { kind: 'b', search_text: true }] }), 'b');
  assert.equal(textVariant({ variants: [{ kind: 'a' }] }), 'original');
  assert.equal(textVariant(null), 'original');
});

test('variantName: the original is translated, others keep their kind', () => {
  assert.equal(variantName('original'), en.variant_original);
  assert.equal(variantName('thumb'), 'thumb');
});

test('shownVersion: 0 is the current one, an unknown number is nothing', () => {
  const doc = { version: 2, versions: [{ version: 1 }, { version: 2 }] };
  assert.equal(shownVersion(doc).version, 2);
  assert.equal(shownVersion(doc, 1).version, 1);
  assert.equal(shownVersion(doc, 9), undefined);
  assert.equal(shownVersion(null), undefined);
});

test('hasVariant: an old version without the entry has none', () => {
  const doc = { version: 2, variants: [{ kind: 'a' }], versions: [] };
  assert.equal(hasVariant(doc, 0, 'a'), true);
  assert.equal(hasVariant(doc, 1, 'a'), false);
  assert.equal(hasVariant(doc, 1, 'original'), true);
});

test('extOf: last extension, lower case', () => {
  assert.equal(extOf('A.TAR.GZ'), 'gz');
  assert.equal(extOf('none'), '');
  assert.equal(extOf('.bashrc'), 'bashrc');
  assert.equal(extOf('dot.'), '');
  assert.equal(extOf(null), '');
  assert.equal(extOf(undefined), '');
});

test('opensInOffice: never for what has its own viewer, whatever the extension', () => {
  const office = { extensions: ['docx', 'txt', 'pdf', 'png', 'json'], create: ['docx'] };
  assert.equal(opensInOffice('a.docx', 'application/msword', 5, office), true);
  for (const [name, mime] of [['a.txt', 'text/plain'], ['a.pdf', 'application/pdf'], ['a.png', 'image/png'], ['a.json', 'application/json']]) {
    assert.equal(opensInOffice(name, mime, 5, office), false, name);
  }
  assert.equal(opensInOffice('a.docx', 'application/msword', 5, null), false);
  assert.equal(opensInOffice('a.xyz', 'application/x', 5, office), false);
});

test('statusLabel: unknown status is undefined, not a crash', () => {
  assert.equal(statusLabel.done, en.status_done);
  assert.equal(statusLabel.nonsense, undefined);
});
