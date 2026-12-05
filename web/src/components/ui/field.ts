// fieldClass is what every text field, text area and select shares (the mock's
// inputs): 36px tall, 14px text on the card, a square edge. It resets the
// type so a field-label wrapped around it does not set it in mono capitals.
export const fieldClass =
  "w-full min-w-0 border border-edge bg-card px-2.5 font-sans text-sm font-normal tracking-normal text-fg normal-case pointer-coarse:text-base placeholder:text-muted-fg disabled:cursor-not-allowed disabled:opacity-50 aria-invalid:border-bad";
