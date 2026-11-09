<!-- Choosing what an API key may do: grouped, each right explained. Only what
     the user holds is offered; a right the key has from before stays removable. -->
<script>
  import { tx } from '#lib/i18n/index.js';
  import { untrack } from 'svelte';
  import Modal from './Modal.svelte';
  import { permLabel, permHelp } from '../perms.js';

  let { title, confirm, choices, held, selected = [], onsave, onclose } = $props();
  let picked = $state(untrack(() => [...selected]));

  const READ = ['view', 'download', 'export'];
  const CHANGE = ['add', 'write', 'tag', 'move', 'delete', 'purge'];
  const MANAGE = ['manage', 'transfer'];
  const groups = $derived([
    [tx('keyrights_reading'), choices.filter((p) => READ.includes(p))],
    [tx('keyrights_changing'), choices.filter((p) => CHANGE.includes(p))],
    [tx('keyrights_sharing'), choices.filter((p) => p.startsWith('share.'))],
    [tx('keyrights_managing'), choices.filter((p) => MANAGE.includes(p))],
    [tx('keyrights_server'), choices.filter((p) => !READ.includes(p) && !CHANGE.includes(p) && !MANAGE.includes(p) && !p.startsWith('share.'))]
  ].filter(([, items]) => items.length));

  const allOn = (items) => items.every((p) => picked.includes(p));
  function toggle(items, on) {
    picked = on ? [...new Set([...picked, ...items])] : picked.filter((p) => !items.includes(p));
  }
</script>

<Modal {title} wide {onclose}>
  {#each groups as [name, items] (name)}
    <div class="head">
      <h3>{name}</h3>
      <label class="inline all"><input type="checkbox" checked={allOn(items)} onchange={(e) => toggle(items, e.currentTarget.checked)} aria-label={tx('keyrights_all_of', { group: name })} /> {tx('keyrights_all')}</label>
    </div>
    <div class="items">
      {#each items as p (p)}
        <label class="inline item">
          <input type="checkbox" bind:group={picked} value={p} aria-label={permLabel(p)} />
          <span><strong>{permLabel(p)}</strong><small>{permHelp(p)}{#if !held.has(p)} <em>{tx('keyrights_no_longer_held')}</em>{/if}</small></span>
        </label>
      {/each}
    </div>
  {/each}
  <div class="row end">
    <button type="button" onclick={onclose}>{tx('common_cancel')}</button>
    <button class="primary" disabled={!picked.length} onclick={() => onsave(picked)}>{confirm}</button>
  </div>
</Modal>

<style>
  .head { display: flex; align-items: baseline; justify-content: space-between; margin-top: 14px; }
  .head:first-child { margin-top: 0; }
  .all { margin: 0; font-size: var(--t-sm); }
  .items { display: grid; grid-template-columns: repeat(auto-fill, minmax(300px, 1fr)); gap: 4px 16px; margin-top: 4px; }
  .item { align-items: flex-start; gap: 8px; margin: 0; padding: 4px 0; font-weight: 400; }
  .item input { margin-top: 3px; }
  .item span { display: flex; flex-direction: column; }
  small { color: var(--muted); }
  em { font-style: normal; color: var(--err); }
</style>
