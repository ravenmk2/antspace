import { useSession } from "@/app/auth";
import { appearanceLabels, useTheme, type Appearance } from "@/app/theme";
import { MenuLink } from "@/components/platform/menu-link";
import { type SurfaceArea } from "@/components/platform/surface-context";
import { Avatar } from "@/components/resource-icon";
import {
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
} from "@/components/ui/dropdown-menu";
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import {
  ChevronDown,
  CircleHelp,
  ExternalLink,
  Home,
  LayoutDashboard,
  LogOut,
  Monitor,
  Moon,
  Settings,
  ShieldCheck,
  Sun,
} from "lucide-react";
import { Menu as DropdownMenu } from "@base-ui/react/menu";
import { useState } from "react";
import { createPath, useLocation, useMatch } from "react-router";

const destinations = [
  { id: "workspace", to: "/home", label: "工作区", icon: Home },
  { id: "console", to: "/admin", label: "控制台", icon: LayoutDashboard },
  { id: "settings", to: "/account", label: "个人设置", icon: Settings },
] as const;

// GitHub mark from Primer Octicons, see github-mark.LICENSE.
function GitHubMark() {
  return (
    <svg viewBox="0 0 16 16" fill="currentColor" className="size-4" aria-hidden>
      <path d="M6.766 11.328c-2.063-.25-3.516-1.734-3.516-3.656 0-.781.281-1.625.75-2.188-.203-.515-.172-1.609.063-2.062.625-.078 1.468.25 1.968.703.594-.187 1.219-.281 1.985-.281.765 0 1.39.094 1.953.265.484-.437 1.344-.765 1.969-.687.218.422.25 1.515.046 2.047.5.593.766 1.39.766 2.203 0 1.922-1.453 3.375-3.547 3.64.531.344.89 1.094.89 1.954v1.625c0 .468.391.734.86.547C13.781 14.359 16 11.53 16 8.03 16 3.61 12.406 0 7.984 0 3.563 0 0 3.61 0 8.031a7.88 7.88 0 0 0 5.172 7.422c.422.156.828-.125.828-.547v-1.25c-.219.094-.5.156-.75.156-1.031 0-1.64-.562-2.078-1.609-.172-.422-.36-.672-.719-.719-.187-.015-.25-.093-.25-.187 0-.188.313-.328.625-.328.453 0 .844.281 1.25.86.313.452.64.655 1.031.655s.641-.14 1-.5c.266-.265.47-.5.657-.656" />
    </svg>
  );
}

function FounderCrown() {
  return (
    <svg
      viewBox="0 0 24 24"
      className="size-4"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.6}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden
    >
      <path
        d="m3 6 4.5 4L12 4l4.5 6L21 6l-2.5 11h-13Z"
        fill="currentColor"
        fillOpacity={0.12}
      />
      <path d="M6 20h12" />
    </svg>
  );
}

function IdentityIcon({
  founder,
  keyboardNavigation,
}: {
  founder: boolean;
  keyboardNavigation: boolean;
}) {
  const label = founder ? "创始人" : "管理员";
  return (
    <TooltipProvider delay={250}>
      <Tooltip>
        <TooltipTrigger
          render={
            <DropdownMenu.Item
              aria-label={label}
              data-keyboard={keyboardNavigation}
              className={`inline-flex size-5 shrink-0 cursor-help items-center justify-center rounded-sm outline-none data-[keyboard=true]:focus:ring-2 data-[keyboard=true]:focus:ring-current ${founder ? "text-(--role-founder)" : "text-info"}`}
              closeOnClick={false}
            >
              {founder ? (
                <FounderCrown />
              ) : (
                <ShieldCheck className="size-4" aria-hidden />
              )}
            </DropdownMenu.Item>
          }
        />
        <TooltipContent side="top">{label}</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  );
}

