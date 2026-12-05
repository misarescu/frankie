import { autocompletion, closeBrackets, completionKeymap, type CompletionContext, type CompletionResult } from "@codemirror/autocomplete";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { markdown } from "@codemirror/lang-markdown";
import { yaml } from "@codemirror/lang-yaml";
import { bracketMatching, HighlightStyle, indentOnInput, syntaxHighlighting } from "@codemirror/language";
import { setDiagnostics, type Diagnostic } from "@codemirror/lint";
import { Compartment, EditorState, StateEffect, StateField, type Range } from "@codemirror/state";
import { Decoration, type DecorationSet, drawSelection, EditorView, highlightActiveLine, highlightActiveLineGutter, keymap, lineNumbers, WidgetType } from "@codemirror/view";
import { tags as t } from "@lezer/highlight";
import { useEffect, useRef } from "react";
import { modelLabel } from "@/workflow-files";
import { priceLabel, type ModelOption } from "@/workflows";

export type EditorProblem = { line: number; message: string; severity?: "error" | "warning" };

// The editor's look, from the page's own tokens so light and dark follow the
// theme with no second palette.
const theme = EditorView.theme({
  "&": { minHeight: "340px", maxHeight: "70vh", fontSize: "13px", color: "var(--fg)", backgroundColor: "var(--card)" },
  "&.cm-focused": { outline: "2px solid var(--ring)", outlineOffset: "-2px" },
  ".cm-scroller": { fontFamily: "var(--font-mono)", fontWeight: "500", lineHeight: "1.65", overflow: "auto" },
  ".cm-content": { caretColor: "var(--fg)", padding: "8px 0" },
  ".cm-line": { padding: "0 12px 0 8px" },
  ".cm-cursor": { borderLeftColor: "var(--fg)" },
  ".cm-gutters": { backgroundColor: "transparent", color: "var(--muted-fg)", border: "none" },
  ".cm-lineNumbers .cm-gutterElement": { minWidth: "38px", padding: "0 6px 0 0" },
  ".cm-activeLine": { backgroundColor: "color-mix(in srgb, var(--primary) 6%, transparent)" },
  ".cm-activeLineGutter": { backgroundColor: "transparent", color: "var(--fg)" },
  "&.cm-focused .cm-selectionBackground, .cm-selectionBackground, ::selection": { backgroundColor: "color-mix(in srgb, var(--primary) 22%, transparent)" },
  ".cm-tooltip": { backgroundColor: "var(--card)", color: "var(--fg)", border: "1px solid var(--border)", borderRadius: "0", boxShadow: "0 8px 24px rgb(0 0 0 / 0.18)" },
  ".cm-tooltip-autocomplete > ul": { fontFamily: "var(--font-mono)", maxHeight: "14em" },
  ".cm-tooltip-autocomplete ul li[aria-selected]": { backgroundColor: "var(--primary-soft)", color: "var(--fg)" },
  ".cm-completionDetail": { color: "var(--muted-fg)", fontStyle: "normal", marginLeft: "1em" },
  ".cm-diagnostic": { fontFamily: "var(--font-sans)", fontSize: "12px", padding: "4px 8px" },
  ".cm-diagnostic-error": { borderLeft: "3px solid var(--bad)" },
  ".cm-diagnostic-warning": { borderLeft: "3px solid var(--warn)" },
  ".cm-lintRange-error": { backgroundImage: "none", textDecoration: "underline wavy var(--bad)", textDecorationThickness: "1.5px", textUnderlineOffset: "4px" },
  ".cm-lintRange-warning": { backgroundImage: "none", textDecoration: "underline wavy var(--warn)", textDecorationThickness: "1.5px", textUnderlineOffset: "4px" },
  ".cm-problem-warning": { backgroundColor: "var(--warn-soft)" },
  ".cm-problem-error": { backgroundColor: "var(--bad-soft)" },
  // The mock's .dg: the problem under its line, a coloured bar, a triangle and the severity in bold capitals.
  ".cm-dg": { whiteSpace: "normal", margin: "2px 12px 4px 38px", padding: "6px 8px", borderLeft: "3px solid var(--warn)", backgroundColor: "var(--card)", font: "500 13px/1.45 var(--font-sans)", color: "var(--fg)" },
  ".cm-dg-error": { borderLeftColor: "var(--bad)" },
  ".cm-dg b": { color: "var(--warn)", textTransform: "uppercase", font: "600 11.5px var(--font-mono)", letterSpacing: ".05em", marginRight: "4px" },
  ".cm-dg-error b": { color: "var(--bad)" },
  ".cm-dg [data-t]::before": { content: "attr(data-t)" },
  ".cm-dg-icon": { color: "var(--warn)", marginRight: "6px", fontSize: "11px" },
  ".cm-dg-error .cm-dg-icon": { color: "var(--bad)" },
});

