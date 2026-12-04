import { Dialog as DialogPrimitive } from "radix-ui";
import { Children, createContext, isValidElement, useContext, useEffect, useRef, useState, type ComponentProps, type PointerEvent as ReactPointerEvent } from "react";
import { WindowContext } from "@/components/app/windows";
import { cn } from "@/lib/utils";
import { leavesPage } from "@/windows";

// A dialog is a window (D225, D229): it does not block the page, a person
// drags it by its title bar, several can be open at once, each opening a
// little below and to the right of the last, and the one clicked comes to the
// front. Only its close button, Escape or its own buttons close it, or a link
// in it followed to another page. Opened through useWindows, it stays open
// when the page changes.
export function Dialog({ modal = false, ...props }: ComponentProps<typeof DialogPrimitive.Root>) {
  return <DialogPrimitive.Root modal={modal} {...props} />;
}
export const DialogTrigger = DialogPrimitive.Trigger;
export const DialogClose = DialogPrimitive.Close;
export const DialogPortal = DialogPrimitive.Portal;

type AutoFocus = { onOpenAutoFocus?: (e: Event) => void; onCloseAutoFocus?: (e: Event) => void };

// useReturnFocus gives focus back to what had it when a dialog opened, as
// Radix does only for a dialog opened by its own Trigger; ours open from
// state (a button's onClick, a 401), and focus would otherwise fall to the
// page. When that is gone (a menu item), the dialog's own onCloseAutoFocus
// decides.
export function useReturnFocus({ onOpenAutoFocus, onCloseAutoFocus }: AutoFocus): Required<AutoFocus> {
  const opener = useRef<Element | null>(null);
  return {
    onOpenAutoFocus: (e) => { opener.current = document.activeElement; onOpenAutoFocus?.(e); },
    onCloseAutoFocus: (e) => {
      const el = opener.current;
      if (el instanceof HTMLElement && el.isConnected && el !== document.body) {
        e.preventDefault();
        el.focus();
        return;
      }
      onCloseAutoFocus?.(e);
    },
  };
}

// The windows open now, for where the next one opens, and the top of the stack.
let open = 0;
let top = 50;

type Drag = { onPointerDown: (e: ReactPointerEvent<HTMLElement>) => void };
const DragContext = createContext<Drag | null>(null);

const closeClass = "grid size-[34px] shrink-0 cursor-pointer place-items-center text-xl leading-none text-fg hover:bg-bad hover:text-white pointer-coarse:size-11";

