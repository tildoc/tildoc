<script>
  import { tx } from '#lib/i18n/index.js';
  // The Ctrl+Enter palette around the search box.
  import SearchBox from './SearchBox.svelte';

  let { onclose } = $props();
</script>

<div class="backdrop" role="presentation" onclick={(e) => e.target === e.currentTarget && onclose()}>
  <div class="palette" role="dialog" aria-modal="true" aria-label={tx('quicksearch_search_documents')}>
    <SearchBox {onclose} />
  </div>
</div>

<style>
  .backdrop { position: fixed; inset: 0; background: var(--scrim); z-index: 60; display: flex; justify-content: center; align-items: flex-start; padding: 12vh 16px 16px; }
  .palette { width: min(640px, 100%); background: var(--surface); border: 1px solid var(--line); border-radius: var(--r-panel); box-shadow: var(--pop-shadow); overflow: hidden; }
</style>
