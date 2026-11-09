// node --test: permission helpers (lib/perms.js). The server decides; these
// only choose what the UI offers, and must not offer too much.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { canEditPdfInOffice, canShareAny, canDownload, permLabel, permHelp } from './perms.js';
import { setMessages } from './i18n/index.js';
import en from './i18n/locales/en-us.json' with { type: 'json' };

setMessages('en-us', en);
const office = { editable: ['pdf'] };
const pdf = { mime: 'application/pdf', size: 10, space_id: 's1' };
const writable = [{ id: 's1', caps: ['write'] }];

test('canEditPdfInOffice needs a PDF, content, an editor and write access', () => {
  assert.equal(canEditPdfInOffice(pdf, 'a.pdf', office, writable), true);
  assert.equal(canEditPdfInOffice({ ...pdf, mime: 'text/plain' }, 'a.pdf', office, writable), false);
  assert.equal(canEditPdfInOffice({ ...pdf, size: 0 }, 'a.pdf', office, writable), false);
  assert.equal(canEditPdfInOffice(pdf, 'a.pdf', { editable: [] }, writable), false);
  assert.equal(canEditPdfInOffice(pdf, 'a.pdf', null, writable), false);
  assert.equal(canEditPdfInOffice(pdf, 'a.pdf', office, [{ id: 's1', caps: ['view'] }]), false);
  assert.equal(canEditPdfInOffice(pdf, 'a.pdf', office, [{ id: 'other', caps: ['write'] }]), false);
  assert.equal(canEditPdfInOffice(pdf, 'a.pdf', office, null), false);
  assert.equal(canEditPdfInOffice(null, 'a.pdf', office, writable), false);
});

test('canShareAny looks for share permissions only', () => {
  assert.equal(canShareAny(['view', 'share.people']), true);
  assert.equal(canShareAny(['view', 'manage', 'shareholder']), false);
  assert.equal(canShareAny([]), false);
  assert.equal(canShareAny(null), false);
});

test('canDownload: a permission list decides, none means a link decides', () => {
  assert.equal(canDownload({ caps: ['view', 'download'] }), true);
  assert.equal(canDownload({ caps: ['view'] }), false);
  assert.equal(canDownload({ caps: [] }), false);
  assert.equal(canDownload({}), true);
});

test('permLabel and permHelp: every server permission has text', () => {
  for (const p of ['view', 'download', 'export', 'write', 'add', 'tag', 'move', 'delete', 'purge', 'manage', 'transfer', 'drop_in',
    'share.people', 'share.links', 'share.drop',
    'administrator', 'users.manage', 'teams.manage', 'teams.create', 'roles.manage', 'spaces.create', 'spaces.recover',
    'tags.manage', 'backups.manage', 'settings.manage', 'audit.view', 'plugins.manage']) {
    assert.notEqual(permLabel(p), p, `${p} has no label`);
    assert.notEqual(permHelp(p), '', `${p} has no help`);
  }
});

test('an unknown permission shows its name and no help', () => {
  assert.equal(permLabel('brand.new'), 'brand.new');
  assert.equal(permHelp('brand.new'), '');
  assert.equal(permLabel('__proto__'), '__proto__');
  assert.equal(permLabel('constructor'), 'constructor');
});

test('togglePerm brings along what is required and removes what depends', async () => {
  const { togglePerm } = await import('./perms.js');
  const requires = { download: 'view', export: 'download' };
  assert.deepEqual(togglePerm([], 'export', true, requires).sort(), ['download', 'export', 'view']);
  assert.deepEqual(togglePerm(['view', 'download', 'export'], 'download', false, requires), ['view']);
});
