import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { afterEach, expect, it, vi } from "vitest";
import { AppShell } from "./fixtures/area-shell";

vi.mock("@/app/auth", () => ({
  useSession: () => ({
    user: {
      id: "1",
      username: "founder",
      display_name: "创始人",
      avatar: { url: "/avatar.png" },
      role: "admin",
      is_founder: true,
    },
  }),
  useAuth: () => ({ settings: { site_name: "AntSpace" } }),
}));
vi.mock("@/app/theme", async (original) => ({
  ...(await original<typeof import("@/app/theme")>()),
  useTheme: () => ({
    appearance: "light",
    resolved: "light",
    setAppearance: vi.fn(),
    cycle: vi.fn(),
  }),
}));
vi.mock("@/hooks/use-api", () => ({ useApiQuery: () => ({}) }));

afterEach(() => {
  localStorage.clear();
});

it.each(["/admin"])(
  "collapses group labels without a sidebar shortcut manager at %s",
  async (route) => {
    localStorage.setItem("antspace.sidebar-collapsed", "true");
    const user = userEvent.setup();
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter initialEntries={[route]}>
          <AppShell />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const navigation = container.querySelector(".sidebar-navigation");
    expect(navigation).toHaveAttribute("data-compact", "true");
    const trigger = screen.getByRole("button", { name: "用户菜单，创始人" });
    const avatar = screen.getByRole("img", { name: "创始人的头像" });
    expect(trigger).toHaveClass("size-11", "p-1.5");
    expect(avatar).toHaveClass("size-8", "max-w-none", "rounded-full");
    expect(
      screen.queryByRole("button", { name: "管理关注项目" }),
    ).not.toBeInTheDocument();
    const labels = container.querySelectorAll(".sidebar-navigation .nav-label");
    expect(screen.getByRole("button", { name: "账号与组织" })).toBeVisible();
    expect(screen.getByRole("link", { name: "系统概览" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    for (const label of labels) {
      expect(label).toHaveAttribute("aria-hidden", "true");
    }

    await user.click(screen.getByRole("button", { name: "展开侧栏" }));
    await waitFor(() =>
      expect(navigation).toHaveAttribute("data-compact", "false"),
    );
    expect(avatar).toHaveClass("size-9", "rounded-full");
    expect(
      localStorage.getItem(
        `antspace.${route === "/admin" ? "console" : "workspace"}.sidebar-collapsed`,
      ),
    ).toBe("false");
    expect(
      screen.queryByRole("button", { name: "管理关注项目" }),
    ).not.toBeInTheDocument();
  },
);
