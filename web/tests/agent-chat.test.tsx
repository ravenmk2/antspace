import { StrictMode } from "react";
import { ApiError, request, type RequestOptions } from "@/api/client";
import { useState } from "react";
import { AgentSessionPage } from "@/areas/workspace/pages/session-page";
import { NavigationGuardProvider } from "@/components/navigation-guard";
import { FileView, MessageContent } from "@/features/agents/chat/content";
import { InteractionCard } from "@/features/agents/chat/interactions";
import { QueuePanel } from "@/features/agents/chat/queue-panel";
import { SessionFiles } from "@/features/agents/chat/session-files";
import { ConversationTimeline } from "@/features/agents/chat/timeline";
import { ToolEvent } from "@/features/agents/chat/tool-event";
import { TurnUsage } from "@/features/agents/chat/turn-usage";
import {
  runDiagnosticReasons,
  runtimeReason,
} from "@/features/agents/data/runtime-reasons";
import {
  ContextUsage,
  tokenPercent,
} from "@/features/agents/chat/context-usage";
import { AgentRuntimeProvider } from "@/features/agents/data/agent-runtime";
import type { ActiveAttempt, DurableRecord } from "@/types/agent-events";
import type { AgentInput, SessionDetail, Artifact } from "@/types/agents";
import { artifactFormat } from "@/features/agents/chat/artifact-cards";
import { turnDeliverables } from "@/features/agents/data/turn-deliverables";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, Outlet, RouterProvider } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { question, records, session, snapshot, time } from "./fixtures/agents";

vi.mock("@/api/client", async (original) => ({
  ...(await original<typeof import("@/api/client")>()),
  request: vi.fn(),
}));
vi.mock("@/app/auth", () => ({
  useSession: () => ({ user: { id: "1", role: "admin" } }),
}));
const mock = vi.mocked(request);

it("offers retained output only inside the expanded tool and distinguishes source omissions", async () => {
  const { user } = mount(
    <ToolEvent
      id="80"
      sessionId="10"
      call={{
        ...records[0],
        seq: "4",
        event_type: "tool/call",
        data: {
          tool_call_id: "80",
          tool_key: "web_fetch",
          mcp_server_id: null,
          mcp_binding_id: null,
          mcp_tool_name: null,
          arguments: { url: "https://example.com" },
          arguments_hash: "hash",
          execution_class: "read_only",
          policy: "allow",
        },
      }}
      result={{
        ...records[0],
        seq: "5",
        event_type: "tool/result",
        data: {
          tool_call_id: "80",
          status: "succeeded",
          executed: true,
          content: [{ type: "text", text: "head ... tail" }],
          truncated: true,
          outcome: { certainty: "known", reason: null },
          output_file: {
            file_id: "42",
            size_bytes: "65536",
            sha256: "a".repeat(64),
          },
          source_truncated: true,
        },
      }}
    />,
  );
  expect(
    screen.queryByRole("link", { name: "下载完整记录" }),
  ).not.toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: /网页读取/ }));
  expect(screen.getByRole("link", { name: "下载完整记录" })).toHaveAttribute(
    "href",
    "/api/v1/agents/files/42/content",
  );
  expect(screen.getByText("来源输出已有省略")).toBeVisible();
  expect(
    screen.queryByText("工具结果超过显示上限，已按服务端规则截断。"),
  ).not.toBeInTheDocument();
});
vi.mock("@/app/theme", () => ({ useTheme: () => ({ resolved: "light" }) }));
const response = (data: unknown, etag = '"v1"') => ({
  data,
  status: 200,
  etag,
});
let current: SessionDetail;
const intersectionCallbacks: IntersectionObserverCallback[] = [];
const sockets: Socket[] = [];
class Socket {
  subscriptionId = "";
  subscriptionCount = 0;
  globalSubscriptionId = "";
  readyState = 0;
  onopen: ((event: Event) => void) | null = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onclose: ((event: CloseEvent) => void) | null = null;
  onerror = null;
  constructor() {
    sockets.push(this);
    queueMicrotask(() => {
      if (this.readyState !== 3) {
        this.readyState = 1;
        this.onopen?.(new Event("open"));
      }
    });
  }
  send(text: string) {
    const value = JSON.parse(text) as { type: string; subscription_id: string };
    if (value.type === "subscribe_sessions") {
      this.globalSubscriptionId = value.subscription_id;
      queueMicrotask(() =>
        this.onmessage?.(
          new MessageEvent("message", {
            data: JSON.stringify({
              type: "sessions_changed",
              subscription_id: value.subscription_id,
              session_ids: [],
              resync: true,
            }),
          }),
        ),
      );
    }
    if (value.type === "subscribe") {
      this.subscriptionCount++;
      this.subscriptionId = value.subscription_id;
      queueMicrotask(() =>
        this.onmessage?.(
          new MessageEvent("message", {
            data: JSON.stringify(snapshot(value.subscription_id, current)),
          }),
        ),
      );
    }
  }
  close() {
    this.readyState = 3;
  }
}
let override: ((url: string, options: RequestOptions) => unknown) | undefined;
beforeEach(() => {
  current = structuredClone(session);
  override = undefined;
  intersectionCallbacks.length = 0;
  sockets.length = 0;
  mock.mockReset();
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  vi.stubGlobal(
    "IntersectionObserver",
    class {
      constructor(callback: IntersectionObserverCallback) {
        intersectionCallbacks.push(callback);
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  vi.stubGlobal("WebSocket", Socket);
  vi.spyOn(document, "hasFocus").mockReturnValue(true);
  mock.mockImplementation(async (url, options = {}) => {
    const result = override?.(url, options);
    if (result !== undefined) return result as ReturnType<typeof response>;
    if (url === "/agents/sessions/10") return response(current);
    if (url.endsWith("/configuration"))
      return response(current.configuration, '"c1"');
    if (url.endsWith("/preference"))
      return response(current.preference, '"p1"');
    if (url === "/agents/interactions/40") return response(question, '"q1"');
    if (url.endsWith("/capabilities"))
      return response({
        limits: {
          input_text_bytes: 65536,
          input_file_refs: 20,
          attachment_file_bytes: 1048576,
        },
      });
    if (url.endsWith("/view-state"))
      return response({
        ...current.view_state,
        viewed_through_seq: "3",
        unviewed_run_count: 0,
        has_unviewed_result: false,
      });
    if (url.endsWith("/archive"))
      return response({ ...current.configuration, archived_at: time });
    return {
      ...response([]),
      pagination: { page: 1, page_size: 20, total: 0 },
    };
  });
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});
function mount(element: React.ReactNode, route = "/agents/sessions/10") {
  const cache = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const router = createMemoryRouter(
    [
      {
        element: (
          <QueryClientProvider client={cache}>
            <NavigationGuardProvider>
              <AgentRuntimeProvider>
                <Outlet />
              </AgentRuntimeProvider>
            </NavigationGuardProvider>
          </QueryClientProvider>
        ),
        children: [{ path: "/agents/sessions/:sessionId", element }],
      },
    ],
    { initialEntries: [route] },
  );
  return {
    cache,
    ...render(<RouterProvider router={router} />),
    user: userEvent.setup(),
  };
}

it("opens the transcript from one snapshot and loads full detail only when opening the workspace", async () => {
  const { user } = mount(
    <StrictMode>
      <AgentSessionPage />
    </StrictMode>,
  );
  await screen.findByRole("button", { name: "打开会话工作区" });
  expect(
    sockets.reduce((total, socket) => total + socket.subscriptionCount, 0),
  ).toBe(1);
  expect(
    mock.mock.calls.some(
      ([url]) =>
        url === "/agents/sessions/10" || url.endsWith("/10/configuration"),
    ),
  ).toBe(false);
  await user.click(screen.getByRole("button", { name: "打开会话工作区" }));
  await screen.findByRole("heading", { name: "会话工作区" });
  expect(
    mock.mock.calls.filter(([url]) => url === "/agents/sessions/10"),
  ).toHaveLength(1);
});

it.each([false, true])(
  "changes thinking in a locked conversation (active run: %s)",
  async (running) => {
    if (running) {
      current.state.active_run_id = "20";
      current.state.active_run_status = "running";
    }
    override = (url, options) => {
      if (url === "/agents/catalog/4")
        return response({
          model_options: [
            {
              binding_id: "8",
              display_name: "研发模型",
              provider_label: "DeepSeek",
              thinking_options: [
                { key: "default", label: "标准思考" },
                { key: "high", label: "高" },
              ],
            },
          ],
        });
      if (url.endsWith("/configuration") && options.method === "PATCH") {
        current = {
          ...current,
          selection: {
            ...current.selection,
            thinking_option_key: "high",
            thinking_label: "高",
            model_selection_hash: "high-hash",
          },
          configuration: {
            ...current.configuration,
            model_selection: {
              model_binding_id: "8",
              thinking_option_key: "high",
            },
          },
        };
        return response(current.configuration, '"c2"');
      }
    };
    const { user } = mount(<AgentSessionPage />);
    const thinking = await screen.findByRole("combobox", {
      name: "选择思考强度",
    });
    expect(
      screen.queryByRole("combobox", { name: "选择模型" }),
    ).not.toBeInTheDocument();
    await user.click(thinking);
    await user.click(await screen.findByRole("option", { name: "高" }));
    await waitFor(() => expect(thinking).toHaveTextContent("高"));
    expect(mock).toHaveBeenCalledWith(
      "/agents/sessions/10/configuration",
      expect.objectContaining({
        method: "PATCH",
        etag: '"c1"',
        body: {
          model_selection: {
            model_binding_id: "8",
            thinking_option_key: "high",
          },
        },
      }),
    );
    expect(
      screen.queryByRole("dialog", { name: "会话设置" }),
    ).not.toBeInTheDocument();
    expect(thinking).toBeEnabled();
  },
);

it("keeps the previous thinking selection after a failed save", async () => {
  override = (url, options) => {
    if (url === "/agents/catalog/4")
      return response({
        model_options: [
          {
            binding_id: "8",
            display_name: "研发模型",
            thinking_options: [
              { key: "default", label: "标准思考" },
              { key: "high", label: "高" },
            ],
          },
        ],
      });
    if (url.endsWith("/configuration") && options.method === "PATCH")
      throw new ApiError("VERSION_CONFLICT", "配置已变化，请重新选择", 412);
  };
  const { user } = mount(<AgentSessionPage />);
  const thinking = await screen.findByRole("combobox", {
    name: "选择思考强度",
  });
  await user.click(thinking);
  await user.click(await screen.findByRole("option", { name: "高" }));
  expect(await screen.findByText("配置已变化，请重新选择")).toBeVisible();
  await waitFor(() => expect(thinking).toBeEnabled());
  expect(thinking).toHaveTextContent("标准思考");
});

function failedHistory(partial = ""): DurableRecord[] {
  const ended = records.find((record) => record.event_type === "run/ended")!;
  return [
    {
      ...ended,
      seq: "40",
      event_type: "assistant/attempt",
      data: {
        attempt_id: "a1",
        model_call_id: "c1",
        status: "failed",
        partial: Boolean(partial),
        reason_code: "MODEL_CONNECTION_FAILED",
        content: partial ? [{ type: "text", text: partial }] : [],
      },
    },
    {
      ...ended,
      seq: "41",
      data: {
        ...ended.data,
        status: "failed",
        reason_code: "EXECUTION_FAILED",
      },
    },
  ];
}

function deliveryEvent(
  names = ["排查报告.md"],
): Extract<DurableRecord, { event_type: "artifact/shown" }> {
  return {
    schema_version: 1,
    seq: "50",
    occurred_at: time,
    run_id: "20",
    event_type: "artifact/shown",
    data: {
      tool_call_id: "8",
      artifacts: names.map((filename, i): Artifact => ({
        id: String(80 + i),
        session_id: "10",
        run_id: "child-run",
        tool_call_id: "8",
        file_id: String(90 + i),
        filename,
        description: "已验证的交付文件",
        media_type: "application/octet-stream",
        size_bytes: "1024",
        sha256: "a".repeat(64),
        source: {
          cloud_computer_id: "1",
          binding_id: "2",
          path: `/data/workspace/${filename}`,
        },
        created_at: time,
        deleted_at: null,
        version: "f1",
      })),
    },
  };
}

it("waits for the run boundary and places deliveries after the final reply but before its actions", async () => {
  const delivery = deliveryEvent();
  const reply = records.find(
    (record) => record.event_type === "assistant/message",
  )!;
  const ended = records.find((record) => record.event_type === "run/ended")!;
  function Stream() {
    const [done, setDone] = useState(false);
    return (
      <>
        <button onClick={() => setDone(true)}>结束验收任务</button>
        <ConversationTimeline
          records={done ? [delivery, reply, ended] : [delivery, reply]}
          sessionId="10"
          attempt={null}
        />
      </>
    );
  }
  const { user } = mount(<Stream />);
  expect(
    screen.queryByRole("region", { name: "本轮制品" }),
  ).not.toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "结束验收任务" }));
  const cards = screen.getByRole("region", { name: "本轮制品" });
  expect(
    screen.getByText("已完成配置核对。").compareDocumentPosition(cards) &
      Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
  expect(
    cards.compareDocumentPosition(
      screen.getByRole("button", { name: "复制回复" }),
    ) & Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "查看制品：排查报告.md" }),
  ).toHaveAttribute("data-file-kind", "markdown");
});

