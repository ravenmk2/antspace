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

interface App {
  id: string;
  name: string;
  corp_id: string;
  client_id: string;
  robot_code: string;
  enabled: boolean;
  agent_id: string | null;
  version: string;
  image_input_mode: string;
  followup_timeout_minutes: number | null;
  has_secret: boolean;
  connection_status: string;
  last_error_code: string | null;
}
interface Group {
  id: string;
  name: string;
  conversation_id: string;
  status: string;
  version: string;
}
interface View {
  apps: App[];
  agents: { id: string; name: string }[];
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
  ignored: "未授权",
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
        image_input_mode: form.image_input_mode,
        followup_timeout_minutes: form.followup_timeout_minutes,
        version: form.version,
      },
    });
    setSecret("");
    await onSaved();
  }
  async function decide(g: Group, status: string) {
    await request(base + "/" + app.id + "/groups/" + g.id, {
      method: "PUT",
      body: { status, version: g.version },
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
          <Field label="服务型助手">
            <Select
              value={form.agent_id ?? ""}
              onValueChange={(v) => set("agent_id", v || null)}
            >
              <option value="">未绑定</option>
              {view.agents.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                </option>
              ))}
            </Select>
          </Field>
          <Field label="收到图片时">
            <Select
              value={form.image_input_mode}
              onValueChange={(v) => set("image_input_mode", v)}
            >
              <option value="workspace_upload">上传到工作区</option>
              <option value="image_attachment">作为图片附件</option>
            </Select>
          </Field>
          <Field label="追问超时（分钟）" hint="留空表示永不超时。">
            <Input
              type="number"
              min={1}
              max={4294967295}
              value={form.followup_timeout_minutes ?? ""}
              onChange={(e) =>
                set(
                  "followup_timeout_minutes",
                  e.target.value === "" ? null : Number(e.target.value),
                )
              }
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
          <Button type="submit" disabled={pending}>
            保存配置
          </Button>
        </form>
      </Panel>
      {app.id && (
        <>
          <Panel
            title="群聊范围"
            action={
              <Button disabled={pending} onClick={() => void act(refresh)}>
                刷新
              </Button>
            }
          >
            <p>在企业群中添加并 @机器人 后，可在这里允许该群使用助手。</p>
            <SimpleTable
              label="群聊范围"
              headers={["群名称", "群会话 ID", "授权", "操作"]}
            >
              {view.groups.map((g) => (
                <tr key={g.id}>
                  <td>{g.name}</td>
                  <td>{g.conversation_id}</td>
                  <td>
                    {(
                      {
                        allowed: "已允许",
                        revoked: "已撤销",
                        pending: "待授权",
                      } as Record<string, string>
                    )[g.status] ?? g.status}
                  </td>
                  <td>
                    <Button
                      disabled={pending}
                      onClick={() =>
                        void act(() =>
                          decide(
                            g,
                            g.status === "allowed" ? "revoked" : "allowed",
                          ),
                        )
                      }
                    >
                      {g.status === "allowed" ? "撤销" : "允许"}
                    </Button>
                  </td>
                </tr>
              ))}
              {!view.groups.length && (
                <tr>
                  <td colSpan={4}>尚未发现群聊</td>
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
