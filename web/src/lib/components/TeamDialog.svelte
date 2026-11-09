<script>
  import { askConfirm } from '#lib/dialogs.svelte.js';
  import { tx } from '#lib/i18n/index.js';
  // Members and spaces of one team.
  import Modal from './Modal.svelte';
  import { get, put, del } from '../api.js';
  import { session, refreshSpaces, errorToast } from '../state.svelte.js';

  let { team, canManage, onclose, onchanged } = $props();

  let members = $state([]);
  let users = $state([]);
  let addUser = $state(''), addRole = $state('member');
  const roles = () => [['member', tx('teams_member')], ['manager', tx('teams_manager')]];
  let teamSpaces = $derived(session.spaces.filter((s) => s.owner_team_id === team.id));

  $effect(() => {
    get(`/teams/${team.id}/members`).then((m) => (members = m)).catch(errorToast);
    get('/users').then((u) => (users = u)).catch(() => {});
  });

  async function setRole(m, role) {
    try {
      members = await put(`/teams/${team.id}/members/${m.user_id}`, { role });
      await refreshSpaces();
    } catch (e) {
      errorToast(e);
      members = await get(`/teams/${team.id}/members`);
    }
  }
  async function add(e) {
    e.preventDefault();
    try {
      members = await put(`/teams/${team.id}/members/${encodeURIComponent(addUser)}`, { role: addRole });
      addUser = '';
    } catch (err) {
      errorToast(err);
    }
  }
  async function remove(m) {
    const self = m.user_id === session.user.id;
    const yes = await askConfirm({
      title: tx('teams_remove_member'), danger: true, confirm: self ? tx('teams_leave') : tx('common_remove'),
      message: tx('teams_remove_x_from_x', { username: m.username, current: team.name })
    });
    if (!yes) return;
    try {
      await del(`/teams/${team.id}/members/${m.user_id}`);
      members = members.filter((x) => x.user_id !== m.user_id);
      if (self) {
        await refreshSpaces();
        onchanged?.();
        onclose();
      }
    } catch (e) {
      errorToast(e);
    }
  }
</script>

<Modal title={tx('common_team_x', { name: team.name })} wide {onclose}>
  <section>
    <h3>{tx('teams_members')}</h3>
    <div class="table-wrap">
      <table class="plain">
        <thead><tr><th>{tx('access_person')}</th><th>{tx('common_role')}</th><th></th></tr></thead>
        <tbody>
          {#each members as m (m.user_id)}
            <tr>
              <td>{m.display_name} <small class="muted">@{m.username}</small></td>
              <td>
                {#if canManage}
                  <select value={m.role} onchange={(e) => setRole(m, e.target.value)} style="width:auto" aria-label={tx('common_role_of', { name: m.username })}>
                    {#each roles() as [v, l]}<option value={v}>{l}</option>{/each}
                  </select>
                {:else}{m.role === 'manager' ? tx('teams_manager') : tx('teams_member')}{/if}
              </td>
              <td class="actions">
                {#if canManage || m.user_id === session.user.id}
                  <button class="small ghost" onclick={() => remove(m)}>{m.user_id === session.user.id ? tx('teams_leave') : tx('common_remove')}</button>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    {#if canManage}
      <form class="row add" onsubmit={add}>
        <input list="team-users" placeholder={tx('common_username')} bind:value={addUser} required aria-label={tx('common_username')} />
        <datalist id="team-users">{#each users.filter((u) => !members.some((m) => m.user_id === u.id)) as u}<option value={u.username}>{u.display_name}</option>{/each}</datalist>
        <select bind:value={addRole} style="width:auto" aria-label={tx('common_role')}>{#each roles() as [v, l]}<option value={v}>{l}</option>{/each}</select>
        <button class="primary">{tx('teams_add_member')}</button>
      </form>
      <dl>
        <dt>{tx('teams_member')}</dt><dd>{tx('teams_gets_what_the_team_has_on')}</dd>
        <dt>{tx('teams_manager')}</dt><dd>{tx('teams_also_owns_the_team_s_spaces')}</dd>
      </dl>
    {/if}
  </section>
  <section>
    <h3>{tx('teams_team_spaces')}</h3>
    {#if teamSpaces.length}
      <ul>{#each teamSpaces as s (s.id)}<li><a href={`/f/${s.root_folder_id}`} onclick={onclose}>{s.name}</a> <small class="muted mono">{s.slug}</small></li>{/each}</ul>
    {:else}<p class="muted">{tx('teams_no_spaces_yet')}</p>{/if}
  </section>
</Modal>

<style>
  section + section { margin-top: 20px; padding-top: 16px; border-top: 1px solid var(--line); }
  h3 { font-size: var(--t-md); font-weight: 600; margin: 0 0 10px; }
  .add { margin-top: 12px; }
  .add input { flex: 1; min-width: 140px; }
  dl { display: grid; grid-template-columns: max-content 1fr; gap: 2px 12px; font-size: var(--t-sm); color: var(--ink-2); margin: 14px 0 0; }
  dt { font-weight: 600; color: var(--ink); }
  dd { margin: 0; }
  ul { padding-left: 18px; margin: 0 0 12px; }
  p { margin: 0 0 12px; }
</style>
