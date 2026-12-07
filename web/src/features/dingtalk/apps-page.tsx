import { useState } from "react";
import { useParams } from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import { request } from "@/api/client";
import { Button } from "@/components/button";
import { Field, Input, Select } from "@/components/fields";
import { PageHeader, Panel } from "@/components/layout";
import { AsyncBoundary } from "@/components/feedback";
import { SimpleTable } from "@/components/table";
import { useApiQuery } from "@/hooks/use-api";
import { formatDate } from "@/lib/utils";

interface AssistantSettings {
  agent_id: string | null;
  reply_mode: string;
  image_input_mode: string;
  followup_timeout_minutes: number | null;
}
interface App extends AssistantSettings {
  id: string;
  name: string;
  corp_id: string;
  client_id: string;
  robot_code: string;
  enabled: boolean;
  version: string;
  has_secret: boolean;
  connection_status: string;
  last_error_code: string | null;
}
interface Group extends AssistantSettings {
  id: string;
  name: string;
  conversation_id: string;
  enabled: boolean;
  version: string;
}
interface View {
  apps: App[];
  agents: { id: string; name: string; executor_kind: "robot" | "chat_user" }[];
  groups: Group[];
  messages: {
    id: string;
    received_at: string;
    status: string;
    reply_status: string;
    error_code: string;
  }[];
}
const statusNames: Record<string, string> = {
  pending: "待处理",
  sending: "发送中",
  online: "已连接",
  offline: "离线",
  connecting: "连接中",
  reconnecting: "重连中",
  received: "已收件",
  waiting: "等待助手",
  replying: "回复中",
  done: "已处理",
  skipped: "已跳过",
  ignored: "已忽略",
  accepted: "钉钉已受理",
  failed: "失败",
  unknown: "结果未知",
};
const blank: App = {
  id: "",
  name: "",
  corp_id: "",
  client_id: "",
  robot_code: "",
  enabled: false,
  agent_id: null,
  version: "0",
  reply_mode: "final_only",
  image_input_mode: "workspace_upload",
  followup_timeout_minutes: 30,
  has_secret: false,
  connection_status: "offline",
  last_error_code: null,
};