it("keeps saved deliveries accessible when a failed run has no final reply and its process is collapsed", async () => {
  const history = failedHistory("部分输出");
  const { user } = mount(
    <ConversationTimeline
      records={[deliveryEvent(["opaque.custom"]), ...history]}
      sessionId="10"
      attempt={null}
    />,
  );
  await user.click(screen.getByRole("button", { name: "失败 · 执行过程" }));
  expect(
    screen.getByRole("button", { name: "查看制品：opaque.custom" }),
  ).toBeVisible();
  expect(screen.getByText("二进制文件")).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "复制回复" }),
  ).not.toBeInTheDocument();
});

it("expands a file collection, preserves ownership and removes deleted deliveries", async () => {
  const delivery = deliveryEvent([
    "a.pdf",
    "b.docx",
    "c.xlsx",
    "d.pptx",
    "e.bin",
    "f.csv",
    "g.md",
  ]);
  const ended = records.find((record) => record.event_type === "run/ended")!;
  const { user } = mount(
    <ConversationTimeline
      records={[delivery, ended]}
      sessionId="10"
      attempt={null}
    />,
  );
  expect(screen.getAllByRole("button", { name: /^查看制品：/ })).toHaveLength(
    6,
  );
  await user.click(screen.getByRole("button", { name: "展开其余 1 个制品" }));
  expect(screen.getAllByRole("button", { name: /^查看制品：/ })).toHaveLength(
    7,
  );
  const deleted: DurableRecord = {
    ...delivery,
    seq: "52",
    event_type: "artifact/deleted",
    data: {
      artifact_id: "80",
      deleted_at: time,
      actor_ref: { kind: "user", id: "1" },
    },
  };
  const grouped = turnDeliverables([delivery, delivery, deleted]);
  expect(grouped.get("20")?.map((file) => file.filename)).toEqual([
    "b.docx",
    "c.xlsx",
    "d.pptx",
    "e.bin",
    "f.csv",
    "g.md",
  ]);
  expect(grouped.has("child-run")).toBe(false);
});

it.each([
  ["REPORT.PDF", "pdf"],
  ["notes.docx", "document"],
  ["budget.xlsx", "spreadsheet"],
  ["slides.pptx", "presentation"],
  ["image.png", "image"],
  ["src.ts", "code"],
  ["backup.zip", "archive"],
  ["unknown.constructor", "binary"],
  ["opaque.bin", "binary"],
])("recognizes file icons with a binary fallback: %s", (filename, kind) => {
  expect(artifactFormat(filename, "application/octet-stream").kind).toBe(kind);
});

it("consolidates an empty failed attempt into an accessible result hint without a blank reply", async () => {
  const { user, container } = mount(
    <ConversationTimeline
      records={failedHistory()}
      sessionId="10"
      attempt={null}
    />,
  );
  expect(container.querySelector(".agent-message-assistant")).toBeNull();
  expect(
    screen.queryByText(/未完整完成的输出|执行失败，可查看/),
  ).not.toBeInTheDocument();
  expect(
    screen.queryByText(runtimeReason("MODEL_CONNECTION_FAILED")),
  ).not.toBeInTheDocument();
  const hint = screen.getByRole("button", { name: "本轮异常 · 1 项" });
  await user.tab();
  expect(hint).toHaveFocus();
  expect(await screen.findByRole("tooltip")).toHaveTextContent(
    runtimeReason("MODEL_CONNECTION_FAILED"),
  );
  await user.keyboard("{Escape}");
  await user.click(hint);
  const dialog = await screen.findByRole("dialog", { name: "本轮异常" });
  expect(dialog).toHaveTextContent(runtimeReason("MODEL_CONNECTION_FAILED"));
  expect(dialog).not.toHaveTextContent("执行失败，可查看");
  expect(container.querySelector(".agent-turn-result button")).toBeNull();
  await user.keyboard("{Escape}");
  await waitFor(() =>
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
  );
});

it("keeps partial generated text inside the completed turn fold without a duplicate marker", async () => {
  const { user } = mount(
    <ConversationTimeline
      records={failedHistory("已经生成的内容")}
      sessionId="10"
      attempt={null}
    />,
  );
  expect(screen.getByText("已经生成的内容")).not.toBeVisible();
  await user.click(screen.getByRole("button", { name: "失败 · 执行过程" }));
  expect(screen.getByText("已经生成的内容")).toBeVisible();
  expect(screen.queryByText("未完成")).toBeNull();
  expect(
    screen.queryByText(runtimeReason("MODEL_CONNECTION_FAILED")),
  ).not.toBeInTheDocument();
});

it("keeps the diagnostic beside the duration and independent of the process fold", async () => {
  const history = failedHistory("折叠内的部分内容");
  const end = history[1] as Extract<DurableRecord, { event_type: "run/ended" }>;
  history[1] = {
    ...end,
    data: { ...end.data, status: "cancelled", reason_code: "user_stopped" },
  };
  const { user } = mount(
    <ConversationTimeline records={history} sessionId="10" attempt={null} />,
  );
  const fold = screen.getByRole("button", { name: "已取消 · 执行过程" });
  expect(fold).toHaveTextContent("已取消");
  const hint = screen.getByRole("button", { name: /本轮过程记录/ });
  expect(hint.closest(".agent-turn-heading")).toBe(fold.parentElement);
  await user.click(hint);
  expect(await screen.findByRole("dialog")).toHaveTextContent("操作者已停止");
  expect(fold).toHaveAttribute("aria-expanded", "false");
  await user.keyboard("{Escape}");
  await waitFor(() =>
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument(),
  );
  expect(hint).toHaveFocus();
  await user.click(fold);
  expect(fold).toHaveAttribute("aria-expanded", "true");
  await user.click(fold);
  expect(fold).toHaveAttribute("aria-expanded", "false");
  await user.click(hint);
  expect(await screen.findByRole("dialog")).toHaveTextContent(
    runtimeReason("MODEL_CONNECTION_FAILED"),
  );
  expect(fold).toHaveAttribute("aria-expanded", "false");
});

it("keeps tool failure details local without turning them into a turn warning", async () => {
  const call: Extract<DurableRecord, { event_type: "tool/call" }> = {
    ...records[0],
    seq: "5",
    event_type: "tool/call",
    data: {
      tool_call_id: "t1",
      tool_key: "read",
      mcp_server_id: null,
      mcp_binding_id: null,
      mcp_tool_name: null,
      arguments: { path: "missing.txt" },
      arguments_hash: "hash",
      execution_class: "read_only",
      policy: "allow",
    },
  };
  const result: Extract<DurableRecord, { event_type: "tool/result" }> = {
    ...call,
    seq: "6",
    event_type: "tool/result",
    data: {
      tool_call_id: "t1",
      status: "failed",
      executed: false,
      content: [],
      truncated: false,
      outcome: { certainty: "known", reason: "workspace_unavailable" },
      diagnostic: {
        source: "sandbox",
        stage: "execute",
        code: "SANDBOX_AUTHENTICATION_FAILED",
        http_status: 403,
      },
    },
  };
  const end = records[2] as Extract<DurableRecord, { event_type: "run/ended" }>;
  const { user } = mount(
    <ConversationTimeline
      records={[
        call,
        result,
        {
          ...end,
          seq: "7",
          data: {
            ...end.data,
            status: "succeeded",
            reason_code: null,
          },
        },
      ]}
      sessionId="10"
      attempt={null}
    />,
  );
  expect(screen.queryByRole("button", { name: /^已使用工具 1 次/ })).toBeNull();
  expect(
    screen.queryByRole("button", { name: /本轮异常|本轮过程记录/ }),
  ).toBeNull();
  await user.click(screen.getByRole("button", { name: "已完成 · 执行过程" }));
  await user.click(screen.getByRole("button", { name: /^已使用工具 1 次/ }));
  expect(screen.queryByRole("button", { name: "查看本轮工具异常" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "工具调用失败原因" }));
  expect(await screen.findByRole("tooltip")).toHaveTextContent("HTTP 403");
  expect(screen.queryByRole("dialog", { name: "本轮异常" })).toBeNull();
});

