// shortDay is a date as the mock's lists write it: "Dec 4", with the year only
// when it is not this one. Times are left out; a title or tooltip carries them.
export function shortDay(iso: string, now: Date = new Date(), locale?: string, timeZone?: string): string {
  const d = new Date(iso);
  const opts: Intl.DateTimeFormatOptions = { month: "short", day: "numeric", timeZone };
  if (d.getFullYear() !== now.getFullYear()) opts.year = "numeric";
  return d.toLocaleDateString(locale, opts);
}

// shortDayTime is a date and its time as the mock's detail lists write them: "Dec 4 · 12:58".
export function shortDayTime(iso: string, now: Date = new Date(), locale?: string, timeZone?: string): string {
  const time = new Date(iso).toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit", hour12: false, timeZone });
  return `${shortDay(iso, now, locale, timeZone)} · ${time}`;
}

// clockTime is a time of day: "13:40".
export const clockTime = (iso: string, locale?: string, timeZone?: string): string =>
  new Date(iso).toLocaleTimeString(locale, { hour: "2-digit", minute: "2-digit", hour12: false, timeZone });
