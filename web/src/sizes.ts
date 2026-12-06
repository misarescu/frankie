// Pod sizes per role (M21, D276): what a project sets, what recent runs
// suggest, and the platform's cap.

export type RoleSize = { cpuRequest: string; cpuLimit: string; memory: string };

export type RoleSizeRow = {
  role: string;
  // The size the project sets; null when the role gets the chart's.
  current: RoleSize | null;
  // What the role's recent steps call for; null without enough of them.
  suggested: RoleSize | null;
  samples: number;
  updatedBy?: string;
  updatedAt?: string;
};

export type RoleSizes = {
  // The platform's podResources.max; empty strings when there is none.
  cap: { cpu: string; memory: string };
  minSamples: number;
  roles: RoleSizeRow[];
};

// sizeText words a size: CPU request and limit, then memory.
export function sizeText(s: RoleSize): string {
  return `CPU ${s.cpuRequest} to ${s.cpuLimit}, memory ${s.memory}`;
}

export function sameSize(a: RoleSize | null, b: RoleSize | null): boolean {
  return a !== null && b !== null && a.cpuRequest === b.cpuRequest && a.cpuLimit === b.cpuLimit && a.memory === b.memory;
}

// rowNote says why a row has nothing to apply, or what applying does.
export function rowNote(r: RoleSizeRow, minSamples: number): string {
  if (r.suggested === null) {
    return r.samples === 0
      ? "No finished steps measured yet."
      : `${r.samples} of ${minSamples} finished steps measured: not enough to suggest a size.`;
  }
  if (sameSize(r.current, r.suggested)) return "The size set is the suggested one.";
  return `From the last ${r.samples} finished steps.`;
}

// sizeChangeText words an entry of the settings' history for a role's size; the
// setting is "pod_size.<role>" and each side is a size as the server wrote it,
// empty for none (the chart's size).
export function sizeChangeText(setting: string, from: string, to: string): string | undefined {
  const prefix = "pod_size.";
  if (!setting.startsWith(prefix)) return undefined;
  const role = setting.slice(prefix.length);
  if (to === "") return `Pod size of ${role} went back to the default (was ${from})`;
  if (from === "") return `Pod size of ${role} set to ${to}`;
  return `Pod size of ${role} changed from ${from} to ${to}`;
}