it("does not attribute recovered attempts or another run's failures to the final result", () => {
  const history = failedHistory();
  const ended = history[1] as Extract<
    DurableRecord,
    { event_type: "run/ended" }
  >;
  const reply: Extract<DurableRecord, { event_type: "assistant/message" }> = {
    ...ended,
    seq: "42",
    event_type: "assistant/message",
    data: {
      attempt_id: "a2",
      model_call_id: "c2",
      content: [{ type: "text", text: "已恢复" }],
      finish_reason: "stop",
    },
  };
  const success = {
    ...ended,
    seq: "43",
    data: { ...ended.data, status: "succeeded" as const, reason_code: null },
  };
  const other = {
    ...ended,
    seq: "44",
    run_id: "other",
    data: { ...ended.data, run_id: "other" },
  };
  const results = runDiagnosticReasons([history[0], reply, success, other]);
  expect(results.get(ended.run_id!)).toEqual([]);
  expect(results.get("other")).toEqual([runtimeReason("EXECUTION_FAILED")]);
  expect(
    runDiagnosticReasons([history[0], history[0], ended]).get(ended.run_id!),
  ).toEqual([runtimeReason("MODEL_CONNECTION_FAILED")]);
  expect(
    runDiagnosticReasons([history[0], reply, ended]).get(ended.run_id!),
  ).toEqual([runtimeReason("EXECUTION_FAILED")]);
});
it("renders long chat Markdown without document navigation", () => {
  const { container } = mount(
    <MessageContent
      sessionId="10"
      blocks={[
        {
          type: "text",
          text: "# 总结\n正文\n\n## 细节\n内容\n\n### 结果\n完成",
        },
      ]}
    />,
  );
  expect(screen.getByRole("heading", { name: "总结" })).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "目录" }),
  ).not.toBeInTheDocument();
  expect(
    screen.queryByRole("navigation", { name: "文档目录" }),
  ).not.toBeInTheDocument();
  expect(container.querySelector(".has-directory")).toBeNull();
});
it("shows measured reasoning time on collapsed rows without inventing old timings", () => {
  mount(
    <MessageContent
      sessionId="10"
      blocks={[
        { type: "reasoning", text: "新思考", duration_ms: 2530 },
        { type: "reasoning", text: "旧思考" },
      ]}
    />,
  );
  expect(screen.getByRole("button", { name: /思考\s*· 2 秒/ })).toHaveAttribute(
    "aria-expanded",
    "false",
  );
  expect(screen.getByRole("button", { name: /^思考$/ })).toHaveAttribute(
    "aria-expanded",
    "false",
  );
});
it("calculates token ratios without converting large counts to imprecise numbers", () => {
  expect(tokenPercent("9007199254740992", "18014398509481984")).toBe(50);
  expect(tokenPercent("999999", "1000000")).toBe(99.99);
  expect(tokenPercent("0", "100")).toBe(0);
  expect(tokenPercent(null, "100")).toBeNull();
  expect(tokenPercent("1", "0")).toBeNull();
  expect(tokenPercent("101", "100")).toBeNull();
  expect(tokenPercent("101", "100", true)).toBe(101);
});
it("shows session cost in the workspace independently of token completeness", async () => {
  override = (url) =>
    url.endsWith("/usage")
      ? response({
          usage_completeness: "complete",
          model_call_count: 2,
          priced_call_count: 0,
          estimated_cost: null,
          input_tokens: "200",
          output_tokens: "20",
          cache_read_tokens: null,
          cache_write_tokens: null,
        })
      : undefined;
  const { user } = mount(<AgentSessionPage />);
  await user.click(
    await screen.findByRole("button", { name: "打开会话工作区" }),
  );
  await user.click(await screen.findByRole("tab", { name: "上下文" }));
  expect(
    (await screen.findByText("会话估算费用")).nextElementSibling,
  ).toHaveTextContent("—");
  expect(screen.getByText("计费覆盖").nextElementSibling).toHaveTextContent(
    "0 / 2 次",
  );
});
it.each([false, true])(
  "shows session cache ratio and projected context progress after compaction: %s",
  async (stale) => {
    override = (url) =>
      url.endsWith("/usage")
        ? response({
            run_count: 4,
            model_call_count: 5,
            priced_call_count: 4,
            estimated_cost: { amount: "0.01234000", currency: "CNY" },
            output_speed: {
              tokens_per_second: 35,
              covered_call_count: 2,
              call_count: 3,
            },
            step_count: 12,
            input_tokens: "30000",
            output_tokens: "1000",
            context: {
              window_tokens: "1048576",
              effective_window_tokens: "128000",
              reserved_output_tokens: "8192",
              projected_tokens: stale ? "6400" : "38400",
              estimated_tokens: "36000",
              compaction_threshold_tokens: "102400",
              measurement_source: "usage_adjusted",
              input_tokens: "32000",
              cache_read_tokens: "0",
              model_call_id: "9",
              observed_at: time,
              stale,
            },
            cache: {
              call_count: 3,
              covered_call_count: 2,
              input_tokens: "10000",
              cache_read_tokens: "8000",
              cache_write_tokens: null,
            },
          })
        : undefined;
    const { user } = mount(<ContextUsage sessionId="10" />);
    await user.hover(
      await screen.findByRole("button", {
        name: `上下文已用 ${stale ? "5%" : "30%"}，缓存命中 80%，查看会话统计`,
      }),
    );
    expect(await screen.findByText("80%")).toBeVisible();
    expect(screen.getByText("缓存命中 80%")).toBeVisible();
    expect(
      screen.getByText("有效上下文窗口").nextElementSibling,
    ).toHaveTextContent("128,000");
    expect(
      screen.getByText("模型上下文上限").nextElementSibling,
    ).toHaveTextContent("1,048,576");
    expect(
      screen.getByText("最近请求缓存命中").nextElementSibling,
    ).toHaveTextContent("0%");
    expect(
      screen.getByRole("progressbar", { name: "上下文已用" }),
    ).toHaveAttribute("aria-valuenow", stale ? "5" : "30");
    expect(screen.getByText("2 / 3 次")).toBeVisible();
    expect(screen.getByText("35.0 tok/s（2 / 3 次调用）")).toBeVisible();
    expect(
      screen.getByText("会话估算费用").nextElementSibling,
    ).toHaveTextContent("¥0.01234（部分）");
    expect(screen.getByText("计费覆盖").nextElementSibling).toHaveTextContent(
      "4 / 5 次",
    );
    expect(screen.getByText("会话轮数").nextElementSibling).toHaveTextContent(
      "4",
    );
    expect(screen.getByText("已结束步骤").nextElementSibling).toHaveTextContent(
      "12",
    );
    expect(screen.getByRole("dialog").querySelector("p")).toBeNull();
  },
);
it("loads turn statistics on hover, separates retries from ended steps, and reuses data on click", async () => {
  override = (url) => {
    if (url.includes("/runs/20/model-calls"))
      return response(
        [1, 2].map((id) => ({
          id: String(id),
          estimated_cost: { amount: "0.00000001", currency: "CNY" },
          usage_completeness: "complete",
          usage: {
            input_tokens: "1000",
            output_tokens: "20",
            cache_read_tokens: "800",
            cache_write_tokens: null,
          },
        })),
      );
    if (url === "/agents/runs/20")
      return response({
        step_count: 1,
        output_speed: {
          tokens_per_second: 0,
          covered_call_count: 2,
          call_count: 2,
        },
      });
  };
  const { user } = mount(<TurnUsage sessionId="10" runId="20" />);
  expect(mock).not.toHaveBeenCalled();
  const trigger = screen.getByRole("button", { name: "本轮用量" });
  expect(trigger).toHaveClass("agent-chat-icon-button");
  expect(trigger).toHaveTextContent("");
  await user.hover(trigger);
  expect(await screen.findByText("2,000")).toBeVisible();
  expect(screen.getByText("0.0 tok/s")).toBeVisible();
  expect(screen.getByText("本轮估算费用").nextElementSibling).toHaveTextContent(
    "¥0.00000002",
  );
  expect(screen.getByText("计费覆盖").nextElementSibling).toHaveTextContent(
    "2 / 2 次",
  );
  expect(
    screen.getByText("输入（含缓存）").nextElementSibling,
  ).toHaveTextContent("2,000");
  expect(screen.getByText("已结束步骤").nextElementSibling).toHaveTextContent(
    "1",
  );
  expect(screen.getByText("模型调用").nextElementSibling).toHaveTextContent(
    "2 次",
  );
  expect(screen.getByText("缓存命中").nextElementSibling).toHaveTextContent(
    "80%",
  );
  expect(screen.getByRole("dialog").querySelector("p")).toBeNull();
  await user.unhover(trigger);
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  await user.click(trigger);
  expect(await screen.findByText("2,000")).toBeVisible();
  expect(mock).toHaveBeenCalledTimes(2);
});

it("offers statistics for a failed turn without inventing a reply to copy", () => {
  mount(
    <ConversationTimeline
      sessionId="10"
      attempt={null}
      records={[
        records[0],
        {
          ...records[2],
          data: { ...records[2].data, status: "failed" },
        } as DurableRecord,
      ]}
    />,
  );
  expect(screen.getByRole("button", { name: "本轮用量" })).toBeVisible();
  expect(screen.queryByRole("button", { name: "复制回复" })).toBeNull();
});

it("keeps Shift+Enter as a newline without sending the draft", async () => {
  const { user } = mount(<AgentSessionPage />);
  const input = await screen.findByRole("textbox", { name: "消息内容" });
  await user.type(input, "第一行");
  await user.keyboard("{Shift>}{Enter}{/Shift}");
  await user.type(input, "第二行");
  expect(input).toHaveValue("第一行\n第二行");
  expect(
    mock.mock.calls.some(([, options]) => options?.method === "POST"),
  ).toBe(false);
});
it("requires answering a waiting turn instead of retrying the ended run", async () => {
  current.view_state!.latest_result!.status = "waiting_input";
  mount(<AgentSessionPage />);
  await screen.findByText("已完成配置核对。");
  expect(
    screen.queryByRole("button", { name: "继续生成" }),
  ).not.toBeInTheDocument();
});

it.each(["failed", "cancelled", "interrupted"])(
  "does not infer generation continuation from %s status",
  async (status) => {
    current.view_state!.latest_result!.status = status as "failed";
    mount(<AgentSessionPage />);
    await screen.findByText("已完成配置核对。");
    expect(screen.queryByRole("button", { name: "继续生成" })).toBeNull();
  },
);

