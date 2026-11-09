import { extOf } from './format.js';
import { labels } from './i18n/index.js';

// Names for the permission catalogue (internal/core/permissions.go).
// a PDF can go to the office server if the user may change it there
export const canEditPdfInOffice = (doc, name, office, spaces) =>
  (doc?.mime ?? '').startsWith('application/pdf') && doc?.size > 0 && (office?.editable ?? []).includes(extOf(name))
  && !!spaces?.find((s) => s.id === doc.space_id)?.caps?.includes('write');
export const canShareAny = (caps) => (caps ?? []).some((c) => c.startsWith('share.'));
// a single file: people only where the space allows it; a drop link needs a folder
export const canShareFile = (caps, settings) =>
  (caps ?? []).includes('share.links') || ((caps ?? []).includes('share.people') && !!settings?.allow_file_shares);
// one permission switched: with what it needs, or without what needs it
export function togglePerm(perms, p, on, requires) {
  const set = new Set(perms);
  if (on) for (let x = p; x; x = requires[x]) set.add(x);
  else {
    set.delete(p);
    for (let changed = true; changed; ) {
      changed = false;
      for (const x of set) if (requires[x] && !set.has(requires[x])) { set.delete(x); changed = true; }
    }
  }
  return [...set];
}
// a document without a permission list (public links) decides by the link
export const canDownload = (doc) => !doc?.caps || doc.caps.includes('download');

const PERM_LABEL = labels({ view: 'perm_view', download: 'perm_download', export: 'perm_export', write: 'perm_write', add: 'perm_add', tag: 'perm_tag', move: 'perm_move', delete: 'perm_delete', purge: 'perm_purge', manage: 'perm_manage', transfer: 'perm_transfer', drop_in: 'perm_drop_in', "share.people": 'perm_share_people', "share.links": 'perm_share_links', "share.drop": 'perm_share_drop', administrator: 'perm_administrator', "users.manage": 'perm_users_manage', "teams.manage": 'perm_teams_manage', "teams.create": 'perm_teams_create', "roles.manage": 'perm_roles_manage', "spaces.create": 'perm_spaces_create', "spaces.recover": 'perm_spaces_recover', "tags.manage": 'perm_tags_manage', "backups.manage": 'perm_backups_manage', "settings.manage": 'perm_settings_manage', "audit.view": 'perm_audit_view', 'plugins.manage': 'perm_plugins_manage' });
const PERM_HELP = labels({ view: 'permhelp_view', download: 'permhelp_download', export: 'permhelp_export', write: 'permhelp_write', add: 'permhelp_add', tag: 'permhelp_tag', move: 'permhelp_move', delete: 'permhelp_delete', purge: 'permhelp_purge', manage: 'permhelp_manage', transfer: 'permhelp_transfer', drop_in: 'permhelp_drop_in', "share.people": 'permhelp_share_people', "share.links": 'permhelp_share_links', "share.drop": 'permhelp_share_drop', administrator: 'permhelp_administrator', "users.manage": 'permhelp_users_manage', "teams.manage": 'permhelp_teams_manage', "teams.create": 'permhelp_teams_create', "roles.manage": 'permhelp_roles_manage', "spaces.create": 'permhelp_spaces_create', "spaces.recover": 'permhelp_spaces_recover', "tags.manage": 'permhelp_tags_manage', "backups.manage": 'permhelp_backups_manage', "settings.manage": 'permhelp_settings_manage', "audit.view": 'permhelp_audit_view', 'plugins.manage': 'permhelp_plugins_manage' });
export const permLabel = (p) => PERM_LABEL[p] ?? p;
export const permHelp = (p) => PERM_HELP[p] ?? '';
