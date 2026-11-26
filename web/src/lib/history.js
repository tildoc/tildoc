import { tx } from './i18n/index.js';
import { labelAnywhere } from './pluginLabels.js';

// Layout of a document's history, in the style of `git log --graph`, oldest
// at the top. The history is a tree of contents (API /documents/{id}/changes
// .nodes): a node is one content, its parent the content it was made from.
// Files are positions in it, not lines of their own, so the picture is the
// same from every file of the tree:
// - the first child of a node continues its lane, every further child
//   branches off into a lane of its own;
// - a file that started on its own begins a lane at the top (a root);
// - the variants derived from this file's version on a node
//   hang below that node on a side lane; a variant of a variant continues
//   there;
// - what happened to places (this file renamed or moved, a joined file
//   renamed) sits as a small row on the lane of the node that file was on
//   then.
// Variants and events are the only rows that depend on the file looked at.
// Pure function: no DOM, unit-testable (node --test).

export const variantLabel = (kind) => labelAnywhere(`variant.${kind}`, kind);

// treeOf builds the tree of a single document from its versions, by the
// server's rule: a content that is new makes a node below the content before
// it, a content that was there already is a move to that node. Used until
// the tree is loaded, and for a file shared without its space.
export function treeOf(versions, current) {
  const nodes = new Map();
  let before = '';
  for (const v of [...(versions ?? [])].sort((a, b) => a.version - b.version)) {
    let n = nodes.get(v.sha256);
    if (!n) {
      n = { id: v.sha256, parent: before, created_at: v.created_at, author: v.created_by ?? '', name: '', versions: [], files: [], open: true, size: v.size, mime: v.mime, current: false };
      nodes.set(v.sha256, n);
    }
    n.versions.push(v.version);
    if (v.name) n.name = v.name;
    if (v.version === current) n.current = true;
    before = v.sha256;
  }
  return [...nodes.values()];
}

// placeEvents says on which node each event of places belongs.
//   own:     API /documents/{id}/events (the first placing is the upload: left out)
//   renames: API /documents/{id}/changes .renames
//   -> [{ id, node, own, at, data }], oldest first
export function placeEvents(nodes, versions, own = [], renames = []) {
  const vs = [...(versions ?? [])].sort((a, b) => a.version - b.version);
  const nodeOfVersion = (v) => (nodes ?? []).find((n) => (n.versions ?? []).includes(v))?.id;
  const out = [];
  (own ?? []).forEach((e, i) => {
    if (i === 0 && e.kind === 'placed') return;
    let v = vs[0]; // the version that was current then
    for (const x of vs) if (x.created_at <= e.at) v = x;
    const node = v && nodeOfVersion(v.version);
    if (node) out.push({ id: `e-${e.id}`, node, own: true, at: e.at, data: e });
  });
  for (const c of renames ?? []) {
    const node = (nodes ?? []).find((n) => (n.files ?? []).some((f) => f.key === c.key && f.version === c.version))?.id;
    if (node) out.push({ id: `r-${c.ref}`, node, own: false, at: c.created_at, data: c });
  }
  return out.sort((a, b) => (a.at < b.at ? -1 : a.at > b.at ? 1 : 0));
}