it("continues only the offered failure and preserves a nonempty draft", async () => {
  current.view_state!.continuation = {
    ...current.view_state!.latest_result!,
    status: "failed",
    end_seq: "90",
  };
  const { user } = mount(<AgentSessionPage />);
  await screen.findByRole("button", { name: "继续生成" });
  const input = screen.getByRole("textbox", { name: "消息内容" });
  await user.type(input, "new request");
  expect(screen.queryByRole("button", { name: "继续生成" })).toBeNull();
  expect(input).toHaveValue("new request");
  await user.clear(input);
  await user.click(await screen.findByRole("button", { name: "继续生成" }));
  await waitFor(() =>
    expect(
      mock.mock.calls.some(
        ([url, options]) =>
          url === "/agents/runs/20/retry" &&
          options?.method === "POST" &&
          JSON.stringify(options.body) ===
            JSON.stringify({ expected_end_seq: "90" }),
      ),
    ).toBe(true),
  );
});

it("does not render an empty retry control as a user message", () => {
  const input = records.find(
    (record) => record.event_type === "input/message",
  )!;
  mount(
    <ConversationTimeline
      sessionId="10"
      attempt={null}
      records={[
        ...records,
        {
          ...input,
          seq: "90",
          data: {
            ...input.data,
            input_id: "retry",
            content: [],
            file_refs: [],
          },
        },
      ]}
    />,
  );
  expect(screen.getAllByRole("button", { name: "复制消息" })).toHaveLength(1);
});

it.each([false, true])(
  "projects physical settlement without rewriting the ended result: %s",
  (settled) => {
    const ended = records.find((record) => record.event_type === "run/ended")!;
    const history: DurableRecord[] = [
      {
        ...ended,
        data: { ...ended.data, physical_activity_state: "reconciling" },
      },
    ];
    if (settled)
      history.push({
        ...ended,
        seq: "90",
        event_type: "run/settled",
        data: {
          run_id: ended.data.run_id,
          settled_at: time,
          physical_activity_state: "none",
        },
      });
    mount(
      <ConversationTimeline records={history} sessionId="10" attempt={null} />,
    );
    expect(
      screen.queryByRole("button", { name: "本轮异常 · 1 项" }) !== null,
    ).toBe(!settled);
  },
);

it("refreshes sidebar and attention on global lifecycle hints, not token chunks", async () => {
  current.state.active_run_id = "21";
  current.state.active_run_status = "running";
  const { cache } = mount(<AgentSessionPage />);
  const invalidations = vi.spyOn(cache, "invalidateQueries");
  await screen.findByText("已完成配置核对。");
  expect(screen.queryByRole("status", { name: "任务仍在运行" })).toBeNull();
  await waitFor(() =>
    expect(invalidations).toHaveBeenCalledWith(
      {
        queryKey: ["agent-sessions"],
      },
      { cancelRefetch: false },
    ),
  );
  // The initial snapshot schedules its own usage refresh independently of
  // the global sidebar hint. Finish both before measuring token-only updates.
  await waitFor(() =>
    expect(invalidations).toHaveBeenCalledWith({
      queryKey: ["agent-session", "10", "workspace", "usage"],
    }),
  );
  invalidations.mockClear();
  const socket = sockets.at(-1)!;
  const inject = (frame: object) =>
    socket.onmessage?.(
      new MessageEvent("message", {
        data: JSON.stringify({
          subscription_id: socket.subscriptionId,
          session_id: "10",
          ...frame,
        }),
      }),
    );
  await act(async () => {
    inject({
      type: "assistant_stream",
      kind: "start",
      runtime_epoch: "e1",
      revision: "1",
      index: 0,
      attempt_id: "100",
      run_id: "21",
      step: 1,
      content: [],
    });
    inject({
      type: "assistant_stream",
      kind: "chunk",
      runtime_epoch: "e1",
      revision: "2",
      index: 1,
      attempt_id: "100",
      delta: { type: "text_delta", block_index: 0, text: "正在生成" },
    });
    await new Promise((resolve) => setTimeout(resolve, 250));
  });
  expect(invalidations).not.toHaveBeenCalledWith(
    {
      queryKey: ["agent-sessions"],
    },
    { cancelRefetch: false },
  );
  expect(invalidations).not.toHaveBeenCalledWith(
    {
      queryKey: ["workspace-attention"],
    },
    { cancelRefetch: false },
  );
  expect(invalidations).not.toHaveBeenCalledWith({
    queryKey: ["agent-session", "10", "workspace", "usage"],
  });
  await act(async () =>
    inject({
      type: "assistant_stream",
      kind: "end",
      runtime_epoch: "e1",
      revision: "3",
      index: 2,
      attempt_id: "100",
      outcome: { kind: "abandoned" },
    }),
  );
  expect(screen.queryByRole("article", { name: "正在生成的回复" })).toBeNull();
  expect(screen.queryByRole("status", { name: "任务仍在运行" })).toBeNull();
  await act(async () =>
    inject({
      type: "event",
      schema_version: 1,
      seq: "4",
      run_id: "21",
      occurred_at: time,
      event_type: "run/ended",
      data: {
        run_id: "21",
        status: "succeeded",
        reason_code: null,
        finished_at: time,
        usage_completeness: "unknown",
        physical_activity_state: "none",
      },
    }),
  );
  await act(async () =>
    inject({
      type: "sessions_changed",
      subscription_id: socket.globalSubscriptionId,
      session_ids: ["10"],
      resync: false,
    }),
  );
  await waitFor(() =>
    expect(invalidations).toHaveBeenCalledWith(
      {
        queryKey: ["agent-sessions"],
      },
      { cancelRefetch: false },
    ),
  );
  expect(invalidations).toHaveBeenCalledWith(
    {
      queryKey: ["workspace-attention"],
    },
    { cancelRefetch: false },
  );
  expect(invalidations).toHaveBeenCalledWith({
    queryKey: ["agent-session", "10", "workspace", "usage"],
  });
});
it("never marks a result from initial detail or subscription; only a visible foreground terminal record", async () => {
  mount(<AgentSessionPage />);
  await screen.findByText("已完成配置核对。");
  expect(
    mock.mock.calls.filter(([url]) => url.endsWith("/view-state")),
  ).toHaveLength(0);
  await act(async () => {
    for (const callback of intersectionCallbacks)
      callback(
        [{ isIntersecting: true } as IntersectionObserverEntry],
        {} as IntersectionObserver,
      );
  });
  await waitFor(() =>
    expect(
      mock.mock.calls.filter(([url]) => url.endsWith("/view-state")),
    ).toHaveLength(1),
  );
  expect(
    mock.mock.calls.find(([url]) => url.endsWith("/view-state"))?.[1]?.body,
  ).toEqual({ through_seq: "3" });
});
it("marks a result only after it scrolls clear of the floating composer", async () => {
  const { container } = mount(<AgentSessionPage />);
  await screen.findByText("已完成配置核对。");
  const scroll = container.querySelector(".agent-chat-scroll")!;
  const footer = container.querySelector(".agent-chat-footer")!;
  const result = container.querySelector(".agent-turn-result")!;
  let resultBottom = 650;
  vi.spyOn(scroll, "getBoundingClientRect").mockReturnValue({
    top: 0,
    bottom: 800,
  } as DOMRect);
  vi.spyOn(footer, "getBoundingClientRect").mockReturnValue({
    top: 600,
  } as DOMRect);
  vi.spyOn(result, "getBoundingClientRect").mockImplementation(
    () => ({ top: resultBottom, bottom: resultBottom }) as DOMRect,
  );
  await act(async () => {
    for (const callback of intersectionCallbacks)
      callback(
        [{ isIntersecting: true } as IntersectionObserverEntry],
        {} as IntersectionObserver,
      );
  });
  expect(
    mock.mock.calls.filter(([url]) => url.endsWith("/view-state")),
  ).toHaveLength(0);
  resultBottom = 580;
  await act(async () => {
    scroll.dispatchEvent(new Event("scroll"));
  });
  await waitFor(() =>
    expect(
      mock.mock.calls.filter(([url]) => url.endsWith("/view-state")),
    ).toHaveLength(1),
  );
});
it.each([false, true])(
  "hands off an idle submission without a queue flash or duplicate bubble (event first: %s)",
  async (eventFirst) => {
    let accept!: (value: ReturnType<typeof response>) => void;
    const pending = new Promise<ReturnType<typeof response>>((resolve) => {
      accept = resolve;
    });
    override = (url, options) =>
      url.endsWith("/inputs") && options.method === "POST"
        ? pending
        : undefined;
    const { user, container } = mount(<AgentSessionPage />);
    const input = await screen.findByRole("textbox", { name: "消息内容" });
    await user.type(input, "发送期间保留这份草稿");
    await user.click(screen.getByRole("button", { name: "发送" }));
    expect(
      screen.getByRole("button", { name: "正在发送消息" }),
    ).toHaveAttribute("aria-busy", "true");
    expect(input).toHaveValue("发送期间保留这份草稿");
    expect(
      container.querySelector(".agent-composer-feedback"),
    ).toBeEmptyDOMElement();
    const socket = sockets.at(-1)!;
    const inject = (record: DurableRecord) =>
      socket.onmessage?.(
        new MessageEvent("message", {
          data: JSON.stringify({
            type: "event",
            subscription_id: socket.subscriptionId,
            ...record,
          }),
        }),
      );
    const queued: AgentInput = {
      id: "90",
      session_id: "10",
      kind: "message",
      content: [{ type: "text", text: "发送期间保留这份草稿" }],
      file_refs: [],
      question_answer: null,
      origin_kind: "human",
      actor_ref: { kind: "user", id: "1" },
      source_ref: null,
      delivery: "next_turn",
      state: "pending",
      position: "1",
      queue_deadline_at: time,
      claimed_run_id: null,
      accepted_seq: "4",
      revision: "1",
      version: "v1",
      created_at: time,
      updated_at: time,
      last_modified_by: null,
    };
    await act(async () =>
      inject({
        ...records[0],
        seq: "4",
        run_id: null,
        event_type: "input/accepted",
        data: { input: queued },
      }),
    );
    expect(screen.queryByRole("button", { name: "待处理输入 1" })).toBeNull();
    const durable: DurableRecord = {
      ...records[0],
      seq: "5",
      run_id: "22",
      event_type: "input/message",
      data: { ...queued, input_id: "90" },
    };
    if (eventFirst) await act(async () => inject(durable));
    await act(async () =>
      accept(response({ input_id: "90", run_id: null, delivery: "next_turn" })),
    );
    await waitFor(() => expect(input).toHaveValue(""));
    const bubble = screen.getByText("发送期间保留这份草稿");
    expect(bubble.closest("article")).toHaveAttribute(
      "data-message-anchor",
      "input:90",
    );
    expect(screen.queryByRole("button", { name: "待处理输入 1" })).toBeNull();
    if (!eventFirst) await act(async () => inject(durable));
    expect(screen.getAllByText("发送期间保留这份草稿")).toHaveLength(1);
    expect(screen.getByText("发送期间保留这份草稿")).toBe(bubble);
  },
);

