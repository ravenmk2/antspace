import { render, screen, within, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";
import { AgentUsagePage } from "@/areas/console/pages/agents/usage-page";
import { it, expect, vi } from "vitest";
import { OverviewPage } from "@/areas/console/pages/overview-page";
import { formatCompactNumber } from "@/lib/utils";

vi.mock("@/app/auth", () => ({
  useAuth: () => ({
    session: { user: { id: "1" } },
    settings: { timezone: "Asia/Shanghai" },
  }),
}));

const generated_at = "2026-12-12T03:00:00Z";
const today = {
  start: "2026-12-12",
  end: "2026-12-12",
  input_tokens: null,
  output_tokens: null,
  model_call_count: 0,
  priced_call_count: 0,
  estimated_cost: null,
  incomplete_call_count: 0,
  pending_call_count: 0,
  missing_usage_reasons: [] as {
    code: string;
    http_status?: number;
    count: number;
  }[],
};
const week = {
  ...today,
  start: "2026-12-07",
  end: "2026-12-13",
  input_tokens: "9007199254740993",
  output_tokens: "1012",
  model_call_count: 2,
};
const month = {
  ...week,
  start: "2026-12-01",
  end: "2026-12-31",
  model_call_count: 1234,
  priced_call_count: 2,
  estimated_cost: { amount: "1234.56780000", currency: "CNY" },
  incomplete_call_count: 4,
  pending_call_count: 1,
  missing_usage_reasons: [
    { code: "MODEL_REMOTE_SERVICE_ERROR", http_status: 504, count: 1 },
    { code: "MODEL_REQUEST_TIMEOUT", count: 2 },
  ],
  output_tokens: week.output_tokens as string | null,
  input_tokens: week.input_tokens as string | null,
};
const active = {
  session_id: "22",
  run_id: "120",
  title: "核对清单",
  status: "running",
  agent_name: "产品助手",
  agent_id: "4",
  agent_type: "chat",
  started_at: "2026-12-12T02:58:23Z",
  finished_at: null,
  reason_code: null,
};
const failure = {
  ...active,
  session_id: "23",
  title: null,
  status: "failed",
  run_id: "121",
  finished_at: "2026-12-12T02:59:20Z",
  reason_code: "MODEL_REQUEST_TIMEOUT",
};
function mount(monthData = month) {
  const urls: string[] = [];
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = String(input);
    urls.push(url);
    const result = url.endsWith("/stats")
      ? {
          today,
          week,
          month: monthData,
          timezone: "Asia/Shanghai",
          generated_at,
        }
      : url.includes("/model-calls?")
        ? []
        : {
            active: [active],
            active_total: 1,
            more_active: false,
            recent: url.includes("status=failed")
              ? [failure]
              : [
                  failure,
                  {
                    ...failure,
                    session_id: "24",
                    run_id: "123",
                    title: "汇总回访",
                    agent_type: "service",
                    status: "waiting_input",
                    reason_code: "human_input_required",
                  },
                ],
            more_recent: !url.includes("recent_page=2"),
            generated_at,
          };
    return new Response(JSON.stringify({ data: result }));
  });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <Routes>
          <Route path="/" element={<OverviewPage />} />
          <Route path="/admin/agent-usage" element={<AgentUsagePage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return urls;
}
it.each([
  [9999n, "9,999", undefined],
  [10000n, "1", "万"],
  [12345n, "1.23", "万"],
  [123456n, "12.35", "万"],
  [1234567n, "123.5", "万"],
  [12345678n, "1,235", "万"],
  [99994999n, "9,999", "万"],
  [99995000n, "1", "亿"],
  [123456789n, "1.23", "亿"],
  [1000000000000n, "1", "万亿"],
] as const)(
  "formats %s with Chinese units and limited precision",
  (value, number, unit) => {
    expect(formatCompactNumber(value)).toEqual({ number, unit });
  },
);

