// Editing an issue's spec on its page (M12, D153, D157): the write, and the
// words around it. Whose text an edit changes follows who owns it, and the
// control plane says which on the issue (spec_edit): a draft's text lives on
// the provider, a refined spec waiting for approval is Frankie's proposal, and
// from ready on Frankie's own copy is the one kept.

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

export type SpecEditMode = "source" | "proposal" | "copy" | "locked";

export type SpecEditState = { mode: SpecEditMode; reason?: string };

// One edit made in the page, for the Activity tab.
export type SpecEditLog = { at: string; by: string; kind: "source" | "proposal" | "copy"; note?: string };

export type SpecEditReply = { kind: "source" | "proposal" | "copy"; warning?: string };

// SourceChangedError is a draft's save refused because the provider issue
// changed after the page read it: Newer is what it says now.
export class SourceChangedError extends Error {
  constructor(readonly newer: { spec: string; updated_at: string }) {
    super("The issue changed on its source since you opened it.");
  }
}

// editSpec saves a spec. A draft's save carries base, the provider's
// updated_at the page last saw; the other modes ignore it.
export async function editSpec(fetchFn: Fetch, key: string, spec: string, base?: string): Promise<SpecEditReply> {
  const r = await fetchFn(`/api/issues/${encodeURIComponent(key)}/spec`, {
    method: "PUT",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ spec, ...(base ? { base_updated_at: base } : {}) }),
  });
  if (r.status === 409) {
    const text = await r.text();
    try {
      const body = JSON.parse(text) as { code?: string; newer?: { spec: string; updated_at: string } };
      if (body.code === "source_changed" && body.newer) throw new SourceChangedError(body.newer);
    } catch (e) {
      if (e instanceof SourceChangedError) throw e;
    }
    throw new Error(text.trim() || "status 409");
  }
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
  return (await r.json()) as SpecEditReply;
}

// specEditOf is what the page may do with the spec: a control plane older
// than D157 sends nothing, and then there is no editor.
export function specEditOf(is: { spec_edit?: SpecEditState }): SpecEditState {
  return is.spec_edit ?? { mode: "locked" };
}

const owners: Record<Exclude<SpecEditMode, "locked">, { title: string; hint: string; save: string }> = {
  source: {
    title: "Edit the spec",
    hint: "This draft follows its source issue: saving writes the text there, and the next sync reads it back.",
    save: "Save to the source issue",
  },
  proposal: {
    title: "Edit the refined spec",
    hint: "You are editing the refiner's proposal. Approving it makes this text the spec; the refiner's note stays, marked as edited.",
    save: "Save the refined spec",
  },
  copy: {
    title: "Edit the spec",
    hint: "The factory keeps its own copy of this spec. Saving changes that copy and adds a comment with the new text on the source issue.",
    save: "Save the spec",
  },
};

export function editorWords(mode: Exclude<SpecEditMode, "locked">) {
  return owners[mode];
}

// editedNote is the mark on a refined spec a person changed.
export const editedNote = (by: string): string => `edited by ${by}`;
