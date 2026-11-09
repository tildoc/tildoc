<script>
  import { askConfirm } from '#lib/dialogs.svelte.js';
  import { tx } from '#lib/i18n/index.js';
  import { del } from '#lib/api.js';
  import { session, ui, toast, errorToast, refreshCollections } from '#lib/state.svelte.js';
  import { date } from '#lib/format.js';
  import { goto } from '$app/navigation';
  import { onMount, untrack } from 'svelte';
  import SearchBox from '#lib/components/SearchBox.svelte';
  import CollectionForm from '#lib/components/CollectionForm.svelte';

  let box = $state();
  let editing = $state(null);

  onMount(() => {
    if (matchMedia('(pointer: fine)').matches) box?.focus(); // no keyboard popping up on phones
  });
  // Ctrl+Enter on this page
  const seen = untrack(() => ui.searchFocus);
  $effect(() => {
    if (ui.searchFocus !== seen) box?.focus();
  });

  async function remove(c) {
    const yes = await askConfirm({
      title: tx('c_delete_collection'), danger: true, confirm: tx('c_delete_collection'),
      message: tx('c_delete_the_collection_x_the_documents', { collection: c.name })
    });
    if (!yes) return;
    try {
      await del(`/collections/${c.id}`);
      await refreshCollections();
      toast(tx('c_deleted_the_collection_its_documents_are'), 'success');
    } catch (e) {
      errorToast(e);
    }
  }
</script>

{#if session.user}<!-- nothing may load before login: a 401 would beat the redirect to first setup -->
<div class="page">
  <div class="search"><SearchBox bind:this={box} inline /></div>
  {#if !session.spaces.length}<p class="muted">{tx('home_you_have_no_spaces_yet_create')}</p>{/if}
  <header>
    <h1>{tx('docdetails_collections')}</h1>
    <p>{tx('layout_group_documents_from_several_spaces_for')}</p>
  </header>
  <CollectionForm inline onsaved={(c) => toast(tx('start_created_collection_x', { name: c.name }), 'success')} />
  <div class="table-wrap">
    <table class="plain">
      <thead><tr><th>{tx('common_name')}</th><th>{tx('common_belongs_to')}</th><th>{tx('admin_tag')}</th><th>{tx('start_documents')}</th><th>{tx('common_created')}</th><th></th></tr></thead>
      <tbody>
        {#each session.collections as c (c.id)}
          <tr>
            <td><button class="link" onclick={() => goto(`/c/${c.id}`)}>{c.name}</button></td>
            <td>{c.team_name ? tx('common_team_x', { name: c.team_name }) : tx('spaces_just_you')}</td>
            <td>{c.tag_name ?? ''}</td>
            <td>{c.count}</td>
            <td>{date(c.created_at)}</td>
            <td class="actions">
              {#if c.exportable > 0}<a class="btn small ghost" href={`/api/v1/collections/${c.id}/export?format=zip`} download title={c.exportable < c.count ? tx('c_zip_partial_hint', { exportable: c.exportable, total: c.count }) : tx('export_hint_zip')}>{c.exportable < c.count ? tx('c_zip_partial', { exportable: c.exportable, total: c.count }) : tx('c_zip')}</a>{/if}
              {#if c.can_manage}
                <button class="small" onclick={() => (editing = c)}>{tx('c_edit')}</button>
                <button class="small ghost" onclick={() => remove(c)}>{tx('common_delete')}</button>
              {/if}
            </td>
          </tr>
        {:else}
          <tr><td colspan="6" class="muted">{tx('start_no_collections_yet')}</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</div>
{/if}

{#if editing}<CollectionForm collection={editing} onsaved={() => (editing = null)} onclose={() => (editing = null)} />{/if}

<style>
  .search { width: min(640px, 100%); margin: 0 auto 32px; }
</style>
