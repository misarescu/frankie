import { autocompletion, closeBrackets, completionKeymap, type CompletionContext, type CompletionResult } from "@codemirror/autocomplete";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { markdown } from "@codemirror/lang-markdown";
import { yaml } from "@codemirror/lang-yaml";
import { bracketMatching, HighlightStyle, indentOnInput, syntaxHighlighting } from "@codemirror/language";
import { lintGutter, setDiagnostics, type Diagnostic } from "@codemirror/lint";
import { Compartment, EditorState } from "@codemirror/state";
import { drawSelection, EditorView, highlightActiveLine, highlightActiveLineGutter, keymap, lineNumbers } from "@codemirror/view";
import { tags as t } from "@lezer/highlight";
import { useEffect, useRef } from "react";
import { modelLabel } from "@/workflow-files";
import { priceLabel, type ModelOption } from "@/workflows";

export type EditorProblem = { line: number; message: string; severity?: "error" | "warning" };

// The editor's look, from the page's own tokens so light and dark follow the
// theme with no second palette.
const theme = EditorView.theme({
  "&": { height: "100%", fontSize: "12.5px", color: "var(--fg)", backgroundColor: "var(--card)" },
  "&.cm-focused": { outline: "2px solid var(--ring)", outlineOffset: "-2px" },
  ".cm-scroller": { fontFamily: "var(--font-mono)", lineHeight: "1.6", overflow: "auto" },
  ".cm-content": { caretColor: "var(--fg)", padding: "8px 0" },
  ".cm-cursor": { borderLeftColor: "var(--fg)" },
  ".cm-gutters": { backgroundColor: "var(--code)", color: "var(--muted-fg)", border: "none", borderRight: "1px solid var(--border)" },
  ".cm-activeLine": { backgroundColor: "color-mix(in srgb, var(--primary) 6%, transparent)" },
  ".cm-activeLineGutter": { backgroundColor: "var(--hover)", color: "var(--fg)" },
  "&.cm-focused .cm-selectionBackground, .cm-selectionBackground, ::selection": { backgroundColor: "color-mix(in srgb, var(--primary) 22%, transparent)" },
  ".cm-tooltip": { backgroundColor: "var(--card)", color: "var(--fg)", border: "1px solid var(--border)", borderRadius: "8px", boxShadow: "0 8px 24px rgb(0 0 0 / 0.18)" },
  ".cm-tooltip-autocomplete > ul": { fontFamily: "var(--font-mono)", maxHeight: "14em" },
  ".cm-tooltip-autocomplete ul li[aria-selected]": { backgroundColor: "var(--primary-soft)", color: "var(--fg)" },
  ".cm-completionDetail": { color: "var(--muted-fg)", fontStyle: "normal", marginLeft: "1em" },
  ".cm-diagnostic": { fontFamily: "var(--font-sans)", fontSize: "12px", padding: "4px 8px" },
  ".cm-diagnostic-error": { borderLeft: "3px solid var(--bad)" },
  ".cm-diagnostic-warning": { borderLeft: "3px solid var(--warn)" },
  ".cm-lintRange-error": { backgroundImage: "none", textDecoration: "underline wavy var(--bad)", textUnderlineOffset: "3px" },
  ".cm-lintRange-warning": { backgroundImage: "none", textDecoration: "underline wavy var(--warn)", textUnderlineOffset: "3px" },
  ".cm-lint-marker-error": { content: "none" },
});

const highlight = HighlightStyle.define([
  { tag: [t.propertyName, t.definition(t.propertyName)], color: "var(--primary)" },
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
          syntaxHighlighting(highlight), theme, lintGutter(),
          language === "yaml" ? yaml() : [markdown(), EditorView.lineWrapping],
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
    v.dispatch(setDiagnostics(v.state, diagnostics));
    // problems are compared by value through key
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, value]);

  return <div ref={host} className={className} data-language={language} />;
}
