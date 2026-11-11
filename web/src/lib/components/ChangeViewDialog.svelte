<script>
  import { tx } from '#lib/i18n/index.js';
  // A version of another file in the tree, shown read-only: its content is
  // read through this file's change endpoint, nothing of it can be edited.
  // Taking it over is a separate, explicit step (History tab).
  import Modal from './Modal.svelte';
  import DocView from './viewer/DocView.svelte';
  import { date } from '../format.js';

  let { doc, name, change, onclose } = $props();
  const title = $derived(tx('changeview_x_read_only', { name: change.readable && change.name ? change.name : name }));
</script>

<Modal {title} {onclose} wide>
  <p class="muted small">{change.author ? tx('changeview_version_by_x_of_x', { author: change.author, date: date(change.created_at) }) : tx('changeview_version_of_x', { date: date(change.created_at) })}</p>
  <div class="stage">
    <DocView file={{ document_id: doc.id, name, mime: change.mime ?? '', size: change.size ?? 0 }} contentBase={`/api/v1/documents/${doc.id}/changes/${change.ref}/content`} mode="peek" />
  </div>
</Modal>

<style>
  .stage { height: min(70vh, 720px); border: 1px solid var(--line); border-radius: var(--r-control); overflow: auto; margin-top: 8px; background: var(--stage); }
</style>