export function DialogContent({ className, children, showClose = true, onOpenAutoFocus, onCloseAutoFocus, onInteractOutside, style, ...props }:
  ComponentProps<typeof DialogPrimitive.Content> & { showClose?: boolean }) {
  const focus = useReturnFocus({ onOpenAutoFocus, onCloseAutoFocus });
  const ref = useRef<HTMLDivElement>(null);
  const [slot] = useState(() => open);
  const [z, setZ] = useState(() => ++top);
  const [at, setAt] = useState<{ left: number; top: number } | null>(null);
  useEffect(() => {
    open++;
    return () => { open--; };
  }, []);

  const drag: Drag = {
    onPointerDown: (e) => {
      if (e.button !== 0 || (e.target as HTMLElement).closest("button")) return;
      const el = ref.current;
      if (!el) return;
      const r = el.getBoundingClientRect();
      const dx = e.clientX - r.left, dy = e.clientY - r.top;
      const bar = e.currentTarget;
      bar.setPointerCapture(e.pointerId);
      setAt({ left: r.left, top: r.top });
      const move = (ev: PointerEvent) => setAt({
        left: Math.min(Math.max(ev.clientX - dx, 0), window.innerWidth - 80),
        top: Math.min(Math.max(ev.clientY - dy, 0), window.innerHeight - 40),
      });
      const up = () => {
        bar.removeEventListener("pointermove", move);
        bar.removeEventListener("pointerup", up);
        bar.removeEventListener("pointercancel", up);
      };
      bar.addEventListener("pointermove", move);
      bar.addEventListener("pointerup", up);
      bar.addEventListener("pointercancel", up);
    },
  };
  const win = useContext(WindowContext);
  const offset = (slot % 8) * 28;
  const place = at
    ? { left: at.left, top: at.top, translate: "none" }
    : { top: `calc(64px + ${offset}px)`, left: `calc(50% + ${offset}px)` };

  return (
    <DialogPortal>
      <DialogPrimitive.Content
        ref={ref}
        data-slot="dialog-content"
        onPointerDownCapture={() => setZ(++top)}
        onClickCapture={(e) => { if (win && leavesPage(e.target, e)) setTimeout(win.close, 0); }}
        onInteractOutside={(e) => { e.preventDefault(); onInteractOutside?.(e); }}
        className={cn(
          "fixed flex max-h-[calc(100dvh-80px)] max-md:max-h-[calc(100dvh-144px)] w-[min(540px,calc(100%-24px))] -translate-x-1/2 flex-col bg-card text-fg shadow-[0_14px_36px_rgba(0,0,0,0.24)] outline-1 -outline-offset-1 outline-edge",
          className,
        )}
        style={{ ...place, zIndex: z, ...style }}
        {...props}
        {...focus}
      >
        <DragContext.Provider value={drag}>
          <div className="flex min-h-0 flex-col gap-2.5 overflow-auto p-3 [&_[data-slot=dialog-header]:first-child]:-mx-3 [&_[data-slot=dialog-header]:first-child]:-mt-3">
            {children}
          </div>
          {showClose && (
            <DialogPrimitive.Close className={cn(closeClass, "absolute top-1 right-1")} aria-label="Close">×</DialogPrimitive.Close>
          )}
        </DragContext.Provider>
      </DialogPrimitive.Content>
    </DialogPortal>
  );
}

// DialogHeader is the window's title bar, which drags it, holding its title;
// what else it holds (a description) follows below the bar.
export function DialogHeader({ className, children, ...props }: ComponentProps<"div">) {
  const drag = useContext(DragContext);
  const all = Children.toArray(children);
  const titles = all.filter((c) => isValidElement(c) && c.type === DialogTitle);
  const rest = all.filter((c) => !titles.includes(c));
  if (!drag) {
    return <div data-slot="dialog-header" className={cn("flex flex-col gap-1", className)} {...props}>{children}</div>;
  }
  return (
    <div data-slot="dialog-header" className={cn("flex flex-col gap-2.5", className)} {...props}>
      <div
        onPointerDown={drag.onPointerDown}
        className="flex min-h-[42px] cursor-move touch-none items-center gap-2 border-b border-edge bg-primary-soft py-1 pr-12 pl-3 select-none pointer-coarse:min-h-[52px]"
      >
        <span aria-hidden="true" className="text-xs tracking-[-2px] text-muted-fg">⋮⋮</span>
        {titles}
      </div>
      {rest.length > 0 && <div className="flex flex-col gap-1 px-3">{rest}</div>}
    </div>
  );
}

export function DialogFooter({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="dialog-footer" className={cn("mt-1.5 flex flex-wrap justify-end gap-2", className)} {...props} />;
}

// DialogTitle numbers a window when another of its kind was open first
// ("New issue · 2", D229).
export function DialogTitle({ className, children, ...props }: ComponentProps<typeof DialogPrimitive.Title>) {
  const win = useContext(WindowContext);
  return (
    <DialogPrimitive.Title data-slot="dialog-title" className={cn("display min-w-0 flex-1 text-[15px] leading-tight", className)} {...props}>
      {children}{win && win.num > 1 ? ` · ${win.num}` : null}
    </DialogPrimitive.Title>
  );
}

export function DialogDescription({ className, ...props }: ComponentProps<typeof DialogPrimitive.Description>) {
  return <DialogPrimitive.Description data-slot="dialog-description" className={cn("text-[13px] text-muted-fg", className)} {...props} />;
}
