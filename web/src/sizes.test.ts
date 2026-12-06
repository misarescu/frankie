import { expect, test } from "bun:test";
import { rowNote, sameSize, sizeChangeText, sizeText, type RoleSize, type RoleSizeRow } from "./sizes";

const small: RoleSize = { cpuRequest: "250m", cpuLimit: "1", memory: "1Gi" };
const row = (r: Partial<RoleSizeRow>): RoleSizeRow => ({ role: "coder", current: null, suggested: null, samples: 0, ...r });

test("M21 D276: a size reads as its CPU range and memory", () => {
  expect(sizeText(small)).toBe("CPU 250m to 1, memory 1Gi");
});

test("M21 D276: two sizes are the same only when every quantity is", () => {
  expect(sameSize(small, { ...small })).toBe(true);
  expect(sameSize(small, { ...small, memory: "2Gi" })).toBe(false);
  expect(sameSize(null, small)).toBe(false);
  expect(sameSize(null, null)).toBe(false);
});

test("M21 D276: a row says why it has no suggestion, and what the suggestion is from", () => {
  expect(rowNote(row({}), 5)).toBe("No finished steps measured yet.");
  expect(rowNote(row({ samples: 3 }), 5)).toBe("3 of 5 finished steps measured: not enough to suggest a size.");
  expect(rowNote(row({ samples: 12, suggested: small }), 5)).toBe("From the last 12 finished steps.");
  expect(rowNote(row({ samples: 12, suggested: small, current: { ...small } }), 5)).toBe("The size set is the suggested one.");
});

test("M21 D276: the history words a role's size change, and leaves other settings alone", () => {
  expect(sizeChangeText("pod_size.coder", "", "cpu 250m/1, memory 1Gi")).toBe("Pod size of coder set to cpu 250m/1, memory 1Gi");
  expect(sizeChangeText("pod_size.coder", "cpu 1/2, memory 3Gi", "")).toBe("Pod size of coder went back to the default (was cpu 1/2, memory 3Gi)");
  expect(sizeChangeText("pod_size.reviewer", "a", "b")).toBe("Pod size of reviewer changed from a to b");
  expect(sizeChangeText("flag_cleanup_days", "1", "2")).toBeUndefined();
});
