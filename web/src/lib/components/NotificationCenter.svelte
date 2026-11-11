<script>
  import { tx } from '#lib/i18n/index.js';
  // The notification centre: requests for changes. Incoming: someone who
  // holds earlier content asks for a change the user made. Outgoing: the
  // user's own requests with their answers.
  import Modal from './Modal.svelte';
  import Icon from './Icon.svelte';
  import { get, post, del } from '../api.js';
  import { errorToast, toast } from '../state.svelte.js';
  import { watchLive } from '../events.svelte.js';
  import { date } from '../format.js';

  let inbox = $state({ incoming: [], outgoing: [], unread: 0 });
  let open = $state(false);
  const load = () => get('/me/requests').then((r) => (inbox = r)).catch(() => {});
  load();
  watchLive((ev) => ev.type === 'requests', load);

  async function show() {
    open = true;
    await load();
    if (inbox.outgoing.some((r) => r.unseen)) post('/me/requests/seen').then(() => (inbox.unread = inbox.incoming.length)).catch(() => {});
  }
  async function decide(r, grant) {
    try {
      await post(`/me/requests/${r.id}/${grant ? 'grant' : 'decline'}`);
      toast(grant ? tx('notifications_shared_the_change') : tx('notifications_declined_the_request'), 'success');
      await load();
    } catch (e) {
      errorToast(e);
    }
  }
  async function withdraw(r) {
    try {
      await del(`/me/requests/${r.id}`);
      await load();
    } catch (e) {
      errorToast(e);
    }
  }
  const who = (r) => ({ requester: r.requester, name: r.name, version: r.version, space: r.space, owner: r.space_owner });
  function asks(r) {
    if (r.kind === 'name') return r.name ? tx('notifications_x_asks_for_the_new_name_of', who(r)) : tx('notifications_x_asks_for_a_new_name_you', who(r));
    return r.name ? tx('notifications_x_asks_for_your_change_of', who(r)) : tx('notifications_x_asks_for_a_change_you_made', who(r));
  }
  function asked(r) {
    if (r.kind === 'name') return r.name ? tx('notifications_you_asked_x_for_a_new_name_of', { author: r.author, name: r.name }) : tx('notifications_you_asked_x_for_a_new_name', { author: r.author });
    return r.name ? tx('notifications_you_asked_x_for_a_change_of', { author: r.author, name: r.name }) : tx('notifications_you_asked_x_for_a_change', { author: r.author });
  }
  const STATUS = { open: tx('notifications_waiting_for_an_answer'), granted: tx('notifications_shared_with_your_space'), declined: tx('notifications_declined') };
  const label = $derived(inbox.unread ? tx('notifications_open_x_new', { count: inbox.unread }) : tx('notifications_title'));
</script>

<button class="icon bell" onclick={show} title={label} aria-label={label}>
  <Icon name="bell" size={17} />{#if inbox.unread}<span class="count">{inbox.unread}</span>{/if}
</button>

{#if open}
  <Modal title={tx('notifications_title')} onclose={() => (open = false)} wide>
    <h3>{tx('notifications_requests_to_you')}</h3>
    {#if inbox.incoming.length === 0}<p class="muted">{tx('notifications_nothing_here')}</p>{/if}
    <ul class="list">
      {#each inbox.incoming as r (r.id)}
        <li>
          <span class="what">{asks(r)}<small class="muted">{date(r.created_at)}</small></span>
          <span class="acts">
            <button class="small primary" onclick={() => decide(r, true)}>{tx('notifications_share_it')}</button>
            <button class="small" onclick={() => decide(r, false)}>{tx('notifications_decline')}</button>
          </span>
        </li>
      {/each}
    </ul>
    <h3>{tx('notifications_your_requests')}</h3>
    {#if inbox.outgoing.length === 0}<p class="muted">{tx('notifications_nothing_here')}</p>{/if}
    <ul class="list">
      {#each inbox.outgoing as r (r.id)}
        <li class:unseen={r.unseen}>
          <span class="what">{asked(r)}
            <small class="muted">{date(r.created_at)} | <span class="pill">{STATUS[r.status] ?? r.status}</span></small>
            {#if r.status === 'open'}<small class="muted id" title={tx('notifications_an_administrator_of_the_server_can')}>{tx('notifications_request_x', { id: r.id })}</small>{/if}
          </span>
          <span class="acts">{#if r.status === 'open'}<button class="small ghost" onclick={() => withdraw(r)}>{tx('notifications_withdraw')}</button>{/if}</span>
        </li>
      {/each}
    </ul>
  </Modal>
{/if}

<style>
  .bell { position: relative; }
  .count { position: absolute; top: -2px; right: -2px; min-width: 15px; height: 15px; padding: 0 3px; border-radius: 99px; background: var(--accent); color: var(--surface); font-size: 0.65rem; line-height: 15px; text-align: center; }
  .list { list-style: none; margin: 0 0 12px; padding: 0; }
  .list li { display: flex; gap: 12px; align-items: flex-start; justify-content: space-between; padding: 8px 0; border-bottom: 1px solid var(--line); }
  .list li.unseen { background: var(--accent-soft); }
  .what { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
  .acts { display: inline-flex; gap: 6px; flex: none; }
  .id { font-family: var(--mono, monospace); user-select: all; }
</style>