it("keeps archived conversations and files read only, while restore remains explicit", async () => {
  current.configuration.archived_at = time;
  const { user } = mount(<AgentSessionPage />);
  await screen.findByText("已完成配置核对。");
  expect(
    screen.queryByRole("textbox", { name: "消息内容" }),
  ).not.toBeInTheDocument();
  expect(
    screen.queryByRole("button", { name: "压缩上下文" }),
  ).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "恢复会话" })).toBeEnabled();
  await user.click(screen.getByRole("button", { name: "附件与制品" }));
  expect(
    screen.queryByRole("button", { name: /删除|引用到消息/ }),
  ).not.toBeInTheDocument();
  expect(
    mock.mock.calls.some(([, options]) => options?.method === "POST"),
  ).toBe(false);
});
it("keeps the draft and focus when the supplementary workspace is collapsed", async () => {
  const { user } = mount(<AgentSessionPage />);
  const input = await screen.findByRole("textbox", { name: "消息内容" });
  await user.type(input, "继续核对这个长任务，保留我的草稿。");
  expect(
    screen.queryByRole("complementary", { name: "会话工作区" }),
  ).not.toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "打开会话工作区" }));
  const workspace = screen.getByRole("complementary", { name: "会话工作区" });
  await user.click(
    within(workspace).getByRole("button", { name: "收起会话工作区" }),
  );
  expect(
    screen.queryByRole("complementary", { name: "会话工作区" }),
  ).not.toBeInTheDocument();
  const toggle = screen.getByRole("button", { name: "打开会话工作区" });
  expect(toggle).toHaveFocus();
  expect(input).toHaveValue("继续核对这个长任务，保留我的草稿。");
  await user.click(toggle);
  expect(
    screen.getByRole("complementary", { name: "会话工作区" }),
  ).toBeVisible();
  expect(input).toHaveValue("继续核对这个长任务，保留我的草稿。");
  expect(
    mock.mock.calls.filter(([url]) => url.endsWith("/view-state")),
  ).toHaveLength(0);
});
it("keeps stop and queue controls accessible while active-session maintenance stays disabled", async () => {
  current.state.active_run_id = "21";
  current.state.active_run_status = "running";
  const { user } = mount(<AgentSessionPage />);
  await screen.findByRole("textbox", { name: "消息内容" });
  expect(screen.getByRole("button", { name: "停止任务" })).toBeEnabled();
  await user.click(screen.getByRole("button", { name: "会话的操作" }));
  expect(
    await screen.findByRole("menuitem", { name: /待处理输入/ }),
  ).not.toHaveAttribute("aria-disabled", "true");
  expect(
    await screen.findByRole("menuitem", { name: "归档会话" }),
  ).toHaveAttribute("aria-disabled", "true");
  expect(
    await screen.findByRole("menuitem", { name: "压缩上下文" }),
  ).toHaveAttribute("aria-disabled", "true");
  expect(
    mock.mock.calls.some(([, options]) => options?.method === "POST"),
  ).toBe(false);
});
it("renders Markdown reports safely and retains the authenticated original download", async () => {
  override = (url) =>
    url === "/agents/files/90"
      ? response({
          id: "90",
          filename: "排查报告.md",
          media_type: "text/plain",
          size_bytes: "128",
          preview_available: true,
          download_url: "/api/v1/agents/files/90/content",
        })
      : undefined;
  const fetcher = vi
    .fn()
    .mockResolvedValue(
      new Response(
        '# 排查结论\n\n- 已核对\n\n<img src="https://example.invalid/track" onerror="alert(1)">\n\n[不安全链接](javascript:alert(1))',
        { headers: { "Content-Type": "text/plain;charset=utf-8" } },
      ),
    );
  vi.stubGlobal("fetch", fetcher);
  const { container } = mount(<FileView id="90" sessionId="10" />);
  expect(
    await screen.findByRole("heading", { name: "排查结论" }),
  ).toBeVisible();
  expect(screen.getByText("已核对").closest("li")).not.toBeNull();
  expect(
    container.querySelector("img,script,[onerror],a[href^='javascript:']"),
  ).toBeNull();
  expect(screen.getByRole("link", { name: "下载文件" })).toHaveAttribute(
    "href",
    "/api/v1/agents/files/90/content",
  );
  expect(fetcher).toHaveBeenCalledTimes(1);
});
it("keeps unavailable usage distinct from an actual zero in the keyboard-accessible context tab", async () => {
  override = (url) =>
    url.endsWith("/usage")
      ? response({
          input_tokens: "2345",
          output_tokens: "120",
          cache_read_tokens: "0",
          cache_write_tokens: null,
          usage_completeness: "partial",
        })
      : undefined;
  const { user } = mount(<AgentSessionPage />);
  await user.click(
    await screen.findByRole("button", { name: "打开会话工作区" }),
  );
  const first = await screen.findByRole("tab", { name: /^进度$/ });
  first.focus();
  await user.keyboard("{End}");
  const context = screen.getByRole("tab", { name: /^上下文$/ });
  expect(context).toHaveFocus();
  await screen.findByText("部分数据");
  const panel = screen.getByRole("tabpanel", { name: "上下文" });
  expect(within(panel).getByText("未提供")).toBeVisible();
  expect(within(panel).getByText("0")).toBeVisible();
  expect(screen.getByRole("textbox", { name: "消息内容" })).toBeEnabled();
});
it("recovers a restore configuration conflict explicitly and uses a fresh request key", async () => {
  current.configuration.archived_at = time;
  let attempts = 0;
  override = (url) => {
    if (url.endsWith("/configuration"))
      return response(current.configuration, attempts ? '"c2"' : '"c1"');
    if (url.endsWith("/restore")) {
      attempts++;
      if (attempts === 1)
        throw new ApiError("VERSION_CONFLICT", "配置已变化", 412);
      return response({ ...current.configuration, archived_at: null }, '"c3"');
    }
  };
  const { user } = mount(<AgentSessionPage />);
  await user.click(await screen.findByRole("button", { name: "恢复会话" }));
  await user.click(
    await screen.findByRole("button", { name: "读取最新会话配置" }),
  );
  await waitFor(() =>
    expect(screen.queryByText("配置已变化")).not.toBeInTheDocument(),
  );
  await user.click(screen.getByRole("button", { name: "恢复会话" }));
  await waitFor(() => expect(attempts).toBe(2));
  const calls = mock.mock.calls.filter(([url]) => url.endsWith("/restore"));
  expect(calls[0][1]?.etag).toBe('"c1"');
  expect(calls[1][1]?.etag).toBe('"c2"');
  expect(calls[1][1]?.idempotencyKey).not.toBe(calls[0][1]?.idempotencyKey);
});
it("steers the saved input revision instead of reusing the pre-edit version", async () => {
  let input: AgentInput = {
    id: "70",
    session_id: "10",
    kind: "message",
    content: [{ type: "text", text: "原内容" }],
    file_refs: [],
    question_answer: null,
    origin_kind: "human",
    actor_ref: { kind: "user", id: "1" },
    source_ref: null,
    delivery: "next_turn",
    state: "pending",
    position: "1",
    queue_deadline_at: time,
    claimed_run_id: null,
    accepted_seq: "4",
    revision: "1",
    version: "i1",
    created_at: time,
    updated_at: time,
    last_modified_by: null,
  };
  override = (url, options) => {
    if (url.includes("/inputs?"))
      return {
        ...response([input]),
        pagination: { page: 1, page_size: 20, total: 1 },
      };
    if (url.endsWith("/inputs/70") && options.method === "PATCH") {
      input = {
        ...input,
        content: [{ type: "text", text: "修订内容" }],
        revision: "2",
        version: "i2",
      };
      return response(input, '"i2"');
    }
    if (url.endsWith("/inputs/70")) return response(input, '"i1"');
  };
  const { user } = mount(
    <QueuePanel
      inline
      sessionId="10"
      archived={false}
      canControl
      onChanged={vi.fn()}
      onClose={vi.fn()}
    />,
  );
  const edit = await screen.findByRole("button", { name: "编辑" });
  await user.hover(screen.getByText("原内容"));
  expect(await screen.findByRole("tooltip")).toHaveTextContent("原内容");
  await user.unhover(screen.getByText("原内容", { selector: "p" }));
  expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "删除" })).toBeEnabled();
  await user.click(edit);
  await user.clear(await screen.findByRole("textbox", { name: "消息正文" }));
  await user.type(
    screen.getByRole("textbox", { name: "消息正文" }),
    "修订内容",
  );
  await user.click(screen.getByRole("button", { name: "保存修订" }));
  await screen.findByText("修订内容");
  expect(
    screen.queryByRole("button", { name: "改为尽快引导" }),
  ).not.toBeInTheDocument();
  expect(mock.mock.calls.some(([url]) => url.endsWith("/steer"))).toBe(false);
});
it("answers a continued question with its independent ETag and preserves a paused reply queue", async () => {
  override = (url) =>
    url.endsWith("/answers")
      ? response({
          interaction_id: "40",
          status: "reply_queued",
          delivery: "next_turn",
          input_id: "60",
          run_id: null,
          queue_paused: true,
          accepted_seq: "4",
        })
      : undefined;
  const { user } = mount(
    <InteractionCard
      id="40"
      sessionId="10"
      status="continued"
      canAnswer
      canApprove={false}
      archived={false}
      onChanged={vi.fn()}
    />,
  );
  await user.click(await screen.findByRole("radio", { name: "测试环境" }));
  await user.click(screen.getByRole("button", { name: "提交回答" }));
  await screen.findByText("补充回答已加入暂停队列，恢复队列后处理。");
  const action = mock.mock.calls.find(([url]) => url.endsWith("/answers"))?.[1];
  expect(action).toMatchObject({
    method: "POST",
    etag: '"q1"',
    body: {
      answers: [
        {
          status: "answered",
          question_id: "q1",
          option_ids: ["test"],
          text: null,
        },
      ],
    },
  });
  expect(action?.idempotencyKey).toBeTruthy();
});
it("keeps answers across question pages and submits them together", async () => {
  const questions = question.kind === "question" ? question.questions : [];
  override = (url) =>
    url === "/agents/interactions/40"
      ? response(
          {
            ...question,
            questions: [
              ...questions,
              {
                ...questions[0],
                id: "q2",
                question: "第二项选择",
              },
            ],
          },
          '"q1"',
        )
      : url.endsWith("/answers")
        ? response({
            interaction_id: "40",
            status: "reply_queued",
            delivery: "next_turn",
            input_id: "60",
            run_id: null,
            queue_paused: false,
            accepted_seq: "4",
          })
        : undefined;
  const { user } = mount(
    <InteractionCard
      id="40"
      sessionId="10"
      status="continued"
      canAnswer
      canApprove={false}
      archived={false}
      onChanged={vi.fn()}
    />,
  );
  await user.click(await screen.findByRole("radio", { name: "测试环境" }));
  await user.click(screen.getByRole("button", { name: "下一题" }));
  expect(screen.getByText("2. 第二项选择")).toBeVisible();
  await user.click(screen.getByRole("radio", { name: /生产环境/ }));
  await user.click(screen.getByRole("button", { name: "上一题" }));
  expect(screen.getByRole("radio", { name: "测试环境" })).toBeChecked();
  await user.click(screen.getByRole("button", { name: "下一题" }));
  await user.click(screen.getByRole("button", { name: "提交回答" }));
  await waitFor(() =>
    expect(
      mock.mock.calls.find(([url]) => url.endsWith("/answers"))?.[1]?.body,
    ).toMatchObject({
      answers: [
        { status: "answered", question_id: "q1", option_ids: ["test"] },
        { status: "answered", question_id: "q2", option_ids: ["prod"] },
      ],
    }),
  );
});
it("shows credential scope and arguments before a one-time approval", async () => {
  override = (url) =>
    url === "/agents/interactions/40"
      ? response({
          id: "40",
          kind: "approval",
          status: "pending",
          session_id: "10",
          run_id: "20",
          tool_call_id: "50",
          expires_at: new Date(Date.now() + 60000).toISOString(),
          version: "a1",
          action: {
            tool_key: "exec_cred",
            summary: "凭据执行",
            arguments: {
              command: "repo-cli list",
              credentials: [{ code: "repo", env: { REPO_TOKEN: "value" } }],
              output: "redacted",
            },
            arguments_hash: "h",
          },
        })
      : undefined;
  mount(
    <InteractionCard
      id="40"
      sessionId="10"
      status="pending"
      canAnswer
      canApprove
      archived={false}
      onChanged={vi.fn()}
    />,
  );
  expect(
    await screen.findByText(/命令及其子进程可读取所选凭据/),
  ).toHaveTextContent("脱敏");
  expect(screen.getByText(/REPO_TOKEN/)).toBeVisible();
  expect(screen.getByRole("button", { name: "批准本次操作" })).toBeEnabled();
});

