import { useState, type ReactNode } from "react";
import {
  useLocation,
  useNavigate,
  useParams,
  useSearchParams,
} from "react-router";
import { useQueryClient } from "@tanstack/react-query";
import {
  ArrowLeft,
  Bot,
  Inbox,
  KeyRound,
  MessageCircle,
  Plus,
  Users,
} from "lucide-react";
import { request } from "@/api/client";
import { Button } from "@/components/button";
import {
  AsyncBoundary,
  EmptyState,
  ErrorNotice,
  Notice,
  RefreshButton,
  StatusBadge,
} from "@/components/feedback";
import { Field, Input, Select } from "@/components/fields";
import { PageHeader, Panel, TabPanel, Tabs } from "@/components/layout";
import { OverlayPresence } from "@/components/overlay-presence";
import { Drawer, OverlayCancelButton } from "@/components/overlays";
import { SimpleTable } from "@/components/table";
import { useToast } from "@/components/toast";
import { Switch } from "@/components/ui/switch";
import { useApiQuery } from "@/hooks/use-api";
import { useSubmission } from "@/hooks/use-form";
import { useUnsaved } from "@/hooks/use-unsaved";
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
  session_mode: "per_user" | "shared";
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
  const [params, setParams] = useSearchParams();
  const { pathname } = useLocation();
  const navigate = useNavigate();
  const selected = params.get("app") ?? "";
  const id = /^[1-9]\d*$/.test(selected) ? selected : "";
  const creating = selected === "new";
  const path = id ? base + "/" + id : base;
  const query = useApiQuery<View>(["dingtalk-apps", base, id], path);
  const client = useQueryClient();
  const view = query.data?.data;
  const app = creating ? blank : id ? view?.apps[0] : undefined;
  const back = () => void navigate(pathname, { replace: true });
  async function refresh() {
    await client.invalidateQueries({ queryKey: ["dingtalk-apps", base] });
  }
  return (
    <div className="page @container">
      <PageHeader
        title={creating ? "新建钉钉企业应用" : (app?.name ?? "钉钉企业应用")}
        description={
          id
            ? app && (
                <div className="flex flex-wrap items-center gap-2">
                  <EnabledBadge enabled={app.enabled} />
                  <Connection app={app} />
                </div>
              )
            : creating
              ? "创建后，企业 Corp ID 和 Client ID 无法修改。"
              : "管理企业内部应用的 Stream 机器人、单聊助手和群聊绑定。"
        }
        actions={
          <>
            {(creating || id) && (
              <Button variant="outline" onClick={back}>
                <ArrowLeft />
                返回应用列表
              </Button>
            )}
            {!creating && (
              <RefreshButton
                loading={query.isFetching}
                onClick={() => void query.refetch()}
              />
            )}
            {!creating && !id && (
              <Button onClick={() => setParams({ app: "new" })}>
                <Plus />
                新建应用
              </Button>
            )}
          </>
        }
      />
      <AsyncBoundary
        loading={query.isPending}
        error={!view && query.error}
        onRetry={() => void query.refetch()}
      >
        {view && query.error && (
          <div className="mb-4">
            <ErrorNotice error={query.error} />
          </div>
        )}
        {view &&
          (app ? (
            <Editor
              key={selected}
              app={app}
              view={view}
              path={path}
              refresh={refresh}
              onCreated={back}
            />
          ) : (
            <AppList view={view} select={(app) => setParams({ app })} />
          ))}
      </AsyncBoundary>
    </div>
  );
}

function EnabledBadge({ enabled }: { enabled: boolean }) {
  return (
    <StatusBadge tone={enabled ? "success" : "neutral"}>
      {enabled ? "已启用" : "未启用"}
    </StatusBadge>
  );
}

