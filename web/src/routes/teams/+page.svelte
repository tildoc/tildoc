<script>
  import { askConfirm, askText } from '#lib/dialogs.svelte.js';
  import { tx } from '#lib/i18n/index.js';
  import { get, post, del } from '#lib/api.js';
  import { session, refreshSpaces, toast, errorToast } from '#lib/state.svelte.js';
  import { date } from '#lib/format.js';
  import TeamDialog from '#lib/components/TeamDialog.svelte';

  let teams = $state([]);
  let name = $state('');
  let opened = $state(null);

  async function load() {
    teams = await get('/teams');
  }
  $effect(() => {
    load().catch(errorToast);
  });

  const canManage = (t) => t.role === 'manager' || session.user.is_admin;
  const spaceCount = (t) => session.spaces.filter((s) => s.owner_team_id === t.id).length;
  const roleName = (r) => (r === 'manager' ? tx('teams_manager') : r === 'member' ? tx('teams_member') : tx('teams_administrator_view'));

  async function create(e) {
    e.preventDefault();
    try {
      const t = await post('/teams', { name });
      name = '';
      await load();
      toast(tx('teams_created_team_x', { name: t.name }), 'success');
    } catch (err) {
      errorToast(err);
    }
  }
  async function createSpace(t) {
    const name = await askText({ title: tx('teams_new_team_space'), label: tx('teams_name_of_the_new_team_space'), value: t.name, confirm: tx('dialog_create') });
    if (!name) return;
    try {
      await post('/spaces', { name, team_id: t.id });
      await refreshSpaces();
      toast(tx('teams_created_the_team_space'), 'success');
    } catch (e) {
      errorToast(e);
    }
  }
  async function remove(t) {
    const yes = await askConfirm({
      title: tx('teams_delete_team'), danger: true, confirm: tx('common_delete'),
      message: tx('teams_delete_the_team_x_this_only', { current: t.name })
    });
    if (!yes) return;
    try {
      await del(`/teams/${t.id}`);
      await load();
      await refreshSpaces();
    } catch (e) {
      errorToast(e);
    }
  }
</script>

<div class="page">
  <header>
    <h1>{tx('layout_teams')}</h1>
    <p>{tx('teams_a_team_shares_spaces_roles_decide')}</p>
  </header>
  <form class="section" onsubmit={create}>
    <h2>{tx('teams_new_team')}</h2>
    <div class="section-grid">
      <label>{tx('common_name')}<input bind:value={name} required /></label>
    </div>
    <button class="primary">{tx('teams_create_team')}</button>
  </form>
  <div class="table-wrap">
    <table class="plain">
      <thead><tr><th>{tx('common_name')}</th><th>{tx('spaces_your_role')}</th><th>{tx('common_spaces')}</th><th>{tx('common_created')}</th><th></th></tr></thead>
      <tbody>
        {#each teams as t (t.id)}
          <tr>
            <td><button class="link" onclick={() => (opened = t)}>{t.name}</button></td>
            <td>{roleName(t.role)}</td>
            <td>{spaceCount(t)}</td>
            <td>{date(t.created_at)}</td>
            <td class="actions">
              <button class="small" onclick={() => (opened = t)}>{tx('teams_members')}</button>
              {#if canManage(t)}
                <button class="small" onclick={() => createSpace(t)}>{tx('teams_new_team_space')}</button>
                <button class="small ghost" onclick={() => remove(t)}>{tx('common_delete')}</button>
              {/if}
            </td>
          </tr>
        {:else}
          <tr><td colspan="5" class="muted">{tx('teams_you_are_not_in_any_team')}</td></tr>
        {/each}
      </tbody>
    </table>
  </div>
</div>

{#if opened}<TeamDialog team={opened} canManage={canManage(opened)} onclose={() => (opened = null)} onchanged={() => load().catch(errorToast)} />{/if}