it("never presents an expired approval as executable", async () => {
  override = (url) =>
    url === "/agents/interactions/40"
      ? response({
          id: "40",
          kind: "approval",
          status: "pending",
          session_id: "10",
          run_id: "20",
          tool_call_id: "50",
          expires_at: "2000-01-01T00:00:00Z",
          version: "a1",
          action: {
            tool_key: "mcp.example",
            summary: "修改资源",
            arguments: {},
            arguments_hash: "h",
          },
        })
      : undefined;
  mount(
    <InteractionCard
      id="40"
      sessionId="10"
      status="pending"
      canAnswer
      canApprove
      archived={false}
      onChanged={vi.fn()}
    />,
  );
  await screen.findByText("修改资源");
  expect(
    screen.queryByRole("button", { name: "批准本次操作" }),
  ).not.toBeInTheDocument();
});

it("shows a recommendation without selecting it and submits multiple option IDs for one question", async () => {
  if (question.kind !== "question")
    throw new Error("Expected question fixture");
  const initialQuestion = question.questions[0];
  override = (url) =>
    url === "/agents/interactions/40"
      ? response(
          {
            ...question,
            questions: [
              {
                ...initialQuestion,
                multi_select: true,
                options: [
                  { id: "test", label: "测试环境", recommended: true },
                  { id: "prod", label: "生产环境" },
                ],
              },
            ],
          },
          '"q1"',
        )
      : url.endsWith("/answers")
        ? response({
            interaction_id: "40",
            status: "reply_queued",
            delivery: "next_turn",
            input_id: "60",
            run_id: null,
            queue_paused: false,
            accepted_seq: "4",
          })
        : undefined;
  const { user } = mount(
    <InteractionCard
      id="40"
      sessionId="10"
      status="continued"
      canAnswer
      canApprove={false}
      archived={false}
      onChanged={vi.fn()}
    />,
  );
  const recommended = await screen.findByRole("checkbox", { name: /测试环境/ });
  expect(recommended).not.toBeChecked();
  expect(screen.getByText("推荐", { exact: true })).toBeVisible();
  expect(screen.getByText("可多选")).toBeVisible();
  await user.click(recommended);
  await user.click(screen.getByRole("checkbox", { name: "生产环境" }));
  await user.click(screen.getByRole("button", { name: "提交回答" }));
  await waitFor(() =>
    expect(
      mock.mock.calls.find(([url]) => url.endsWith("/answers"))?.[1]?.body,
    ).toMatchObject({
      answers: [
        { status: "answered", question_id: "q1", option_ids: ["test", "prod"] },
      ],
    }),
  );
});
it("retains a question draft when the waiting window expires", async () => {
  if (question.kind !== "question") throw new Error("Unexpected fixture");
  const questions = [{ ...question.questions[0], type: "text", options: [] }];
  let status = "waiting";
  override = (url) =>
    url === "/agents/interactions/40"
      ? response({ ...question, status, questions }, `"${status}"`)
      : undefined;
  function ExpiringQuestion() {
    const [current, setCurrent] = useState("waiting");
    return (
      <>
        <button
          onClick={() => {
            status = "continued";
            setCurrent(status);
          }}
        >
          模拟超时
        </button>
        <InteractionCard
          id="40"
          sessionId="10"
          status={current}
          canAnswer
          canApprove={false}
          archived={false}
          onChanged={vi.fn()}
        />
      </>
    );
  }
  const { user } = mount(<ExpiringQuestion />);
  const field = await screen.findByRole("textbox", { name: "你的回答" });
  await user.type(field, "仍在填写的回答");
  await user.click(screen.getByRole("button", { name: "收起提问" }));
  expect(field).not.toBeVisible();
  await user.click(screen.getByRole("button", { name: "展开提问" }));
  expect(field).toBeVisible();
  expect(field).toHaveValue("仍在填写的回答");
  await user.click(screen.getByRole("button", { name: "模拟超时" }));
  await screen.findByText("可补充回答");
  expect(screen.getByRole("textbox", { name: "你的回答" })).toBe(field);
  expect(field).toHaveValue("仍在填写的回答");
});

it("renders and copies a late answer without empty text blocks or surrounding blank lines", async () => {
  if (records[0].event_type !== "input/message" || question.kind !== "question")
    throw new Error("Unexpected fixtures");
  const reply: DurableRecord = {
    ...records[0],
    data: {
      ...records[0].data,
      content: [{ type: "text", text: "\n  \n" }],
      question_context: { tool_call_id: "80", questions: question.questions },
      question_answer: {
        answers: [
          {
            status: "answered",
            question_id: "q1",
            option_ids: ["test"],
            text: "\r\n补充第一行\r\n补充第二行\r\n",
          },
        ],
      },
    },
  };
  const { container, user } = mount(
    <ConversationTimeline records={[reply]} sessionId="10" attempt={null} />,
  );
  const bubble = container.querySelector(".agent-user-bubble")!;
  expect(bubble.children).toHaveLength(1);
  expect(bubble.textContent).toBe("测试环境；补充第一行\n补充第二行");
  await user.click(screen.getByRole("button", { name: "复制消息" }));
  expect(await navigator.clipboard.readText()).toBe(
    "测试环境；补充第一行\n补充第二行",
  );
});

it("shows the saved filename for upload-only submissions and durable messages", () => {
  const first = records[0];
  if (first.event_type !== "input/message")
    throw new Error("Unexpected fixture");
  const upload = {
    operation_id: "42",
    filename: "notes (2).txt",
    path: "/data/sessions/0/a/notes (2).txt",
  };
  const record: DurableRecord = {
    ...first,
    data: {
      ...first.data,
      content: [],
      file_refs: [],
      workspace_files: [upload],
    },
  };
  const { container } = mount(
    <ConversationTimeline
      records={[record]}
      submissions={[
        {
          inputId: "pending",
          text: "",
          fileRefs: [],
          workspaceFiles: [upload],
          time,
        },
      ]}
      sessionId="10"
      attempt={null}
    />,
  );
  expect(container.querySelector(".agent-user-bubble")).toBeNull();
  expect(
    screen.getAllByRole("button", { name: "查看附件 notes (2).txt" }),
  ).toHaveLength(2);
  expect(
    screen.queryByRole("button", { name: "复制消息" }),
  ).not.toBeInTheDocument();
});

it("places a mixed attachment strip above the text and opens the full list from its overflow", async () => {
  const first = records[0];
  if (first.event_type !== "input/message")
    throw new Error("Unexpected fixture");
  mock.mockResolvedValue(
    response({
      filename: "photo.png",
      file_id: "90",
      media_type: "image/png",
      state: "bound",
    }),
  );
  const files = ["report.pdf", "table.csv", "code.ts", "extra.zip"].map(
    (filename, index) => ({
      filename,
      path: "/data/sessions/0/a/" + filename,
      operation_id: String(index + 1),
    }),
  );
  const { user, container } = mount(
    <ConversationTimeline
      sessionId="10"
      computerId="3"
      attempt={null}
      records={[
        {
          ...first,
          data: {
            ...first.data,
            file_refs: [{ kind: "attachment", id: "71" }],
            workspace_files: files,
          },
        },
      ]}
    />,
  );
  const strip = screen.getByRole("group", { name: "消息附件" });
  expect(strip.nextElementSibling).toBe(
    container.querySelector(".agent-user-bubble"),
  );
  expect(
    await within(strip).findByRole("button", { name: "查看附件 photo.png" }),
  ).toBeVisible();
  expect(within(strip).getAllByRole("button")).toHaveLength(4);
  const more = within(strip).getByRole("button", {
    name: "查看全部 5 个附件，另有 2 个",
  });
  await user.click(more);
  const dialog = await screen.findByRole("dialog", { name: "消息附件（5）" });
  expect(within(dialog).getAllByRole("listitem")).toHaveLength(5);
  expect(within(dialog).getByText("extra.zip")).toBeVisible();
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
});
it("does not mark child history as read and keeps the user message on the right", () => {
  const { container } = mount(
    <ConversationTimeline records={records} sessionId="11" attempt={null} />,
  );
  expect(
    container
      .querySelector("article")
      ?.classList.contains("agent-message-user"),
  ).toBe(true);
  expect(mock.mock.calls.some(([url]) => url.endsWith("/view-state"))).toBe(
    false,
  );
});