function Connection({ app }: { app: App }) {
  const status = app.connection_status;
  return (
    <span className="inline-flex items-center gap-2 whitespace-nowrap text-xs text-muted">
      <span
        aria-hidden
        className={`size-2 rounded-full ${status === "online" ? "bg-success" : app.enabled ? "bg-warning" : "bg-faint"}`}
      />
      Stream {statusNames[status] ?? status}
    </span>
  );
}

function agentName(agents: View["agents"], id: string | null) {
  return id
    ? (agents.find((a) => a.id === id)?.name ?? "助手不可用")
    : "未绑定";
}

function AppList({
  view,
  select,
}: {
  view: View;
  select: (id: string) => void;
}) {
  return (
    <Panel>
      {!view.apps.length ? (
        <EmptyState
          icon={Bot}
          title="暂无企业应用"
          description="新建应用后，可绑定服务型助手并接收钉钉消息。"
        />
      ) : (
        <SimpleTable
          label="企业内部应用"
          headers={["应用名称", "单聊助手", "机器人", "连接状态", "操作"]}
          actions
        >
          {view.apps.map((app) => (
            <tr key={app.id}>
              <td>
                <button
                  type="button"
                  className="link text-left font-medium wrap-anywhere"
                  onClick={() => select(app.id)}
                >
                  {app.name}
                </button>
                <div
                  className="mt-1 max-w-64 truncate font-mono text-xs text-muted"
                  title={app.client_id}
                >
                  {app.client_id}
                </div>
              </td>
              <td>{agentName(view.agents, app.agent_id)}</td>
              <td>
                <EnabledBadge enabled={app.enabled} />
              </td>
              <td>
                <Connection app={app} />
              </td>
              <td>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => select(app.id)}
                >
                  配置
                </Button>
              </td>
            </tr>
          ))}
        </SimpleTable>
      )}
    </Panel>
  );
}

type EditorProps = {
  app: App;
  view: View;
  path: string;
  refresh: () => Promise<void>;
  onCreated: () => void;
};

function Editor(props: EditorProps) {
  const { app, view, path, refresh } = props;
  const [tab, setTab] = useState("config");
  if (!app.id) return <AppForm {...props} />;
  return (
    <Tabs
      label="企业应用管理"
      value={tab}
      onChange={setTab}
      listClassName="mb-5"
      items={[
        { value: "config", label: "机器人配置" },
        { value: "groups", label: `群聊配置（${view.groups.length}）` },
        { value: "diagnostics", label: "收发诊断" },
      ]}
    >
      <TabPanel value="config" keepMounted>
        <AppForm {...props} />
      </TabPanel>
      <TabPanel value="groups">
        <Groups view={view} path={path} refresh={refresh} />
      </TabPanel>
      <TabPanel value="diagnostics">
        <Diagnostics app={app} messages={view.messages} />
      </TabPanel>
    </Tabs>
  );
}

function settingsBody(
  value: AssistantSettings & { enabled: boolean; version: string },
) {
  return {
    enabled: value.enabled,
    agent_id: value.agent_id,
    reply_mode: value.reply_mode,
    image_input_mode: value.image_input_mode,
    followup_timeout_minutes: value.followup_timeout_minutes,
    version: value.version,
  };
}

function appFields(app: App) {
  return {
    name: app.name,
    corp_id: app.corp_id,
    client_id: app.client_id,
    client_secret: "",
    robot_code: app.robot_code,
    ...settingsBody(app),
  };
}

function hasChanges<T extends object>(draft: T, saved: T) {
  return (Object.keys(saved) as (keyof T)[]).some(
    (key) => draft[key] !== saved[key],
  );
}

