<script>
  import { tx, labels } from '#lib/i18n/index.js';
  import { date } from '../format.js';
  // What a PDF says about itself. The values are the file's own claims: Svelte
  // shows them as plain text, and nothing here may turn them into links.
  let { info } = $props();

  const rowLabel = labels({
    title: 'pdfinfo_title', author: 'pdfinfo_author', subject: 'pdfinfo_subject', keywords: 'pdfinfo_keywords',
    created: 'pdfinfo_created', modified: 'pdfinfo_modified', creator: 'pdfinfo_creator', producer: 'pdfinfo_producer',
    version: 'pdfinfo_version', language: 'pdfinfo_language', pages: 'docdetails_pages', page_size: 'pdfinfo_page_size',
    linearized: 'pdfinfo_linearized', forms: 'pdfinfo_forms', xfa: 'pdfinfo_xfa', signatures: 'pdfinfo_signatures',
    encryption: 'pdfinfo_encryption', encrypted: 'pdfinfo_encryption'
  });
  const restrictionLabel = labels({
    print: 'pdfinfo_perm_print', print_high: 'pdfinfo_perm_print_high', copy: 'pdfinfo_perm_copy',
    copy_accessibility: 'pdfinfo_perm_copy_accessibility', modify: 'pdfinfo_perm_modify',
    annotate: 'pdfinfo_perm_annotate', fill_forms: 'pdfinfo_perm_fill_forms', assemble: 'pdfinfo_perm_assemble'
  });
</script>

<div class="pdfinfo">
  <p class="muted">{tx('pdfinfo_claims')}</p>
  <dl>
    {#each info.rows as r (r.id)}
      <dt>{rowLabel[r.id]}</dt>
      <dd>
        {#if r.text !== undefined}<bdi>{r.text}</bdi>
        {:else if r.date}{date(r.date)}
        {:else if r.count}{r.count}
        {:else if r.mm}{tx('pdfinfo_mm', { width: r.mm[0], height: r.mm[1] })}
        {:else}{r.yes ? tx('pdfinfo_yes') : tx('pdfinfo_no')}{/if}
      </dd>
    {/each}
  </dl>
  {#if info.signed}<p class="muted">{tx('pdfinfo_signature_not_checked')}</p>{/if}
  {#if info.restrictions}
    <h3>{tx('pdfinfo_restrictions')}</h3>
    <p class="muted">{tx('pdfinfo_restrictions_hint')}</p>
    <dl>
      {#each info.restrictions as r (r.id)}
        <dt>{restrictionLabel[r.id]}</dt>
        <dd>{r.allowed ? tx('pdfinfo_allowed') : tx('pdfinfo_not_allowed')}</dd>
      {/each}
    </dl>
  {/if}
</div>

<style>
  .pdfinfo p { margin: 0 0 12px; font-size: var(--t-sm); }
  .pdfinfo h3 { margin: 16px 0 6px; font-size: var(--t-md); font-weight: 600; }
  dl { display: grid; grid-template-columns: max-content 1fr; gap: 6px 14px; margin: 0 0 12px; font-size: var(--t-sm); }
  dt { color: var(--ink-2); }
  dd { margin: 0; min-width: 0; overflow-wrap: anywhere; }
</style>
