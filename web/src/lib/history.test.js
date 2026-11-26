// node --test: layout of the history tree (lib/history.js)
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { layoutHistory, placeEvents, treeOf, edgePath, nodeSelection, nodeVariant } from './history.js';
import { pluginLabels } from './pluginLabels.js';

pluginLabels.all = { p: { 'en-us': { 'variant.searchable_pdf': 'tildoc OCR', 'variant.image_only_pdf': 'Image only' } } };

const sha = (n) => n.toString(16).padStart(64, '0');
const node = (n, parent, versions = []) => ({ id: sha(n), parent: parent ? sha(parent) : '', versions, files: [] });
const place = (rows) => rows.map((r) => `${r.kind === 'variant' ? r.variant : parseInt(r.node.id, 16)}@${r.row},${r.lane}`);
const edge = (edges, kind) => edges.filter((e) => e.kind === kind).map((e) => `${e.from.lane},${e.from.row}>${e.to.lane},${e.to.row}`);

test('contents made one after the other stay on one line', () => {
  const { rows, edges, lanes } = layoutHistory([node(1, 0, [1]), node(2, 1, [2]), node(3, 2, [3])]);
  assert.deepEqual(place(rows), ['1@0,0', '2@1,0', '3@2,0']);
  assert.deepEqual(edge(edges, 'main'), ['0,0>0,1', '0,1>0,2']);
  assert.equal(lanes, 1);
});

test('a second child of a node branches off, the first continues the lane', () => {
  // 1 -> 2 -> 4, and 3 made from 1 later
  const { rows, edges, lanes } = layoutHistory([node(1), node(2, 1), node(3, 1), node(4, 2)]);
  assert.deepEqual(place(rows), ['1@0,0', '2@1,0', '4@2,0', '3@3,1']);
  assert.deepEqual(edge(edges, 'branch'), ['0,0>1,3']);
  assert.equal(lanes, 2);
});

test('the tree is the same whichever file looks at it', () => {
  const shape = (g) => g.rows.map((r) => `${r.node.id}@${r.row},${r.lane}`);
  const a = layoutHistory([node(1, 0, [1]), node(2, 1, [2]), node(3, 1)], [{ version: 1, sha256: sha(1) }, { version: 2, sha256: sha(2) }]);
  const b = layoutHistory([node(1, 0), node(2, 1, [1]), node(3, 1, [2, 3])], [{ version: 1, sha256: sha(2) }, { version: 3, sha256: sha(3) }]);
  assert.deepEqual(shape(a), shape(b));
  // only what the file itself was on differs
  assert.deepEqual(a.rows.map((r) => r.version), [1, 2, 0]);
  assert.deepEqual(b.rows.map((r) => r.version), [0, 1, 3]);
});

test('a file that started on its own begins a lane at the top', () => {
  const { rows, lanes } = layoutHistory([node(1), node(2, 1), node(5), node(6, 5)]);
  assert.deepEqual(place(rows), ['1@0,0', '2@1,0', '5@2,0', '6@3,0']);
  assert.equal(lanes, 1); // the first tree has ended: its lane is free again
});

test('variants hang below the node of the version they were derived from', () => {
  const { rows, edges } = layoutHistory([node(1, 0, [1]), node(2, 1, [2])], [
    { version: 1, sha256: sha(1), variants: [
      { kind: 'searchable_pdf', sha256: sha(12), input: sha(11) },
      { kind: 'image_only_pdf', sha256: sha(11), input: sha(1) }
    ] },
    { version: 2, sha256: sha(2) }
  ]);
  assert.deepEqual(place(rows), ['1@0,0', 'image_only_pdf@1,1', 'searchable_pdf@2,1', '2@3,0']);
  assert.deepEqual(edge(edges, 'branch'), ['0,0>1,1']);
  assert.deepEqual(edge(edges, 'main'), ['1,1>1,2', '0,0>0,3']);
  assert.equal(nodeVariant(rows[1]), 'image_only_pdf');
  assert.deepEqual(nodeSelection({ version: 2 }, rows[1]), { viewVersion: 1, viewVariant: 'image_only_pdf' });
  assert.deepEqual(nodeSelection({ version: 2 }, rows[3]), { viewVersion: 0, viewVariant: 'original' });
});

