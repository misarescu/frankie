import { useQuery } from "@tanstack/react-query";
import { useNavigate, useRouterState } from "@tanstack/react-router";
import { LogOutIcon, MonitorIcon, MoonIcon, SunIcon, type LucideIcon } from "lucide-react";
import { useSyncExternalStore } from "react";
import { useLogout } from "@/api/mutations";
import { meQuery } from "@/api/queries";
import { accessSummary, displayUserName, initials } from "@/auth";
import { activeNav, settingsNavItems } from "@/components/app/nav";
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuRadioGroup, DropdownMenuRadioItem,
  DropdownMenuSeparator, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { toast } from "@/components/ui/toast";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";
import { currentChoice, nextChoice, setThemeChoice, subscribeTheme, themeChoices, type ThemeChoice } from "@/theme";

export const themeIcons: Record<ThemeChoice, LucideIcon> = { system: MonitorIcon, light: SunIcon, dark: MoonIcon };

export const useThemeChoice = (): ThemeChoice => useSyncExternalStore(subscribeTheme, currentChoice, () => "system" as const);

// Avatar is a person's initials in a round accent badge.
export function Avatar({ name, className }: { name: string; className?: string }) {
  return (
    <span aria-hidden="true" className={cn("grid size-[30px] shrink-0 place-items-center rounded-full bg-accent text-xs font-semibold text-accent-fg", className)}>
      {initials(name)}
    </span>
  );
}

// AccountMenu is the signed-in person's menu (D147, D225): who they are, the
// theme, the settings pages they may open, and signing out. The sidebar's
// foot opens it with the person's name; a phone's tab bar with "Account".
export function AccountMenu({ variant = "foot", onNavigate }: { variant?: "foot" | "tab"; onNavigate?: () => void }) {
  const me = useQuery(meQuery());
  const logout = useLogout();
  const navigate = useNavigate();
  const path = useRouterState({ select: (s) => s.location.pathname });
  const theme = useThemeChoice();
  const user = me.data;
  if (!user) return null;
  const name = displayUserName(user);
  const active = activeNav(path);
  const onSettings = path.startsWith("/settings/");
  const settings = settingsNavItems.filter((i) => !i.adminOnly || user.admin);

  const go = (href: string) => {
    onNavigate?.();
    void navigate({ href });
  };

  const signOut = () => {
    logout.mutate(undefined, {
      onSuccess: () => {
        onNavigate?.();
        toast("Signed out.");
        void navigate({ href: paths.login(), replace: true });
      },
    });
  };

  return (
    <DropdownMenu>
      {variant === "foot" ? (
        <DropdownMenuTrigger
          className={cn("flex min-h-10 min-w-0 flex-1 cursor-pointer items-center gap-2.5 px-2 py-1 text-left text-[13.5px] font-medium hover:bg-hover",
            onSettings && "bg-primary-soft text-primary shadow-[inset_3px_0_0_var(--primary)]")}
          aria-label={`${name}: account menu`}
        >
          <Avatar name={name} />
          <span className="min-w-0 truncate">{name}</span>
        </DropdownMenuTrigger>
      ) : (
        <DropdownMenuTrigger
          className={cn("flex min-h-14 cursor-pointer flex-col items-center justify-center gap-[5px] px-0.5 py-1.5 text-xs font-medium",
            onSettings ? "bg-primary-soft text-primary shadow-[inset_0_3px_0_var(--primary)]" : "text-fg")}
          aria-label={`${name}: account menu`}
        >
          <Avatar name={name} className="size-6 text-[11px]" />
          <span>Account</span>
        </DropdownMenuTrigger>
      )}
      <DropdownMenuContent side={variant === "tab" ? "top" : "top"} align="start" className="w-[300px] max-w-[calc(100vw-16px)] p-1.5">
        <div className="grid border-b border-line px-2 pt-1.5 pb-2">
          <span className="truncate font-semibold">{name}</span>
          <span className="truncate text-xs text-muted-fg">{user.username} · {user.admin ? "administrator" : accessSummary(user.projects)}</span>
        </div>
        <DropdownMenuLabel className="mono pt-2 text-[11px] font-semibold tracking-[0.06em] uppercase">Theme</DropdownMenuLabel>
        <DropdownMenuRadioGroup value={theme} onValueChange={(v) => setThemeChoice(v as ThemeChoice)} className="mx-2 mb-2 flex flex-wrap">
          {themeChoices.map((c) => {
            const Icon = themeIcons[c.value];
            return (
              <DropdownMenuRadioItem
                key={c.value}
                value={c.value}
                onSelect={(e) => e.preventDefault()}
                className="mono -ml-px min-h-[34px] gap-1.5 border border-edge bg-card px-3 text-[11.5px] font-semibold tracking-[0.05em] uppercase first:ml-0 data-[state=checked]:z-10 data-[state=checked]:border-primary data-[state=checked]:bg-primary data-[state=checked]:text-primary-fg pointer-coarse:min-h-11"
              >
                <Icon className="size-4" />{c.label}
              </DropdownMenuRadioItem>
            );
          })}
        </DropdownMenuRadioGroup>
        <DropdownMenuLabel className="mono text-[11px] font-semibold tracking-[0.06em] uppercase">Settings</DropdownMenuLabel>
        {settings.map((item) => (
          <DropdownMenuItem
            key={item.id}
            onSelect={() => go(item.href)}
            className={cn("min-h-[34px] pointer-coarse:min-h-11", active === item.id && "bg-primary-soft text-primary shadow-[inset_3px_0_0_var(--primary)]")}
          >
            <item.icon className="size-4 text-primary" />{item.menuLabel ?? item.label}
          </DropdownMenuItem>
        ))}
        <DropdownMenuSeparator />
        <DropdownMenuItem disabled={logout.isPending} onSelect={signOut} className="min-h-[34px] pointer-coarse:min-h-11">
          <LogOutIcon className="size-4 text-primary" />Sign out
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

// ThemeButton moves the theme on: system, light, dark (D225).
export function ThemeButton() {
  const theme = useThemeChoice();
  const next = nextChoice(theme);
  const Icon = themeIcons[theme];
  const label = (c: ThemeChoice) => themeChoices.find((x) => x.value === c)?.label ?? c;
  return (
    <button
      type="button"
      onClick={() => setThemeChoice(next)}
      aria-label={`Theme: ${label(theme)}. Switch to ${label(next)}`}
      title={`Theme: ${label(theme)}. Switch to ${label(next)}`}
      className="grid size-9 shrink-0 cursor-pointer place-items-center text-fg outline-1 -outline-offset-1 outline-edge hover:text-primary hover:outline-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
    >
      <Icon className="size-4" />
    </button>
  );
}
