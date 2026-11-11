// node --test: layout of the history graph (lib/history.js)
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { layoutHistory, edgePath } from './history.js';
import { pluginLabels } from './pluginLabels.js';

pluginLabels.all = { p: { 'en-us': { 'variant.searchable_pdf': 'tildoc OCR', 'variant.image_only_pdf': 'Image only' } } };

const sha = (n) => n.toString(16).padStart(64, '0');
const lanesOf = (rows) => Object.fromEntries(rows.map((r) => [r.id, [r.row, r.lane]]));
const edge = (edges, kind) => edges.filter((e) => e.kind === kind).map((e) => `${e.from.lane},${e.from.row}>${e.to.lane},${e.to.row}${e.via !== undefined ? '/' + e.via : ''}`);

test('plain versions stay on one line', () => {
  const { rows, edges, lanes } = layoutHistory([{ version: 2, sha256: sha(2) }, { version: 1, sha256: sha(1) }]);
  assert.deepEqual(lanesOf(rows), { v1: [0, 0], v2: [1, 0] });
  assert.deepEqual(edge(edges, 'main'), ['0,0>0,1']);
  assert.equal(lanes, 1);
});

test('variants branch off once, then continue on their lane (like a git branch)', () => {
  const { rows, edges } = layoutHistory([
    { version: 1, sha256: sha(1), variants: [
      { kind: 'searchable_pdf', sha256: sha(12), input: sha(11) },
      { kind: 'image_only_pdf', sha256: sha(11), input: sha(1) }
    ] }
  ]);
  assert.deepEqual(lanesOf(rows), { v1: [0, 0], 'v1-image_only_pdf': [1, 1], 'v1-searchable_pdf': [2, 1] });
  assert.deepEqual(edge(edges, 'branch'), ['0,0>1,1', '1,1>1,2']); // diagonal once, then straight
});

test('continuation from a variant and a restore join back into the main line', () => {
  const { rows, edges, lanes } = layoutHistory([
    { version: 1, sha256: sha(1), variants: [
      { kind: 'image_only_pdf', sha256: sha(11), input: sha(1) },
      { kind: 'searchable_pdf', sha256: sha(12), input: sha(11) }
    ] },
    { version: 2, sha256: sha(2) },
    { version: 3, sha256: sha(12), continued_from: { version: 1, variant: 'searchable_pdf' } },
    { version: 4, sha256: sha(2), restored_from: 2 }
  ]);
  assert.deepEqual(lanesOf(rows), { v1: [0, 0], 'v1-image_only_pdf': [1, 1], 'v1-searchable_pdf': [2, 1], v2: [3, 0], v3: [4, 0], v4: [5, 0] });
  assert.deepEqual(edge(edges, 'merge'), ['1,2>0,4']);
  // the restore uses lane 1 again once the variant branch has joined back
  assert.deepEqual(edge(edges, 'restore'), ['0,3>0,5/1']);
  assert.equal(lanes, 2);
});

test('two variants of the same node get two lanes', () => {
  const { rows } = layoutHistory([
    { version: 1, sha256: sha(1), variants: [
      { kind: 'image_only_pdf', sha256: sha(11), input: sha(1) },
      { kind: 'searchable_pdf', sha256: sha(12), input: sha(1) }
    ] }
  ]);
  assert.deepEqual(lanesOf(rows), { v1: [0, 0], 'v1-image_only_pdf': [1, 1], 'v1-searchable_pdf': [2, 2] });
});

test('a lane held by a later continuation is not reused meanwhile', () => {
  const { rows } = layoutHistory([
    { version: 1, sha256: sha(1), variants: [{ kind: 'searchable_pdf', sha256: sha(12), input: sha(1) }] },
    { version: 2, sha256: sha(2), variants: [{ kind: 'searchable_pdf', sha256: sha(22), input: sha(2) }] },
    { version: 3, sha256: sha(12), continued_from: { version: 1, variant: 'searchable_pdf' } }
  ]);
  const l = lanesOf(rows);
  assert.equal(l['v1-searchable_pdf'][1], 1);
  assert.equal(l['v2-searchable_pdf'][1], 2); // lane 1 is busy until version 3
});

test('edge paths are valid SVG path data', () => {
  const { edges } = layoutHistory([
    { version: 1, sha256: sha(1), variants: [{ kind: 'searchable_pdf', sha256: sha(12), input: sha(1) }] },
    { version: 2, sha256: sha(2) },
    { version: 3, sha256: sha(12), continued_from: { version: 1, variant: 'searchable_pdf' } }
  ]);
  for (const e of edges) assert.match(edgePath(e, (l) => 10 + l * 16, (r) => 20 + r * 48), /^M [\d.]+ [\d.]+( (L|C) [\d., ]+)+$/);
});