test('two branches off one node take two lanes while both run', () => {
  const { rows, lanes } = layoutHistory([node(1), node(2, 1), node(3, 1), node(4, 1), node(5, 3)]);
  assert.deepEqual(place(rows), ['1@0,0', '2@1,0', '3@2,1', '5@3,1', '4@4,2']);
  assert.equal(lanes, 3);
});

test('a single file: equal content is a move, not a node', () => {
  // v1 A, v2 B, v3 A again (restored), v4 C: C is made from A, beside B
  const nodes = treeOf([
    { version: 1, sha256: sha(1), created_by: 'ada' }, { version: 2, sha256: sha(2), name: 'second' },
    { version: 3, sha256: sha(1) }, { version: 4, sha256: sha(3) }
  ], 4);
  assert.deepEqual(nodes.map((n) => [parseInt(n.id, 16), n.parent ? parseInt(n.parent, 16) : 0, n.versions, n.current]),
    [[1, 0, [1, 3], false], [2, 1, [2], false], [3, 1, [4], true]]);
  assert.equal(nodes[1].name, 'second');
  assert.equal(nodes[0].author, 'ada');
  const { rows } = layoutHistory(nodes, []);
  assert.deepEqual(place(rows), ['1@0,0', '2@1,0', '3@2,1']);
});

test('a node whose parent is not in the answer is drawn as a root', () => {
  const { rows, edges } = layoutHistory([node(2, 1), node(3, 2)]);
  assert.deepEqual(place(rows), ['2@0,0', '3@1,0']);
  assert.equal(edges.length, 1);
});

test('events of places sit on the lane of the node the file was on then', () => {
  const nodes = [{ ...node(1, 0, [1]), files: [{ key: 'd1', version: 1 }] }, node(2, 1, [2])];
  const versions = [{ version: 1, sha256: sha(1), created_at: '2026-01-01T10:00:00Z' }, { version: 2, sha256: sha(2), created_at: '2026-01-03T10:00:00Z' }];
  const events = placeEvents(nodes, versions, [
    { id: 'a', kind: 'placed', at: '2026-01-01T10:00:00Z' }, // the upload itself
    { id: 'b', kind: 'renamed', at: '2026-01-02T10:00:00Z' },
    { id: 'c', kind: 'moved', at: '2026-01-04T10:00:00Z' }
  ], [{ ref: 'x', key: 'd1', version: 1, created_at: '2026-01-02T12:00:00Z' }, { ref: 'gone', key: 'd9', version: 1, created_at: '2026-01-02T12:00:00Z' }]);
  assert.deepEqual(events.map((e) => [e.id, parseInt(e.node, 16), e.own]), [['e-b', 1, true], ['r-x', 1, false], ['e-c', 2, true]]);
  const { rows, edges } = layoutHistory(nodes, versions, events);
  assert.deepEqual(rows.map((r) => `${r.kind}@${r.row},${r.lane}`), ['node@0,0', 'event@1,0', 'event@2,0', 'node@3,0', 'event@4,0']);
  assert.equal(edges.every((e) => e.kind === 'main'), true);
});

test('edge paths', () => {
  const x = (l) => l * 10, y = (r) => r * 100;
  assert.equal(edgePath({ kind: 'main', from: { lane: 0, row: 0 }, to: { lane: 0, row: 2 } }, x, y), 'M 0 0 L 0 200');
  assert.equal(edgePath({ kind: 'branch', from: { lane: 0, row: 0 }, to: { lane: 1, row: 3 } }, x, y), 'M 0 0 C 0 50, 10 50, 10 100 L 10 300');
});
