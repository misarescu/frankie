import { useNavigate } from "@tanstack/react-router";
import { ListTreeIcon } from "lucide-react";
import { useId, useState } from "react";
import { usePlanIdea } from "@/api/mutations";
import { WriteError } from "@/components/app/states";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import { toast } from "@/components/ui/toast";
import type { Project } from "@/issues";
import { MAX_IDEA_BYTES } from "@/plan";
import { paths } from "@/paths";

// PlanIdeaDialog turns a rough idea into an epic written to the project's git
// host and starts the planner on it (D178). The planner's breakdown then waits
// in Approvals to edit and approve; nothing but the epic is written until then.
export function PlanIdeaDialog({ project, open, onOpenChange }: { project: Project; open: boolean; onOpenChange: (open: boolean) => void }) {
  const id = useId();
  const navigate = useNavigate();
  const plan = usePlanIdea(project.key_prefix);
  const [idea, setIdea] = useState("");
  const tooLong = new TextEncoder().encode(idea).length > MAX_IDEA_BYTES;
  const reset = () => { setIdea(""); plan.reset(); };
  const submit = () => {
    if (idea.trim() === "" || tooLong) return;
    plan.mutate(idea, {
      onSuccess: (epic) => {
        toast(epic.warning ? `Wrote ${epic.key}; the planner did not start.` : `Wrote ${epic.key}; the planner is breaking it down.`);
        onOpenChange(false);
        reset();
        void navigate({ href: paths.issue(epic.key) });
      },
    });
  };
  return (
    <Dialog open={open} onOpenChange={(o) => { if (plan.isPending) return; onOpenChange(o); if (!o) reset(); }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-xl">
        <form onSubmit={(e) => { e.preventDefault(); submit(); }} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>Plan from an idea</DialogTitle>
            <DialogDescription>
              Frankie writes your idea to {project.repository ?? project.name} as an epic, then the planner reads the code and proposes stories and tasks
              with their blockers. You edit and approve them in Approvals; nothing else is written and nothing starts until you ask.
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-1.5">
            <label htmlFor={`${id}-idea`} className="text-[12.5px] font-medium">The idea <span className="font-normal text-muted-fg">(the first line becomes the epic's title)</span></label>
            <Textarea id={`${id}-idea`} rows={8} value={idea} disabled={plan.isPending} aria-invalid={tooLong ? true : undefined}
              placeholder={"Readers can search their shelves\n\nA search box on the shelf page, by title and author, with filters."}
              onChange={(e) => setIdea(e.target.value)} />
            {tooLong && <p role="alert" className="text-xs text-bad">The idea is longer than the git host takes.</p>}
          </div>
          <WriteError error={plan.error} what="plan the idea" />
          <DialogFooter>
            <Button type="button" variant="outline" disabled={plan.isPending} onClick={() => { onOpenChange(false); reset(); }}>Cancel</Button>
            <Button type="submit" disabled={plan.isPending || idea.trim() === "" || tooLong}>
              <ListTreeIcon className="size-3.5" />{plan.isPending ? "Writing the epic..." : "Write the epic and plan it"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
