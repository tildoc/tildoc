// node --test: a PDF's own information, from an untrusted file (lib/viewer/pdfinfo.js)
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { clean, parseDate, describe } from './pdfinfo.js';

const row = (d, id) => d.rows.find((r) => r.id === id);

test('values cannot disguise themselves or grow without end', () => {
  assert.equal(clean('a‮b\u0000c  d'), 'a b c d');
  assert.equal(clean(42), '');
  assert.equal(clean(undefined), '');
  const long = clean('😀'.repeat(600));
  assert.equal([...long].length, 501);
  assert.ok(long.endsWith('…'));
});

test('PDF dates', () => {
  assert.equal(parseDate("D:20260102030405+01'00'"), '2026-01-02T02:04:05.000Z');
  assert.equal(parseDate("D:20260102030405-05'30'"), '2026-01-02T08:34:05.000Z');
  assert.equal(parseDate('D:20260102030405Z'), '2026-01-02T03:04:05.000Z');
  assert.equal(parseDate('D:2026'), '2026-01-01T00:00:00.000Z');
  assert.equal(parseDate('D:20261345'), null);
  assert.equal(parseDate('D:20260231'), null);
  assert.equal(parseDate('yesterday'), null);
});

test('rows: empty values are left out, an unreadable date stays as text', () => {
  const d = describe({ info: { Title: '  ', Author: 'Jane', CreationDate: 'D:2026', ModDate: 'soon' }, pages: 3, width: 595.28, height: 841.89 });
  assert.equal(row(d, 'title'), undefined);
  assert.equal(row(d, 'author').text, 'Jane');
  assert.ok(row(d, 'created').date);
  assert.equal(row(d, 'modified').text, 'soon');
  assert.equal(row(d, 'pages').count, 3);
  assert.deepEqual(row(d, 'page_size').mm, [210, 297]);
  assert.equal(row(d, 'signatures').yes, false);
  assert.equal(row(d, 'encrypted').yes, false);
});

test('signatures are only reported as present', () => {
  const d = describe({ info: { IsSignaturesPresent: true } });
  assert.equal(d.signed, true);
  assert.equal(row(d, 'signatures').yes, true);
});

test('restrictions: none set, or each one named', () => {
  assert.equal(describe({}).restrictions, null);
  const r = describe({ permissions: [4, 16] }).restrictions;
  assert.equal(r.find((x) => x.id === 'print').allowed, true);
  assert.equal(r.find((x) => x.id === 'copy').allowed, true);
  assert.equal(r.find((x) => x.id === 'modify').allowed, false);
  assert.equal(r.length, 8);
});
