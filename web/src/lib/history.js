import { tx } from './i18n/index.js';
import { labelAnywhere } from './pluginLabels.js';

// Layout of a document's history graph (versions + derived variants), in
// the style of `git log --graph`, oldest at the top:
// - lane 0 is the main line of versions;
// - derived variants branch off a version diagonally once and then continue
//   on that lane, like commits on a git branch (original, then image only ->
//   variants side by side on one lower lane); only a second variant of
//   the same node opens another lane;
// - a version that continues from a variant (or from an older version, or
//   restores one) joins back into lane 0 from that node;
// - the versions of other documents joined by content branch off the node
//   they continue from, one lane per document; what yet another document made
//   of such a node branches off it. Any number of paths can leave one node.
//   A document that started on its own begins at the top, without a parent;
//   where its path reaches content that is in the tree already, it runs into
//   that node (joins).
// Pure function: no DOM, unit-testable (node --test).

export const variantLabel = (kind) => labelAnywhere(`variant.${kind}`, kind);

// - what happened to the places of this document (renamed, moved, ...) sits
//   on lane 0 after the version that was current then.
// layoutHistory(versions, changes, events, paths) -> { rows, edges, lanes }
//   versions: API document.versions (any order)
//   changes:  API /documents/{id}/changes (optional)
//   events:   API /documents/{id}/events (optional)
//   paths:    API /documents/{id}/changes .joins (optional)
//   rows:  [{ id, kind: 'version'|'variant'|'change'|'event', lane, row, version, variant?, ... }]
//   edges: [{ kind: 'main'|'branch'|'merge'|'restore'|'link', from: {lane,row}, to: {lane,row}, via?: lane }]
export function layoutHistory(versions, changes = [], events = [], paths = []) {
  const vs = [...(versions ?? [])].sort((a, b) => a.version - b.version);
  const rows = [];
  // changes by the node they continue from: ':3:0' = version 3 of this
  // document, 'd1:2:0' = version 2 of the other document d1, 'd1:2:1' = its
  // first rename after that version
  const node = (key, version, seq) => `${key ?? ''}:${version}:${seq ?? 0}`;
  const byOrigin = new Map();
  for (const c of changes ?? []) {
    const k = node(c.from?.key, c.from?.version, c.from?.seq);
    byOrigin.set(k, [...(byOrigin.get(k) ?? []), c]);
  }
  const nodeRow = new Map(); // node -> row
  const addChanges = (parent, origin) => {
    for (const c of byOrigin.get(origin) ?? []) {
      const r = { id: `c-${c.key}-${c.version}${c.seq ? `-n${c.seq}` : ''}`, kind: 'change', change: c, data: c, row: rows.length, parent };
      rows.push(r);
      nodeRow.set(node(c.key, c.version, c.seq), r);
      addChanges(r, node(c.key, c.version, c.seq));
    }
  };
  // own events by the version that was current then (the first placing is
  // the upload itself: not shown)
  const evs = (events ?? []).filter((e, i) => !(i === 0 && e.kind === 'placed')).map((e, i) => ({ ...e, n: i }));
  const eventsOf = (v, next) => evs.filter((e) => e.at >= v.created_at && (!next || e.at < next.created_at));
  const bySha = new Map(); // `${version}:${sha}` -> row of that node
  const versionRow = new Map(); // version -> row

  // 1. rows: what other documents had before they met this one, then each
  // version with its variants depth-first along their inputs
  addChanges(null, node('', 0, 0));
  for (const v of vs) {
    const vr = { id: `v${v.version}`, kind: 'version', version: v.version, data: v, row: rows.length, parent: null };
    rows.push(vr);
    versionRow.set(v.version, vr);
    nodeRow.set(node('', v.version, 0), vr);
    bySha.set(`${v.version}:${v.sha256}`, vr);
    const variants = v.variants ?? [];
    const walk = (parent, inputSha) => {
      for (const x of variants) {
        if (x.input !== inputSha || x.sha256 === inputSha) continue;
        const r = { id: `v${v.version}-${x.kind}`, kind: 'variant', version: v.version, variant: x.kind, data: x, row: rows.length, parent };
        rows.push(r);
        bySha.set(`${v.version}:${x.sha256}`, r);
        walk(r, x.sha256);
      }
    };
    walk(vr, v.sha256);
    addChanges(vr, node('', v.version, 0));
    for (const e of eventsOf(v, vs[vs.indexOf(v) + 1])) rows.push({ id: `e${e.n}`, kind: 'event', lane: 0, data: e, row: rows.length, parent: vr });
  }

  // 2. what each version continues from (a node of an earlier version)
  // other paths running into a node that is there already
  const links = [];
  for (const j of paths ?? []) {
    const from = nodeRow.get(node(j.from?.key, j.from?.version, j.from?.seq));
    const to = nodeRow.get(node(j.to?.key, j.to?.version, j.to?.seq));
    if (from && to && from !== to) links.push({ from, to });
  }
  const joins = []; // {from: rowObj, to: rowObj, kind: 'merge'|'restore'}
  for (const v of vs) {
    const to = versionRow.get(v.version);
    if (v.restored_from) {
      const from = versionRow.get(v.restored_from);
      if (from) joins.push({ from, to, kind: 'restore' });
    } else if (v.continued_from) {
      const c = v.continued_from;
      const from = c.variant ? rows.find((r) => r.version === c.version && r.variant === c.variant) : versionRow.get(c.version);
      if (from) joins.push({ from, to, kind: from.kind === 'variant' ? 'merge' : 'restore' });
    }
  }

  // 3. lanes. Every variant and every version-to-version jump needs a lane
  // for an interval of rows; intervals are packed greedily (lowest free lane,
  // right of the lane they branch from).
  const intervals = [];
  for (const r of rows) {
    if (r.kind === 'change') {
      // the next change of the same document continues on its lane
      let end = r.row; // its lane stays taken down to the node its path runs into
      for (const l of links) if (l.from === r) end = Math.max(end, l.to.row - 1);
      if (!r.parent) {
        intervals.push({ owner: r, start: r.row, end, after: () => 0, follow: null });
        continue;
      }
      const same = r.parent.kind === 'change' && r.parent.change.key === r.change.key;
      intervals.push({ owner: r, start: r.parent.row + 1, end, after: () => r.parent.lane, follow: same ? r.parent : null });
      continue;
    }
    if (r.kind !== 'variant') continue;
    let end = r.row;
    for (const j of joins) if (j.from === r) end = Math.max(end, j.to.row - 1);
    // a variant of a variant continues on its parent's lane when that is free
    // its line runs from just below the parent (where the diagonal lands)
    // down to its own row
    intervals.push({ owner: r, start: r.parent.row + 1, end, after: () => r.parent.lane, follow: r.parent.kind === 'variant' ? r.parent : null });
  }
  for (const j of joins) {
    if (j.from.kind === 'version') intervals.push({ owner: j, start: j.from.row + 1, end: j.to.row - 1, after: () => 0 });
  }
  intervals.sort((a, b) => a.start - b.start);
  const busyUntil = [Infinity]; // lane -> last occupied row (lane 0 always busy)
  for (const r of rows) if (r.kind === 'version') r.lane = 0;
  for (const iv of intervals) {
    let lane = iv.after() + 1;
    if (iv.follow && busyUntil[iv.follow.lane] < iv.start) lane = iv.follow.lane;
    else while (lane < busyUntil.length && busyUntil[lane] >= iv.start) lane++;
    busyUntil[lane] = iv.end;
    iv.owner.lane = lane;
  }

  // 4. edges
  const edges = [];
  const pt = (r) => ({ lane: r.lane, row: r.row });
  for (let i = 1; i < vs.length; i++) {
    edges.push({ kind: 'main', from: pt(versionRow.get(vs[i - 1].version)), to: pt(versionRow.get(vs[i].version)) });
  }
  for (const r of rows) if ((r.kind === 'variant' || r.kind === 'change') && r.parent) edges.push({ kind: 'branch', from: pt(r.parent), to: pt(r) });
  for (const l of links) edges.push({ kind: l.to.row > l.from.row ? 'merge' : 'link', from: pt(l.from), to: pt(l.to) });
  for (const j of joins) {
    if (j.from.kind === 'variant') edges.push({ kind: 'merge', from: pt(j.from), to: pt(j.to) });
    else edges.push({ kind: 'restore', from: pt(j.from), to: pt(j.to), via: j.lane }); // lane assigned in step 3
  }

  const lanes = Math.max(1, ...rows.map((r) => r.lane + 1), ...edges.map((e) => (e.via ?? 0) + 1));
  return { rows, edges, lanes };
}

