<script module>
  const open = []; // the dialogs on screen, the top one last
</script>

<script>
  import { onMount } from 'svelte';
  import { tx } from '#lib/i18n/index.js';
  import Icon from './Icon.svelte';
  let { title, onclose, children, footer, wide = false, full = false } = $props(); // full: as wide as the window allows (two columns)
  const me = {};
  onMount(() => {
    open.push(me);
    return () => open.splice(open.indexOf(me), 1);
  });
  function key(e) {
    if (e.key !== 'Escape' || e.defaultPrevented || open.at(-1) !== me) return; // only the top dialog closes
    e.preventDefault(); // handlers underneath (the viewer) must not close too
    onclose?.();
  }
</script>

<svelte:window onkeydowncapture={key} />
<div class="backdrop" role="presentation" onclick={(e) => e.target === e.currentTarget && onclose?.()}>
  <div class="modal" class:wide class:full role="dialog" aria-modal="true" aria-label={title}>
    <header>
      <h2>{title}</h2>
      <button class="icon" onclick={() => onclose?.()} aria-label={tx('importdialog_close')}><Icon name="close" size={18} /></button>
    </header>
    <div class="body">{@render children()}</div>
    {#if footer}<footer>{@render footer()}</footer>{/if}
  </div>
</div>

<style>
  .backdrop { position: fixed; inset: 0; background: var(--scrim); display: grid; place-items: center; z-index: 50; padding: 16px; }
  .modal { background: var(--surface); color: var(--ink); border-radius: var(--r-panel); width: min(460px, 100%); max-height: 88vh;
    display: flex; flex-direction: column; box-shadow: var(--pop-shadow); border: 1px solid var(--line); }
  .modal.wide { width: min(760px, 100%); }
  .modal.full { width: min(1180px, 100%); }
  header { display: flex; align-items: center; justify-content: space-between; padding: 12px 12px 4px 20px; }
  h2 { font-size: var(--t-md); }
  .body { padding: 10px 20px 18px; overflow: auto; }
  footer { display: flex; gap: 8px; justify-content: flex-end; padding: 12px 20px; border-top: 1px solid var(--line); }
</style>
