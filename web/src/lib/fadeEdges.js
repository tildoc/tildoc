// Svelte action for a scrolling list without a scroll bar: marks the edges past
// which there is more, so the CSS can fade them out.
export function fadeEdges(node) {
  const update = () => {
    node.classList.toggle('fade-top', node.scrollTop > 1);
    node.classList.toggle('fade-bottom', node.scrollTop + node.clientHeight < node.scrollHeight - 1);
  };
  const resized = new ResizeObserver(update);
  const changed = new MutationObserver(update);
  resized.observe(node);
  changed.observe(node, { childList: true, subtree: true, attributes: true, attributeFilter: ['hidden'] });
  node.addEventListener('scroll', update, { passive: true });
  update();
  return {
    destroy() {
      resized.disconnect();
      changed.disconnect();
      node.removeEventListener('scroll', update);
    }
  };
}