// Selecting a node: which variant it is ('original' for a version node) and
// the selection { viewVersion (0 = current), viewVariant } that shows it.
export const nodeVariant = (r) => (r.kind === 'version' ? 'original' : r.variant);
export function nodeSelection(doc, r) {
  return { viewVersion: r.version === doc.version ? 0 : r.version, viewVariant: nodeVariant(r) };
}
export function nodeName(r) {
  return r.kind === 'version' ? tx('history_version', { version: r.version }) : tx('history_variant_of_version', { variant: variantLabel(r.variant), version: r.version });
}

// path returns the SVG path of an edge. x(lane) and y(row) give centres.
export function edgePath(e, x, y) {
  const { from: a, to: b } = e;
  const curve = (x1, y1, x2, y2) => {
    const m = (y1 + y2) / 2;
    return `C ${x1} ${m}, ${x2} ${m}, ${x2} ${y2}`;
  };
  switch (e.kind) {
    case 'main':
      return `M ${x(a.lane)} ${y(a.row)} L ${x(b.lane)} ${y(b.row)}`;
    case 'branch': {
      // leave the parent diagonally, then straight down in the own lane
      const y1 = y(a.row + 1);
      return `M ${x(a.lane)} ${y(a.row)} ${curve(x(a.lane), y(a.row), x(b.lane), y1)} L ${x(b.lane)} ${y(b.row)}`;
    }
    case 'merge': {
      // down in the variant's lane, then diagonally into the version
      const y1 = y(b.row - 1);
      return `M ${x(a.lane)} ${y(a.row)} L ${x(a.lane)} ${y1} ${curve(x(a.lane), y1, x(b.lane), y(b.row))}`;
    }
    case 'link': // into a node further up
      return `M ${x(a.lane)} ${y(a.row)} ${curve(x(a.lane), y(a.row), x(b.lane), y(b.row))}`;
    case 'restore': {
      // out of lane 0 into a side lane, down, back into lane 0
      const v = e.via, y1 = y(a.row + 1), y2 = y(b.row - 1);
      return `M ${x(a.lane)} ${y(a.row)} ${curve(x(a.lane), y(a.row), x(v), y1)} L ${x(v)} ${y2} ${curve(x(v), y2, x(b.lane), y(b.row))}`;
    }
  }
  return '';
}