it("keeps calendar dates and distinguishes absent usage from zero", async () => {
  const urls = mount();
  const current = within(await screen.findByRole("region", { name: "今日" }));
  expect(current.getByText("2026-12-12")).toBeVisible();
  expect(screen.queryByText("模型请求")).not.toBeInTheDocument();
  expect(screen.getAllByText("估算费用")).toHaveLength(3);
  expect(current.getAllByText("0")).toHaveLength(2);
  expect(current.getByText("¥0.00")).toBeVisible();
  expect(current.queryByRole("link")).not.toBeInTheDocument();
  const weekly = within(screen.getByRole("region", { name: "本周" }));
  expect(weekly.getByText("2026-12-07 至 2026-12-13")).toBeVisible();
  expect(weekly.getByText("9,007")).toHaveTextContent("9,007 万亿");
  expect(weekly.getByText("1,012")).toBeVisible();
  expect(weekly.getByText("—")).toBeVisible();
  expect(weekly.queryByRole("link")).not.toBeInTheDocument();
  const monthly = within(screen.getByRole("region", { name: "本月" }));
  expect(monthly.getByText("2026-12")).toBeVisible();
  expect(monthly.getByText("1,012")).toBeVisible();
  expect(
    monthly.getByRole("link", { name: "本月，3 次用量缺失" }),
  ).toBeVisible();
  expect(monthly.queryByText(/用量缺失/)).not.toBeInTheDocument();
  expect(monthly.getByText("¥1,234.57")).toHaveTextContent("部分");
  await userEvent.setup().hover(monthly.getByText("¥1,234.57"));
  expect(await screen.findByRole("tooltip")).toHaveTextContent(
    "已估算 2 / 1234 次调用",
  );
  await userEvent.setup().click(screen.getByRole("button", { name: "刷新" }));
  await waitFor(() =>
    expect(urls.filter((x) => x.includes("/overview/"))).toHaveLength(4),
  );
});
it("explains missing usage without fetching and opens filtered calls in site time", async () => {
  const user = userEvent.setup();
  const urls = mount();
  const link = await screen.findByRole("link", { name: "本月，3 次用量缺失" });
  await user.hover(link);
  const tip = await screen.findByRole("tooltip");
  expect(tip).toHaveTextContent(
    "共 1,234 次模型调用，其中 3 次未能获取完整用量",
  );
  expect(tip).toHaveTextContent("1 次调用仍在进行");
  expect(tip).toHaveTextContent(
    /模型请求超时2 次.*上游服务超时（HTTP 504）1 次/,
  );
  expect(urls).toHaveLength(2);
  await user.click(link);
  await screen.findByText("尚无模型调用");
  const query = new URL(urls.at(-1)!, "http://localhost").searchParams;
  expect(query.get("from")).toBe("2026-11-30T16:00:00.000Z");
  expect(query.get("to")).toBe("2026-12-31T16:00:00.000Z");
  expect(query.get("usage_state")).toBe("missing");
  await user.click(screen.getByRole("button", { name: "清除筛选" }));
  await waitFor(() => expect(urls.at(-1)).not.toContain("usage_state"));
});
it("separates ongoing requests from missing usage", async () => {
  mount({ ...month, pending_call_count: 4, missing_usage_reasons: [] });
  const link = await screen.findByRole("link", { name: "本月，4 次统计中" });
  expect(screen.queryByText(/次统计中/)).not.toBeInTheDocument();
  expect(link).toHaveAttribute(
    "href",
    expect.stringContaining("usage_state=pending"),
  );
  await userEvent.setup().hover(link);
  expect(await screen.findByRole("tooltip")).not.toHaveTextContent("缺失");
});
it("shows an unavailable summary only if no token counts are known", async () => {
  mount({
    ...month,
    model_call_count: 3,
    incomplete_call_count: 3,
    pending_call_count: 0,
    input_tokens: null,
    output_tokens: null,
  });
  const link = await screen.findByRole("link", { name: "本月，暂无可用统计" });
  expect(screen.queryByText("暂无可用统计")).not.toBeInTheDocument();
  const user = userEvent.setup();
  await user.tab();
  await user.tab();
  await user.tab();
  await user.tab();
  expect(link).toHaveFocus();
  expect(await screen.findByRole("tooltip")).toHaveTextContent("暂无可用统计");
});
it("distinguishes sub-cent costs from free calls", async () => {
  mount({
    ...month,
    estimated_cost: { amount: "0.00000001", currency: "CNY" },
    priced_call_count: month.model_call_count,
  });
  const cost = await screen.findByText("<¥0.01");
  await userEvent.setup().hover(cost);
  expect(await screen.findByRole("tooltip")).toHaveTextContent("¥0.00000001");
  expect(screen.queryByText("部分")).not.toBeInTheDocument();
});

it("reveals exact large token counts on hover and keyboard focus", async () => {
  const user = userEvent.setup();
  mount();
  const weekly = within(await screen.findByRole("region", { name: "本周" }));
  const count = weekly.getByText("9,007");
  const exact = "9,007,199,254,740,993 Token";
  await user.hover(count);
  expect(await screen.findByRole("tooltip")).toHaveTextContent(exact);
  await user.unhover(count);
  await waitFor(() => expect(screen.queryByRole("tooltip")).toBeNull());
  await user.tab();
  await user.tab();
  expect(count).toHaveFocus();
  expect(await screen.findByRole("tooltip")).toHaveTextContent(exact);
});
it("shows safe links, elapsed time and a pinnable failure popover, and filters on the server", async () => {
  const urls = mount();
  const user = userEvent.setup();
  const running = within(
    await screen.findByRole("table", { name: "运行中会话" }),
  );
  expect(running.getByRole("link", { name: "核对清单" })).toHaveAttribute(
    "href",
    "/chats/22",
  );
  expect(running.getByText("1 分 37 秒")).toBeVisible();
  expect(screen.getByRole("link", { name: "汇总回访" })).toHaveAttribute(
    "href",
    "/admin/agents/4/debug/24",
  );
  expect(
    screen.queryByRole("link", { name: "个人会话" }),
  ).not.toBeInTheDocument();
  expect(screen.getByText("等待补充")).toBeVisible();
  const info = screen.getByRole("button", { name: "会话 #23 详情" });
  await user.hover(info);
  expect(await screen.findByText("MODEL_REQUEST_TIMEOUT")).toBeVisible();
  await user.click(info);
  await user.unhover(info);
  expect(screen.getByText("#121")).toBeVisible();
  await user.keyboard("{Escape}");
  await waitFor(() =>
    expect(screen.queryByText("#121")).not.toBeInTheDocument(),
  );
  await user.click(screen.getByRole("button", { name: "下一页" }));
  await screen.findByText("第 2 页");
  await user.click(screen.getByRole("button", { name: "只看失败" }));
  await waitFor(() =>
    expect(screen.queryByText("汇总回访")).not.toBeInTheDocument(),
  );
  expect(urls.at(-1)).toContain("recent_page=1&status=failed");
  expect(await screen.findByText("失败")).toBeVisible();
});