export function UserMenu({
  compact,
  onLogout,
  onNavigate,
  area,
}: {
  compact: boolean;
  onLogout: () => void;
  onNavigate?: () => void;
  area: Exclude<SurfaceArea, "public">;
}) {
  const session = useSession();
  const location = useLocation();
  const settings = useMatch("/account/*");
  const current = settings ? "settings" : area;
  const { appearance, setAppearance } = useTheme();
  const [keyboardNavigation, setKeyboardNavigation] = useState(false);
  const rail = area === "workspace" && compact;
  return (
    <div className={`border-t border-t-border-subtle ${rail ? "p-2" : "p-3"}`}>
      <DropdownMenu.Root>
        <DropdownMenu.Trigger
          render={
            <button
              className={`sidebar-user flex items-center rounded-lg text-left text-navigation hover:bg-surface-hover ${rail ? "mx-auto size-11 justify-center p-1.5" : "w-full gap-2 p-2"}`}
              aria-label={`用户菜单，${session.user.display_name}`}
              onKeyDownCapture={() => setKeyboardNavigation(true)}
              onPointerDownCapture={() => setKeyboardNavigation(false)}
            >
              <Avatar
                url={session.user.avatar?.url}
                name={session.user.display_name}
                className={rail ? "size-8" : undefined}
              />
              <span
                className="sidebar-label min-w-0 flex-1"
                aria-hidden={compact}
              >
                <strong className="block truncate text-xs">
                  {session.user.display_name}
                </strong>
                <small className="block truncate text-[11px] text-muted">
                  @{session.user.username}
                </small>
              </span>
              <ChevronDown
                className="sidebar-label size-4 text-current"
                aria-hidden
              />
            </button>
          }
        />
        <DropdownMenuContent
          side="top"
          align="start"
          sideOffset={8}
          className="w-72 p-2 text-navigation"
          onKeyDownCapture={() => setKeyboardNavigation(true)}
          onPointerMoveCapture={() => setKeyboardNavigation(false)}
          onPointerDownCapture={() => setKeyboardNavigation(false)}
        >
          <div className="mb-2 flex items-center gap-3 rounded-lg bg-surface-subtle p-3">
            <Avatar
              url={session.user.avatar?.url}
              name={session.user.display_name}
              className="size-11"
            />
            <div className="min-w-0 flex-1">
              <div className="flex min-w-0 items-center gap-1.5">
                <strong className="truncate">
                  {session.user.display_name}
                </strong>
                {session.user.role === "admin" && (
                  <IdentityIcon
                    founder={session.user.is_founder}
                    keyboardNavigation={keyboardNavigation}
                  />
                )}
              </div>
              <small className="text-muted">@{session.user.username}</small>
            </div>
          </div>
          <DropdownMenu.RadioGroup
            value={appearance}
            onValueChange={(value) => setAppearance(value as Appearance)}
            aria-label="外观"
            className="mb-2 grid grid-cols-3 gap-1 rounded-lg bg-surface-subtle p-1"
          >
            {(["light", "dark", "system"] as Appearance[]).map((value) => (
              <DropdownMenu.RadioItem
                closeOnClick={false}
                key={value}
                value={value}
                className="flex min-h-9 cursor-pointer items-center justify-center gap-1.5 rounded-md px-1 py-2 text-xs outline-none select-none hover:bg-surface-hover focus-visible:ring-2 focus-visible:ring-ring data-[checked]:bg-surface data-[checked]:text-foreground data-[checked]:shadow-sm"
              >
                {value === "light" ? (
                  <Sun className="size-3.5" aria-hidden />
                ) : value === "dark" ? (
                  <Moon className="size-3.5" aria-hidden />
                ) : (
                  <Monitor className="size-3.5" aria-hidden />
                )}
                {value === "system" ? "跟随" : appearanceLabels[value]}
              </DropdownMenu.RadioItem>
            ))}
          </DropdownMenu.RadioGroup>
          {destinations
            .filter(
              (entry) =>
                entry.id !== "console" || session.user.role === "admin",
            )
            .map((entry) => (
              <MenuLink
                key={entry.id}
                to={entry.to}
                icon={entry.icon}
                label={entry.label}
                current={entry.id === current}
                state={
                  entry.id === "settings"
                    ? { personalSettingsReturnTo: createPath(location) }
                    : undefined
                }
                onClick={onNavigate}
                iconClassName="text-current"
                className="text-navigation focus:text-navigation"
              />
            ))}
          <DropdownMenuSeparator className="my-2" />
          <DropdownMenuSub>
            <DropdownMenuSubTrigger className="min-h-9 text-navigation">
              <CircleHelp aria-hidden />
              帮助
            </DropdownMenuSubTrigger>
            <DropdownMenuSubContent>
              <DropdownMenuItem
                render={
                  <a
                    href="https://github.com/ravenmk2/antspace"
                    target="_blank"
                    rel="noopener noreferrer"
                  />
                }
              >
                <GitHubMark />
                GitHub
                <ExternalLink
                  className="ml-auto size-3.5 text-muted"
                  aria-hidden
                />
              </DropdownMenuItem>
            </DropdownMenuSubContent>
          </DropdownMenuSub>
          <DropdownMenuItem
            className="flex min-h-9 items-center gap-2 rounded-sm px-2 py-2 text-sm text-navigation outline-hidden select-none focus:bg-surface-hover focus:text-navigation data-[open]:bg-surface-hover"
            onClick={onLogout}
          >
            <LogOut className="size-4 text-current" />
            退出登录
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu.Root>
    </div>
  );
}
