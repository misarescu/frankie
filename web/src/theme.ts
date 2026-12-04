// The theme (D141): the .dark class on <html>, from the person's choice
// (prefs.ts) or else the system's, applied before the first paint and kept in
// step with the system while no choice is stored.

import { loadTheme, resolveTheme, saveTheme, type Theme } from "./prefs";

const listeners = new Set<() => void>();
const media = () => (typeof matchMedia === "undefined" ? null : matchMedia("(prefers-color-scheme: dark)"));

export const currentTheme = (): Theme => resolveTheme(loadTheme(), media()?.matches ?? false);

function apply() {
  document.documentElement.classList.toggle("dark", currentTheme() === "dark");
  for (const l of listeners) l();
}

export function initTheme(): void {
  apply();
  media()?.addEventListener("change", apply);
}

export function setTheme(t: Theme): void {
  saveTheme(t);
  apply();
}

// ThemeChoice is what a person picks (D225): a theme, or the system's.
export type ThemeChoice = Theme | "system";

export const themeChoices: { value: ThemeChoice; label: string }[] = [
  { value: "system", label: "System" }, { value: "light", label: "Light" }, { value: "dark", label: "Dark" },
];

export const currentChoice = (): ThemeChoice => loadTheme() ?? "system";

export function setThemeChoice(c: ThemeChoice): void {
  saveTheme(c === "system" ? null : c);
  apply();
}

// nextChoice is the choice the sidebar's theme button moves to: system,
// light, dark, then system again.
export const nextChoice = (c: ThemeChoice): ThemeChoice => (c === "system" ? "light" : c === "light" ? "dark" : "system");

export function subscribeTheme(l: () => void): () => void {
  listeners.add(l);
  return () => { listeners.delete(l); };
}
