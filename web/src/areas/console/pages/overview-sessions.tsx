import type { ReactNode } from "react";
import { Link } from "react-router";
import { ChevronLeft, ChevronRight, Info } from "lucide-react";
import { IconButton } from "@/components/button";
import { EmptyState, StatusBadge, type Tone } from "@/components/feedback";
import { Panel } from "@/components/layout";
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/popover";
import { runtimeReason } from "@/features/agents/data/runtime-reasons";
import {
  identityNames,
  runStatusNames,
} from "@/features/agents/resources/admin-shared";
import { formatDate } from "@/lib/utils";
import type { RunMetadata, RunStatus } from "@/types/agents";
import styles from "./overview.module.css";

interface SessionRow extends Pick<
  RunMetadata,
  | "session_id"
  | "agent_id"
  | "agent_type"
  | "status"
  | "reason_code"
  | "started_at"
  | "finished_at"
> {
  title: string | null;
  agent_name: string;
  run_id: string;
  created_at: string;
}
export interface SessionOverview {
  generated_at: string;
  active: SessionRow[];
  active_total: number;
  more_active: boolean;
  recent: SessionRow[];
  more_recent: boolean;
}
const tones: Record<RunStatus, Tone> = {
  preparing: "info",
  running: "info",
  stopping: "warning",
  waiting_input: "warning",
  succeeded: "success",
  failed: "danger",
  interrupted: "warning",
  cancelled: "neutral",
};
function elapsed(row: SessionRow, now: string) {
  const seconds = Math.max(
    0,
    Math.floor(
      (Date.parse(row.finished_at ?? now) -
        Date.parse(row.started_at ?? row.created_at)) /
        1000,
    ),
  );
  const minutes = Math.floor(seconds / 60);
  return (
    (minutes >= 60 ? Math.floor(minutes / 60) + " 时 " : "") +
    (minutes >= 1 ? (minutes % 60) + " 分 " : "") +
    (seconds % 60) +
    " 秒"
  );
}

function SessionInfo({
  row,
  timezone,
  duration,
}: {
  row: SessionRow;
  timezone: string;
  duration: string;
}) {
  const date = (value: string) => formatDate(value, timezone, "medium");
  const label = "会话 #" + row.session_id + " 详情";
  return (
    <Popover>
      <PopoverTrigger
        openOnHover
        delay={200}
        closeDelay={150}
        render={
          <IconButton
            label={label}
            size="iconSm"
            className="size-6"
            title={undefined}
          >
            <Info aria-hidden />
          </IconButton>
        }
      />
      <PopoverContent
        aria-label={label}
        side="top"
        className="w-84 max-w-[calc(100vw-24px)] text-sm"
      >
        <h3 className="mb-3 border-b border-border-subtle pb-2 font-semibold wrap-anywhere">
          {row.title ?? "个人会话"} · #{row.session_id}
        </h3>
        <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-2 tabular-nums [&_dt]:text-muted [&_dd]:text-right [&_dd]:wrap-anywhere">
          <dt>助手</dt>
          <dd>
            {row.agent_name} · {identityNames[row.agent_type]}
          </dd>
          <dt>运行 ID</dt>
          <dd className="select-all">#{row.run_id}</dd>
          <dt>{row.started_at ? "开始时间" : "提交时间"}</dt>
          <dd>{date(row.started_at ?? row.created_at)}</dd>
          {row.finished_at && (
            <>
              <dt>结束时间</dt>
              <dd>{date(row.finished_at)}</dd>
            </>
          )}
          <dt>已用时</dt>
          <dd>{duration}</dd>
          {row.status === "failed" && (
            <>
              <dt>失败原因</dt>
              <dd className="text-danger">
                {runtimeReason(row.reason_code) || "未提供"}
              </dd>
              {row.reason_code && (
                <>
                  <dt>诊断码</dt>
                  <dd className="select-all">{row.reason_code}</dd>
                </>
              )}
            </>
          )}
        </dl>
      </PopoverContent>
    </Popover>
  );
}

