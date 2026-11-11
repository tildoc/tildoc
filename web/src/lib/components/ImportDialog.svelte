<script>
  import { tx } from '#lib/i18n/index.js';
  // Import a tildoc export as a new space.
  // Every file goes through the normal upload path (stored once).
  import { goto } from '$app/navigation';
  import Modal from './Modal.svelte';
  import { get } from '../api.js';
  import { uploadTransfer, waitTransfer } from '../upload.js';
  import { errorToast, refreshSpaces, bumpTree } from '../state.svelte.js';

  let { onclose, ondone } = $props();
  let file = $state(null);
  let name = $state('');
  let slug = $state('');
  let team = $state('');
  let oldVersions = $state(true), metadata = $state(true);
  let teams = $state([]);
  let phase = $state('choose'); // choose | upload | apply | done | failed
  let progress = $state(0);
  let transfer = $state(null);

  $effect(() => {
    get('/teams').then((t) => (teams = t.filter((x) => x.role === 'manager'))).catch(() => {});
  });

  const result = $derived(transfer?.result ?? {});

  function pick(e) {
    file = e.currentTarget.files[0] ?? null;
    if (file && !name) name = file.name.replace(/\.tildoc$/i, '');
  }

  async function start(e) {
    e.preventDefault();
    if (!file) return;
    phase = 'upload';
    try {
      const t = await uploadTransfer(file, {
        kind: 'import_bundle', space_name: name, space_slug: slug, team_id: team,
        latest_only: oldVersions ? '' : '1', no_metadata: metadata ? '' : '1'
      }, (p) => (progress = p));
      phase = 'apply';
      transfer = await waitTransfer(t.id, (x) => {
        transfer = x;
        progress = x.progress;
      });
      phase = transfer.status === 'done' ? 'done' : 'failed';
      if (phase === 'done') {
        await refreshSpaces();
        bumpTree();
        ondone?.(transfer);
      }
    } catch (err) {
      errorToast(err);
      phase = 'choose';
    }
  }

  function openResult() {
    onclose();
    const fid = result.folder_id;
    if (fid) goto(`/f/${fid}`);
  }
</script>

<Modal title={tx('importdialog_import_a_space')} {onclose}>
  {#if phase === 'choose'}
    <form onsubmit={start}>
      <p class="muted">{tx('importdialog_hint_space')}</p>
      <label>{tx('admin_file')}<input type="file" accept=".tildoc" onchange={pick} required /></label>
      <label>{tx('importdialog_name_of_the_new_space')}<input bind:value={name} required /></label>
      <label>{tx('importdialog_short_name')}<input bind:value={slug} placeholder={tx('importdialog_made_from_the_name')} /><span class="hint">{tx('importdialog_optional_lowercase_letters_digits_and_dashes')}</span></label>
      <label>{tx('common_belongs_to')}
        <select bind:value={team}>
          <option value="">{tx('common_just_me')}</option>
          {#each teams as t (t.id)}<option value={t.id}>{tx('common_team_x', { name: t.name })}</option>{/each}
        </select>
      </label>
      {#if file}
        <label class="check"><input type="checkbox" bind:checked={oldVersions} /> {tx('importdialog_old_versions')}</label>
        <span class="hint">{tx('importdialog_old_versions_hint')}</span>
        <label class="check"><input type="checkbox" bind:checked={metadata} /> {tx('importdialog_metadata')}</label>
        <span class="hint">{tx('importdialog_metadata_hint')}</span>
      {/if}
      <div class="row end">
        <button type="button" onclick={onclose}>{tx('common_cancel')}</button>
        <button class="primary" disabled={!file}>{tx('f_import')}</button>
      </div>
    </form>
  {:else if phase === 'upload' || phase === 'apply'}
    <p>{phase === 'upload' ? tx('importdialog_uploading') : tx('importdialog_importing')} {file.name}…</p>
    <div class="bar" role="progressbar" aria-valuenow={Math.round(progress * 100)} aria-valuemin="0" aria-valuemax="100">
      <span style:width="{Math.round(progress * 100)}%"></span>
    </div>
    <p class="muted small">{phase === 'apply' ? tx('importdialog_you_can_close_this_window_the') : ''}</p>
  {:else if phase === 'done'}
    <p><strong>{tx('importdialog_imported')}</strong></p>
    <p class="muted">{tx('importdialog_x_new_documents_x_already_here', { documents: result.documents, unchanged: result.unchanged, places: result.places, blobs_existing: result.blobs_existing })}</p>
    <div class="row end"><button onclick={onclose}>{tx('importdialog_close')}</button><button class="primary" onclick={openResult}>{tx('common_open')}</button></div>
  {:else}
    <p class="err"><strong>{tx('importdialog_the_import_failed')}</strong> {transfer?.error}</p>
    <p class="muted small">{tx('importdialog_nothing_was_changed')}</p>
    <div class="row end"><button onclick={() => (phase = 'choose')}>{tx('importdialog_try_another_file')}</button><button onclick={onclose}>{tx('importdialog_close')}</button></div>
  {/if}
</Modal>

<style>
  .bar { height: 8px; background: var(--surface-2); border-radius: 99px; overflow: hidden; margin: 8px 0; }
  .bar span { display: block; height: 100%; background: var(--accent); transition: width 0.3s; }
  @media (prefers-reduced-motion: reduce) { .bar span { transition: none; } }
</style>
