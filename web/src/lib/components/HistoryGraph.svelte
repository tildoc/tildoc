<script>
  import { pluginText } from '../pluginLabels.js';
  import { tx } from '#lib/i18n/index.js';
  import { canDownload } from '../perms.js';
  // History of a document: the tree of contents it is part of (lib/history.js).
  // A node is one content; this file and the files joined to it are positions
  // on it. The tree is the same from every file; this view adds where the
  // file is and was, and what the caller may do. The SVG is decoration; the
  // list next to it carries names, details and actions.
  // Every row is drawn the same way: name, who is there, then hash, author,
  // date and size. A node this file was on can be selected (shown in the
  // preview or viewer, nothing is changed by that) and made current again.
  import Icon from './Icon.svelte';
  import { layoutHistory, treeOf, edgePath, nodeVariant, nodeSelection, variantLabel } from '../history.js';
  import { size, date, shownVariant } from '../format.js';
  import { goto } from '$app/navigation';
  import { session } from '../state.svelte.js';

  // viewVersion: 0 = current; viewVariant: '' = the default for that version
  // viewNode: a node this file was never on that is shown instead (null: a version of this file)
  let { doc, nodes = [], canWrite = false, viewVersion = $bindable(0), viewVariant = $bindable(''), viewNode = $bindable(null),
    // compact: the tree to select from only (details panel); else with names, actions and the events of places
    compact = false, events = [], onrestore, onpurge, onadopt, onrequest, onpublish, onrename, onusename, onpublishname } = $props();

  // until the tree is loaded, and for a file shared without its space: the
  // tree of this file alone, by the same rule
  const tree = $derived(nodes?.length ? nodes : treeOf(doc.versions, doc.version));
  const ROW = 54, LANE = 16, PAD = 10, R = 5;
  const graph = $derived(layoutHistory(tree, doc.versions, compact ? [] : events));
  const EVENT = {
    placed: (e) => tx('historygraph_event_placed', { path: e.new_path }),
    renamed: (e) => tx('historygraph_event_renamed', { path: e.new_path }),
    moved: (e) => tx('historygraph_event_moved', { path: e.new_path }),
    trashed: (e) => tx('historygraph_event_trashed', { path: e.old_path }),
    restored: (e) => tx('historygraph_event_restored', { path: e.new_path }),
    removed: (e) => tx('historygraph_event_removed', { path: e.old_path })
  };
  const who = (author) => (author ? tx('historygraph_changed_by_x', { author }) : tx('historygraph_author_unknown'));
  const width = $derived(PAD * 2 + (graph.lanes - 1) * LANE);
  const x = (lane) => PAD + lane * LANE;
  const y = (row) => row * ROW + 19; // centre of the title line
  const color = (lane) => `var(--lane-${lane % 4})`;
  const shownVer = $derived(viewVersion || doc.version);
  const shownVar = $derived(shownVariant(doc, viewVersion, viewVariant));
  const isShown = (r) => r.kind !== 'event' && (viewNode ? r.kind === 'node' && r.node.id === viewNode.id : (r.kind === 'variant' ? r.version === shownVer : r.node.versions.includes(shownVer)) && nodeVariant(r) === shownVar);
  // every node the caller may open is selected the same way: one of this
  // file by its version, any other by its reference
  const selectable = (r) => r.kind === 'variant' || !!r.version || (r.node.open && !!r.node.ref);
  function select(r) {
    if (r.kind === 'node' && !r.version) {
      viewNode = r.node;
      viewVersion = 0;
      viewVariant = '';
      return;
    }
    viewNode = null;
    ({ viewVersion, viewVariant } = nodeSelection(doc, r));
  }
  const contentURL = $derived(`/api/v1/documents/${doc.id}/content`);

  // a node is named in place, through this file's version on it: click, type, Enter
  let naming = $state(''); // the node whose name is being typed
  let nameDraft = $state('');
  function startNaming(r) {
    naming = r.node.id;
    nameDraft = r.node.name ?? '';
  }
  function nameKey(e, r) {
    e.stopPropagation(); // the viewer's keys are not meant
    if (e.key === 'Enter') {
      e.preventDefault();
      if (nameDraft.trim() !== (r.node.name ?? '')) onrename?.(r.version, nameDraft.trim());
      naming = '';
    } else if (e.key === 'Escape') {
      e.preventDefault();
      naming = '';
    }
  }
  const focusNow = (el) => {
    el.focus();
    el.select();
  };

  const REQUEST = { open: tx('historygraph_asked'), declined: tx('historygraph_declined') };
  let fullHash = $state(''); // the node whose hash is shown in full
  // the other files that are on a node now; those that moved on are in the tooltip
  const here = (n) => (n.files ?? []).filter((f) => f.current);
  const fileOf = (n) => (n.files ?? []).find((f) => f.readable && f.link_id);
  const title = (r) => {
    const n = r.node;
    if (n.name) return n.name;
    if (r.version) return tx('historygraph_version_x', { version: r.version });
    return fileOf(n)?.name ?? tx('historygraph_changed_elsewhere');
  };
  const fileText = (f) => (f.readable && f.name ? tx('historygraph_x_is_here', { name: f.name }) : f.author ? tx('historygraph_a_file_of_x_is_here', { author: f.author }) : tx('historygraph_another_file_is_here'));
  const fileTip = (f) => (f.readable ? tx('historygraph_x_version_x_since_x', { path: f.path, version: f.version, date: date(f.created_at) }) : tx('historygraph_this_file_is_not_shared_with_you', { date: date(f.created_at) }));
  // always in this order, after the hash: author | date | size | how this file got the content
  const SOURCE = { web: tx('historygraph_web_upload'), api: 'API', webdav: tx('historygraph_webdav'), sftp: 'SFTP', s3: 'S3', rename: tx('common_rename'), copy: tx('common_copy'), restore: tx('historygraph_restore'), editor: tx('historygraph_editor'), office: tx('historygraph_office'), adopt: tx('historygraph_taken_over'), plugin: tx('historygraph_plugin'), drop: tx('historygraph_drop_in') };
  const nodeInfo = (n, v) => [n.author ? tx('historygraph_changed_by_x', { author: n.author }) : tx('historygraph_author_unknown'), date(n.created_at), n.open && n.size !== undefined ? size(n.size) : '', v ? SOURCE[v.source] ?? v.source : ''].filter(Boolean).join(' | ');
  const nodeTip = (r) => {
    const n = r.node;
    const was = (n.files ?? []).length - here(n).length;
    return [n.versions.length ? tx('historygraph_this_file_was_here_as_version_x', { count: n.versions.length, versions: n.versions.join(', ') }) : '',
      was > 0 ? tx('historygraph_x_other_files_were_here', { count: was }) : '',
      n.open ? '' : tx('historygraph_the_content_of_this_change_is_not'),
      (r.data?.facts ?? []).map((f) => pluginText(f.plugin, f.value, f.value)).join(', ')].filter(Boolean).join(' ');
  };
  const variantInfo = (v) => [date(v.created_at), size(v.size), v.engine || tx('historygraph_unknown_program')].join(' | ');
  function variantTip(v) {
    const what = v.description ? pluginText(v.plugin, v.description, '') : '';
    return [variantInfo(v), what, v.meta?.langs].filter(Boolean).join(', ');
  }
  function variantQuery(r) {
    const q = new URLSearchParams();
    if (r.version !== doc.version) q.set('version', String(r.version));
    q.set('variant', nodeVariant(r));
    return q;
  }
