import { Link } from "react-router";
import { useState, type FormEvent } from "react";
import { Plus, Search } from "lucide-react";
import { request } from "@/api/client";
import { ConsoleListPage } from "@/areas/console/components/list-page";
import { Drawer } from "@/components/overlays";
import { ErrorNotice } from "@/components/feedback";
import { Field, Input } from "@/components/fields";
import { AccountEmailField } from "@/features/access/account-email-field";
import { RobotResources } from "@/features/agents/resources/robot-resources";
import {
  usernameSchema,
  displayNameSchema,
  optionalEmailSchema,
} from "@/domain/validation";
import { Button } from "@/components/button";
import { AsyncBoundary, StatusBadge } from "@/components/feedback";
import { StandaloneInput } from "@/components/fields";
import { PageHeader } from "@/components/layout";
import { Pagination } from "@/components/pagination";
import { SimpleTable } from "@/components/table";
import { TableToolbar } from "@/components/table-toolbar";
import { useApiQuery } from "@/hooks/use-api";
import { useDebouncedSearch } from "@/hooks/use-search";
import { useListParams } from "@/features/agents/resources/admin-shared";
import type { AgentSummary } from "@/types/agents";
import { agentAdminRoot } from "@/features/agents/data/agent-api";
import type { RobotAccount } from "@/types/auth";

export function RobotsPage() {
  const [edit, setEdit] = useState<string>();
  const { params, page, size, change } = useListParams();
  const q = params.get("q") ?? "";
  const search = useDebouncedSearch(q, (value) =>
    change({ q: value, page: "1" }),
  );
  const query = useApiQuery<RobotAccount[]>(
    ["robots", q, page, size],
    `/admin/robots?${new URLSearchParams({ q, page: String(page), page_size: String(size) })}`,
  );
  return (
    <ConsoleListPage>
      <PageHeader
        title="机器人账号"
        description="独立管理运行账号、项目权限和账号凭据。机器人不能登录，可作为作业和事件订阅的运行账号；服务型助手绑定后不可换绑。"
      />
      <TableToolbar
        refreshing={query.isFetching}
        onRefresh={() => void query.refetch()}
        onReset={() => {
          search.setValue("");
          change({ q: "", page: "1" });
        }}
        actions={
          <Button onClick={() => setEdit("new")}>
            <Plus />
            创建机器人
          </Button>
        }
      >
        <form
          className="relative flex items-center"
          onSubmit={(event) => {
            event.preventDefault();
            if (!search.composing.current) search.submit();
          }}
        >
          <Search
            aria-hidden
            className="pointer-events-none absolute left-3 size-4 text-muted"
          />
          <StandaloneInput
            aria-label="搜索机器人"
            placeholder="搜索名称或账号"
            className="ps-9"
            value={search.value}
            onChange={(e) => search.setValue(e.target.value)}
            onCompositionStart={() => {
              search.composing.current = true;
            }}
            onCompositionEnd={search.compositionEnd}
          />
        </form>
      </TableToolbar>
      <AsyncBoundary
        loading={query.isPending}
        error={query.error}
        onRetry={() => query.refetch()}
        empty={query.data?.data.length === 0}
        emptyTitle="暂无机器人账号"
      >
        <SimpleTable
          actions
          label="机器人账号"
          headers={["机器人", "状态", "绑定助手", "操作"]}
        >
          {query.data?.data.map((user) => (
            <tr key={user.id}>
              <td>
                <strong>{user.display_name}</strong>
                <p className="mt-1 text-xs text-muted">{user.username}</p>
              </td>
              <td>
                <StatusBadge
                  tone={user.status === "active" ? "success" : "neutral"}
                >
                  {user.status === "active" ? "已启用" : "已停用"}
                </StatusBadge>
              </td>
              <td>{user.bound_agent_count}</td>
              <td>
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => setEdit(user.id)}
                >
                  管理
                </Button>
              </td>
            </tr>
          ))}
        </SimpleTable>
        <Pagination
          page={page}
          size={size}
          total={query.data?.pagination?.total}
          pending={query.isFetching}
          onChange={(next, count) =>
            change({ page: String(next), page_size: String(count) })
          }
        />
      </AsyncBoundary>
      {edit && (
        <RobotEditor
          key={edit}
          id={edit}
          onClose={() => setEdit(undefined)}
          onSaved={() => void query.refetch()}
        />
      )}
    </ConsoleListPage>
  );
}