export function SessionPanel({
  active = false,
  total,
  rows,
  page,
  more,
  onPage,
  action,
  timezone,
  now,
}: {
  active?: boolean;
  total?: number;
  rows: SessionRow[];
  page: number;
  more: boolean;
  onPage: (page: number) => void;
  action?: ReactNode;
  timezone: string;
  now: string;
}) {
  const title = active ? "运行中" : "最近结束";
  const clock = new Intl.DateTimeFormat("zh-CN", {
    timeZone: timezone,
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
  });
  const day = new Intl.DateTimeFormat("zh-CN", {
    timeZone: timezone,
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
  });
  function ended(time: string) {
    const date = new Date(time);
    return day.format(date) === day.format(new Date(now))
      ? clock.format(date)
      : day.format(date);
  }
  return (
    <Panel
      title={
        <>
          {title}
          {active && (
            <span className="ml-2 rounded-md bg-surface-subtle px-2 py-0.5 text-sm tabular-nums">
              {total}
            </span>
          )}
        </>
      }
      action={
        action ?? <span className="text-sm text-muted">用时最长优先</span>
      }
      headerClassName="min-h-14 py-2"
      bodyClassName="p-0"
    >
      <div className="overflow-x-auto">
        <table className={styles.table} aria-label={title + "会话"}>
          <thead>
            <tr>
              <th>会话名称</th>
              <th>助手</th>
              <th>会话 ID</th>
              <th>{active ? "状态" : "结果"}</th>
              <th>{active ? "已用时" : "结束时间"}</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => {
              const duration = elapsed(row, now);
              return (
                <tr key={row.run_id}>
                  <td>
                    {row.title === null ? (
                      <span className="text-muted">个人会话</span>
                    ) : (
                      <Link
                        className="block truncate font-medium hover:text-primary hover:underline"
                        title={row.title}
                        to={
                          row.agent_type === "service"
                            ? "/admin/agents/" +
                              row.agent_id +
                              "/debug/" +
                              row.session_id
                            : "/chats/" + row.session_id
                        }
                      >
                        {row.title}
                      </Link>
                    )}
                  </td>
                  <td>
                    <span className="block truncate" title={row.agent_name}>
                      {row.agent_name}
                    </span>
                  </td>
                  <td>
                    <div className="flex items-center gap-1 text-muted">
                      <span className="min-w-0 truncate font-mono select-all">
                        #{row.session_id}
                      </span>
                      <SessionInfo
                        row={row}
                        timezone={timezone}
                        duration={duration}
                      />
                    </div>
                  </td>
                  <td>
                    <StatusBadge tone={tones[row.status]} className="text-xs">
                      {row.status === "succeeded"
                        ? "成功"
                        : runStatusNames[row.status]}
                    </StatusBadge>
                  </td>
                  <td className="text-muted">
                    {row.finished_at ? (
                      <time
                        dateTime={row.finished_at}
                        title={formatDate(row.finished_at, timezone, "medium")}
                      >
                        {ended(row.finished_at)}
                      </time>
                    ) : (
                      duration
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {!rows.length && (
        <EmptyState
          compact
          title={
            page > 1
              ? "本页暂无记录"
              : active
                ? "当前没有运行中的会话"
                : "暂无符合条件的结束记录"
          }
        />
      )}
      {(page > 1 || more) && (
        <nav
          aria-label={title + "会话分页"}
          className="flex items-center justify-end gap-2 border-t border-border-subtle px-4 py-1.5 text-xs text-muted"
        >
          <IconButton
            label="上一页"
            size="iconSm"
            disabled={page === 1}
            onClick={() => onPage(page - 1)}
          >
            <ChevronLeft />
          </IconButton>
          第 {page} 页
          <IconButton
            label="下一页"
            size="iconSm"
            disabled={!more}
            onClick={() => onPage(page + 1)}
          >
            <ChevronRight />
          </IconButton>
        </nav>
      )}
    </Panel>
  );
}
