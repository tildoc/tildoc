<script>
  import { tx } from '#lib/i18n/index.js';
  // A space the user can't open: only the files shared with them, without folders.
  import { get } from '#lib/api.js';
  import { page } from '$app/state';
  import { openView } from '#lib/nav.js';
  import { session, errorToast } from '#lib/state.svelte.js';
  import { size, date, shortType } from '#lib/format.js';

  let all = $state(null);
  $effect(() => { get('/shared').then((f) => (all = f)).catch(errorToast); });
  const files = $derived(all?.filter((f) => f.space_id === page.params.space && !f.folder_id));
  const name = $derived(session.sharedSpaces.find((s) => s.id === page.params.space)?.name ?? '');
</script>

<svelte:head><title>{tx('shared_title', { name })}</title></svelte:head>

<div class="page">
  <header><h1>{name}</h1><p>{tx('layout_only_files_shared_with_you')}</p></header>
  {#if files}
    <div class="table-wrap">
      <table class="plain">
        <thead><tr><th>{tx('common_name')}</th><th>{tx('common_type')}</th><th>{tx('common_size')}</th><th>{tx('common_changed')}</th></tr></thead>
        <tbody>
          {#each files as f (f.link_id)}
            <tr>
              <td><button class="link" onclick={() => openView(`/view/${f.link_id}`)}>{f.name}</button></td>
              <td>{shortType(f.mime, f.name)}</td><td>{size(f.size)}</td><td>{date(f.modified_at)}</td>
            </tr>
          {:else}<tr><td colspan="4" class="muted">{tx('shared_nothing_has_been_shared_with_you')}</td></tr>{/each}
        </tbody>
      </table>
    </div>
  {/if}
</div>