it("folds reasoning and intermediate replies while retaining the final reply and its mounted content", async () => {
  const thought: DurableRecord = {
    ...records[1],
    seq: "2",
    event_type: "assistant/message",
    data: {
      attempt_id: "thought",
      model_call_id: "29",
      content: [
        { type: "reasoning", text: "核对实际文件后给出结论" },
        { type: "text", text: "我先核对实际文件。" },
        { type: "tool_reference", tool_call_id: "80" },
      ],
      finish_reason: "tool_calls",
    },
  };
  const history = [
    records[0],
    thought,
    { ...records[1], seq: "3" },
    { ...records[2], seq: "4" },
  ];
  const { user } = mount(
    <ConversationTimeline records={history} sessionId="10" attempt={null} />,
  );
  const reply = screen.getByText("已完成配置核对。");
  expect(
    within(
      screen
        .getByText("我先核对实际文件。")
        .closest(".agent-message-assistant") as HTMLElement,
    ).queryByRole("button", { name: "复制回复" }),
  ).not.toBeInTheDocument();
  expect(screen.getAllByRole("button", { name: "复制回复" })).toHaveLength(1);
  expect(reply).toBeVisible();
  expect(screen.queryByText("查看工具调用")).not.toBeInTheDocument();
  const toggle = screen.getByRole("button", { name: "已完成 · 执行过程" });
  expect(toggle).toHaveAttribute("aria-expanded", "false");
  await user.click(toggle);
  const process = screen.getByRole("button", { name: /^思考过程/ });
  expect(process).toHaveAttribute("aria-expanded", "false");
  await user.click(process);
  expect(screen.getByText("思考")).toBeVisible();
  await user.click(toggle);
  expect(screen.getByText("思考")).not.toBeVisible();
  expect(screen.getByText("我先核对实际文件。")).not.toBeVisible();
  expect(reply).toBeVisible();
  await user.click(toggle);
  expect(screen.getByText("思考")).toBeVisible();
  expect(screen.getByText("我先核对实际文件。")).toBeVisible();
  await user.click(toggle);
  expect(toggle).toHaveFocus();
  expect(screen.getByText("已完成配置核对。")).toBe(reply);
  expect(reply).toBeVisible();
});

it("retains the turn bar and final reply without an empty fold when streaming completes or history reloads", async () => {
  const draft = {
    attempt_id: "a1",
    run_id: "20",
    step: 1,
    next_index: 2,
    content: [{ type: "text" as const, text: "已完成配置核对。" }],
  };
  const { rerender } = render(
    <ConversationTimeline
      records={[records[0]]}
      sessionId="10"
      attempt={draft}
    />,
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={new QueryClient()}>
          {children}
        </QueryClientProvider>
      ),
    },
  );
  const reply = screen.getByText("已完成配置核对。");
  rerender(
    <ConversationTimeline records={records} sessionId="10" attempt={null} />,
  );
  expect(screen.getAllByText("已完成配置核对。")).toHaveLength(1);
  expect(screen.getByText("已完成配置核对。")).toBe(reply);
  const user = userEvent.setup();
  const toggle = screen.getByRole("button", { name: "已完成 · 执行过程" });
  expect(toggle).toBeDisabled();
  expect(toggle).not.toHaveAttribute("aria-expanded");
  await user.click(toggle);
  expect(reply).toBeVisible();
  expect(screen.getByText("请核对发布配置")).toBeVisible();
  await user.click(toggle);
  expect(reply).toBeVisible();
  expect(screen.getByText("已完成配置核对。")).toBe(reply);
  rerender(
    <ConversationTimeline
      key="reloaded"
      records={structuredClone(records)}
      sessionId="10"
      attempt={null}
    />,
  );
  const restored = screen.getByRole("button", { name: "已完成 · 执行过程" });
  expect(restored).toBeDisabled();
  await user.click(restored);
  expect(screen.getByText("已完成配置核对。")).toBeVisible();
});

it("preserves nested disclosure combinations across whole-turn toggles without hiding the final reply", async () => {
  const progress: DurableRecord = {
    ...records[1],
    seq: "2",
    event_type: "assistant/message",
    data: {
      attempt_id: "progress",
      model_call_id: "29",
      finish_reason: "tool_calls",
      content: [{ type: "text", text: "中间进度说明" }],
    },
  };
  const reasoning: DurableRecord = {
    ...progress,
    seq: "3",
    data: {
      ...progress.data,
      attempt_id: "reasoning",
      content: [{ type: "reasoning", text: "展开的思考正文" }],
    },
  };
  const call: DurableRecord = {
    ...records[0],
    seq: "4",
    event_type: "tool/call",
    data: {
      tool_call_id: "80",
      tool_key: "read",
      mcp_server_id: null,
      mcp_binding_id: null,
      mcp_tool_name: null,
      arguments: { path: "example.txt" },
      arguments_hash: "hash",
      execution_class: "read_only",
      policy: "allow",
    },
  };
  const result: DurableRecord = {
    ...call,
    seq: "5",
    event_type: "tool/result",
    data: {
      tool_call_id: "80",
      status: "succeeded",
      executed: true,
      content: [{ type: "text", text: "展开的工具正文" }],
      truncated: false,
      outcome: { certainty: "known", reason: null },
    },
  };
  const { user } = mount(
    <ConversationTimeline
      records={[
        records[0],
        progress,
        reasoning,
        call,
        result,
        { ...records[1], seq: "6" },
        { ...records[2], seq: "7" },
      ]}
      sessionId="10"
      attempt={null}
    />,
  );
  const turn = screen.getByRole("button", { name: "已完成 · 执行过程" });
  await user.click(turn);
  const group = screen.getByRole("button", { name: /^已使用工具 1 次/ });
  const reply = screen.getByText("已完成配置核对。");
  expect(
    turn.compareDocumentPosition(screen.getByText("中间进度说明")) &
      Node.DOCUMENT_POSITION_FOLLOWING,
  ).toBeTruthy();
  for (const reasoningOpen of [false, true]) {
    for (const toolOpen of [false, true]) {
      for (const groupOpen of [false, true]) {
        if (group.getAttribute("aria-expanded") !== "true")
          await user.click(group);
        const thought = screen.getByRole("button", { name: "思考" });
        const tool = screen.getByRole("button", { name: /读取文件/ });
        if (thought.getAttribute("aria-expanded") !== String(reasoningOpen))
          await user.click(thought);
        if (tool.getAttribute("aria-expanded") !== String(toolOpen))
          await user.click(tool);
        if (!groupOpen) await user.click(group);
        expect(screen.getByText("中间进度说明")).toBeVisible();
        expect(
          screen.getByRole("region", { name: "工具过程" }),
        ).not.toContainElement(screen.getByText("中间进度说明"));
        await user.click(turn);
        expect(reply).toBeVisible();
        expect(screen.getByText("中间进度说明")).not.toBeVisible();
        expect(group).not.toBeVisible();
        await user.click(turn);
        expect(reply).toBeVisible();
        expect(screen.getByText("中间进度说明")).toBeVisible();
        expect(screen.getByText("已完成配置核对。")).toBe(reply);
        expect(group).toHaveAttribute("aria-expanded", String(groupOpen));
        expect(thought).toHaveAttribute("aria-expanded", String(reasoningOpen));
        expect(tool).toHaveAttribute("aria-expanded", String(toolOpen));
        if (groupOpen && reasoningOpen)
          expect(screen.getByText("展开的思考正文")).toBeVisible();
        else expect(screen.getByText("展开的思考正文")).not.toBeVisible();
        if (toolOpen && groupOpen)
          expect(screen.getByText("展开的工具正文")).toBeVisible();
        else if (screen.queryByText("展开的工具正文"))
          expect(screen.getByText("展开的工具正文")).not.toBeVisible();
      }
    }
  }
});
it("shows the actual loaded skill version without claiming a filesystem copy", async () => {
  const base = { schema_version: 1 as const, occurred_at: time, run_id: "20" };
  const loaded: DurableRecord[] = [
    {
      ...base,
      seq: "4",
      event_type: "tool/call",
      data: {
        tool_call_id: "80",
        tool_key: "skill",
        mcp_server_id: null,
        mcp_binding_id: null,
        mcp_tool_name: null,
        arguments: { name: "public-check" },
        arguments_hash: "a".repeat(64),
        execution_class: "read_only",
        policy: "allow",
      },
    },
    {
      ...base,
      seq: "5",
      event_type: "tool/result",
      data: {
        tool_call_id: "80",
        status: "succeeded",
        executed: true,
        content: [{ type: "text", text: "公开技能正文" }],
        truncated: false,
        outcome: { certainty: "known", reason: null },
        skill_load: {
          skill_id: "6",
          skill_version_id: "7",
          content_sha256: "b".repeat(64),
          materialized: false,
          stable_path: null,
          relative_path: "SKILL.md",
        },
      },
    },
  ];
  const { user } = mount(
    <ConversationTimeline records={loaded} sessionId="10" attempt={null} />,
  );
  await user.click(screen.getByRole("button", { name: "加载技能" }));
  await user.click(screen.getByRole("button", { name: /^加载技能\s*已完成$/ }));
  expect(screen.getByText(/已加载技能版本 7/)).toBeVisible();
  expect(screen.getByText("技能文本可用，尚无工作目录副本。")).toBeVisible();
  expect(screen.queryByText("工作目录副本已准备。")).not.toBeInTheDocument();
});
it("recognizes a nullable root session and keeps child controls read-only", async () => {
  current.root_session_id = "5";
  mount(<AgentSessionPage />);
  await screen.findByText("已完成配置核对。");
  expect(
    screen.queryByRole("textbox", { name: "消息内容" }),
  ).not.toBeInTheDocument();
  expect(
    screen.queryByRole("button", { name: /^置顶$/ }),
  ).not.toBeInTheDocument();
  expect(mock.mock.calls.some(([url]) => url.endsWith("/view-state"))).toBe(
    false,
  );
});
it("disables archived artifact removal and references even when data arrives late", async () => {
  override = (url) =>
    url.includes("/artifacts?")
      ? {
          ...response([
            {
              id: "80",
              file_id: "90",
              filename: "报告.md",
              description: "保留结果",
              size_bytes: "1024",
              created_at: time,
              version: "f1",
            },
          ]),
          pagination: { total: 1 },
        }
      : undefined;
  mount(
    <SessionFiles
      sessionId="10"
      readonly
      canReference={false}
      onReference={vi.fn()}
      onClose={vi.fn()}
    />,
  );
  await screen.findByText("报告.md");
  expect(
    screen.queryByRole("button", { name: /删除|引用到消息/ }),
  ).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "查看文件" })).toBeEnabled();
});

