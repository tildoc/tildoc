<script>
  import { pluginText } from '../pluginLabels.js';
  import { tx } from '#lib/i18n/index.js';
  import { canDownload } from '../perms.js';
  // History of a document as one graph: versions on the main line, derived
  // variants branching off diagonally, joins where a version continues from a
  // variant or restores an older version. Layout: lib/history.js. The SVG is
  // decoration; the list next to it carries names, details and actions.
  // Every node of this document is selectable: selecting shows it (version +
  // variant) in the preview or viewer; only the shown node is marked.
  // Changes other documents made of this content are shown as branches: that
  // they exist, who made them and when for everyone; the file and the action
  // to take one over only with rights on that document.
  import Icon from './Icon.svelte';
  import { layoutHistory, edgePath, nodeVariant, nodeSelection, nodeName, variantLabel } from '../history.js';
  import { size, date, shownVariant } from '../format.js';
  import { goto } from '$app/navigation';
  import { session } from '../state.svelte.js';

  // viewVersion: 0 = current; viewVariant: '' = the default for that version
  let { doc, changes = [], held = [], joins = [], events = [], onusename, canWrite = false, viewVersion = $bindable(0), viewVariant = $bindable(''), onrestore, onpurge, onadopt, onrequest, onpublish, onpublishname, onview, onrename } = $props();
  // the content of a change can be had: rights on its document, or its author shared it
  const open = (c) => c.readable || c.published;
  // other files that hold a version's content as it is: where this file meets them
  const heldAt = $derived.by(() => {
    const m = new Map();
    for (const h of held ?? []) m.set(h.version, [...(m.get(h.version) ?? []), h]);
    return m;
  });
  const heldText = (h) => {
    if (h.readable && h.name) return h.earlier ? tx('historygraph_continues_x', { name: h.name }) : tx('historygraph_same_content_as_x', { name: h.name });
    if (h.author) return h.earlier ? tx('historygraph_continues_a_file_of_x', { author: h.author }) : tx('historygraph_same_content_as_a_file_of_x', { author: h.author });
    return h.earlier ? tx('historygraph_continues_a_file_elsewhere') : tx('historygraph_same_content_as_a_file_elsewhere');
  };
  const heldTip = (h) => (h.readable ? tx('historygraph_x_version_x_since_x', { path: h.path, version: h.their_version, date: date(h.created_at) }) : tx('historygraph_this_file_is_not_shared_with_you', { date: date(h.created_at) }));
  // a version's name is edited in place: click, type, Enter
  let naming = $state(0); // the version whose name is being typed
  let nameDraft = $state('');
  function startNaming(v) {
    naming = v.version;
    nameDraft = v.name ?? '';
  }
  function nameKey(e, v) {
    e.stopPropagation(); // the viewer's keys are not meant
    if (e.key === 'Enter') {
      e.preventDefault();
      if (nameDraft.trim() !== (v.name ?? '')) onrename?.(v.version, nameDraft.trim());
      naming = 0;
    } else if (e.key === 'Escape') {
      e.preventDefault();
      naming = 0;
    }
  }
  const focusNow = (el) => {
    el.focus();
    el.select();
  };
  const REQUEST = { open: tx('historygraph_asked'), declined: tx('historygraph_declined') };

  const ROW = 54, LANE = 16, PAD = 10, R = 5;
  const graph = $derived(layoutHistory(doc.versions, changes, events, joins));
  const EVENT = {
    placed: (e) => tx('historygraph_event_placed', { path: e.new_path }),
    renamed: (e) => tx('historygraph_event_renamed', { path: e.new_path }),
    moved: (e) => tx('historygraph_event_moved', { path: e.new_path }),
    trashed: (e) => tx('historygraph_event_trashed', { path: e.old_path }),
    restored: (e) => tx('historygraph_event_restored', { path: e.new_path }),
    removed: (e) => tx('historygraph_event_removed', { path: e.old_path })
  };
  const eventText = (e) => EVENT[e.kind]?.(e) ?? e.kind;
  const changeTitle = (c) => {
    if (c.kind === 'name') return c.new_name ? tx('historygraph_renamed_to_x', { name: c.new_name }) : tx('historygraph_renamed_elsewhere');
    if (c.readable && c.name) return c.label ? tx('historygraph_x_named_x', { name: c.name, label: c.label }) : c.name;
    return tx('historygraph_changed_elsewhere');
  };
  const width = $derived(PAD * 2 + (graph.lanes - 1) * LANE);
  const x = (lane) => PAD + lane * LANE;
  const y = (row) => row * ROW + 19; // centre of the title line
  const color = (lane) => `var(--lane-${lane % 4})`;
  const shownVer = $derived(viewVersion || doc.version);
  const shownVar = $derived(shownVariant(doc, viewVersion, viewVariant));
  const isShown = (r) => (r.kind === 'version' || r.kind === 'variant') && r.version === shownVer && nodeVariant(r) === shownVar;

  function select(r) {
    ({ viewVersion, viewVariant } = nodeSelection(doc, r));
  }
  const contentURL = $derived(`/api/v1/documents/${doc.id}/content`);

  const factsText = (facts) => (facts ?? []).map((f) => pluginText(f.plugin, f.value, f.value)).join(', ');

  function relation(v) {
    if (v.restored_from) return tx('historygraph_restored_from_version_x', { restored_from: v.restored_from });
    const c = v.continued_from;
    if (!c) return '';
    return c.variant ? tx('historygraph_continued_from_x_of_version_x', { variant: variantLabel(c.variant), version: c.version }) : tx('historygraph_same_content_as_version_x', { version: c.version });
  }

  // Row metadata, always in this order: date | size | where it came from
  // (upload channel of a version, program and version that made a variant).
  // Further details go into the tooltip.
  const SOURCE = { web: tx('historygraph_web_upload'), api: 'API', webdav: tx('historygraph_webdav'), sftp: 'SFTP', s3: 'S3', rename: tx('common_rename'), copy: tx('common_copy'), restore: tx('historygraph_restore'), editor: tx('historygraph_editor'), office: tx('historygraph_office'), adopt: tx('historygraph_taken_over'), plugin: tx('historygraph_plugin'), drop: tx('historygraph_drop_in') };
  const changeInfo = (c) => [date(c.created_at), c.kind !== 'name' && open(c) ? size(c.size) : ''].filter(Boolean).join(' | ');
  const versionInfo = (v) => [date(v.created_at), size(v.size), SOURCE[v.source] ?? v.source].join(' | ');
  const variantInfo = (x) => [date(x.created_at), size(x.size), x.engine || tx('historygraph_unknown_program')].join(' | ');

  function versionTip(v) {
    return [versionInfo(v), v.created_by ? `by ${v.created_by}` : '', factsText(v.facts)].filter(Boolean).join(', ');
  }
  function variantTip(x) {
    const what = x.description ? pluginText(x.plugin, x.description, '') : '';
    return [variantInfo(x), what, x.meta?.langs].filter(Boolean).join(', ');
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
      <path d={edgePath(e, x, y)} class="edge {e.kind}"
        style:stroke={color(e.kind === 'branch' ? e.to.lane : e.kind === 'merge' ? e.from.lane : e.kind === 'restore' ? e.via : 0)} />
    {/each}
    {#each graph.rows as r (r.id)}
      {#if isShown(r)}<circle cx={x(r.lane)} cy={y(r.row)} r={R + 3.5} class="ring" style:stroke={color(r.lane)} />{/if}
      {#if r.kind === 'version'}
        <circle cx={x(r.lane)} cy={y(r.row)} r={R} style:fill={color(0)} style:stroke={color(0)} />
      {:else if r.kind === 'event'}
        <circle cx={x(0)} cy={y(r.row)} r={R - 2} class="event" style:stroke={color(0)} />
      {:else if r.kind === 'change'}
        <circle cx={x(r.lane)} cy={y(r.row)} r={r.data.kind === 'name' ? R - 2 : R} class="change" class:closed={!open(r.data)}
          style:stroke={color(r.lane)} style:fill={open(r.data) ? color(r.lane) : null} />
      {:else}
        <circle cx={x(r.lane)} cy={y(r.row)} r={R} class="variant" class:search={r.data.search_text && r.version === doc.version}
          style:stroke={color(r.lane)} />
      {/if}
    {/each}
  </svg>

  <ol class="rows" style:padding-left="{width + 6}px" aria-label={tx('historygraph_history_versions_and_their_variants_oldest')}>
    {#each graph.rows as r (r.id)}
      <li class={r.kind} class:shown={isShown(r)}>
        {#if r.kind === 'event'}
          {@const e = r.data}
          <div class="title">
            <span class="vname">{eventText(e)}</span>
            <span class="acts">{#if e.mine && e.kind === 'renamed'}<button class="small ghost" onclick={() => onpublishname?.(e)} title={tx('historygraph_share_this_name')}>{tx('historygraph_share')}</button>{/if}</span>
          </div>
          <span class="meta">{[date(e.at), e.actor ? tx('historygraph_changed_by_x', { author: e.actor }) : ''].filter(Boolean).join(' | ')}</span>
        {:else if r.kind === 'change'}
          {@const c = r.data}
          <div class="title">
            <strong title={c.readable ? c.path : tx('historygraph_the_content_of_this_change_is_not')}>{changeTitle(c)}</strong>
            {#if c.author}<span class="rel">{tx('historygraph_changed_by_x', { author: c.author })}</span>{/if}
            {#if c.published && !c.readable}<span class="pill">{tx('historygraph_shared_with_your_space')}</span>{:else if !open(c) && REQUEST[c.request]}<span class="pill">{REQUEST[c.request]}</span>{/if}
            <span class="acts">
              {#if c.kind === 'name'}
                {#if c.new_name && canWrite && c.new_name !== doc.name}<button class="small ghost" onclick={() => onusename?.(c)} title={tx('historygraph_give_this_file_the_same_name')}>{tx('historygraph_use_this_name')}</button>
                {:else if !c.new_name && c.request !== 'open'}<button class="small ghost" onclick={() => onrequest?.(c)} title={tx('historygraph_ask_the_author_to_share_this')}>{tx('historygraph_ask_for_it')}</button>{/if}
              {:else if open(c)}
                <button class="small ghost" onclick={() => onview?.(c)} title={tx('historygraph_look_at_this_version_read_only')} aria-label={tx('historygraph_look_at_this_version_read_only')}><Icon name="open" size={14} /></button>
                {#if canWrite}<button class="small ghost" onclick={() => onadopt?.(c)} title={tx('historygraph_take_this_change_over_as_a_new')}>{tx('historygraph_take_over')}</button>{/if}
                {#if c.link_id}<button class="small ghost" onclick={() => goto(`/f/${c.folder_id}?sel=${c.link_id}`)} title={tx('historygraph_show_this_file_in_its_folder')} aria-label={tx('historygraph_show_this_file_in_its_folder')}><Icon name="link" size={14} /></button>{/if}
                <a class="btn small ghost" href={`/api/v1/documents/${doc.id}/changes/${c.ref}/content`} download title={tx('historygraph_download_this_change')} aria-label={tx('historygraph_download_this_change')}><Icon name="download" size={14} /></a>
              {:else if c.request !== 'open'}
                <button class="small ghost" onclick={() => onrequest?.(c)} title={tx('historygraph_ask_the_author_to_share_this')}>{tx('historygraph_ask_for_it')}</button>
              {/if}
            </span>
          </div>
          <span class="meta" title={open(c) ? '' : tx('historygraph_the_content_of_this_change_is_not')}>{changeInfo(c)}</span>
        {:else}
        <button class="pick" aria-pressed={isShown(r)} onclick={() => select(r)}
          aria-label={r.kind === 'version' ? tx('historygraph_show_version', { version: r.version }) : tx('historygraph_show_variant', { variant: variantLabel(r.variant), version: r.version })}></button>
        {#if r.kind === 'version'}
          {@const v = r.data}
          <div class="title">
            {#if naming === v.version}
              <input class="vinput" maxlength="120" bind:value={nameDraft} use:focusNow onkeydown={(e) => nameKey(e, v)} onblur={() => (naming = 0)}
                placeholder={tx('historygraph_version_x', { version: v.version })} aria-label={tx('historygraph_name_of_version_x', { version: v.version })} />
            {:else if canWrite}
              <button class="vtitle" onclick={() => startNaming(v)} title={tx('historygraph_click_to_name_this_version')}><strong>{v.name || tx('historygraph_version_x', { version: v.version })}</strong></button>
            {:else}
              <strong>{v.name || tx('historygraph_version_x', { version: v.version })}</strong>
            {/if}
            {#if v.name && naming !== v.version}<span class="rel">{tx('historygraph_version_x', { version: v.version })}</span>{/if}
            {#if relation(v)}<span class="rel">{relation(v)}</span>{/if}
            {#each (heldAt.get(v.version) ?? []).slice(0, 2) as h (h.key)}
              {#if h.readable && h.link_id}<button class="link rel held" title={heldTip(h)} onclick={() => goto(`/f/${h.folder_id}?sel=${h.link_id}`)}>{heldText(h)}</button>
              {:else}<span class="rel held" title={heldTip(h)}>{heldText(h)}</span>{/if}
            {/each}
            {#if (heldAt.get(v.version)?.length ?? 0) > 2}<span class="rel">{tx('historygraph_and_x_more_files', { count: heldAt.get(v.version).length - 2 })}</span>{/if}
            <span class="acts">
              {#if v.version > 1 && v.created_by === session.user?.username}<button class="small ghost" onclick={() => onpublish?.(v.version)} title={tx('historygraph_choose_the_spaces_that_see_this')}>{tx('historygraph_share')}</button>{/if}
              {#if v.version !== doc.version && canWrite}<button class="small ghost" onclick={() => onrestore?.(v.version)}>{tx('historygraph_restore')}</button>{/if}
              {#if v.version !== doc.version && doc.caps?.includes('purge')}<button class="small ghost" onclick={() => onpurge?.(v.version)} title={tx('historygraph_delete_this_version_for_good')} aria-label={tx('historygraph_delete_version', { version: v.version })}><Icon name="trash" size={14} /></button>{/if}
              {#if canDownload(doc)}<a class="btn small ghost" href={`${contentURL}?version=${v.version}`} download title={tx('historygraph_download_version', { version: v.version })} aria-label={tx('historygraph_download_version', { version: v.version })}><Icon name="download" size={14} /></a>{/if}
            </span>
          </div>
          <span class="meta" title={versionTip(v)}>{versionInfo(v)}</span>
        {:else}
          {@const vx = r.data}
          <div class="title">
            <span class="vname">{variantLabel(r.variant)}</span>
            {#if vx.search_text && r.version === doc.version}<span class="pill search">{tx('historygraph_used_for_search')}</span>{/if}
            <span class="acts">
              {#if canDownload(doc)}<a class="btn small ghost" href={`${contentURL}?${variantQuery(r)}`} download
                title={tx('historygraph_download_this_variant')} aria-label={tx('historygraph_download_variant', { variant: variantLabel(r.variant), version: r.version })}><Icon name="download" size={14} /></a>{/if}
            </span>
          </div>
          <span class="meta" title={variantTip(vx)}>{variantInfo(vx)}</span>
        {/if}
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
  .edge.restore { stroke-dasharray: 4 4; }
  .ring { fill: none; stroke-width: 2; }
  .variant { fill: var(--surface); stroke-width: 2.5; }
  .variant.search { fill: var(--highlight); }
  .change { stroke-width: 2.5; }
  .event { fill: var(--surface); stroke-width: 2; }
  .change.closed { fill: var(--surface); stroke-dasharray: 3 2; }
  .rows li.change .title strong { font-weight: 600; }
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
  .rel { color: var(--ink-2); font-size: var(--t-sm); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
  .pill.search { background: var(--highlight); color: #1d2a35; border-color: transparent; }
</style>
