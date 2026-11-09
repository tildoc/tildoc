<script>
  import Confirm from './Confirm.svelte';
  import Prompt from './Prompt.svelte';
  import { dialog, answerDialog } from '../dialogs.svelte.js';
</script>

{#key dialog.current}
  {#if dialog.current?.kind === 'confirm'}
    <Confirm title={dialog.current.title} message={dialog.current.message} confirm={dialog.current.confirm} danger={dialog.current.danger}
      onconfirm={() => answerDialog(true)} onclose={() => answerDialog(false)} />
  {:else if dialog.current?.kind === 'text'}
    <Prompt title={dialog.current.title} label={dialog.current.label} value={dialog.current.value ?? ''} confirm={dialog.current.confirm}
      type={dialog.current.type} onsubmit={(v) => answerDialog(v)} onclose={() => answerDialog(null)} />
  {/if}
{/key}
