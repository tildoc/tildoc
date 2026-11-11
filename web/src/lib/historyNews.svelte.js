import { post } from './api.js';
import { SvelteSet } from 'svelte/reactivity';

// Files whose tree got something new in another file since the user last
// looked at it (History tab). File lists ask for the documents they show
// and mark those rows.
export const historyNews = new SvelteSet();

const LIMIT = 500; // per question (server limit)

// askHistoryNews replaces what is known about the given documents.
export async function askHistoryNews(ids) {
  ids = [...new Set(ids.filter(Boolean))].slice(0, LIMIT);
  if (!ids.length) return;
  try {
    const news = new Set((await post('/documents/changed-elsewhere', { ids })).ids);
    for (const id of ids) {
      if (news.has(id)) historyNews.add(id);
      else historyNews.delete(id);
    }
  } catch {
    // a marker is not worth an error message
  }
}

// seenHistory: the user looks at the tree of a document.
export function seenHistory(id) {
  historyNews.delete(id);
  post(`/documents/${id}/changes/seen`).catch(() => {});
}
