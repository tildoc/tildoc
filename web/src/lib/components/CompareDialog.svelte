<script>
  import { tx } from '#lib/i18n/index.js';
  // A text change next to the holder's current version, before it is taken
  // over. Text files only: other content is taken over as it is.
  import Modal from './Modal.svelte';
  import { errorToast } from '../state.svelte.js';

  let { doc, name, change, onclose, onadopt } = $props();
  let host = $state();
  let ready = $state(false);
  $effect(() => {
    let view;
    let gone = false;
    const text = (url) => fetch(url, { credentials: 'same-origin' }).then((r) => {
      if (!r.ok) throw new Error(r.statusText);
      return r.text();
    });
    Promise.all([
      text(`/api/v1/documents/${doc.id}/content`),
      text(`/api/v1/documents/${doc.id}/changes/${change.ref}/content`),
      import('../editor/cm.js')
    ]).then(async ([mine, theirs, cm]) => {
      if (gone) return;
      view = await cm.createDiff({ parent: host, original: mine, modified: theirs, lang: cm.languageName(name, doc.mime) });
      ready = true;
    }).catch((e) => {
      errorToast(e);
      onclose();
    });
    return () => {
      gone = true;
      view?.destroy();
    };
  });
</script>

<Modal title={tx('comparedialog_compare_and_take_over')} {onclose} wide>
  <p class="muted small">{tx('comparedialog_your_current_version_against_the_change')}</p>
  <div class="diff" bind:this={host} aria-busy={!ready}></div>
  <div class="row end">
    <button type="button" onclick={onclose}>{tx('common_cancel')}</button>
    <button class="primary" onclick={onadopt} disabled={!ready}>{tx('comparedialog_take_over_as_a_new_version')}</button>
  </div>
</Modal>

<style>
  .diff { height: min(60vh, 560px); border: 1px solid var(--line); border-radius: var(--r-control); overflow: hidden; margin: 8px 0 14px; }
</style>
