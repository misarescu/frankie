import { useId } from "react";
import { Input } from "@/components/ui/input";
import { modelsFor, roleSetting, setRoleSetting, type Harness, type ModelCatalog, type RoleSetting } from "@/workflows";

const selectClass =
  "h-8 w-full min-w-0 rounded-md border border-line bg-card px-2 text-[13px] disabled:cursor-not-allowed disabled:opacity-50";

// RoleFields are a role's harness, model and budget as form fields (D169). The
// role's YAML is the one source: each field shows what the YAML says and a
// change writes just that line, so the form and the YAML next to it never
// disagree. models is what the platform serves, or null while it has not loaded
// or cannot be read, and the model is then typed.
export function RoleFields({ yaml, harnesses, defaultHarness, models, disabled, onChange }: {
  yaml: string;
  harnesses: Harness[];
  defaultHarness: string;
  models: ModelCatalog | null;
  disabled: boolean;
  onChange: (yaml: string) => void;
}) {
  const id = useId();
  const set = (key: RoleSetting) => (value: string) => onChange(setRoleSetting(yaml, key, value));
  const harness = roleSetting(yaml, "default_harness");
  const model = roleSetting(yaml, "default_model");
  const budget = roleSetting(yaml, "default_budget_usd");
  const selected = harnesses.find((h) => h.name === (harness || defaultHarness));
  const groups = models ? modelsFor(models.models, selected) : [];
  const listed = groups.some((g) => g.models.some((m) => m.ref === model));
  return (
    <div className="grid gap-3 sm:grid-cols-3">
      <div className="space-y-1">
        <label htmlFor={`${id}-harness`} className="text-xs font-medium">Harness</label>
        <select id={`${id}-harness`} className={selectClass} value={harness} disabled={disabled} onChange={(e) => set("default_harness")(e.target.value)}>
          <option value="">Platform default ({defaultHarness})</option>
          {harnesses.filter((h) => h.available && h.name !== defaultHarness || h.name === harness).map((h) => (
            <option key={h.name} value={h.name}>{h.name}</option>
          ))}
        </select>
        <p className="text-xs2 text-muted-fg">Runs a step of this role that names none.</p>
      </div>
      <div className="space-y-1">
        <label htmlFor={`${id}-model`} className="text-xs font-medium">Model</label>
        {models ? (
          <select id={`${id}-model`} className={selectClass} value={model} disabled={disabled} onChange={(e) => set("default_model")(e.target.value)}>
            <option value="">Platform default{models.default ? ` (${models.default})` : ""}</option>
            {model !== "" && !listed && <option value={model}>{model} (not offered to this harness)</option>}
            {groups.map((g) => (
              <optgroup key={g.provider} label={g.provider}>
                {g.models.map((m) => <option key={m.ref} value={m.ref}>{m.label || m.model}</option>)}
              </optgroup>
            ))}
          </select>
        ) : (
          <Input id={`${id}-model`} value={model} disabled={disabled} placeholder="provider/model, or empty for the platform default" className="mono"
            onChange={(e) => set("default_model")(e.target.value)} />
        )}
        <p className="text-xs2 text-muted-fg">
          {models ? `Models ${selected ? `${selected.name} can use` : "served here"}.` : "The platform's model list could not be loaded, so type the model."}
        </p>
      </div>
      <div className="space-y-1">
        <label htmlFor={`${id}-budget`} className="text-xs font-medium">Budget (USD)</label>
        <Input id={`${id}-budget`} type="number" min={0} max={1000} step="0.5" inputMode="decimal" value={budget} disabled={disabled}
          placeholder="Platform default" onChange={(e) => set("default_budget_usd")(e.target.value)} />
        <p className="text-xs2 text-muted-fg">Caps a step of this role that sets no budget of its own.</p>
      </div>
    </div>
  );
}
