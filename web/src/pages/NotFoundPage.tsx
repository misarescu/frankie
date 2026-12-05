import { Link } from "@tanstack/react-router";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { Note } from "@/components/app/plate";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";

// NotFoundPage answers a path the UI has no page for, inside the shell.
export function NotFoundPage() {
  useCrumbs([{ label: "Not found" }]);
  return (
    <Card className="mx-auto mt-5 max-w-[380px] px-[13px] py-3 text-center">
      <h1 className="display mb-1.5 text-2xl leading-tight">No page here</h1>
      <Note>The link may be mistyped, or from another Frankie.</Note>
      <div className="mt-3 flex justify-center">
        <Button asChild><Link to="/">Go to the board</Link></Button>
      </div>
    </Card>
  );
}
