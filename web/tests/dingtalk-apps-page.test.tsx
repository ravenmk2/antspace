import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createMemoryRouter, RouterProvider } from "react-router";
import { expect, it, vi } from "vitest";
import { resetCSRF } from "@/api/client";
import { NavigationGuardProvider } from "@/components/navigation-guard";
import { ToastProvider } from "@/components/toast";
import AppsPage from "@/features/dingtalk/apps-page";

const settings = {
  agent_id: null,
  enabled: false,
  image_input_mode: "workspace_upload",
  reply_mode: "final_only",
  followup_timeout_minutes: 30,
};
function mount(path = "/admin/dingtalk-apps") {
  resetCSRF();
  const writes: unknown[] = [];
  const app = {
    ...settings,
    id: "1",
    name: "研发机器人",
    corp_id: "corp",
    client_id: "client",
    robot_code: "robot",
    has_secret: true,
    enabled: true,
    version: "7",
    connection_status: "online",
    last_error_code: null,
  };
  const group = {
    ...settings,
    id: "2",
    name: "研发群",
    conversation_id: "group",
    session_mode: "per_user",
    version: "3",
  };
  const data = {
    apps: [app],
    agents: [
      { id: "4", name: "开发助手", executor_kind: "robot" },
      { id: "5", name: "个人助手", executor_kind: "chat_user" },
    ],
    groups: [group],
    messages: [
      {
        id: "9",
        received_at: "2026-10-08T00:00:00Z",
        status: "done",
        reply_status: "failed",
        error_code: "SEND_FAILED",
      },
    ],
  };
  const response = (value: unknown) =>
    new Response(JSON.stringify({ data: value }));
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, options) => {
    const url = String(input);
    if (url.endsWith("/auth/csrf")) return response({ csrf_token: "csrf" });
    if (options?.body) {
      const body = JSON.parse(String(options.body));
      writes.push({ url, method: options.method, body });
      if (url.endsWith("/groups/2"))
        Object.assign(group, body, { version: "4" });
      if (url.endsWith("/apps/1"))
        Object.assign(app, { name: body.name, version: "8" });
      return response({});
    }
    return response(data);
  });
  const router = createMemoryRouter(
    [
      {
        path: path.startsWith("/admin")
          ? "/admin/dingtalk-apps"
          : "/projects/:projectId/dingtalk-apps",
        element: (
          <NavigationGuardProvider>
            <AppsPage />
          </NavigationGuardProvider>
        ),
      },
    ],
    { initialEntries: [path] },
  );
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ToastProvider>
        <RouterProvider router={router} />
      </ToastProvider>
    </QueryClientProvider>,
  );
  return { writes, app, user: userEvent.setup() };
}

it("requires credentials only when enabling Stream and returns to the list after creation", async () => {
  const { user, writes } = mount();
  await user.click(await screen.findByRole("button", { name: "新建应用" }));
  expect(screen.queryByRole("tablist")).toBeNull();
  await user.type(
    await screen.findByRole("textbox", { name: "应用名称" }),
    "新应用",
  );
  await user.type(
    screen.getByRole("textbox", { name: "企业 Corp ID" }),
    "corp",
  );
  await user.type(screen.getByRole("textbox", { name: "Client ID" }), "client");
  const secret = screen.getByLabelText(/Client Secret/, { selector: "input" });
  expect(secret).not.toBeRequired();
  await user.click(screen.getByRole("switch", { name: "启用 Stream 机器人" }));
  expect(secret).toBeRequired();
  const code = screen.getByRole("textbox", { name: "机器人编码" });
  expect(code).toBeRequired();
  const create = screen.getByRole("button", { name: "创建应用" });
  await user.click(create);
  expect(writes).toEqual([]);
  await user.type(secret, "sample");
  await user.type(code, "robot");
  await user.click(create);
  expect(
    await screen.findByRole("table", { name: "企业内部应用" }),
  ).toBeVisible();
  expect(writes).toEqual([
    {
      url: "/api/v1/admin/dingtalk/apps",
      method: "POST",
      body: {
        ...settings,
        version: "0",
        enabled: true,
        name: "新应用",
        client_id: "client",
        corp_id: "corp",
        client_secret: "sample",
        robot_code: "robot",
      },
    },
  ]);
});