</script>

<div class="hist" style:--row="{ROW}px">
  <svg class="graph" width={width} height={graph.rows.length * ROW} aria-hidden="true">
    {#each graph.edges as e, i (i)}
      <path d={edgePath(e, x, y)} class="edge" style:stroke={color(e.to.lane)} />
    {/each}
    {#each graph.rows as r (r.id)}
      {#if isShown(r)}<circle cx={x(r.lane)} cy={y(r.row)} r={R + 3.5} class="ring" style:stroke={color(r.lane)} />{/if}
      {#if r.kind === 'event'}
        <circle cx={x(r.lane)} cy={y(r.row)} r={R - 2} class="event" style:stroke={color(r.lane)} />
      {:else if r.kind === 'variant'}
        <circle cx={x(r.lane)} cy={y(r.row)} r={R} class="variant" class:search={r.data.search_text && r.version === doc.version} style:stroke={color(r.lane)} />
      {:else}
        <circle cx={x(r.lane)} cy={y(r.row)} r={R} class="node" class:closed={!r.node.open} class:elsewhere={!r.version}
          style:stroke={color(r.lane)} style:fill={r.version ? color(r.lane) : null} />
      {/if}
    {/each}
  </svg>

  <ol class="rows" style:padding-left="{width + 6}px" aria-label={tx('historygraph_history_versions_and_their_variants_oldest')}>
    {#each graph.rows as r (r.id)}
      <li class={r.kind} class:shown={isShown(r)} class:current={r.kind === 'node' && r.node.current}>
        {#if r.kind === 'event' && r.own}
          {@const e = r.data}
          <div class="title">
            <span class="vname">{EVENT[e.kind]?.(e) ?? e.kind}</span>
            <span class="acts">{#if e.mine && e.kind === 'renamed'}<button class="small ghost" onclick={() => onpublishname?.(e)} title={tx('historygraph_share_this_name')}>{tx('historygraph_share')}</button>{/if}</span>
          </div>
          <span class="meta">{[who(e.actor), date(e.at)].join(' | ')}</span>
        {:else if r.kind === 'event'}
          {@const c = r.data}
          <div class="title">
            <span class="vname" title={c.readable ? c.path : ''}>{c.new_name ? tx('historygraph_renamed_to_x', { name: c.new_name }) : tx('historygraph_renamed_elsewhere')}</span>
            {#if c.published && !c.readable}<span class="pill">{tx('historygraph_shared_with_your_space')}</span>{:else if !c.new_name && REQUEST[c.request]}<span class="pill">{REQUEST[c.request]}</span>{/if}
            <span class="acts">
              {#if c.new_name && canWrite && c.new_name !== doc.name}<button class="small ghost" onclick={() => onusename?.(c)} title={tx('historygraph_give_this_file_the_same_name')}>{tx('historygraph_use_this_name')}</button>
              {:else if !c.new_name && c.request !== 'open'}<button class="small ghost" onclick={() => onrequest?.(c)} title={tx('historygraph_ask_the_author_to_share_this')}>{tx('historygraph_ask_for_it')}</button>{/if}
            </span>
          </div>
          <span class="meta">{[who(c.author), date(c.created_at)].join(' | ')}</span>
        {:else if r.kind === 'variant'}
          {@const vx = r.data}
          <button class="pick" aria-pressed={isShown(r)} onclick={() => select(r)} aria-label={tx('historygraph_show_variant', { variant: variantLabel(r.variant), version: r.version })}></button>
          <div class="title">
            <span class="vname">{variantLabel(r.variant)}</span>
            {#if vx.search_text && r.version === doc.version}<span class="pill search">{tx('historygraph_used_for_search')}</span>{/if}
            <span class="acts">
              {#if canDownload(doc)}<a class="btn small ghost" href={`${contentURL}?${variantQuery(r)}`} download
                title={tx('historygraph_download_this_variant')} aria-label={tx('historygraph_download_variant', { variant: variantLabel(r.variant), version: r.version })}><Icon name="download" size={14} /></a>{/if}
            </span>
          </div>
          <span class="meta" title={variantTip(vx)}>{variantInfo(vx)}</span>
        {:else}
          {@const n = r.node}
          {@const v = r.data}
          {@const f = fileOf(n)}
          {#if selectable(r)}<button class="pick" aria-pressed={isShown(r)} onclick={() => select(r)} aria-label={r.version ? tx('historygraph_show_version', { version: r.version }) : tx('historygraph_show_this_content_x', { hash: n.id.slice(0, 8) })}></button>{/if}
          <div class="title">
            {#if naming === n.id}
              <input class="vinput" maxlength="120" bind:value={nameDraft} use:focusNow onkeydown={(e) => nameKey(e, r)} onblur={() => (naming = '')}
                placeholder={tx('historygraph_version_x', { version: r.version })} aria-label={tx('historygraph_name_of_version_x', { version: r.version })} />
            {:else if r.version && canWrite && !compact}
              <button class="vtitle" onclick={() => startNaming(r)} title={tx('historygraph_click_to_name_this_version')}><strong>{title(r)}</strong></button>
            {:else}
              <strong>{title(r)}</strong>
            {/if}
            {#if n.name && r.version && naming !== n.id}<span class="rel">{tx('historygraph_version_x', { version: r.version })}</span>{/if}
            {#if n.current}<span class="pill here">{tx('historygraph_this_file_is_here')}</span>{/if}
            {#each here(n).slice(0, 2) as h (h.key + ':' + h.version)}
              {#if h.readable && h.link_id}<button class="link rel held" title={fileTip(h)} onclick={() => goto(`/f/${h.folder_id}?sel=${h.link_id}`)}>{fileText(h)}</button>
              {:else}<span class="rel held" title={fileTip(h)}>{fileText(h)}</span>{/if}
            {/each}
            {#if here(n).length > 2}<span class="rel">{tx('historygraph_and_x_more_files', { count: here(n).length - 2 })}</span>{/if}
            {#if n.published}<span class="pill">{tx('historygraph_shared_with_your_space')}</span>{:else if !n.open && REQUEST[n.request]}<span class="pill">{REQUEST[n.request]}</span>{/if}
            {#if !compact}<span class="acts">
              {#if v}
                {#if v.version > 1 && v.created_by === session.user?.username}<button class="small ghost" onclick={() => onpublish?.(v.version)} title={tx('historygraph_choose_the_spaces_that_see_this')}>{tx('historygraph_share')}</button>{/if}
                {#if !n.current && canWrite}<button class="small ghost" onclick={() => onrestore?.(v.version)} title={tx('historygraph_make_this_content_current')}>{tx('historygraph_make_current')}</button>{/if}
                {#if v.version !== doc.version && doc.caps?.includes('purge')}<button class="small ghost" onclick={() => onpurge?.(v.version)} title={tx('historygraph_delete_this_version_for_good')} aria-label={tx('historygraph_delete_version', { version: v.version })}><Icon name="trash" size={14} /></button>{/if}
                {#if canDownload(doc)}<a class="btn small ghost" href={`${contentURL}?version=${v.version}`} download title={tx('historygraph_download_version', { version: v.version })} aria-label={tx('historygraph_download_version', { version: v.version })}><Icon name="download" size={14} /></a>{/if}
              {:else if n.open && n.ref}
                {#if canWrite}<button class="small ghost" onclick={() => onadopt?.(n)} title={tx('historygraph_make_this_content_current')}>{tx('historygraph_make_current')}</button>{/if}
                {#if f}<button class="small ghost" onclick={() => goto(`/f/${f.folder_id}?sel=${f.link_id}`)} title={tx('historygraph_show_this_file_in_its_folder')} aria-label={tx('historygraph_show_this_file_in_its_folder')}><Icon name="link" size={14} /></button>{/if}
                <a class="btn small ghost" href={`/api/v1/documents/${doc.id}/changes/${n.ref}/content`} download title={tx('historygraph_download_this_change')} aria-label={tx('historygraph_download_this_change')}><Icon name="download" size={14} /></a>
              {:else if n.ref && n.request !== 'open'}
                <button class="small ghost" onclick={() => onrequest?.(n)} title={tx('historygraph_ask_the_author_to_share_this')}>{tx('historygraph_ask_for_it')}</button>
              {/if}
            </span>{/if}
          </div>
          <span class="meta" title={nodeTip(r)}>
            <button class="hash" onclick={() => (fullHash = fullHash === n.id ? '' : n.id)} aria-expanded={fullHash === n.id}
              title={fullHash === n.id ? tx('historygraph_show_the_short_hash') : tx('historygraph_show_the_full_hash')}>{fullHash === n.id ? n.id : n.id.slice(0, 8)}</button>
            {#if fullHash !== n.id}{nodeInfo(n, v)}{/if}
          </span>
        {/if}
      </li>
    {/each}
  </ol>
</div>

<style>
  .hist {
    position: relative;
    min-width: 0;
    --lane-0: var(--accent);
    --lane-1: var(--manila);
    --lane-2: var(--ok);
    --lane-3: var(--ink-2);
  }
  .graph { position: absolute; left: 0; top: 0; overflow: visible; }
  .edge { fill: none; stroke-width: 2; stroke-linecap: round; }
  .ring { fill: none; stroke-width: 2; }
  .variant { fill: var(--surface); stroke-width: 2.5; }
  .variant.search { fill: var(--highlight); }
  .node { stroke-width: 2.5; }
  .event { fill: var(--surface); stroke-width: 2; }
  .node.elsewhere { fill: var(--surface); }
  .node.closed { stroke-dasharray: 3 2; }
  .pill.here { background: var(--accent-soft); color: var(--accent-ink); border-color: transparent; }
  .rows { list-style: none; margin: 0; padding: 0; }
  .rows li { position: relative; height: var(--row); display: flex; flex-direction: column; justify-content: flex-start; padding-top: 8px; min-width: 0; border-radius: var(--r-control); }
  .rows li:hover { background: var(--surface-2); }
  .rows li.shown { background: var(--accent-soft); }
  /* the whole row selects; texts let clicks through, actions stay on top */
  .pick { position: absolute; inset: 0 0 0 -8px; width: auto; min-height: 0; border: 0; border-radius: var(--r-control); background: none; padding: 0; cursor: pointer; }
  .pick:hover:not(:disabled) { background: none; }
  .pick:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; }
  .title, .meta { pointer-events: none; position: relative; }
  .acts { pointer-events: auto; position: relative; z-index: 1; }
  .title { display: flex; align-items: center; gap: 6px; min-width: 0; height: 22px; }
  .title strong, .vname { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .vname { font-weight: 600; color: var(--ink-2); }
  .vtitle { all: unset; cursor: text; pointer-events: auto; position: relative; z-index: 1; min-width: 0; display: inline-flex; border-radius: 3px; }
  .vtitle:hover strong { text-decoration: underline dotted; }
  .vtitle:focus-visible { outline: 2px solid var(--accent); outline-offset: 1px; }
  .vinput { pointer-events: auto; position: relative; z-index: 1; height: 22px; min-height: 0; padding: 0 4px; font: inherit; font-weight: 600; width: min(100%, 220px); }
  .acts { margin-left: auto; display: inline-flex; gap: 2px; flex: none; }
  .acts .btn, .acts button { min-height: 24px; padding: 0 6px; }
  .meta { color: var(--ink-2); font-size: var(--t-sm); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; padding-right: 4px; }
  .hash { all: unset; pointer-events: auto; position: relative; z-index: 1; cursor: pointer; font-family: var(--mono, ui-monospace, monospace); font-size: 0.92em; color: var(--ink); background: var(--surface-2); border-radius: 3px; padding: 0 4px; margin-right: 4px; user-select: all; }
  .hash:hover { text-decoration: underline dotted; }
  .hash:focus-visible { outline: 2px solid var(--accent); outline-offset: 1px; }
  .rel { color: var(--ink-2); font-size: var(--t-sm); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
  .pill.search { background: var(--highlight); color: #1d2a35; border-color: transparent; }
</style>
