import { cn } from "@/lib/utils";

// StarMark is Frankie's mark (D223): an original five-point star in the
// primary colour with a gold centre. web/favicon.svg is the same drawing.
export function StarMark({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 24 24" aria-hidden="true" className={cn("size-6 shrink-0", className)}>
      <path d="M12 1.8l2.9 6.6 7.2.7-5.4 4.8 1.6 7.1L12 17.3 5.7 21l1.6-7.1L1.9 9.1l7.2-.7z" fill="var(--primary)" />
      <circle cx="12" cy="12" r="2.3" fill="var(--gold)" />
    </svg>
  );
}