it("shows retry progress without a partial message and keeps the recovered final reply outside the fold", async () => {
  const failed: DurableRecord = {
    ...records[0],
    seq: "2",
    event_type: "assistant/attempt",
    data: {
      attempt_id: "30",
      model_call_id: "30",
      step_no: 1,
      attempt_no: 1,
      status: "failed",
      partial: false,
      content: [],
      reason_code: "MODEL_CONNECTION_FAILED",
      retry: {
        number: 1,
        max_retries: 5,
        delay_ms: 500,
        retry_at: time,
        stage: "request",
      },
    },
  };
  const started: DurableRecord = {
    ...records[0],
    seq: "3",
    event_type: "model/retry-started",
    data: { attempt_id: "31", step_no: 1, attempt_no: 2 },
  };
  const reply: DurableRecord = {
    ...records[0],
    seq: "4",
    event_type: "assistant/message",
    data: {
      attempt_id: "31",
      model_call_id: "31",
      step_no: 1,
      attempt_no: 2,
      content: [{ type: "text", text: "重试后完成任务。" }],
      finish_reason: "stop",
    },
  };
  const end = { ...records[2], seq: "5" };
  const history = [records[0], failed];
  const { rerender, container } = render(
    <ConversationTimeline records={history} sessionId="10" attempt={null} />,
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={new QueryClient()}>
          {children}
        </QueryClientProvider>
      ),
    },
  );
  const user = userEvent.setup();
  const hint = screen.getByRole("button", { name: "本轮异常 · 1 项" });
  expect(container.querySelector(".agent-message-assistant")).toBeNull();
  await user.click(hint);
  expect(await screen.findByRole("dialog")).toHaveTextContent("等待重试 · 1/5");
  rerender(
    <ConversationTimeline
      records={[...history, started]}
      sessionId="10"
      attempt={null}
    />,
  );
  expect(await screen.findByRole("dialog")).toHaveTextContent("正在重试 · 1/5");
  // The popup updates in place as the header moves to the completed turn.
  rerender(
    <ConversationTimeline
      records={[...history, started, reply, end]}
      sessionId="10"
      attempt={null}
    />,
  );
  const recovered = screen.getByRole("button", { name: "本轮过程记录 · 1 项" });
  expect(recovered).toBeVisible();
  if (!screen.queryByRole("dialog")) await user.click(recovered);
  expect(await screen.findByRole("dialog")).toHaveTextContent("模型响应已恢复");
  expect(screen.getByText("重试后完成任务。")).toBeVisible();
  expect(
    screen.getByRole("button", { name: "已完成 · 执行过程" }),
  ).toBeDisabled();
  expect(container.querySelector(".agent-process-steps")).toBeNull();
});

it("keeps live reasoning mounted through tools and finalization, and the final text outside every process fold", async () => {
  const user = userEvent.setup();
  const cache = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const first: ActiveAttempt = {
    attempt_id: "first",
    run_id: "20",
    step: 1,
    next_index: 1,
    content: [{ type: "reasoning", text: "先核对文件" }],
  };
  const thought: DurableRecord = {
    ...records[0],
    seq: "2",
    event_type: "assistant/message",
    data: {
      attempt_id: "first",
      model_call_id: "30",
      finish_reason: "tool_calls",
      content: [{ type: "reasoning", text: "先核对文件", duration_ms: 1200 }],
    },
  };
  const call: DurableRecord = {
    ...records[0],
    seq: "3",
    event_type: "tool/call",
    data: {
      tool_call_id: "80",
      tool_key: "read",
      mcp_server_id: null,
      mcp_binding_id: null,
      mcp_tool_name: null,
      arguments: { path: "example.txt" },
      arguments_hash: "hash",
      execution_class: "read_only",
      policy: "allow",
    },
  };
  const result: DurableRecord = {
    ...call,
    seq: "4",
    event_type: "tool/result",
    data: {
      tool_call_id: "80",
      status: "succeeded",
      executed: true,
      content: [{ type: "text", text: "文件内容" }],
      truncated: false,
      outcome: { certainty: "known", reason: null },
    },
  };
  const last: ActiveAttempt = {
    ...first,
    attempt_id: "last",
    step: 2,
    content: [{ type: "reasoning", text: "根据工具结果整理结论" }],
  };
  const view = (history: DurableRecord[], attempt: ActiveAttempt | null) => (
    <ConversationTimeline records={history} sessionId="10" attempt={attempt} />
  );
  const { rerender } = render(view([records[0]], first), {
    wrapper: ({ children }) => (
      <QueryClientProvider client={cache}>{children}</QueryClientProvider>
    ),
  });
  await user.click(screen.getByRole("button", { name: "思考中" }));
  const firstToggle = screen.getByRole("button", { name: "思考中" });
  await user.click(firstToggle);
  const firstBody = screen.getByText("先核对文件");
  const history = [records[0], thought, call, result];
  rerender(view(history, last));
  expect(screen.getByText("先核对文件")).toBe(firstBody);
  expect(firstBody).toBeVisible();
  expect(firstToggle).toHaveAttribute("aria-expanded", "true");
  const group = screen.getByRole("region", { name: "工具过程" });
  const groupToggle = within(group).getByRole("button", {
    name: "思考与工具过程",
  });
  const lastToggle = within(group).getByRole("button", { name: "思考中" });
  await user.click(lastToggle);
  const lastBody = screen.getByText("根据工具结果整理结论");
  const withText: ActiveAttempt = {
    ...last,
    content: [
      { type: "reasoning", text: "根据工具结果整理结论", duration_ms: 2500 },
      { type: "text", text: "最终完整结论" },
    ],
  };
  rerender(view(history, withText));
  const final = screen.getByText("最终完整结论");
  expect(group).not.toContainElement(final);
  await user.click(groupToggle);
  expect(lastBody).not.toBeVisible();
  expect(final).toBeVisible();
  // Further deltas must not override an explicit process collapse.
  rerender(view(history, { ...withText, next_index: 4 }));
  expect(groupToggle).toHaveAttribute("aria-expanded", "false");
  await user.click(groupToggle);
  const reply: DurableRecord = {
    ...thought,
    seq: "5",
    data: {
      attempt_id: "last",
      model_call_id: "31",
      finish_reason: "stop",
      content: [
        { type: "reasoning", text: "根据工具结果整理结论", duration_ms: 2500 },
        { type: "text", text: "最终完整结论" },
      ],
    },
  };
  rerender(view([...history, reply, { ...records[2], seq: "6" }], null));
  expect(screen.getByText("根据工具结果整理结论")).toBe(lastBody);
  expect(lastBody).toBeVisible();
  expect(lastToggle).toHaveAttribute("aria-expanded", "true");
  expect(lastToggle).toHaveTextContent("· 2 秒");
  expect(screen.getByText("最终完整结论")).toBe(final);
  expect(screen.getByRole("region", { name: "工具过程" })).toBe(group);
  await user.click(screen.getByRole("button", { name: "已完成 · 执行过程" }));
  expect(lastBody).not.toBeVisible();
  expect(final).toBeVisible();
  await user.click(screen.getByRole("button", { name: "已完成 · 执行过程" }));
  expect(lastBody).toBeVisible();
  expect(firstBody).toBeVisible();
});

it.each([1, 2])(
  "keeps the same process fold for single and multiple thoughts (%s thoughts)",
  async (count) => {
    const thoughts: DurableRecord[] = Array.from(
      { length: count },
      (_, index) => ({
        ...records[0],
        seq: String(index + 2),
        event_type: "assistant/message",
        data: {
          attempt_id: `thought-${index}`,
          model_call_id: `call-${index}`,
          finish_reason: "tool_calls",
          content: [
            { type: "reasoning", text: `思考内容 ${index}`, duration_ms: 1000 },
          ],
        },
      }),
    );
    const { user } = mount(
      <ConversationTimeline
        records={[
          records[0],
          ...thoughts,
          { ...records[1], seq: "5" },
          { ...records[2], seq: "6" },
        ]}
        sessionId="10"
        attempt={null}
      />,
    );
    await user.click(screen.getByRole("button", { name: "已完成 · 执行过程" }));
    const group = screen.queryByRole("button", {
      name: /^思考过程/,
    });
    expect(group).toHaveAttribute("aria-expanded", "false");
    await user.click(group!);
    expect(
      screen.getAllByRole("button", { name: /思考\s*· 1 秒/ }),
    ).toHaveLength(count);
    await user.click(screen.getByRole("button", { name: "已完成 · 执行过程" }));
    expect(screen.queryByRole("button", { name: /思考\s*· 1 秒/ })).toBeNull();
    expect(screen.getByText("已完成配置核对。")).toBeVisible();
  },
);

it("collapses the newest ended process even when paged history starts with an older result without process content", async () => {
  const old = { ...records[2], run_id: "old", seq: "1" };
  const reply: DurableRecord = {
    ...records[0],
    seq: "3",
    event_type: "assistant/message",
    data: {
      attempt_id: "newest",
      model_call_id: "31",
      finish_reason: "stop",
      content: [
        { type: "reasoning", text: "本轮思考", duration_ms: 1500 },
        { type: "text", text: "本轮最终回复" },
      ],
    },
  };
  const { user } = mount(
    <ConversationTimeline
      records={[
        old,
        { ...records[0], seq: "2" },
        reply,
        { ...records[2], seq: "4" },
      ]}
      sessionId="10"
      attempt={null}
    />,
  );
  expect(screen.queryByRole("button", { name: /思考.*· 1 秒/ })).toBeNull();
  const turn = screen
    .getAllByRole("button", { name: "已完成 · 执行过程" })
    .find((button) => !button.hasAttribute("disabled"))!;
  expect(turn).toHaveAttribute("aria-expanded", "false");
  await user.click(turn);
  await user.click(screen.getByRole("button", { name: /^思考过程/ }));
  expect(screen.getByRole("button", { name: /思考.*· 1 秒/ })).toBeVisible();
  expect(screen.getByText("本轮最终回复")).toBeVisible();
});

it("shows durable sandbox creation diagnostics even without a run", async () => {
  const cancelled: DurableRecord = {
    ...records[0],
    run_id: null,
    event_type: "input/cancelled",
    data: {
      input_id: "41",
      revision: "1",
      reason: "CLOUD_UNAVAILABLE",
      actor_ref: null,
      diagnostic: {
        source: "sandbox",
        stage: "create",
        code: "SANDBOX_AUTHENTICATION_FAILED",
        http_status: 403,
        operation_id: "71",
        instance_id: "81",
      },
    },
  };
  const { user, unmount } = mount(
    <ConversationTimeline
      records={[cancelled]}
      sessionId="10"
      attempt={null}
    />,
  );
  await user.click(
    screen.getByRole("button", { name: "消息未执行原因 · 1 项" }),
  );
  expect(await screen.findByText("服务返回 HTTP 403")).toBeVisible();
  expect(screen.getByText("失败阶段：创建沙箱")).toBeVisible();
  expect(screen.getByText("环境操作：71")).toBeVisible();
  expect(screen.getByText("服务认证失败，请检查认证配置")).toBeVisible();
  unmount();
  const replay = mount(
    <ConversationTimeline
      records={JSON.parse(JSON.stringify([cancelled]))}
      sessionId="10"
      attempt={null}
    />,
  );
  await replay.user.click(
    screen.getByRole("button", { name: "消息未执行原因 · 1 项" }),
  );
  expect(await screen.findByText("服务返回 HTTP 403")).toBeVisible();
});
