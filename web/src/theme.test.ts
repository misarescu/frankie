import { expect, test } from "bun:test";
import { nextChoice, themeChoices } from "./theme";

test("D225: the theme button moves from the system's theme to light, dark and back", () => {
  expect(themeChoices.map((c) => c.value)).toEqual(["system", "light", "dark"]);
  expect(nextChoice("system")).toBe("light");
  expect(nextChoice("light")).toBe("dark");
  expect(nextChoice("dark")).toBe("system");
});
