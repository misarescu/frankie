import { createContext, useCallback, useContext, useMemo, useRef, useState, type ReactNode } from "react";
import { addWindow, removeWindow, type OpenWindow } from "@/windows";

// A window's body gets close, which removes this window and no other.
export type WindowRender = (close: () => void) => ReactNode;

type Windows = { open: (kind: string, render: WindowRender) => number; close: (id: number) => void };
const WindowsContext = createContext<Windows | null>(null);

// The window a component renders in: its number among its kind, for the title.
export type WindowInfo = { num: number; close: () => void };
export const WindowContext = createContext<WindowInfo | null>(null);

let seq = 0;

// WindowsProvider holds the open windows above the pages (D229): a page opens
// one and it stays, with what was typed in it, when the page changes; each
// open is a new window, so two of a kind can be open side by side.
export function WindowsProvider({ children }: { children: ReactNode }) {
  const [wins, setWins] = useState<OpenWindow<WindowRender>[]>([]);
  const open = useCallback((kind: string, render: WindowRender) => {
    const id = ++seq;
    setWins((ws) => addWindow(ws, id, kind, render));
    return id;
  }, []);
  const close = useCallback((id: number) => setWins((ws) => removeWindow(ws, id)), []);
  const value = useMemo(() => ({ open, close }), [open, close]);
  return (
    <WindowsContext.Provider value={value}>
      {children}
      {wins.map((w) => <WindowHost key={w.id} win={w} close={() => setWins((ws) => removeWindow(ws, w.id))} />)}
    </WindowsContext.Provider>
  );
}

function WindowHost({ win, close }: { win: OpenWindow<WindowRender>; close: () => void }) {
  // The render runs once per window, so its body keeps its own state.
  const closeRef = useRef(close);
  closeRef.current = close;
  const info = useMemo(() => ({ num: win.num, close: () => closeRef.current() }), [win.num]);
  const [body] = useState(() => win.render(() => closeRef.current()));
  return <WindowContext.Provider value={info}>{body}</WindowContext.Provider>;
}

// useWindows opens windows. Outside the signed-in frame (tests, the sign-in
// page) there is nowhere to show one: open does nothing.
export function useWindows(): Windows {
  return useContext(WindowsContext) ?? noWindows;
}

const noWindows: Windows = { open: () => 0, close: () => {} };