test('changes of other documents branch off the version they continue from', () => {
  // d1 changed version 1 twice, d2 changed it once: three paths leave version 1
  const { rows, edges, lanes } = layoutHistory(
    [{ version: 1, sha256: sha(1) }, { version: 2, sha256: sha(2) }],
    [
      { key: 'd1', version: 2, from: { version: 1 } },
      { key: 'd1', version: 3, from: { key: 'd1', version: 2 } },
      { key: 'd2', version: 2, from: { version: 1 } }
    ]
  );
  assert.deepEqual(lanesOf(rows), { v1: [0, 0], 'c-d1-2': [1, 1], 'c-d1-3': [2, 1], 'c-d2-2': [3, 2], v2: [4, 0] });
  assert.deepEqual(edge(edges, 'branch'), ['0,0>1,1', '1,1>1,2', '0,0>2,3']);
  assert.deepEqual(edge(edges, 'main'), ['0,0>0,4']);
  assert.equal(lanes, 3);
});

test('a change of a change branches off that change', () => {
  const { rows, edges } = layoutHistory(
    [{ version: 1, sha256: sha(1) }],
    [
      { key: 'd1', version: 2, from: { version: 1 } },
      { key: 'd2', version: 2, from: { key: 'd1', version: 2 } }
    ]
  );
  assert.deepEqual(lanesOf(rows), { v1: [0, 0], 'c-d1-2': [1, 1], 'c-d2-2': [2, 2] });
  assert.deepEqual(edge(edges, 'branch'), ['0,0>1,1', '1,1>2,2']);
});

test('changes sit below the variants of their version', () => {
  const { rows } = layoutHistory(
    [{ version: 1, sha256: sha(1), variants: [{ kind: 'searchable_pdf', sha256: sha(11), input: sha(1) }] }],
    [{ key: 'd1', version: 2, from: { version: 1 } }]
  );
  assert.deepEqual(rows.map((r) => r.id), ['v1', 'v1-searchable_pdf', 'c-d1-2']);
});

test('renames of another document are nodes of their own', () => {
  const { rows, edges } = layoutHistory(
    [{ version: 1, sha256: sha(1) }],
    [
      { kind: 'content', key: 'd1', version: 2, from: { version: 1 } },
      { kind: 'name', key: 'd1', version: 2, seq: 1, from: { key: 'd1', version: 2 } },
      { kind: 'name', key: 'd1', version: 2, seq: 2, from: { key: 'd1', version: 2, seq: 1 } },
      { kind: 'name', key: 'd2', version: 1, seq: 1, from: { version: 1 } }
    ]
  );
  assert.deepEqual(lanesOf(rows), { v1: [0, 0], 'c-d1-2': [1, 1], 'c-d1-2-n1': [2, 1], 'c-d1-2-n2': [3, 1], 'c-d2-1-n1': [4, 2] });
  assert.deepEqual(edge(edges, 'branch'), ['0,0>1,1', '1,1>1,2', '1,2>1,3', '0,0>2,4']);
});

test('own renames and moves sit on the main line after their version', () => {
  const { rows, edges } = layoutHistory(
    [{ version: 1, sha256: sha(1), created_at: '2026-01-01T10:00:00Z' }, { version: 2, sha256: sha(2), created_at: '2026-01-03T10:00:00Z' }],
    [],
    [
      { kind: 'placed', at: '2026-01-01T10:00:00Z' },
      { kind: 'renamed', at: '2026-01-02T10:00:00Z' },
      { kind: 'moved', at: '2026-01-04T10:00:00Z' }
    ]
  );
  assert.deepEqual(rows.map((r) => [r.id, r.kind, r.lane]), [['v1', 'version', 0], ['e0', 'event', 0], ['v2', 'version', 0], ['e1', 'event', 0]]);
  assert.deepEqual(edge(edges, 'main'), ['0,0>0,2']);
  assert.deepEqual(edge(edges, 'branch'), []);
});

test('another file that started on its own begins at the top and runs into the node it meets', () => {
  // the team file had a version before this upload took its second one over
  const changes = [{ kind: 'content', key: 'd1', version: 1, from: { version: 0 } }];
  const paths = [{ from: { key: 'd1', version: 1 }, to: { version: 1 } }];
  const { rows, edges, lanes } = layoutHistory([{ version: 1, sha256: sha(1) }, { version: 2, sha256: sha(2) }], changes, [], paths);
  assert.deepEqual(rows.map((r) => [r.kind, r.lane, r.row]), [['change', 1, 0], ['version', 0, 1], ['version', 0, 2]]);
  assert.deepEqual(edges.find((e) => e.kind === 'merge'), { kind: 'merge', from: { lane: 1, row: 0 }, to: { lane: 0, row: 1 } });
  assert.equal(edges.some((e) => e.kind === 'branch'), false);
  assert.equal(lanes, 2);
  assert.ok(edgePath(edges.find((e) => e.kind === 'merge'), (l) => l * 10, (r) => r * 10));
});

test('a path into a node further up is drawn as a link', () => {
  const changes = [{ kind: 'content', key: 'd1', version: 2, from: { version: 2 } }];
  const paths = [{ from: { key: 'd1', version: 2 }, to: { version: 1 } }];
  const { edges } = layoutHistory([{ version: 1, sha256: sha(1) }, { version: 2, sha256: sha(2) }], changes, [], paths);
  const link = edges.find((e) => e.kind === 'link');
  assert.deepEqual([link.from, link.to], [{ lane: 1, row: 2 }, { lane: 0, row: 0 }]);
  assert.ok(edgePath(link, (l) => l * 10, (r) => r * 10));
});
