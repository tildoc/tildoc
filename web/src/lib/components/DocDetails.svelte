<script>
  import { untrack } from 'svelte';
  import { pluginText } from '../pluginLabels.js';
  import { askConfirm, askText } from '#lib/dialogs.svelte.js';
  import { tx } from '#lib/i18n/index.js';
  // Details, versions, links and extracted text of one document. Shared by the
  // peek panel and the viewer's info drawer.
  import Icon from './Icon.svelte';
  import TagEditor from './TagEditor.svelte';
  import CollectionPicker from './CollectionPicker.svelte';
  import HistoryGraph from './HistoryGraph.svelte';
  import Modal from './Modal.svelte';
  import { placeEvents, treeOf } from '../history.js';
  import PublishDialog from './PublishDialog.svelte';
  import CompareDialog from './CompareDialog.svelte';
  import PdfInfo from './PdfInfo.svelte';
  import { pdfInfo } from '../viewer/pdfinfo.svelte.js';
  import { get, post, del, patch, api } from '../api.js';
  import { toast, errorToast, session, refreshCollections } from '../state.svelte.js';
  import { size, date, shortType, statusLabel } from '../format.js';
  import { goto } from '$app/navigation';
  import { watchLive } from '../events.svelte.js';
  import { seenHistory } from '../historyNews.svelte.js';

  // viewVersion (0 = current) + viewVariant ('' = default) select what is shown
  // viewNode: a content of another file in the history that is shown instead (null: none)
  let { doc, file, viewVersion = $bindable(0), viewVariant = $bindable(''), viewNode = $bindable(null), onchanged, compact = false } = $props();
  let picking = $state(false);
  let local = $state(null); // document after a tag change (until the parent reloads)
  let shown = $derived(local && local.id === doc.id ? local : doc);

  $effect(() => {
    doc;
    local = null;
  });

  async function collect(c) {
    picking = false;
    try {
      await post(`/collections/${c.id}/items`, { document_ids: [doc.id] });
      await refreshCollections();
      toast(tx('docdetails_added_to_x', { collection: c.name }), 'success');
      onchanged?.();
    } catch (e) {
      errorToast(e);
    }
  }
  let tab = $state('details');
  $effect(() => {
    doc?.id; // the next document may not be a PDF
    untrack(() => {
      if (tab === 'pdf') tab = 'details';
    });
  });
  let text = $state(null);
  let versionInput = $state();

  // what other documents made of this content; the parent reloads doc on
  // live events, which asks again
  let nodes = $state([]); // the tree of contents this file is part of
  let renames = $state([]); // new names of the files joined to it
  let truncated = $state(false); // the tree is larger than one answer holds
  let widelyHeld = $state(0); // > 0: so many places hold this content that it joins nothing
  let events = $state([]); // what happened to this document's own places
  $effect(() => {
    const id = doc?.id;
    doc?.versions;
    doc?.links;
    if (!id) return;
    get(`/documents/${id}/changes`)
      .then((g) => {
        if (doc?.id === id) ({ nodes, renames, truncated, widely_held: widelyHeld } = g);
      })
      .catch(() => {
        nodes = [];
        renames = [];
      });
    get(`/documents/${id}/events`)
      .then((l) => {
        if (doc?.id === id) events = l;
      })
      .catch(() => (events = []));
  });
  $effect(() => {
    doc?.id;
    untrack(() => {
      nodes = [];
      renames = [];
      events = [];
      widelyHeld = 0;
    });
  });
  // a rename elsewhere is applied by hand: this file gets the same name
  async function useName(c) {
    const link = file?.link_id ?? doc.links[0]?.id;
    if (!link) return;
    try {
      await patch(`/files/${link}`, { name: c.new_name });
      toast(tx('docdetails_renamed_to_x', { name: c.new_name }), 'success');
      onchanged?.();
    } catch (e) {
      errorToast(e);
    }
  }

  // a place is renamed where it is listed: also the place of another file with the same content
  async function renamePlace(l) {
    const old = l.path.slice(l.path.lastIndexOf('/') + 1);
    const name = await askText({ title: tx('docdetails_rename_this_place'), label: tx('docdetails_new_name_of_x', { name: old }), value: old, confirm: tx('common_rename') });
    if (!name || name === old) return;
    try {
      await patch(`/files/${l.id}`, { name });
      toast(tx('docdetails_renamed_to_x', { name }), 'success');
      onchanged?.();
    } catch (e) {
      errorToast(e);
    }
  }
  // looking at the history: what is there now is seen (the marker in file lists goes)
  $effect(() => {
    nodes.length;
    if (tab === 'history' && doc?.id) untrack(() => seenHistory(doc.id));
  });
  let publishing = $state(0); // the version whose publication is being chosen
  let publishingName = $state(null); // the rename whose publication is being chosen
  let comparing = $state(null); // the text change being compared before it is taken over
  const reloadChanges = () => get(`/documents/${doc.id}/changes`).then((g) => ({ nodes, renames, truncated } = g)).catch(() => {});
  // a change published, taken back or made elsewhere arrives by itself: the
  // document itself is unchanged then, so its reload would not ask again
  watchLive((ev) => ev.type === 'space' && !!doc && ev.documents?.includes(doc.id), reloadChanges);
  // text is compared first; other content is taken over as it is
  const comparable = (c) => doc.mime?.startsWith('text/') && doc.size <= 2 << 20 && c.size <= 2 << 20;
  async function request(c) {
    try {
      await post(`/documents/${doc.id}/changes/${c.ref}/request`);
      toast(tx('docdetails_asked_the_author_to_share_the'), 'success');
      reloadChanges();
    } catch (e) {
      errorToast(e);
    }
  }
  async function adopt(c, compared = false) {
    if (!compared && comparable(c)) {
      comparing = c;
      return;
    }
    comparing = null;
    try {
      await post(`/documents/${doc.id}/changes/${c.ref}/adopt`);
      toast(tx('docdetails_took_the_change_over_as_the_current'), 'success');
      viewVersion = 0;
      viewVariant = '';
      viewNode = null;
      onchanged?.();
    } catch (e) {
      errorToast(e);
    }
  }

  $effect(() => {
    doc?.id;
    doc?.version;
    text = null;
  });

  $effect(() => {
    if (tab === 'text' && text === null && doc?.has_text) {
      get(`/documents/${doc.id}/text`).then((r) => (text = r.text)).catch(() => (text = ''));
    }
  });

  const spaceName = (id) => session.spaces.find((s) => s.id === id)?.name ?? '';
  const canWrite = $derived(!!session.spaces.find((s) => s.id === doc.space_id)?.caps?.includes('write'));
  const canTag = $derived(!!session.spaces.find((s) => s.id === doc.space_id)?.caps?.includes('tag'));

  async function reprocess() {
    try {
      await post(`/documents/${doc.id}/reprocess`);
      toast(tx('docdetails_text_extraction_queued'));
      onchanged?.();
    } catch (e) {
      errorToast(e);
    }
  }

  async function newVersion(e) {
    const f = e.target.files[0];
    e.target.value = '';
    if (!f) return;
    try {
      await api('POST', `/documents/${doc.id}/versions`, f);
      toast(tx('docdetails_uploaded_a_new_version_every_link'), 'success');
      viewVersion = 0;
      viewVariant = '';
      viewNode = null;
      onchanged?.();
    } catch (err) {
      errorToast(err);
    }
  }

  async function purgeVersion(v) {
    if (!(await askConfirm({ title: tx('dialog_confirm_title'), message: tx('docdetails_delete_version_x_for_good_it', { version: v }), confirm: tx('common_delete'), danger: true }))) return;
    try {
      await del(`/documents/${doc.id}/versions/${v}`);
      viewVersion = 0;
      onchanged?.();
    } catch (e) {
      errorToast(e);
    }
  }
  async function restore(v) {
    try {
      await post(`/documents/${doc.id}/versions/${v}/restore`);
      toast(tx('docdetails_restored_version_x_as_the_current', { version: v }), 'success');
      viewVersion = 0;
      viewVariant = '';
      viewNode = null;
      onchanged?.();
    } catch (e) {
      errorToast(e);
    }
  }

  async function renameVersion(v, name) {
    try {
      await patch(`/documents/${doc.id}/versions/${v}`, { name });
      onchanged?.();
    } catch (e) {
      errorToast(e);
    }
  }

  let overlay = $state(false); // history and places, in one wide view
  // going to a place leaves it
  const visit = (folder, link) => {
    overlay = false;
    goto(`/f/${folder}?sel=${link}`);
  };
  // the events of places, each at the node its file was on then
  const treeEvents = $derived(placeEvents(nodes.length ? nodes : treeOf(doc.versions, doc.version), doc.versions, events, renames));
  // the node that is shown: what the right side of the overlay is about
  const shownNode = $derived(viewNode ?? (nodes.length ? nodes : treeOf(doc.versions, doc.version)).find((n) => n.versions.includes(viewVersion || doc.version)) ?? null);
  const nameGiver = (n, nm) => {
    if (!nm.key) return tx('docdetails_name_by_this_file', { version: nm.version });
    const f = (n.files ?? []).find((x) => x.key === nm.key && x.version === nm.version);
    return f?.readable && f.name ? tx('docdetails_name_by_x', { name: f.name, version: nm.version }) : f?.author ? tx('docdetails_a_file_of_x', { author: f.author }) : tx('docdetails_a_file_elsewhere');
  };
  const placeCount = $derived(doc.links.length + (doc.same_content?.length ?? 0));
  const tabs = $derived([
    ['details', tx('common_details')],
    ['history', doc.versions.length > 1 ? tx('docdetails_history_x', { number: doc.versions.length }) : tx('docdetails_history')],
    ['text', tx('docdetails_text')],
    ...(pdfInfo.current || tab === 'pdf' ? [['pdf', tx('pdfinfo_tab')]] : [])
  ]);