export default function AppsPage() {
  const { projectId } = useParams();
  const base =
    (projectId ? "/projects/" + projectId : "/admin") + "/dingtalk/apps";
  return <Directory key={base} base={base} />;
}
function Directory({ base }: { base: string }) {
  const [selected, setSelected] = useState("");
  const key = ["dingtalk-apps", base, selected];
  const path = selected && selected !== "new" ? base + "/" + selected : base;
  const query = useApiQuery<View>(key, path);
  const client = useQueryClient();
  async function refresh() {
    await client.invalidateQueries({ queryKey: ["dingtalk-apps", base] });
  }
  return (
    <div className="page">
      <PageHeader
        title="钉钉企业应用"
        actions={
          <Button onClick={() => setSelected(selected ? "" : "new")}>
            {selected ? "返回应用列表" : "新建应用"}
          </Button>
        }
      />
      <AsyncBoundary
        loading={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
      >
        {query.data &&
          (selected ? (
            <Editor
              key={selected + ":" + (query.data.data.apps[0]?.version ?? "")}
              base={base}
              app={selected === "new" ? blank : query.data.data.apps[0]!}
              view={query.data.data}
              onSaved={async () => {
                await refresh();
                if (selected === "new") setSelected("");
              }}
              refresh={refresh}
            />
          ) : (
            <Panel>
              <SimpleTable
                label="企业内部应用"
                headers={["名称", "机器人", "Stream 连接"]}
              >
                {query.data.data.apps.map((a) => (
                  <tr key={a.id}>
                    <td>
                      <Button variant="ghost" onClick={() => setSelected(a.id)}>
                        {a.name}
                      </Button>
                    </td>
                    <td>{a.enabled ? "已启用" : "未启用"}</td>
                    <td>
                      {statusNames[a.connection_status] ?? a.connection_status}
                    </td>
                  </tr>
                ))}
                {!query.data.data.apps.length && (
                  <tr>
                    <td colSpan={3}>暂无企业应用</td>
                  </tr>
                )}
              </SimpleTable>
            </Panel>
          ))}
      </AsyncBoundary>
    </div>
  );
}
function Editor({
  base,
  app,
  view,
  onSaved,
  refresh,
}: {
  base: string;
  app: App;
  view: View;
  onSaved: () => Promise<void>;
  refresh: () => Promise<void>;
}) {
  const [form, setForm] = useState(app);
  const [secret, setSecret] = useState("");
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const set = <K extends keyof App>(k: K, v: App[K]) =>
    setForm((x) => ({ ...x, [k]: v }));
  async function act(fn: () => Promise<void>) {
    if (pending) return;
    setPending(true);
    setError("");
    try {
      await fn();
    } catch (e) {
      setError(e instanceof Error ? e.message : "请求失败");
    } finally {
      setPending(false);
    }
  }
  async function save() {
    await request(app.id ? base + "/" + app.id : base, {
      method: app.id ? "PUT" : "POST",
      body: {
        name: form.name,
        corp_id: form.corp_id,
        client_id: form.client_id,
        client_secret: secret,
        robot_code: form.robot_code,
        agent_id: form.agent_id,
        enabled: form.enabled,
        reply_mode: form.reply_mode,
        image_input_mode: form.image_input_mode,
        followup_timeout_minutes: form.followup_timeout_minutes,
        version: form.version,
      },
    });
    setSecret("");
    await onSaved();
  }
  async function saveGroup(g: Group) {
    await request(base + "/" + app.id + "/groups/" + g.id, {
      method: "PUT",
      body: {
        enabled: g.enabled,
        agent_id: g.agent_id,
        reply_mode: g.reply_mode,
        image_input_mode: g.image_input_mode,
        followup_timeout_minutes: g.followup_timeout_minutes,
        version: g.version,
      },
    });
    await refresh();
  }
  return (
    <>
      {error && <p role="alert">{error}</p>}
      <Panel title={app.id ? app.name : "新建企业内部应用"}>
        <form
          className="grid max-w-2xl gap-4"
          onSubmit={(e) => {
            e.preventDefault();
            void act(save);
          }}
        >
          <Field label="应用名称">
            <Input
              required
              maxLength={100}
              value={form.name}
              onChange={(e) => set("name", e.target.value)}
            />
          </Field>
          <Field label="企业 Corp ID">
            <Input
              required
              disabled={!!app.id}
              value={form.corp_id}
              onChange={(e) => set("corp_id", e.target.value)}
            />
          </Field>
          <Field label="Client ID">
            <Input
              required
              disabled={!!app.id}
              value={form.client_id}
              onChange={(e) => set("client_id", e.target.value)}
            />
          </Field>
          <Field
            label="Client Secret"
            hint={app.has_secret ? "已配置，填写新密钥可轮换。" : undefined}
          >
            <Input
              autoComplete="new-password"
              type="password"
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
            />
          </Field>
          <Field label="机器人编码">
            <Input
              value={form.robot_code}
              required={form.enabled}
              onChange={(e) => set("robot_code", e.target.value)}
            />
          </Field>
          <label>
            <input
              type="checkbox"
              checked={form.enabled}
              onChange={(e) => set("enabled", e.target.checked)}
            />{" "}
            启用 Stream 机器人
          </label>
          <fieldset className="grid gap-4">
            <legend>单聊设置</legend>
            <SettingsFields
              value={form}
              agents={view.agents}
              change={(patch) => setForm((f) => ({ ...f, ...patch }))}
            />
          </fieldset>
          <Button type="submit" disabled={pending}>
            保存配置
          </Button>
        </form>
      </Panel>
      {app.id && (
        <>
          <Panel
            title="群聊配置"
            action={
              <Button disabled={pending} onClick={() => void act(refresh)}>
                刷新
              </Button>
            }
          >
            <p>
              在钉钉群中 @机器人 并发送 /登记群 或
              /register，然后在这里绑定助手。
            </p>
            <SimpleTable label="群聊配置" headers={["群聊", "配置", "操作"]}>
              {view.groups.map((g) => (
                <GroupEditor
                  key={g.id + ":" + g.version}
                  group={g}
                  agents={view.agents}
                  pending={pending}
                  save={(g) => void act(() => saveGroup(g))}
                />
              ))}
              {!view.groups.length && (
                <tr>
                  <td colSpan={3}>尚未登记群聊</td>
                </tr>
              )}
            </SimpleTable>
          </Panel>
          <Panel title="收发诊断">
            <p>
              Stream{" "}
              {statusNames[app.connection_status] ?? app.connection_status}{" "}
              {app.last_error_code}
            </p>
            <SimpleTable
              label="最近收件"
              headers={["收件时间", "处理状态", "回发结果", "错误码"]}
            >
              {view.messages.map((m) => (
                <tr key={m.id}>
                  <td>{formatDate(m.received_at)}</td>
                  <td>{statusNames[m.status] ?? m.status}</td>
                  <td>{statusNames[m.reply_status] ?? "—"}</td>
                  <td>{m.error_code || "—"}</td>
                </tr>
              ))}
              {!view.messages.length && (
                <tr>
                  <td colSpan={4}>暂无收件</td>
                </tr>
              )}
            </SimpleTable>
          </Panel>
        </>
      )}
    </>
  );
}

function SettingsFields({
  value,
  agents,
  change,
}: {
  value: AssistantSettings;
  agents: View["agents"];
  change: (patch: Partial<AssistantSettings>) => void;
}) {
  return (
    <>
      <Field label="服务型助手">
        <Select
          value={value.agent_id ?? ""}
          onValueChange={(v) => change({ agent_id: v || null })}
        >
          <option value="">未绑定</option>
          {agents.map((a) => (
            <option key={a.id} value={a.id}>
              {a.name} ·{" "}
              {a.executor_kind === "chat_user" ? "对话用户" : "机器人账号"}
            </option>
          ))}
        </Select>
      </Field>
      <Field label="助手回复方式">
        <Select
          value={value.reply_mode}
          onValueChange={(v) => change({ reply_mode: v })}
        >
          <option value="final_only">仅最终回复</option>
          <option value="per_step">按步骤回复</option>
        </Select>
      </Field>
      <Field label="收到图片时">
        <Select
          value={value.image_input_mode}
          onValueChange={(v) => change({ image_input_mode: v })}
        >
          <option value="workspace_upload">上传到工作区</option>
          <option value="image_attachment">作为图片附件</option>
        </Select>
      </Field>
      <Field label="续问超时（分钟）" hint="留空表示永不超时。">
        <Input
          type="number"
          min={1}
          max={4294967295}
          value={value.followup_timeout_minutes ?? ""}
          onChange={(e) =>
            change({
              followup_timeout_minutes:
                e.target.value === "" ? null : Number(e.target.value),
            })
          }
        />
      </Field>
    </>
  );
}

function GroupEditor({
  group,
  agents,
  pending,
  save,
}: {
  group: Group;
  agents: View["agents"];
  pending: boolean;
  save: (group: Group) => void;
}) {
  const [draft, setDraft] = useState(group);
  const formId = "ding-group-" + group.id;
  return (
    <tr>
      <td>
        {group.name}
        <div>{group.conversation_id}</div>
      </td>
      <td>
        <form
          id={formId}
          className="grid gap-3"
          onSubmit={(e) => {
            e.preventDefault();
            save(draft);
          }}
        >
          <SettingsFields
            value={draft}
            agents={agents}
            change={(patch) => setDraft((d) => ({ ...d, ...patch }))}
          />
          <label>
            <input
              type="checkbox"
              checked={draft.enabled}
              onChange={(e) =>
                setDraft({ ...draft, enabled: e.target.checked })
              }
            />{" "}
            启用此群
          </label>
        </form>
      </td>
      <td>
        <Button
          form={formId}
          type="submit"
          disabled={pending || (draft.enabled && !draft.agent_id)}
        >
          保存群配置
        </Button>
      </td>
    </tr>
  );
}
