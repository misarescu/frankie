// Windows are opened by pages but belong to the app (D229): each open adds a
// new window, numbered among the open windows of its kind, and it stays open
// across page changes until it is closed.

export type OpenWindow<R> = { id: number; kind: string; num: number; render: R };

// addWindow appends a window of kind: the first open one of a kind is 1, a
// second while the first is open is 2, and so on from the highest open number.
export function addWindow<R>(list: OpenWindow<R>[], id: number, kind: string, render: R): OpenWindow<R>[] {
  const nums = list.filter((w) => w.kind === kind).map((w) => w.num);
  const num = nums.length === 0 ? 1 : Math.max(...nums) + 1;
  return [...list, { id, kind, num, render }];
}

export function removeWindow<R>(list: OpenWindow<R>[], id: number): OpenWindow<R>[] {
  return list.filter((w) => w.id !== id);
}

// windowTitle is a window's title with its number when another of its kind
// was open first ("New issue · 2").
export function windowTitle(title: string, num: number): string {
  return num > 1 ? `${title} · ${num}` : title;
}

// leavesPage says whether a click inside a window follows a link to another
// page of the app, after which the window closes (the mock's "leaving").
export function leavesPage(target: EventTarget | null, e: { metaKey: boolean; ctrlKey: boolean; shiftKey: boolean; button: number }): boolean {
  if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) return false;
  if (typeof Element === "undefined" || !(target instanceof Element)) return false;
  const a = target.closest("a[href]");
  if (!a || a.getAttribute("target") === "_blank") return false;
  const href = a.getAttribute("href") ?? "";
  return href.startsWith("/") && !href.startsWith("//");
}
