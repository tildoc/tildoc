<script>
  import { tx } from '#lib/i18n/index.js';
  import { untrack, onMount } from 'svelte';
  import Modal from './Modal.svelte';
  let { title, label = tx('common_name'), value = '', confirm = 'OK', type = 'text', onsubmit, onclose } = $props();
  let v = $state(untrack(() => value));
  let input;
  // once when the dialog opens: focus and select the name without its
  // extension. (As an $effect reading v it re-ran on every keystroke and
  // re-selected the text, so each key replaced everything typed before.)
  onMount(() => {
    input.focus();
    if (type !== 'text') return;
    const dot = v.lastIndexOf('.');
    input.setSelectionRange(0, dot > 0 ? dot : v.length);
  });
</script>

<Modal {title} {onclose}>
  <form onsubmit={(e) => { e.preventDefault(); const text = type === 'password' ? v : v.trim(); text && onsubmit(text); }}>
    <label>{label}<input bind:this={input} bind:value={v} {type} autocomplete={type === 'password' ? 'new-password' : 'off'} /></label>
    <div class="row end"><button type="button" onclick={onclose}>{tx('common_cancel')}</button><button class="primary" type="submit">{confirm}</button></div>
  </form>
</Modal>
