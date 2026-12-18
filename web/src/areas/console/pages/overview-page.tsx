import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { CircleAlert, Info, RefreshCw } from "lucide-react";
import { Link } from "react-router";
import { useAuth } from "@/app/auth";
import { Button } from "@/components/button";
import { AsyncBoundary, ErrorNotice } from "@/components/feedback";
import { PageHeader, Panel } from "@/components/layout";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import {
  agentAdminRequest,
  agentQuery,
} from "@/features/agents/data/agent-api";
import { formatCompactNumber, formatDate } from "@/lib/utils";
import { reasonNames } from "@/features/agents/data/runtime-reasons";
import type { UsageTotals } from "@/types/agents";
import { SessionPanel, type SessionOverview } from "./overview-sessions";
import styles from "./overview.module.css";

interface UsageReason {
  code: string;
  http_status?: number;
  count: number;
}
interface Period extends Pick<
  UsageTotals,
  "estimated_cost" | "priced_call_count"
> {
  start: string;
  end: string;
  input_tokens: string | null;
  output_tokens: string | null;
  model_call_count: number;
  incomplete_call_count: number;
  pending_call_count: number;
  missing_usage_reasons: UsageReason[] | null;
}
interface Stats {
  generated_at: string;
  timezone: string;
  today: Period;
  week: Period;
  month: Period;
}
const usageReasons: Record<string, string> = {
  CANCELLED: "调用被取消",
  MODEL_REQUEST_TIMEOUT: "模型请求超时",
  MODEL_RESULT_UNCONFIRMED: "调用结果未确认",
  MODEL_REMOTE_SERVICE_ERROR: "上游服务异常",
  MODEL_RATE_LIMITED: "模型服务限流",
  MODEL_CONNECTION_FAILED: "模型服务连接失败",
  MODEL_REQUEST_REJECTED: "模型请求被拒绝",
  MODEL_AUTHENTICATION_FAILED: "模型服务认证失败",
  partial: "仅返回部分用量",
  unknown: "未返回用量",
};
function usageReason({ code, http_status }: UsageReason) {
  if (http_status === 504) return "上游服务超时（HTTP 504）";
  const reason = usageReasons[code] ?? reasonNames[code] ?? "未记录具体原因";
  return http_status ? `${reason}（HTTP ${http_status}）` : reason;
}
function PeriodUsage({ title, period }: { title: string; period: Period }) {
  const pending = period.pending_call_count;
  const missing = period.incomplete_call_count - pending;
  if (!period.incomplete_call_count) return null;
  const Icon = missing ? CircleAlert : Info;
  const unavailable =
    missing === period.model_call_count &&
    period.input_tokens === null &&
    period.output_tokens === null;
  const label = unavailable
    ? "暂无可用统计"
    : missing
      ? `${missing.toLocaleString("zh-CN")} 次用量缺失`
      : `${pending.toLocaleString("zh-CN")} 次统计中`;
  const query = agentQuery({
    tab: "calls",
    from: period.start,
    to: period.end,
    usage_state: missing ? "missing" : "pending",
  });
  const reasons = [...(period.missing_usage_reasons ?? [])].sort(
    (a, b) =>
      b.count - a.count ||
      a.code.localeCompare(b.code) ||
      (a.http_status ?? 0) - (b.http_status ?? 0),
  );
  return (
    <Tooltip>
      <TooltipTrigger
        render={<Link to={`/admin/agent-usage?${query}`} />}
        delay={200}
        aria-label={`${title}，${label}`}
        className={`inline-flex size-6 items-center justify-center rounded-sm hover:bg-surface-subtle ${missing ? "text-warning" : "text-muted"}`}
      >
        <Icon aria-hidden size={14} />
      </TooltipTrigger>
      <TooltipContent className="max-h-(--available-height) w-72 max-w-[calc(100vw-1rem)] space-y-2 overflow-y-auto p-3 leading-5">
        <p className="font-medium">{unavailable ? label : "用量统计说明"}</p>
        <p>
          共 {period.model_call_count.toLocaleString("zh-CN")} 次模型调用
          {missing > 0 &&
            `，其中 ${missing.toLocaleString("zh-CN")} 次未能获取完整用量`}
          。
          {pending > 0 &&
            `${pending.toLocaleString("zh-CN")} 次调用仍在进行，结束后更新用量。`}
        </p>
        {missing > 0 && (
          <>
            <dl className="space-y-1">
              {reasons.map((reason) => (
                <div
                  key={`${reason.code}-${reason.http_status}`}
                  className="flex justify-between gap-3"
                >
                  <dt>{usageReason(reason)}</dt>
                  <dd className="shrink-0 tabular-nums">
                    {reason.count.toLocaleString("zh-CN")} 次
                  </dd>
                </div>
              ))}
            </dl>
            <p className="border-t pt-2 text-muted">
              Token 和费用仅统计已知用量。
            </p>
          </>
        )}
        <p className="text-muted">
          点击查看{missing ? "用量缺失的" : "进行中的"}调用
        </p>
      </TooltipContent>
    </Tooltip>
  );
}
function PeriodCost({ period }: { period: Period }) {
  if (!period.model_call_count) return "¥0.00";
  const cost = period.estimated_cost;
  const amount = Number(cost?.amount);
  const partial = cost && period.priced_call_count < period.model_call_count;
  return (
    <Tooltip>
      <TooltipTrigger
        render={<span tabIndex={0} />}
        delay={200}
        className="cursor-help"
      >
        {cost
          ? amount > 0 && amount < 0.01
            ? "<¥0.01"
            : "¥" +
              amount.toLocaleString("zh-CN", {
                minimumFractionDigits: 2,
                maximumFractionDigits: 2,
              })
          : "—"}
        {partial && (
          <span className="ml-1 text-xs font-normal text-muted">部分</span>
        )}
      </TooltipTrigger>
      <TooltipContent>
        {cost
          ? `¥${cost.amount} · 已估算 ${period.priced_call_count} / ${period.model_call_count} 次调用`
          : "缺少计费规则或完整用量，暂时无法估算。"}
      </TooltipContent>
    </Tooltip>
  );
}
function PeriodCard({
  title,
  date,
  period,
}: {
  title: string;
  date: string;
  period: Period;
}) {
  function tokens(value: string | null) {
    if (!period.model_call_count) return "0";
    if (value === null) return "—";
    const count = BigInt(value);
    const { number, unit } = formatCompactNumber(count);
    if (!unit) return number;
    return (
      <Tooltip>
        <TooltipTrigger
          render={<span tabIndex={0} />}
          delay={200}
          className="cursor-help whitespace-nowrap"
        >
          {number}{" "}
          <span className="text-sm font-normal text-muted">{unit}</span>
        </TooltipTrigger>
        <TooltipContent>{count.toLocaleString("zh-CN")} Token</TooltipContent>
      </Tooltip>
    );
  }
  return (
    <Panel aria-label={title} bodyClassName="px-6 py-5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-px">
          <h2 className="text-base font-semibold">{title}</h2>
          <PeriodUsage title={title} period={period} />
        </div>
        <span className="text-sm tabular-nums text-muted">{date}</span>
      </div>
      <dl className={styles.metrics}>
        {(
          [
            ["输入 Token", tokens(period.input_tokens)],
            ["输出 Token", tokens(period.output_tokens)],
            ["估算费用", <PeriodCost key="cost" period={period} />],
          ] as const
        ).map(([label, value]) => (
          <div key={label}>
            <dt className="text-sm text-muted">{label}</dt>
            <dd className="mt-1 font-semibold tabular-nums">{value}</dd>
          </div>
        ))}
      </dl>
    </Panel>
  );
}

