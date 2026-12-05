import { describe, expect, test } from "bun:test";
import { clockTime, shortDay, shortDayTime } from "./dates";

describe("shortDay", () => {
  const now = new Date("2026-12-05T12:00:00Z");
  test("a date this year has no year", () => {
    expect(shortDay("2026-12-04T10:00:00Z", now, "en-US", "UTC")).toBe("Dec 4");
  });
  test("a date of another year has it", () => {
    expect(shortDay("2025-11-30T10:00:00Z", now, "en-US", "UTC")).toBe("Nov 30, 2025");
  });
});

describe("shortDayTime and clockTime", () => {
  const now = new Date("2026-12-05T12:00:00Z");
  test("a day and its time", () => {
    expect(shortDayTime("2026-12-04T12:58:00Z", now, "en-US", "UTC")).toBe("Dec 4 · 12:58");
    expect(clockTime("2026-12-04T13:40:00Z", "en-US", "UTC")).toBe("13:40");
  });
});
