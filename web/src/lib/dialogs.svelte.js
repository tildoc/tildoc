// Questions to the user, always as an overlay. One dialog at a time, shown by
// DialogHost in the layout; a new question cancels one still open.
export const dialog = $state({ current: null });

function open(options) {
  answerDialog(options.kind === 'confirm' ? false : null);
  return new Promise((resolve) => {
    dialog.current = { ...options, resolve };
  });
}

export function answerDialog(value) {
  const d = dialog.current;
  dialog.current = null;
  d?.resolve(value);
}

// askConfirm resolves to true or false: { title, message, confirm, danger }.
export const askConfirm = (options) => open({ ...options, kind: 'confirm' });

// askText resolves to the text, or null: { title, label, value, confirm, type }.
export const askText = (options) => open({ ...options, kind: 'text' });