function AppForm({ app, view, path, refresh, onCreated }: EditorProps) {
  const saved = appFields(app);
  const [draft, setDraft] = useState<typeof saved | null>(null);
  const form = draft ?? saved;
  const submission = useSubmission();
  const { notify } = useToast();
  const dirty = draft !== null;
  const release = useUnsaved(dirty, submission.pending);
  const conflict = form.version !== app.version;
  const needSecret = form.enabled && !app.has_secret;
  function change(patch: Partial<typeof saved>) {
    const next = { ...form, ...patch };
    setDraft(hasChanges(next, saved) ? next : null);
  }
  function reset() {
    setDraft(null);
    submission.setError(null);
  }
  async function save() {
    await request(path, {
      method: app.id ? "PUT" : "POST",
      body: form,
    });
    reset();
    await refresh();
    notify(app.id ? "机器人配置已保存" : "企业应用已创建");
    if (!app.id) {
      release();
      onCreated();
    }
  }
  return (
    <form
      className="grid gap-4"
      onSubmit={(e) => {
        e.preventDefault();
        if (!submission.pending && !conflict && dirty)
          void submission.run(save);
      }}
    >
      <fieldset
        disabled={submission.pending}
        className="grid min-w-0 gap-4 @min-[52rem]:grid-cols-2"
      >
        <Panel
          title={
            <span className="flex items-center gap-2">
              <KeyRound className="size-4 text-muted" />
              应用接入
            </span>
          }
          action={
            <label className="flex cursor-pointer items-center gap-2 text-sm text-text-soft">
              启用 Stream 机器人
              <Switch
                checked={form.enabled}
                onCheckedChange={(enabled) => change({ enabled })}
              />
            </label>
          }
          bodyClassName="@container grid gap-4"
        >
          <Field label="应用名称" required>
            <Input
              required
              maxLength={100}
              placeholder="例如，研发助手"
              value={form.name}
              onChange={(e) => change({ name: e.target.value })}
            />
          </Field>
          <div className="grid gap-4 @min-[22rem]:grid-cols-2">
            <Field label="企业 Corp ID" required={!app.id}>
              <Input
                required
                readOnly={!!app.id}
                maxLength={128}
                value={form.corp_id}
                onChange={(e) => change({ corp_id: e.target.value })}
              />
            </Field>
            <Field label="Client ID" required={!app.id}>
              <Input
                required
                readOnly={!!app.id}
                maxLength={128}
                value={form.client_id}
                onChange={(e) => change({ client_id: e.target.value })}
              />
            </Field>
          </div>
          <div className="grid gap-4 @min-[22rem]:grid-cols-2">
            <Field label="Client Secret" required={needSecret}>
              <Input
                required={needSecret}
                maxLength={512}
                autoComplete="new-password"
                type="password"
                value={form.client_secret}
                onChange={(e) => change({ client_secret: e.target.value })}
              />
            </Field>
            <Field label="机器人编码" required={form.enabled}>
              <Input
                required={form.enabled}
                maxLength={128}
                placeholder="Robot Code"
                value={form.robot_code}
                onChange={(e) => change({ robot_code: e.target.value })}
              />
            </Field>
            <p className="col-span-full -mt-2.5 text-[11px] leading-5 text-muted">
              {app.has_secret
                ? "密钥已配置，留空可保留原密钥。"
                : "启用机器人时，需填写 Client Secret 和机器人编码。"}
            </p>
          </div>
        </Panel>
        <Panel
          title={
            <span className="flex items-center gap-2">
              <MessageCircle className="size-4 text-muted" />
              单聊设置
            </span>
          }
          bodyClassName="@container grid gap-4"
        >
          <SettingsFields value={form} agents={view.agents} change={change} />
        </Panel>
      </fieldset>
      {conflict && (
        <Notice tone="warning">应用配置已更新，请撤销修改后重新编辑。</Notice>
      )}
      <ErrorNotice error={submission.error} />
      <div className="flex flex-wrap items-center justify-end gap-3">
        {dirty && (
          <Button variant="ghost" disabled={submission.pending} onClick={reset}>
            撤销修改
          </Button>
        )}
        <Button
          type="submit"
          pending={submission.pending}
          disabled={conflict || (!!app.id && !dirty)}
        >
          {app.id ? "保存配置" : "创建应用"}
        </Button>
      </div>
    </form>
  );
}

