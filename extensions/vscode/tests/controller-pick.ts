// Accept the first choice in each native single-select Quick Pick.
export function pickFirst() {
  let accept!: () => void;
  return {
    items: [] as unknown[],
    get selectedItems() { return this.items.slice(0, 1); },
    onDidAccept(listener: () => void) { accept = listener; },
    onDidTriggerButton() {},
    onDidHide() {},
    show() { accept(); },
    dispose() {},
  };
}
