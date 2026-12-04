import { Dialog as DialogPrimitive } from "radix-ui";
import type { ComponentProps } from "react";
import { buttonVariants } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { cn } from "@/lib/utils";

// A confirmation is a window like any other (D229, the mock): it does not
// block the page, is dragged by its title bar and closes only by its buttons,
// its close button or Escape. It keeps the alertdialog role.
export const AlertDialog = Dialog;
export const AlertDialogTrigger = DialogTrigger;

export function AlertDialogContent({ className, ...props }: ComponentProps<typeof DialogContent>) {
  return (
    <DialogContent
      role="alertdialog"
      data-slot="alert-dialog-content"
      className={cn("w-[min(460px,calc(100%-24px))] [&>div]:gap-3", className)}
      {...props}
    />
  );
}

export const AlertDialogHeader = DialogHeader;
export const AlertDialogFooter = DialogFooter;
export const AlertDialogTitle = DialogTitle;
export const AlertDialogDescription = DialogDescription;

export function AlertDialogAction({ className, ...props }: ComponentProps<typeof DialogPrimitive.Close>) {
  return <DialogPrimitive.Close className={cn(buttonVariants(), className)} {...props} />;
}

export function AlertDialogCancel({ className, ...props }: ComponentProps<typeof DialogPrimitive.Close>) {
  return <DialogPrimitive.Close className={cn(buttonVariants({ variant: "outline" }), className)} {...props} />;
}
