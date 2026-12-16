import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { RefreshCw } from "lucide-react";
import { useAuth } from "@/app/auth";
import { Button } from "@/components/button";
import { AsyncBoundary, ErrorNotice, StatusBadge } from "@/components/feedback";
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
import type { UsageTotals } from "@/types/agents";
import { SessionPanel, type SessionOverview } from "./overview-sessions";
import styles from "./overview.module.css";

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
}
interface Stats {
  generated_at: string;
  timezone: string;
  today: Period;
  week: Period;
  month: Period;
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
        <h2 className="text-base font-semibold">{title}</h2>
        {period.incomplete_call_count > 0 && (
          <StatusBadge tone="warning">
            {period.input_tokens === null && period.output_tokens === null
              ? "用量未知"
              : "部分用量未知"}
          </StatusBadge>
        )}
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
