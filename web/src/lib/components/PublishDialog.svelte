<script>
  import { tx } from '#lib/i18n/index.js';
  // Who sees a change: its author chooses the spaces that hold the earlier
  // content. Of spaces the author can't open, only name and owner are shown.
  import Modal from './Modal.svelte';
  import { get, put } from '../api.js';
  import { errorToast, toast } from '../state.svelte.js';

  // version: a version of doc; event: a rename of it
  let { doc, version = 0, event = null, onclose, onsaved } = $props();
  const url = $derived(event ? `/documents/${doc.id}/events/${event.id}/publication` : `/documents/${doc.id}/versions/${version}/publication`);
  let holders = $state(null);
  $effect(() => {
    get(url).then((l) => (holders = l)).catch((e) => {
      errorToast(e);
      onclose();
    });
  });
  async function save(e) {
    e.preventDefault();
    try {
      await put(url, { space_ids: holders.filter((h) => h.published).map((h) => h.id) });
      toast(tx('publishdialog_saved_who_sees_this_change'), 'success');
      onsaved?.();
      onclose();
    } catch (err) {
      errorToast(err);
    }
  }
</script>

<Modal title={event ? tx('publishdialog_share_the_new_name') : tx('publishdialog_share_version_x', { version })} {onclose}>
  <form onsubmit={save}>
    <p class="muted">{event ? tx('publishdialog_people_who_hold_the_same_content') : tx('publishdialog_this_change_is_visible_in_its')}</p>
    {#if holders === null}
      <p class="muted" aria-busy="true">{tx('common_opening_document')}</p>
    {:else if holders.length === 0}
      <p>{tx('publishdialog_nobody_elsewhere_holds_the_earlier_content')}</p>
    {:else}
      {#each holders as h (h.id)}
        {@const label = tx('publishdialog_space_x_of_x', { space: h.name, owner: h.owner })}
        <label class="inline opt">
          <input type="checkbox" bind:checked={h.published} aria-label={label} />
          <span><strong>{label}</strong>{#if h.requests}<small>{tx('publishdialog_requests', { count: h.requests })}</small>{/if}</span>
        </label>
      {/each}
      {#if !event}<p class="muted small">{tx('publishdialog_sharing_shows_the_whole_file_as')}</p>{/if}
    {/if}
    <div class="row end">
      <button type="button" onclick={onclose}>{tx('common_cancel')}</button>
      {#if holders?.length}<button class="primary">{tx('collectionform_save')}</button>{/if}
    </div>
  </form>
</Modal>

<style>
  .opt { align-items: flex-start; margin: 6px 0; }
  .opt span { display: flex; flex-direction: column; }
  .opt small { color: var(--ink-2); }
</style>