function SettingsFields({
  value,
  agents,
  change,
  children,
  requireAgent = false,
}: {
  children?: ReactNode;
  requireAgent?: boolean;
  value: AssistantSettings;
  agents: View["agents"];
  change: (patch: Partial<AssistantSettings>) => void;
}) {
  return (
    <>
      <Field
        label="服务型助手"
        required={requireAgent}
        error={
          requireAgent && !value.agent_id
            ? "启用此群前，请先绑定服务型助手。"
            : undefined
        }
      >
        <Select
          value={value.agent_id ?? ""}
          onValueChange={(v) => change({ agent_id: v || null })}
        >
          <option value="">未绑定</option>
          {value.agent_id && !agents.some((a) => a.id === value.agent_id) && (
            <option value={value.agent_id} disabled>
              助手不可用
            </option>
          )}
          {agents.map((a) => (
            <option key={a.id} value={a.id}>
              {a.name} ·{" "}
              {a.executor_kind === "chat_user" ? "对话用户" : "机器人账号"}
            </option>
          ))}
        </Select>
      </Field>
      {children}
      <div className="grid gap-4 @min-[22rem]:grid-cols-2">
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
      </div>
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

function Groups({
  view,
  path,
  refresh,
}: Pick<EditorProps, "view" | "path" | "refresh">) {
  const [editing, setEditing] = useState<Group | null>(null);
  return (
    <>
      <Panel>
        <p className="px-5 py-4 text-sm leading-6 text-muted">
          在钉钉群中 @机器人 并发送{" "}
          <code className="text-foreground">/登记群</code> 或{" "}
          <code className="text-foreground">/register</code>
          ，刷新后即可绑定助手。
        </p>
        {view.groups.length ? (
          <SimpleTable
            actions
            label="群聊配置"
            headers={[
              "群聊",
              "服务型助手",
              "会话模式",
              "回复方式",
              "状态",
              "操作",
            ]}
          >
            {view.groups.map((group) => (
              <tr key={group.id}>
                <td>
                  <div className="font-medium text-foreground">
                    {group.name}
                  </div>
                  <div
                    className="mt-1 max-w-56 truncate font-mono text-xs text-muted"
                    title={group.conversation_id}
                  >
                    {group.conversation_id}
                  </div>
                </td>
                <td>{agentName(view.agents, group.agent_id)}</td>
                <td>
                  {group.session_mode === "shared" ? "群内共享" : "按用户隔离"}
                </td>
                <td>
                  {group.reply_mode === "per_step"
                    ? "按步骤回复"
                    : "仅最终回复"}
                </td>
                <td>
                  <EnabledBadge enabled={group.enabled} />
                </td>
                <td>
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => setEditing(group)}
                  >
                    编辑
                  </Button>
                </td>
              </tr>
            ))}
          </SimpleTable>
        ) : (
          <EmptyState icon={Users} title="尚未登记群聊" compact />
        )}
      </Panel>
      <OverlayPresence>
        {editing && (
          <GroupEditor
            group={editing}
            agents={view.agents}
            path={path}
            refresh={refresh}
            onClose={() => setEditing(null)}
          />
        )}
      </OverlayPresence>
    </>
  );
}

function GroupEditor({
  group,
  agents,
  path,
  refresh,
  onClose,
}: Pick<EditorProps, "path" | "refresh"> & {
  group: Group;
  agents: View["agents"];
  onClose: () => void;
}) {
  const [draft, setDraft] = useState(group);
  const submission = useSubmission();
  const { notify } = useToast();
  const dirty = hasChanges(draft, group);
  useUnsaved(dirty, submission.pending);
  const missingAgent = draft.enabled && !draft.agent_id;
  const canShare = (id: string | null) =>
    agents.some((a) => a.id === id && a.executor_kind === "robot");
  const shared = draft.session_mode === "shared";
  const allowShared = canShare(draft.agent_id);
  async function save() {
    await request(path + "/groups/" + group.id, {
      method: "PUT",
      body: { ...settingsBody(draft), session_mode: draft.session_mode },
    });
    await refresh();
    notify("群聊配置已保存");
    onClose();
  }
  return (
    <Drawer
      open
      title={group.name}
      description={<span className="break-all">{group.conversation_id}</span>}
      onClose={onClose}
      dirty={dirty}
      pending={submission.pending}
      footer={
        <>
          <OverlayCancelButton />
          <Button
            form="ding-group"
            type="submit"
            disabled={!dirty || missingAgent}
            pending={submission.pending}
          >
            保存群配置
          </Button>
        </>
      }
    >
      <form
        id="ding-group"
        onSubmit={(e) => {
          e.preventDefault();
          if (dirty && !missingAgent && !submission.pending)
            void submission.run(save);
        }}
      >
        <fieldset
          disabled={submission.pending}
          className="@container grid min-w-0 gap-4"
        >
          <label className="flex cursor-pointer items-center justify-between border-b border-border-subtle pb-4 font-medium">
            启用此群
            <Switch
              checked={draft.enabled}
              onCheckedChange={(enabled) => setDraft({ ...draft, enabled })}
            />
          </label>
          <SettingsFields
            value={draft}
            agents={agents}
            requireAgent={draft.enabled}
            change={(patch) => {
              const next = { ...draft, ...patch };
              if (patch.agent_id !== undefined && !canShare(next.agent_id))
                next.session_mode = "per_user";
              setDraft(next);
            }}
          >
            <Field
              label="会话模式"
              hint={
                <>
                  {!allowShared
                    ? "仅以机器人账号运行的助手支持群内共享。"
                    : shared
                      ? "群成员共享上下文和会话文件。任何成员发送 /new 或 /stop 都会影响全群。"
                      : "每位群成员独立续问，彼此不共享上下文。"}
                  {draft.session_mode !== group.session_mode &&
                    " 切换模式后将开始新会话，旧上下文不会带入。"}
                </>
              }
            >
              <Select
                value={draft.session_mode}
                onValueChange={(v) =>
                  setDraft({
                    ...draft,
                    session_mode: v === "shared" ? "shared" : "per_user",
                  })
                }
              >
                <option value="per_user">按用户隔离</option>
                <option value="shared" disabled={!allowShared}>
                  群内共享
                </option>
              </Select>
            </Field>
          </SettingsFields>
          <ErrorNotice error={submission.error} />
        </fieldset>
      </form>
    </Drawer>
  );
}

function Diagnostics({
  app,
  messages,
}: {
  app: App;
  messages: View["messages"];
}) {
  return (
    <div className="grid gap-4">
      {app.last_error_code && (
        <Notice tone="warning" title="最近一次 Stream 连接错误">
          <code className="break-all">{app.last_error_code}</code>
        </Notice>
      )}
      <Panel title="最近收件" bodyClassName="p-0">
        {messages.length ? (
          <SimpleTable
            label="最近收件"
            headers={["收件时间", "处理状态", "回发结果", "错误码"]}
          >
            {messages.map((m) => (
              <tr key={m.id}>
                <td className="whitespace-nowrap">
                  {formatDate(m.received_at)}
                </td>
                <td>{statusNames[m.status] ?? m.status}</td>
                <td>
                  {statusNames[m.reply_status] ?? (m.reply_status || "—")}
                </td>
                <td
                  className={m.error_code ? "font-mono text-danger" : undefined}
                >
                  {m.error_code || "—"}
                </td>
              </tr>
            ))}
          </SimpleTable>
        ) : (
          <EmptyState
            icon={Inbox}
            title="暂无收件"
            description="收到钉钉消息后，这里会显示处理状态和回发结果。"
          />
        )}
      </Panel>
    </div>
  );
}