function RobotEditor({
  id,
  onClose,
  onSaved,
}: {
  id: string;
  onClose: () => void;
  onSaved: () => void;
}) {
  const query = useApiQuery<RobotAccount>(
    ["robot", id],
    `/admin/robots/${id}`,
    {
      enabled: id !== "new",
    },
  );
  return (
    <Drawer
      open
      title={id === "new" ? "创建机器人" : "管理机器人"}
      onClose={onClose}
    >
      {id === "new" ? (
        <RobotProfile onSaved={onSaved} onClose={onClose} />
      ) : (
        <AsyncBoundary
          loading={query.isPending}
          error={query.error}
          onRetry={() => query.refetch()}
        >
          {query.data && (
            <>
              <RobotProfile
                key={query.data.data.version}
                user={query.data.data}
                etag={query.data.etag}
                onSaved={() => {
                  onSaved();
                  void query.refetch();
                }}
                onClose={onClose}
              />
              <BoundAgents robotId={id} />
              <RobotResources robotId={id} />
            </>
          )}
        </AsyncBoundary>
      )}
    </Drawer>
  );
}

function BoundAgents({ robotId }: { robotId: string }) {
  const [page, setPage] = useState(1);
  const [size, setSize] = useState(10);
  const query = useApiQuery<AgentSummary[]>(
    ["robot-agents", robotId, page, size],
    `${agentAdminRoot}/definitions?robot_user_id=${robotId}&page=${page}&page_size=${size}`,
  );
  return (
    <section className="mb-6 space-y-3">
      <h3 className="font-semibold">绑定助手</h3>
      <AsyncBoundary
        loading={query.isPending}
        error={query.error}
        onRetry={() => query.refetch()}
        empty={query.data?.data.length === 0}
        emptyTitle="暂无绑定助手"
      >
        <ul>
          {query.data?.data.map((agent) => (
            <li key={agent.id}>
              <Link className="text-primary" to={`/admin/agents/${agent.id}`}>
                {agent.name}
              </Link>{" "}
              · {agent.enabled ? "已启用" : "已停用"}
            </li>
          ))}
        </ul>
        <Pagination
          page={page}
          size={size}
          total={query.data?.pagination?.total}
          pending={query.isFetching}
          onChange={(p, s) => {
            setPage(p);
            setSize(s);
          }}
        />
      </AsyncBoundary>
    </section>
  );
}
function RobotProfile({
  user,
  etag,
  onSaved,
  onClose,
}: {
  user?: RobotAccount;
  etag?: string;
  onSaved: () => void;
  onClose: () => void;
}) {
  const [username, setUsername] = useState(user?.username ?? "");
  const [name, setName] = useState(user?.display_name ?? "");
  const [email, setEmail] = useState(user?.email ?? "");
  const [error, setError] = useState<unknown>();
  const [pending, setPending] = useState(false);
  async function save(event: FormEvent) {
    event.preventDefault();
    setError(undefined);
    const parsedName = displayNameSchema.safeParse(name),
      parsedUser = usernameSchema.safeParse(username);
    if (!parsedName.success || !parsedUser.success) {
      setError(new Error("请填写有效的账号和显示名称"));
      return;
    }
    const parsedEmail = optionalEmailSchema.safeParse(email);
    if (!parsedEmail.success) {
      setError(new Error(parsedEmail.error.issues[0].message));
      return;
    }
    setPending(true);
    try {
      await request(user ? `/admin/users/${user.id}` : "/admin/robots", {
        method: user ? "PATCH" : "POST",
        etag,
        body: {
          ...(!user ? { username: parsedUser.data } : {}),
          display_name: parsedName.data,
          ...(parsedEmail.data !== (user?.email ?? "")
            ? { email: parsedEmail.data }
            : {}),
        },
      });
      onSaved();
      if (!user) onClose();
    } catch (e) {
      setError(e);
    } finally {
      setPending(false);
    }
  }
  async function toggle() {
    if (!user) return;
    setPending(true);
    setError(undefined);
    try {
      await request(`/admin/users/${user.id}/status`, {
        method: "PUT",
        etag,
        body: { status: user.status === "active" ? "disabled" : "active" },
      });
      onSaved();
    } catch (e) {
      setError(e);
    } finally {
      setPending(false);
    }
  }
  return (
    <form noValidate onSubmit={(e) => void save(e)} className="mb-6 space-y-4">
      <ErrorNotice error={error} />
      <fieldset disabled={pending} className="grid gap-4 sm:grid-cols-2">
        <Field label="机器人账号" required>
          <Input
            value={username}
            disabled={Boolean(user)}
            onChange={(e) => setUsername(e.target.value)}
          />
        </Field>
        <Field label="显示名称" required>
          <Input value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <AccountEmailField
          className="sm:col-span-2"
          value={email}
          savedEmail={user?.email}
          verified={user?.email_verified}
          onChange={setEmail}
        />
      </fieldset>
      {user && user.status === "active" && user.bound_agent_count > 0 && (
        <p className="text-sm text-muted">
          停用此账号会影响 {user.bound_agent_count} 个绑定助手。
        </p>
      )}
      <div className="flex gap-2">
        <Button type="submit" pending={pending}>
          {user ? "保存资料" : "创建"}
        </Button>
        {user && (
          <Button
            variant="outline"
            pending={pending}
            onClick={() => void toggle()}
          >
            {user.status === "active" ? "停用账号" : "启用账号"}
          </Button>
        )}
      </div>
    </form>
  );
}