// The problem a line carries, drawn under it. The widget is part of the
// editor's content, so it moves with the line as the text changes.
class ProblemWidget extends WidgetType {
  constructor(readonly message: string, readonly severity: "error" | "warning") { super(); }
  eq(o: ProblemWidget) { return o.message === this.message && o.severity === this.severity; }
  // The words are generated content, so they are not part of the text a person
  // copies or a script reads from the editor; the note's label carries them.
  toDOM() {
    const el = document.createElement("div");
    el.className = `cm-dg cm-dg-${this.severity}`;
    el.setAttribute("role", "note");
    el.setAttribute("aria-label", `${this.severity}: ${this.message}`);
    el.dataset.message = this.message;
    const icon = document.createElement("span");
    icon.className = "cm-dg-icon";
    icon.dataset.t = "\u25B2";
    const word = document.createElement("b");
    word.dataset.t = this.severity;
    const msg = document.createElement("span");
    msg.dataset.t = this.message;
    for (const c of [icon, word, msg]) c.setAttribute("aria-hidden", "true");
    el.append(icon, word, msg);
    return el;
  }
  ignoreEvent() { return true; }
}

const setProblemRows = StateEffect.define<EditorProblem[]>();

const problemRows = StateField.define<DecorationSet>({
  create: () => Decoration.none,
  update(rows, tr) {
    rows = rows.map(tr.changes);
    for (const e of tr.effects) {
      if (!e.is(setProblemRows)) continue;
      const doc = tr.state.doc;
      const ranges: Range<Decoration>[] = [];
      for (const p of e.value) {
        const line = doc.line(Math.min(Math.max(p.line, 1), doc.lines));
        const severity = p.severity ?? "error";
        ranges.push(Decoration.line({ class: `cm-problem-${severity}` }).range(line.from));
        ranges.push(Decoration.widget({ widget: new ProblemWidget(p.message, severity), block: true, side: 1 }).range(line.to));
      }
      rows = Decoration.set(ranges, true);
    }
    return rows;
  },
  provide: (f) => EditorView.decorations.from(f),
});

const highlight = HighlightStyle.define([
  { tag: [t.propertyName, t.definition(t.propertyName)], color: "var(--primary)", fontWeight: "600" },
  { tag: [t.separator, t.punctuation], color: "var(--muted-fg)" },
  { tag: [t.string, t.special(t.string)], color: "var(--ok)" },
  { tag: [t.number, t.bool, t.null, t.atom], color: "var(--warn)" },
  { tag: [t.comment, t.lineComment], color: "var(--muted-fg)", fontStyle: "italic" },
  { tag: [t.meta, t.keyword, t.operator], color: "var(--muted-fg)" },
  { tag: t.heading, color: "var(--fg)", fontWeight: "600" },
  { tag: t.strong, fontWeight: "600" },
  { tag: t.emphasis, fontStyle: "italic" },
  { tag: [t.link, t.url], color: "var(--primary)" },
  { tag: t.monospace, color: "var(--warn)" },
  { tag: t.quote, color: "var(--muted-fg)" },
]);

// A model ref typed after `model:` completes to the models the platform serves.
// A completion's `from` is where the typed word starts.
export function modelCompletions(models: ModelOption[]) {
  return (ctx: CompletionContext): CompletionResult | null => {
    const m = ctx.matchBefore(/(?:^|[\s,{])(?:default_)?model:[ \t]*[^\s,}]*/);
    if (!m) return null;
    const typed = /[^\s,{:]*$/.exec(m.text)![0];
    return {
      from: m.to - typed.length,
      options: models.map((o) => ({ label: o.ref, detail: [modelLabel(o), priceLabel(o)].filter(Boolean).join("  "), type: "constant" })),
      validFor: /^[^\s,}]*$/,
    };
  };
}

