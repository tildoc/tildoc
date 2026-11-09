// node --test: names plugins bring along (lib/pluginLabels.js)
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { pluginLabels, pluginText, labelAnywhere } from './pluginLabels.js';
import { setMessages } from './i18n/index.js';

beforeEach(() => {
  setMessages('en-us', {});
  pluginLabels.all = {
    a: { 'en-us': { k: 'english', only_en: 'only english' }, 'de-de': { k: 'deutsch' } },
    b: { 'de-de': { other: 'anderes' } }
  };
});

test('the current language first, then English, then the fallback', () => {
  assert.equal(pluginText('a', 'k'), 'english');
  setMessages('de-de', {});
  assert.equal(pluginText('a', 'k'), 'deutsch');
  assert.equal(pluginText('a', 'only_en'), 'only english');
  assert.equal(pluginText('a', 'none', 'fb'), 'fb');
  assert.equal(pluginText('a', 'none'), 'none');
});

test('an unknown plugin is the fallback, not a crash', () => {
  assert.equal(pluginText('nope', 'k', 'fb'), 'fb');
  pluginLabels.all = {};
  assert.equal(labelAnywhere('k', 'fb'), 'fb');
});

test('labelAnywhere finds a name in any plugin', () => {
  setMessages('de-de', {});
  assert.equal(labelAnywhere('other'), 'anderes');
  assert.equal(labelAnywhere('missing', 'fb'), 'fb');
  assert.equal(labelAnywhere('missing'), 'missing');
});

test('an empty text counts as missing', () => {
  pluginLabels.all = { a: { 'en-us': { k: '' } }, b: { 'en-us': { k: 'real' } } };
  assert.equal(labelAnywhere('k', 'fb'), 'real');
});