export function OverviewPage() {
  const { session, settings } = useAuth();
  const [activePage, setActivePage] = useState(1);
  const [recentPage, setRecentPage] = useState(1);
  const [failed, setFailed] = useState(false);
  const key = ["agents", "overview", session?.user.id, settings.timezone];
  const stats = useQuery({
    queryKey: [...key, "stats"],
    queryFn: ({ signal }) =>
      agentAdminRequest<Stats>("/overview/stats", { signal }),
    refetchInterval: 60_000,
    retry: 1,
  });
  const params = agentQuery({
    active_page: activePage,
    recent_page: recentPage,
    status: failed ? "failed" : undefined,
  });
  const sessions = useQuery({
    queryKey: [...key, "sessions", params],
    queryFn: ({ signal }) =>
      agentAdminRequest<SessionOverview>("/overview/sessions?" + params, {
        signal,
      }),
    refetchInterval: 10_000,
    retry: 1,
  });
  const data = stats.data?.data;
  const lists = sessions.data?.data;
  const timezone = data?.timezone ?? settings.timezone;
  return (
    <div className={`page page-wide console-overview ${styles.scope}`}>
      <PageHeader
        title="系统概览"
        actions={
          <>
            <span className="mr-2 text-sm text-muted tabular-nums">
              {timezone}
              {data &&
                " · 统计至 " +
                  formatDate(data.generated_at, timezone, "medium")}
            </span>
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                void stats.refetch();
                void sessions.refetch();
              }}
            >
              <RefreshCw
                aria-hidden
                className={
                  stats.isFetching || sessions.isFetching
                    ? "animate-spin"
                    : undefined
                }
              />
              刷新
            </Button>
          </>
        }
      />
      <div className="grid gap-5">
        <AsyncBoundary
          loading={stats.isPending}
          error={!data && stats.error}
          onRetry={() => void stats.refetch()}
        >
          {data && (
            <>
              {stats.error && (
                <ErrorNotice error="统计刷新失败，正在显示上次更新的数据。" />
              )}
              <div className={styles.periods}>
                <PeriodCard
                  title="今日"
                  date={data.today.start}
                  period={data.today}
                />
                <PeriodCard
                  title="本周"
                  date={data.week.start + " 至 " + data.week.end}
                  period={data.week}
                />
                <PeriodCard
                  title="本月"
                  date={data.month.start.slice(0, 7)}
                  period={data.month}
                />
              </div>
            </>
          )}
        </AsyncBoundary>
        <AsyncBoundary
          loading={sessions.isPending}
          error={!lists && sessions.error}
          onRetry={() => void sessions.refetch()}
        >
          {lists && (
            <>
              {sessions.error && (
                <ErrorNotice error="会话刷新失败，正在显示上次更新的数据。" />
              )}
              <div className={styles.lists}>
                <SessionPanel
                  active
                  total={lists.active_total}
                  rows={lists.active}
                  page={activePage}
                  more={lists.more_active}
                  onPage={setActivePage}
                  timezone={timezone}
                  now={lists.generated_at}
                />
                <SessionPanel
                  rows={lists.recent}
                  page={recentPage}
                  more={lists.more_recent}
                  onPage={setRecentPage}
                  timezone={timezone}
                  now={lists.generated_at}
                  action={
                    <Button
                      variant={failed ? "dangerSoft" : "outline"}
                      size="sm"
                      aria-pressed={failed}
                      onClick={() => {
                        setFailed(!failed);
                        setRecentPage(1);
                      }}
                    >
                      {failed ? "查看全部结果" : "只看失败"}
                    </Button>
                  }
                />
              </div>
            </>
          )}
        </AsyncBoundary>
      </div>
    </div>
  );
}
