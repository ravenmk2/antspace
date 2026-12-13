import { Link as RouterLink } from "react-router";
import { useState } from "react";
import { isVersionConflict, request } from "@/api/client";
import { Button } from "@/components/button";
import { AsyncBoundary, ErrorNotice, Notice } from "@/components/feedback";
import { StandaloneSelect, StandaloneInput } from "@/components/fields";
import { Panel } from "@/components/layout";
import { Pagination } from "@/components/pagination";
import { SimpleTable } from "@/components/table";
import { useApiQuery } from "@/hooks/use-api";
import { useDebouncedSearch } from "@/hooks/use-search";
import { providerFor } from "@/domain/service-providers";
import { sshProvider } from "@/domain/ssh-provider";
import { CredentialPanel } from "@/features/credentials/credential-panel";
import type { Resource, Page, ResourceKind } from "@/types/collaboration";
import type { ServiceConnection } from "@/types/integrations";

export function RobotResources({
  robotId,
  readOnly = false,
  embedded = false,
}: {
  robotId: string;
  readOnly?: boolean;
  embedded?: boolean;
}) {
  const [section, setSection] = useState<"projects" | "teams" | "credentials">(
    "projects",
  );
  return (
    <div className="space-y-5">
      {embedded ? (
        <p className="text-[13px] text-muted">
          机器人账号 #{robotId}{" "}
          的权限和凭据由使用该账号的助手共享。权限修改对后续执行生效。
        </p>
      ) : (
        <Notice>
          机器人账号：{robotId}
          。权限和凭据由使用该账号的助手共享，权限修改对后续执行生效。
        </Notice>
      )}
      <div
        className="agent-robot-sections flex flex-wrap gap-2"
        role="group"
        aria-label="机器人资源类别"
      >
        {(
          [
            ["projects", "项目权限"],
            ["teams", "团队权限"],
            ["credentials", "账号凭据"],
          ] as const
        ).map(([key, label]) => (
          <Button
            key={key}
            aria-pressed={section === key}
            variant={
              embedded ? "ghost" : section === key ? "default" : "outline"
            }
            onClick={() => setSection(key)}
          >
            {label}
          </Button>
        ))}
      </div>
      {section === "credentials" ? (
        <RobotCredentials robotId={robotId} readOnly={readOnly} />
      ) : (
        <RobotMembership
          key={section}
          robotId={robotId}
          embedded={embedded}
          kind={section}
          readOnly={readOnly}
        />
      )}
    </div>
  );
}
function RobotMembership({
  embedded,
  robotId,
  kind,
  readOnly,
}: {
  robotId: string;
  kind: ResourceKind;
  embedded: boolean;
  readOnly: boolean;
}) {
  const [q, setQ] = useState(""),
    [page, setPage] = useState(1),
    [size, setSize] = useState(20);
  const search = useDebouncedSearch(q, (value) => {
    setQ(value);
    setPage(1);
  });
  const base = `/admin/robots/${robotId}/grants/${kind}`;
  const query = useApiQuery<Page<Resource>>(
    ["robot-grants", robotId, kind, q, page, size],
    `${base}?${new URLSearchParams({ q, page: String(page), page_size: String(size) })}`,
  );
  return (
    <Panel
      variant={embedded ? "plain" : "outlined"}
      bodyClassName={embedded ? "space-y-4" : "p-5 space-y-4"}
    >
      <StandaloneInput
        className="max-w-sm"
        aria-label="搜索授权资源"
        placeholder="搜索名称"
        value={search.value}
        onChange={(e) => search.setValue(e.target.value)}
      />
      <p className="text-[13px] text-muted">
        直接权限与真人成员使用同一规则。项目权限还可从关联团队继承，移除直接授权不一定撤销继承权限。
      </p>
      <AsyncBoundary
        loading={query.isPending}
        error={query.error}
        onRetry={() => query.refetch()}
        empty={query.data?.data.items.length === 0}
        emptyTitle="暂无匹配资源"
      >
        <SimpleTable
          label="机器人资源权限"
          headers={
            readOnly
              ? ["资源", "当前访问", "直接权限"]
              : ["资源", "当前访问", "直接权限", "操作"]
          }
          actions={!readOnly}
        >
          {query.data?.data.items.map((item) => (
            <GrantRow
              key={`${item.id}:${item.membership_version}:${readOnly}`}
              item={item}
              base={base}
              readOnly={readOnly}
              onSaved={() => void query.refetch()}
            />
          ))}
        </SimpleTable>
        <Pagination
          page={page}
          size={size}
          total={query.data?.data.total}
          pending={query.isFetching}
          onChange={(next, count) => {
            setPage(next);
            setSize(count);
          }}
        />
      </AsyncBoundary>
    </Panel>
  );
}
function GrantRow({
  item,
  base,
  onSaved,
  readOnly,
}: {
  item: Resource;
  base: string;
  onSaved: () => void;
  readOnly: boolean;
}) {
  const [role, setRole] = useState(item.direct_role),
    [pending, setPending] = useState(false),
    [error, setError] = useState<unknown>();
  const conflict = isVersionConflict(error);
  return (
    <tr>
      <td>
        <span className="font-medium">{item.name}</span>
        <p className="text-xs text-muted">{item.code}</p>
      </td>
      <td>{item.is_member ? "可以访问" : "未授权"}</td>
      <td>
        {readOnly ? (
          item.direct_role === "admin" ? (
            "管理员"
          ) : item.direct_role === "member" ? (
            "成员"
          ) : (
            "无直接权限"
          )
        ) : (
          <StandaloneSelect
            aria-label={`${item.name} 的直接权限`}
            value={role || "none"}
            disabled={pending || conflict}
            onValueChange={(value) =>
              setRole(value === "none" ? "" : (value as typeof role))
            }
          >
            <option value="none">无直接权限</option>
            <option value="member">成员</option>
            <option value="admin">管理员</option>
          </StandaloneSelect>
        )}
        <ErrorNotice error={error} />
      </td>
      {!readOnly && (
        <td>
          <Button
            variant="outline"
            pending={pending}
            disabled={role === item.direct_role || conflict}
            onClick={async () => {
              setPending(true);
              setError(undefined);
              try {
                await request(`${base}/${item.id}`, {
                  method: "PUT",
                  etag: item.membership_etag,
                  body: { role },
                });
                onSaved();
              } catch (e) {
                setError(e);
              } finally {
                setPending(false);
              }
            }}
          >
            保存
          </Button>
          {conflict && (
            <Button variant="ghost" onClick={onSaved}>
              读取最新权限
            </Button>
          )}
        </td>
      )}
    </tr>
  );
}
function RobotCredentials({
  robotId,
  readOnly,
}: {
  robotId: string;
  readOnly: boolean;
}) {
  const [kind, setKind] = useState<"services" | "hosts">("services"),
    [selected, setSelected] = useState<string>("");
  const path =
    kind === "services"
      ? `/admin/robots/${robotId}/service-connections`
      : "/remote-hosts";
  const query = useApiQuery<{ items: ServiceConnection[] }>(
    ["robot-credential-directory", robotId, kind],
    path,
  );
  const item = query.data?.data.items.find((v) => v.id === selected);
  const provider = item
    ? kind === "hosts"
      ? sshProvider
      : providerFor(item.service_type)
    : undefined;
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap gap-3">
        <StandaloneSelect
          aria-label="凭据类别"
          value={kind}
          onValueChange={(value) => {
            setKind(value as typeof kind);
            setSelected("");
          }}
        >
          <option value="services">服务集成</option>
          <option value="hosts">远程主机</option>
        </StandaloneSelect>
        <StandaloneSelect
          className="w-64 max-w-full"
          aria-label="选择连接"
          value={selected}
          onValueChange={setSelected}
        >
          <option value="">选择资源以设置首选凭据</option>
          {query.data?.data.items.map((v) => (
            <option key={v.id} value={v.id}>
              {v.name}
              {v.enabled ? "" : "（已停用）"}
            </option>
          ))}
        </StandaloneSelect>
      </div>
      <AsyncBoundary
        loading={query.isPending}
        error={query.error}
        onRetry={() => query.refetch()}
      >
        {item && provider ? (
          <CredentialPanel
            readonly={readOnly}
            key={`${kind}:${selected}:${readOnly}`}
            provider={provider}
            base={`/admin/robots/${robotId}/${kind === "hosts" ? "remote-hosts" : `service-connections/${item.service_type}`}/${item.id}/credentials`}
          />
        ) : (
          <RouterLink
            className="text-sm text-primary"
            to={`/admin/robots/${robotId}/credentials`}
          >
            管理机器人账号凭据 →
          </RouterLink>
        )}
      </AsyncBoundary>
    </div>
  );
}
