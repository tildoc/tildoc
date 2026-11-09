// node --test: text lookup (lib/i18n/index.js)
import { test, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import { tx, txParts, setMessages, setLocale, matchLocale, labels, currentLocale, formatLocale, SOURCE_LOCALE } from './index.js';
import en from './locales/en-us.json' with { type: 'json' };

afterEach(() => setMessages(SOURCE_LOCALE, en));

test('placeholders are filled once, and a value is never read as one', () => {
  setMessages('xx', { t: 'a {{x}} b {{ y }} {{missing}}' });
  assert.equal(tx('t', { x: '{{y}}', y: '$&' }), 'a {{y}} b $& {{missing}}');
  assert.equal(tx('t'), 'a {{x}} b {{ y }} {{missing}}');
});

test('zero and other falsy values are filled', () => {
  setMessages('xx', { t: '{{n}}|{{s}}|{{b}}' });
  assert.equal(tx('t', { n: 0, s: '', b: false }), '0||false');
});

test('an unknown key shows the key', () => {
  assert.equal(tx('no.such.key'), 'no.such.key');
});

test('a non-numeric count is not a plural', () => {
  setMessages('xx', { t: 'plain', t_one: 'one', t_other: 'other' });
  assert.equal(tx('t', { count: '1' }), 'plain');
  assert.equal(tx('t', { count: 1 }), 'one');
});

test('txParts keeps markup in values as text', () => {
  setMessages('xx', { t: 'Hi <strong>{{name}}</strong> and {{rest}}' });
  assert.deepEqual(txParts('t', { name: '<img src=x>', rest: '<script>' }), [
    { text: 'Hi ' }, { tag: 'strong', text: '<img src=x>' }, { text: ' and <script>' }
  ]);
});

test('txParts ignores tags it does not know and mismatched pairs', () => {
  setMessages('xx', { t: '<b>x</b> <strong>y</code>' });
  assert.deepEqual(txParts('t'), [{ text: '<b>x</b> <strong>y</code>' }]);
});

test('labels: looked up when read, unknown names are undefined', () => {
  const l = labels({ a: 'k' });
  setMessages('xx', { k: 'first' });
  assert.equal(l.a, 'first');
  setMessages('xx', { k: 'second' });
  assert.equal(l.a, 'second');
  assert.equal(l.b, undefined);
  assert.equal(l.constructor, undefined);
  assert.equal(l.__proto__, undefined);
});

test('matchLocale: exact, then the language, then English', () => {
  const have = ['de-de', 'de-at', 'pl-pl'];
  assert.equal(matchLocale(['de-AT'], have), 'de-at');
  assert.equal(matchLocale(['de-CH'], have), 'de-de');
  assert.equal(matchLocale(['fr-FR', 'pl'], have), 'pl-pl');
  assert.equal(matchLocale(['fr-FR'], have), SOURCE_LOCALE);
  assert.equal(matchLocale([], have), SOURCE_LOCALE);
  assert.equal(matchLocale(['en-GB'], have), SOURCE_LOCALE);
});

test('setLocale: unknown languages stay English, loaders are used', async () => {
  await setLocale('xx-yy', {});
  assert.equal(currentLocale(), SOURCE_LOCALE);
  assert.equal(formatLocale(), undefined);
  await setLocale('de-de', { 'de-de': async () => ({ default: { history_version: 'Fassung {{version}}' } }) });
  assert.equal(currentLocale(), 'de-de');
  assert.equal(formatLocale(), 'de-de');
  assert.equal(tx('history_version', { version: 2 }), 'Fassung 2');
  await setLocale(SOURCE_LOCALE);
  assert.equal(currentLocale(), SOURCE_LOCALE);
});