// layoutHistory(nodes, versions, events) -> { rows, edges, lanes }
//   nodes:    the tree, parents before their children
//   versions: API document.versions (any order): the variants of this file
//   events:   placeEvents(...) (optional)
//   rows:  [{ id, kind: 'node'|'variant'|'event', lane, row, node, version, data, variant?, own? }]
//          version: this file's latest version on the node (0: it was never there)
//          data:    that version (node), the variant or the event
//   edges: [{ kind: 'main'|'branch', from: {lane,row}, to: {lane,row} }]
export function layoutHistory(nodes, versions = [], events = []) {
  const byVersion = new Map((versions ?? []).map((v) => [v.version, v]));
  const ids = new Set((nodes ?? []).map((n) => n.id));
  const children = new Map();
  const roots = [];
  for (const n of nodes ?? []) {
    if (n.parent && ids.has(n.parent) && n.parent !== n.id) children.set(n.parent, [...(children.get(n.parent) ?? []), n]);
    else roots.push(n);
  }

  // 1. rows, depth first: a node, its variants, its first child and all that
  // follows it, then the other children. A chain is a run of rows on one lane.
  const rows = [];
  const chains = [];
  const add = (r, parent, chain) => {
    r.row = rows.length;
    r.parent = parent;
    rows.push(r);
    if (chain) chain.end = r.row;
    else chains.push((chain = { head: r, start: parent ? parent.row + 1 : r.row, end: r.row, parent }));
    r.chain = chain;
    return r;
  };
  const visit = (n, parent, chain) => {
    const version = Math.max(0, ...(n.versions ?? []));
    const v = byVersion.get(version);
    const r = add({ id: `n-${n.id}`, kind: 'node', node: n, version, data: v ?? null }, parent, chain);
    const variants = v?.variants ?? [];
    const derived = (from, inputSha, lane) => {
      for (const x of variants) {
        if (x.input !== inputSha || x.sha256 === inputSha) continue;
        const vr = add({ id: `n-${n.id}-${x.kind}`, kind: 'variant', node: n, version, variant: x.kind, data: x }, from, lane);
        derived(vr, x.sha256, lane ?? vr.chain);
        lane = null; // a second variant of the same input opens another lane
      }
    };
    if (v) derived(r, v.sha256, null);
    for (const e of events ?? []) if (e.node === n.id) add({ id: e.id, kind: 'event', node: n, version: 0, own: e.own, data: e.data }, r, r.chain);
    (children.get(n.id) ?? []).forEach((c, i) => visit(c, r, i === 0 ? r.chain : null));
  };
  for (const n of roots) visit(n, null, null);
  // a chain is extended by rows added later: its end is its last row
  for (const r of rows) r.chain.end = Math.max(r.chain.end, r.row);

  // 2. lanes: chains are packed greedily, a branch right of the lane it leaves
  chains.sort((a, b) => a.start - b.start || a.head.row - b.head.row);
  const busyUntil = [];
  for (const c of chains) {
    let lane = c.parent ? c.parent.chain.lane + 1 : 0;
    while (lane < busyUntil.length && busyUntil[lane] >= c.start) lane++;
    busyUntil[lane] = c.end;
    c.lane = lane;
  }
  for (const r of rows) r.lane = r.chain.lane;

  // 3. edges
  const pt = (r) => ({ lane: r.lane, row: r.row });
  const edges = rows.filter((r) => r.parent).map((r) => ({ kind: r.lane === r.parent.lane ? 'main' : 'branch', from: pt(r.parent), to: pt(r) }));
  return { rows, edges, lanes: Math.max(1, ...rows.map((r) => r.lane + 1)) };
}

// Selecting a row: which variant it is ('original' for a node) and the
// selection { viewVersion (0 = current), viewVariant } that shows it.
export const nodeVariant = (r) => (r.kind === 'variant' ? r.variant : 'original');
export function nodeSelection(doc, r) {
  return { viewVersion: r.version === doc.version ? 0 : r.version, viewVariant: nodeVariant(r) };
}
export function nodeName(r) {
  return r.kind === 'variant' ? tx('history_variant_of_version', { variant: variantLabel(r.variant), version: r.version }) : tx('history_version', { version: r.version });
}

// edgePath returns the SVG path of an edge. x(lane) and y(row) give centres.
export function edgePath(e, x, y) {
  const { from: a, to: b } = e;
  if (e.kind === 'main') return `M ${x(a.lane)} ${y(a.row)} L ${x(b.lane)} ${y(b.row)}`;
  // leave the parent diagonally, then straight down in the own lane
  const y1 = y(a.row + 1), m = (y(a.row) + y1) / 2;
  return `M ${x(a.lane)} ${y(a.row)} C ${x(a.lane)} ${m}, ${x(b.lane)} ${m}, ${x(b.lane)} ${y1} L ${x(b.lane)} ${y(b.row)}`;
}