</script>

<div class="details" class:compact>
  <div class="tabs" role="tablist">
    {#each tabs as [k, l] (k)}
      <button role="tab" aria-selected={tab === k} class:active={tab === k} onclick={() => (tab = k)}>{l}</button>
    {/each}
  </div>

  <div class="body">
    {#if tab === 'details'}
      <div class="org">
        <span class="lbl">{tx('admin_tags')}</span>
        <TagEditor doc={shown} canWrite={canTag} onchange={(d) => { local = d; onchanged?.(); }} />
        <span class="lbl">{tx('docdetails_collections')}</span>
        <div class="colls">
          {#each shown.collections as c (c.id)}<a class="pill" href={`/c/${c.id}`}><Icon name="collection" size={13} /> {c.name}</a>{/each}
          <button class="small ghost" onclick={() => (picking = true)}><Icon name="plus" size={14} /> {tx('common_add_to_collection')}</button>
        </div>
      </div>
      <dl>
        <dt>{tx('common_type')}</dt><dd>{shortType(doc.mime, file?.name ?? doc.name)} <span class="muted">({doc.mime})</span></dd>
        <dt>{tx('common_size')}</dt><dd>{size(doc.size)}</dd>
        {#if doc.pages}<dt>{tx('docdetails_pages')}</dt><dd>{doc.pages}</dd>{/if}
        <dt>{tx('docdetails_text')}</dt>
        <dd>
          <span class="pill status {doc.status}">{statusLabel[doc.status] ?? doc.status}</span>
        </dd>
        {#each doc.facts ?? [] as f, i (i)}<dt>{pluginText(f.plugin, f.label)}</dt><dd>{pluginText(f.plugin, f.value, f.value)}</dd>{/each}
        {#if doc.process_error}<dt>{tx('docdetails_problem')}</dt><dd class="err">{doc.process_error}</dd>{/if}
        <dt>{tx('docdetails_version')}</dt><dd>{doc.version}</dd>
        <dt>{tx('docdetails_added')}</dt><dd>{date(doc.created_at)}</dd>
        <dt>{tx('common_changed')}</dt><dd>{date(doc.updated_at)}</dd>
        {#if file?.original_path}<dt>{tx('docdetails_imported_as')}</dt><dd class="path">{file.original_path}</dd>{/if}
        <dt>{tx('docdetails_sha_256')}</dt><dd class="mono hash">{doc.sha256}</dd>
      </dl>
      {#if canWrite}
        <div class="row actions">
          <button class="small" onclick={() => versionInput.click()}><Icon name="history" size={15} /> {tx('docdetails_upload_new_version')}</button>
          <button class="small ghost" onclick={reprocess}><Icon name="refresh" size={15} /> {tx('docdetails_extract_text_again')}</button>
          <input type="file" hidden bind:this={versionInput} onchange={newVersion} />
        </div>
      {/if}
      {#if doc.versions.length > 1 || doc.variants?.length}
        <p class="muted small summary">
          {tx('docdetails_version_x_of_x', { version: doc.version, total: doc.versions.length })}{#if doc.variants?.length}{tx('docdetails_derived_variants', { count: doc.variants.length })}{/if}.
          <button class="link" onclick={() => (tab = 'history')}>{tx('docdetails_show_history')}</button>
        </p>
      {/if}
      {#if doc.copy}<p class="muted small">{tx('docdetails_this_document_is_a_copy')}</p>{/if}
    {:else if tab === 'pdf'}
      {#if pdfInfo.current}<PdfInfo info={pdfInfo.current} />{:else}<p class="muted">{tx('common_opening_document')}</p>{/if}
    {:else if tab === 'history'}
      <p class="summary"><button onclick={() => (overlay = true)}><Icon name="open" size={15} /> {tx('docdetails_history_and_places')}</button>
        <span class="muted small">{tx('docdetails_x_places', { count: placeCount })}</span></p>
      <HistoryGraph {doc} {nodes} compact bind:viewVersion bind:viewVariant bind:viewNode />
      {#if truncated}<p class="muted small">{tx('docdetails_the_history_is_larger_than_shown')}</p>{/if}
      {#if widelyHeld}<p class="muted small">{tx('docdetails_this_content_is_held_in_x', { count: widelyHeld })}</p>{/if}
    {:else if tab === 'text'}
      {#if doc.has_text}
        <pre class="text">{text ?? 'Loading…'}</pre>
      {:else if doc.status === 'partial'}
        <p class="muted">{tx('docdetails_some_pages_have_no_text_layer')}</p>
      {:else if doc.status === 'unsupported'}
        <p class="muted">{tx('docdetails_text_extraction_is_not_available_for')}</p>
      {:else}
        <p class="muted">{tx('docdetails_no_text_yet_x', { status: statusLabel[doc.status] ?? doc.status })}</p>
      {/if}
    {/if}
  </div>
</div>

{#if overlay}
  <Modal title={tx('docdetails_history_and_places_of_x', { name: file?.name ?? doc.name })} onclose={() => (overlay = false)} full>
    <div class="hp">
      <section class="hp-tree" aria-label={tx('docdetails_history')}>
        <HistoryGraph {doc} {nodes} {canWrite} events={treeEvents} bind:viewVersion bind:viewVariant bind:viewNode onrestore={restore} onpurge={purgeVersion} onadopt={adopt} onrequest={request}
          onpublish={(v) => (publishing = v)} onrename={renameVersion} onusename={useName} onpublishname={(e) => (publishingName = e)} />
        {#if truncated}<p class="muted small">{tx('docdetails_the_history_is_larger_than_shown')}</p>{/if}
        {#if widelyHeld}<p class="muted small">{tx('docdetails_this_content_is_held_in_x', { count: widelyHeld })}</p>{/if}
      </section>
      <section class="hp-side">
        {#if shownNode}
          {@const n = shownNode}
          <h4 class="phead">{tx('docdetails_the_selected_content')}</h4>
          <p class="hp-hash">{n.id}</p>
          <p class="muted small">{[n.author ? tx('historygraph_changed_by_x', { author: n.author }) : tx('historygraph_author_unknown'), date(n.created_at), n.open && n.size !== undefined ? size(n.size) : ''].filter(Boolean).join(' | ')}</p>
          <h4 class="phead">{tx('docdetails_names_of_this_content')}</h4>
          {#if n.names?.length}
            <ul class="places">
              {#each n.names as nm (nm.key + ':' + nm.version)}
                <li><span class="place still">
                  <span class="pname"><strong>{nm.name}</strong>{#if nm.name === n.name}<span class="pill">{tx('docdetails_name_shown')}</span>{/if}</span>
                  <span class="pwhere flat">{[nameGiver(n, nm), date(nm.at)].join(' | ')}</span>
                </span></li>
              {/each}
            </ul>
          {:else}<p class="muted small">{tx('docdetails_no_name_yet')}</p>{/if}
          <h4 class="phead">{tx('docdetails_files_with_this_content')}</h4>
          <ul class="places">
            {#if n.versions?.length}
              <li><span class="place still">
                <span class="pname"><Icon name="file" size={15} /><strong>{file?.name ?? doc.name}</strong><span class="pill">{n.current ? tx('docdetails_is_here_now') : tx('docdetails_went_on')}</span></span>
                <span class="pwhere">{tx('docdetails_this_file_as_version_x', { count: n.versions.length, versions: n.versions.join(', ') })}</span>
              </span></li>
            {/if}
            {#each n.files ?? [] as f (f.key + ':' + f.version)}
              <li>
                {#if f.readable && f.link_id}
                  <button class="place" onclick={() => visit(f.folder_id, f.link_id)} title={tx('docdetails_show_in_its_folder')}>
                    <span class="pname"><Icon name="file" size={15} /><strong>{f.name}</strong><span class="pill">{f.current ? tx('docdetails_is_here_now') : tx('docdetails_went_on')}</span></span>
                    <span class="pwhere"><span class="pspace">{spaceName(f.space_id)}</span>{[f.path.slice(0, f.path.lastIndexOf('/') + 1), tx('historygraph_version_x', { version: f.version }), date(f.created_at)].join(' | ')}</span>
                  </button>
                {:else}
                  <span class="place still">
                    <span class="pname"><Icon name="file" size={15} /><strong>{f.author ? tx('docdetails_a_file_of_x', { author: f.author }) : tx('docdetails_a_file_elsewhere')}</strong><span class="pill">{f.current ? tx('docdetails_is_here_now') : tx('docdetails_went_on')}</span></span>
                    <span class="pwhere">{date(f.created_at)}</span>
                  </span>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}
      {#snippet place(l, spaceId, note)}
        <li>
          <button class="place" onclick={() => visit(l.folder_id, l.id)} title={tx('docdetails_show_in_its_folder')}>
            <span class="pname"><Icon name="file" size={15} /><strong>{l.path.slice(l.path.lastIndexOf('/') + 1)}</strong>{#if l.id === file?.link_id}<span class="pill">{tx('docdetails_place_shown_here')}</span>{/if}</span>
            <span class="pwhere"><span class="pspace">{spaceName(spaceId)}</span>{l.path.slice(0, l.path.lastIndexOf('/') + 1)}</span>
            {#if note}<span class="pnote">{note}</span>{/if}
          </button>
          {#if session.spaces.find((s) => s.id === spaceId)?.caps?.includes('write')}
            <button class="small ghost" onclick={() => renamePlace(l)} title={tx('docdetails_rename_this_place')}>{tx('common_rename')}</button>
          {/if}
        </li>
      {/snippet}
      <h4 class="phead">{tx('docdetails_places_of_this_document', { count: doc.links.length })}</h4>
      <ul class="places">
        {#each doc.links as l (l.id)}
          {@render place(l, doc.space_id, l.original_path !== l.path ? tx('docdetails_imported_as_x', { original_path: l.original_path }) : '')}
        {/each}
      </ul>
      {#if doc.same_content?.length}
        <h4 class="phead">{tx('docdetails_places_of_same_content', { count: doc.same_content.length })}</h4>
        <ul class="places">
          {#each doc.same_content as l (l.id)}
            {@render place(l, l.space_id, '')}
          {/each}
        </ul>
        <p class="muted small">{tx('docdetails_identical_content_is_stored_only_once')}</p>
      {/if}
      </section>
    </div>
  </Modal>
  {#if publishing}<PublishDialog {doc} version={publishing} onclose={() => (publishing = 0)} />{/if}
  {#if publishingName}<PublishDialog {doc} event={publishingName} onclose={() => (publishingName = null)} />{/if}
  {#if comparing}<CompareDialog {doc} name={file?.name ?? doc.name} change={comparing} onclose={() => (comparing = null)} onadopt={() => adopt(comparing, true)} />{/if}
{/if}

{#if picking}<CollectionPicker onpick={collect} onclose={() => (picking = false)} />{/if}

<style>
  .org { display: grid; grid-template-columns: max-content 1fr; gap: 8px 14px; align-items: center; margin-bottom: 14px; padding-bottom: 12px; border-bottom: 1px solid var(--line-soft); }
  .org .lbl { color: var(--ink-2); font-size: var(--t-sm); }
  .colls { display: flex; flex-wrap: wrap; gap: 6px; align-items: center; }
  .colls .pill { color: var(--ink); text-decoration: none; }
  .colls .pill:hover { background: var(--accent-soft); }
  .details { display: flex; flex-direction: column; min-height: 0; height: 100%; }
  .tabs { display: flex; gap: 2px; padding: 0 12px; border-bottom: 1px solid var(--line); overflow-x: auto; flex: none; }
  .tabs button { border: 0; border-bottom: 2px solid transparent; border-radius: 0; background: none; padding: 8px 10px 6px; min-height: 0; color: var(--ink-2); font-size: var(--t-sm); }
  .tabs button:hover:not(:disabled) { background: none; color: var(--ink); }
  .tabs button.active { border-bottom-color: var(--accent); color: var(--ink); font-weight: 600; }
  .body { flex: 1; overflow: auto; padding: 14px 16px 18px; }
  dl { display: grid; grid-template-columns: max-content 1fr; gap: 6px 14px; margin: 0 0 14px; font-size: var(--t-sm); }
  dt { color: var(--ink-2); }
  dd { margin: 0; min-width: 0; overflow-wrap: anywhere; }
  .hash { font-size: 0.72rem; line-height: 1.4; }
  .path { overflow-wrap: anywhere; }
  .actions { margin-bottom: 10px; }
  .summary { margin: 0 0 10px; }
  /* history and places: the tree on the left, the selected content and the places on the right */
  .hp { display: grid; grid-template-columns: minmax(0, 3fr) minmax(260px, 2fr); gap: 20px; align-items: start; }
  .hp-tree { min-width: 0; overflow-x: auto; }
  .hp-side { min-width: 0; border-left: 1px solid var(--line-soft); padding-left: 20px; }
  .hp-hash { margin: 0 0 2px; font-family: var(--mono, ui-monospace, monospace); font-size: var(--t-sm); overflow-wrap: anywhere; user-select: all; }
  @media (max-width: 760px) {
    .hp { grid-template-columns: minmax(0, 1fr); }
    .hp-side { border-left: 0; padding-left: 0; }
  }
  .phead { margin: 14px 0 6px; font-size: var(--t-sm); font-weight: 600; color: var(--ink-2); }
  .phead:first-of-type { margin-top: 0; }
  .places { list-style: none; padding: 0; margin: 0 0 8px; border: 1px solid var(--line); border-radius: var(--r-panel); background: var(--surface); overflow: hidden; }
  .places li { display: flex; align-items: center; gap: 6px; padding-right: 6px; }
  .places li + li { border-top: 1px solid var(--line-soft); }
  .place { all: unset; box-sizing: border-box; display: flex; flex-direction: column; gap: 2px; flex: 1; min-width: 0; padding: 8px 10px; cursor: pointer; }
  .place.still { cursor: default; }
  .place.still:hover { background: none; }
  .pwhere.flat { padding-left: 0; }
  .place:hover { background: var(--surface-2); }
  .place:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; }
  .pname { display: flex; align-items: center; gap: 6px; min-width: 0; }
  .pname strong { font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .pwhere, .pnote { color: var(--ink-2); font-size: var(--t-sm); overflow-wrap: anywhere; padding-left: 21px; }
  .pspace { color: var(--ink); font-weight: 600; margin-right: 6px; }
  .text { white-space: pre-wrap; overflow-wrap: anywhere; font-size: var(--t-sm); line-height: 1.6; margin: 0; }
</style>
