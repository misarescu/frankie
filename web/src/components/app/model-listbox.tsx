import { CheckIcon } from "lucide-react";
import { useId } from "react";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";
import { modelLabel } from "@/workflow-files";
import { modelsFor, priceLabel, type Harness, type ModelCatalog } from "@/workflows";

// ModelListbox picks a model by its label and price, from the models the
// harness can serve (D48, D170), with the default of whatever the step falls
// back to on top. models is null while the platform's list has not loaded or
// cannot be read, and the ref is typed then. A ref that is set but not offered
// stays visible, marked, so nothing is hidden from the person editing it.
export function ModelListbox({ models, harness, value, onChange, defaultLabel, disabled, label }: {
  models: ModelCatalog | null;
  harness: Harness | undefined;
  value: string;
  onChange: (ref: string) => void;
  defaultLabel: string;
  disabled: boolean;
  label: string;
}) {
  const id = useId();
  if (!models) {
    return (
      <div className="space-y-1">
        <span id={id} className="block field-label">{label}</span>
        <Input aria-labelledby={id} value={value} disabled={disabled} placeholder="provider/model, or empty for the default" className="mono"
          onChange={(e) => onChange(e.target.value)} />
        <p className="text-xs2 text-muted-fg">The platform's model list could not be loaded, so type the model.</p>
      </div>
    );
  }
  const groups = modelsFor(models.models, harness);
  const listed = groups.some((g) => g.models.some((m) => m.ref === value));
  const row = (selected: boolean, text: string, price: string, ref: string, hint?: string) => (
    <button key={ref || "default"} type="button" role="option" aria-selected={selected} disabled={disabled} onClick={() => onChange(ref)}
      className={cn("flex w-full cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-left text-[13px] disabled:cursor-not-allowed disabled:opacity-60", selected ? "bg-primary-soft text-primary shadow-[inset_3px_0_0_var(--primary)]" : "hover:bg-muted")}>
      <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{text}{hint && <span className="text-muted-fg"> {hint}</span>}</span>
      {price && <span className="shrink-0 text-xs2 text-muted-fg tnum">{price}</span>}
      {selected && <CheckIcon className="size-3.5 shrink-0 text-primary" aria-hidden />}
    </button>
  );
  return (
    <div className="space-y-1">
      <span id={id} className="block field-label">{label}</span>
      <div role="listbox" aria-labelledby={id} className="max-h-64 space-y-0.5 overflow-auto border border-edge bg-card p-1">
        {row(value === "", `Default${defaultLabel ? ` (${defaultLabel})` : ""}`, "", "")}
        {value !== "" && !listed && row(true, value, "", value, "(not offered to this harness)")}
        {groups.map((g) => (
          <div key={g.provider} role="group" aria-label={g.provider}>
            <p className="px-2 pt-1.5 pb-0.5 text-xs2 font-medium text-muted-fg">{g.provider}</p>
            {g.models.map((m) => row(m.ref === value, modelLabel(m), priceLabel(m), m.ref))}
          </div>
        ))}
        <p className="border-t border-line px-2 pt-1.5 pb-0.5 text-xs2 text-muted-fg">
          {harness ? `Only models the ${harness.name} harness can serve. Prices per million tokens, in / out.` : "Prices per million tokens, in / out."}
        </p>
      </div>
    </div>
  );
}
