// The information of the PDF on screen, read once per opened file by PdfView
// and shown by DocDetails, in the preview and the viewer alike. Not kept beyond
// that: the same URL can show a newer version later.
export const pdfInfo = $state({ current: null });

let owner = null;

export function publishPdfInfo(who, info) {
  owner = who;
  pdfInfo.current = info;
}

// A closing view only clears what it published: the next one may already be up.
export function clearPdfInfo(who) {
  if (owner !== who) return;
  owner = null;
  pdfInfo.current = null;
}