it("keeps the app draft separate from group changes, diagnostics and refreshes", async () => {
  const { user, writes } = mount("/projects/5/dingtalk-apps");
  await user.click(await screen.findByRole("button", { name: "研发机器人" }));
  const name = await screen.findByRole("textbox", { name: "应用名称" });
  await user.type(name, "改");
  await user.click(screen.getByRole("tab", { name: /群聊配置/ }));
  const table = await screen.findByRole("table", { name: "群聊配置" });
  expect(within(table).queryByRole("combobox")).toBeNull();
  await user.click(within(table).getByRole("button", { name: "编辑" }));
  const dialog = within(await screen.findByRole("dialog", { name: "研发群" }));
  await user.click(dialog.getByRole("switch", { name: "启用此群" }));
  const save = dialog.getByRole("button", { name: "保存群配置" });
  expect(save).toBeDisabled();
  await user.click(dialog.getByRole("combobox", { name: "服务型助手" }));
  await user.click(await screen.findByRole("option", { name: /开发助手/ }));
  await user.click(save);
  expect(await within(table).findByText("已启用")).toBeVisible();
  expect(writes).toEqual([
    {
      url: "/api/v1/projects/5/dingtalk/apps/1/groups/2",
      method: "PUT",
      body: {
        ...settings,
        enabled: true,
        agent_id: "4",
        session_mode: "per_user",
        version: "3",
      },
    },
  ]);
  await user.click(await screen.findByRole("tab", { name: "收发诊断" }));
  expect(await screen.findByText("SEND_FAILED")).toBeVisible();
  await user.click(screen.getByRole("tab", { name: "机器人配置" }));
  expect(screen.getByRole("textbox", { name: "应用名称" })).toHaveValue(
    "研发机器人改",
  );
  await user.click(screen.getByRole("button", { name: "保存配置" }));
  expect(
    await screen.findByRole("heading", { name: "研发机器人改" }),
  ).toBeVisible();
  expect(writes[1]).toMatchObject({
    url: "/api/v1/projects/5/dingtalk/apps/1",
    method: "PUT",
    body: {
      client_secret: "",
      agent_id: null,
      version: "7",
      name: "研发机器人改",
    },
  });
});

it("shares group context only with a robot and resets to isolation on assistant change", async () => {
  const { user, writes } = mount();
  await user.click(await screen.findByRole("button", { name: "研发机器人" }));
  await user.click(await screen.findByRole("tab", { name: /群聊配置/ }));
  const table = within(await screen.findByRole("table", { name: "群聊配置" }));
  expect(table.getByText("按用户隔离")).toBeVisible();
  await user.click(table.getByRole("button", { name: "编辑" }));
  const mode = () => screen.getByRole("combobox", { name: "会话模式" });
  const selectAgent = async (name: RegExp) => {
    await user.click(screen.getByRole("combobox", { name: "服务型助手" }));
    await user.click(await screen.findByRole("option", { name }));
  };
  await selectAgent(/开发助手/);
  await user.click(mode());
  await user.click(await screen.findByRole("option", { name: "群内共享" }));
  expect(screen.getByText(/任何成员发送/)).toHaveTextContent(
    /旧上下文不会带入/,
  );
  await user.click(screen.getByRole("button", { name: "保存群配置" }));
  expect(await table.findByText("群内共享")).toBeVisible();
  expect(writes[0]).toMatchObject({
    body: { agent_id: "4", session_mode: "shared" },
  });
  await user.click(table.getByRole("button", { name: "编辑" }));
  await selectAgent(/个人助手/);
  expect(mode()).toHaveTextContent("按用户隔离");
  expect(screen.getByText(/仅以机器人账号运行/)).toBeVisible();
  await user.click(mode());
  expect(
    await screen.findByRole("option", { name: "群内共享" }),
  ).toHaveAttribute("aria-disabled", "true");
  await user.keyboard("{Escape}");
  await user.click(screen.getByRole("button", { name: "保存群配置" }));
  expect(await table.findByText("按用户隔离")).toBeVisible();
  expect(writes[1]).toMatchObject({
    body: { agent_id: "5", session_mode: "per_user" },
  });
});

it("protects a draft if the application changes on refresh", async () => {
  const { user, app, writes } = mount();
  await user.click(await screen.findByRole("button", { name: "配置" }));
  const input = await screen.findByRole("textbox", { name: "应用名称" });
  await user.type(input, "草稿");
  app.name = "新版本";
  app.version = "8";
  await user.click(screen.getByRole("button", { name: "刷新" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("应用配置已更新");
  expect(input).toHaveValue("研发机器人草稿");
  expect(screen.getByRole("button", { name: "保存配置" })).toBeDisabled();
  await user.click(screen.getByRole("button", { name: "撤销修改" }));
  expect(input).toHaveValue("新版本");
  expect(writes).toEqual([]);
});
