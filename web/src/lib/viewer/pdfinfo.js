// What a PDF says about itself, prepared for display. Everything here comes
// from the untrusted file: values are cleaned and only ever shown as plain text.

const MAX_TEXT = 500;
const POINTS_PER_MM = 72 / 25.4;

// PDF permission bits, as pdf.js reports them (ISO 32000, table 22)
const PERMISSIONS = [
  ['print', 4],
  ['print_high', 2048],
  ['copy', 16],
  ['copy_accessibility', 512],
  ['modify', 8],
  ['annotate', 32],
  ['fill_forms', 256],
  ['assemble', 1024]
];

// clean removes what could disguise a value on screen: control characters and
// direction overrides. Long values are cut.
export function clean(v) {
  if (typeof v !== 'string') return '';
  const s = v.replace(/[\u0000-\u001f\u007f-\u009f‎‏‪-‮⁦-⁩]+/g, ' ').replace(/\s+/g, ' ').trim();
  const chars = [...s];
  return chars.length > MAX_TEXT ? chars.slice(0, MAX_TEXT).join('') + '…' : s;
}

// parseDate reads a PDF date (D:YYYYMMDDHHmmSS+HH'mm') into an ISO string, or
// returns null if it isn't one.
export function parseDate(v) {
  const m = /^(?:D:)?(\d{4})(\d{2})?(\d{2})?(\d{2})?(\d{2})?(\d{2})?(?:([Zz])|([+-])(\d{2})'?(\d{2})?'?)?$/.exec(String(v ?? '').trim());
  if (!m) return null;
  const [y, mo, d, h, mi, s] = [m[1], m[2] ?? 1, m[3] ?? 1, m[4] ?? 0, m[5] ?? 0, m[6] ?? 0].map(Number);
  const t = Date.UTC(y, mo - 1, d, h, mi, s);
  const c = new Date(t);
  if (c.getUTCMonth() !== mo - 1 || c.getUTCDate() !== d || c.getUTCHours() !== h || c.getUTCMinutes() !== mi || c.getUTCSeconds() !== s) return null;
  const offset = m[8] ? (m[8] === '-' ? -1 : 1) * (Number(m[9]) * 60 + Number(m[10] ?? 0)) : 0;
  return new Date(t - offset * 60000).toISOString();
}

function dateRow(id, v) {
  if (!clean(v)) return null;
  const iso = parseDate(v);
  return iso ? { id, date: iso } : { id, text: clean(v) };
}

// describe turns pdf.js's answers into rows. permissions is the list of allowed
// bits, or null if the file sets no restrictions.
export function describe({ info = {}, permissions = null, pages = 0, width = 0, height = 0 }) {
  const text = (id, v) => (clean(v) ? { id, text: clean(v) } : null);
  const yes = (id, v) => ({ id, yes: !!v });
  const rows = [
    text('title', info.Title),
    text('author', info.Author),
    text('subject', info.Subject),
    text('keywords', info.Keywords),
    dateRow('created', info.CreationDate),
    dateRow('modified', info.ModDate),
    text('creator', info.Creator),
    text('producer', info.Producer),
    text('version', info.PDFFormatVersion),
    text('language', info.Language),
    pages ? { id: 'pages', count: pages } : null,
    width && height ? { id: 'page_size', mm: [Math.round(width / POINTS_PER_MM), Math.round(height / POINTS_PER_MM)] } : null,
    yes('linearized', info.IsLinearized),
    yes('forms', info.IsAcroFormPresent),
    yes('xfa', info.IsXFAPresent),
    yes('signatures', info.IsSignaturesPresent),
    clean(info.EncryptFilterName) ? { id: 'encryption', text: clean(info.EncryptFilterName) } : yes('encrypted', false)
  ].filter(Boolean);
  return {
    rows,
    signed: !!info.IsSignaturesPresent,
    restrictions: permissions ? PERMISSIONS.map(([id, bit]) => ({ id, allowed: permissions.includes(bit) })) : null
  };
}