// CodeEditor is a CodeMirror 6 editor of one file: YAML or Markdown, line
// numbers, problems of the control plane as underlines and gutter marks on the
// lines they name, and model refs that complete. The text is the parent's: it
// is told on every change and may replace it from outside.
export function CodeEditor({ value, onChange, language, readOnly = false, label, problems = [], models = [], onCursorLine, reveal, className }: {
  value: string;
  onChange?: (text: string) => void;
  language: "yaml" | "markdown";
  readOnly?: boolean;
  label: string;
  problems?: EditorProblem[];
  models?: ModelOption[];
  onCursorLine?: (line: number) => void;
  // Move the cursor to a line and scroll to it; `n` makes the same line asked twice move again.
  reveal?: { line: number; n: number };
  className?: string;
}) {
  const host = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  // The latest callbacks, so the editor is made once.
  const cb = useRef({ onChange, onCursorLine, models });
  cb.current = { onChange, onCursorLine, models };
  const readOnlyCompartment = useRef(new Compartment());

  useEffect(() => {
    const el = host.current;
    if (!el) return;
    const v = new EditorView({
      parent: el,
      state: EditorState.create({
        doc: value,
        extensions: [
          lineNumbers(), highlightActiveLineGutter(), history(), drawSelection(), indentOnInput(), bracketMatching(), closeBrackets(), highlightActiveLine(),
          syntaxHighlighting(highlight), theme, problemRows,
          language === "yaml" ? yaml() : markdown(), EditorView.lineWrapping,
          autocompletion({ override: language === "yaml" ? [(ctx) => modelCompletions(cb.current.models)(ctx)] : [] }),
          keymap.of([...completionKeymap, ...historyKeymap, ...defaultKeymap, indentWithTab]),
          readOnlyCompartment.current.of([EditorState.readOnly.of(readOnly), EditorView.editable.of(!readOnly)]),
          EditorView.contentAttributes.of({ "aria-label": label, "aria-multiline": "true" }),
          EditorView.updateListener.of((u) => {
            if (u.docChanged) cb.current.onChange?.(u.state.doc.toString());
            if (u.selectionSet || u.docChanged) cb.current.onCursorLine?.(u.state.doc.lineAt(u.state.selection.main.head).number);
          }),
        ],
      }),
    });
    // A scrolling region a keyboard can reach even when the text is read only.
    v.scrollDOM.tabIndex = 0;
    view.current = v;
    return () => { v.destroy(); view.current = null; };
    // One editor per file and language: the parent keys it by file.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [language, label]);

  // The text changed from outside the editor: a form edit, a revert.
  useEffect(() => {
    const v = view.current;
    if (v && v.state.doc.toString() !== value) {
      const head = Math.min(v.state.selection.main.head, value.length);
      v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: value }, selection: { anchor: head } });
    }
  }, [value]);

  useEffect(() => {
    view.current?.dispatch({ effects: readOnlyCompartment.current.reconfigure([EditorState.readOnly.of(readOnly), EditorView.editable.of(!readOnly)]) });
  }, [readOnly]);

  useEffect(() => {
    const v = view.current;
    if (!v || !reveal) return;
    const line = v.state.doc.line(Math.min(Math.max(reveal.line, 1), v.state.doc.lines));
    v.dispatch({ selection: { anchor: line.from }, effects: EditorView.scrollIntoView(line.from, { y: "center" }) });
    v.focus();
  }, [reveal]);

  const key = JSON.stringify(problems);
  useEffect(() => {
    const v = view.current;
    if (!v) return;
    const doc = v.state.doc;
    const diagnostics: Diagnostic[] = problems.map((p) => {
      const line = doc.line(Math.min(Math.max(p.line, 1), doc.lines));
      const text = line.text;
      const indent = text.length - text.trimStart().length;
      return { from: line.from + indent, to: Math.max(line.to, line.from + indent + 1), severity: p.severity ?? "error", message: p.message };
    });
    v.dispatch(setDiagnostics(v.state, diagnostics), { effects: setProblemRows.of(problems) });
    // problems are compared by value through key
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, value]);

  return <div ref={host} className={className} data-language={language} />;
}
