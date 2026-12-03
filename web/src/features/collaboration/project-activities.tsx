import { useState } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Activity, Bot } from "lucide-react";
import { Link } from "react-router";
import { request } from "@/api/client";
import { useAuth } from "@/app/auth";
import { Button } from "@/components/button";
import { AsyncBoundary, StatusBadge } from "@/components/feedback";
import { PageHeader } from "@/components/layout";
import { MarkdownView } from "@/components/markdown";
import { formatDate } from "@/lib/utils";

type Destination = { ref: string; parent_id?: string; session_type?: string };
interface ActivityItem {
  id: string;
  title: string;
  details?: string;
  source_name: string;
  level: 10 | 20 | 30;
  created_at: string;
  has_target: boolean;
  destination?: Destination;
}
interface ActivityPage {
  items: ActivityItem[];
  next_before_id?: string;
}

function targetLink(target: Destination, project: string) {
  const [type, id] = target.ref.split("/");
  switch (type) {
    case "projects":
      return { to: `/projects/${id}`, label: "查看项目" };
    case "agent-sessions":
      return {
        to:
          target.session_type === "service"
            ? `/admin/agents/${target.parent_id}/debug/${id}`
            : `/chats/${id}`,
        label: "查看会话",
      };
    case "job-runs":
      return {
        to: `/projects/${project}/jobs/${target.parent_id}/runs/${id}`,
        label: "查看运行记录",
      };
  }
}

export function ProjectActivities({ projectId }: { projectId: string }) {
  const [level, setLevel] = useState(10);
  const { settings } = useAuth();
  const feed = useInfiniteQuery({
    queryKey: ["project-activities", projectId, level],
    initialPageParam: "",
    queryFn: ({ pageParam, signal }) =>
      request<ActivityPage>(
        `/projects/${projectId}/activities?min_level=${level}${pageParam ? "&before_id=" + pageParam : ""}`,
        { signal },
      ),
    getNextPageParam: (last) => last.data.next_before_id || undefined,
  });
  const rows = feed.data?.pages.flatMap((page) => page.data.items) ?? [];
  return (
    <section>
      <PageHeader title="最近动态" variant="divided" />
      <label className="my-4 flex items-center gap-2 text-sm text-muted">
        关注程度
        <select
          className="rounded border border-border-subtle bg-surface px-2 py-1"
          value={level}
          onChange={(e) => setLevel(Number(e.target.value))}
        >
          <option value={10}>全部</option>
          <option value={20}>常规及以上</option>
          <option value={30}>仅重要</option>
        </select>
      </label>
      <AsyncBoundary
        loading={feed.isPending}
        error={feed.error}
        onRetry={() => void feed.refetch()}
        empty={!rows.length}
        emptyIcon={Activity}
        emptyTitle={level === 10 ? "暂无项目动态" : "暂无符合条件的动态"}
      >
        <ul className="divide-y divide-border-subtle">
          {rows.map((row) => {
            const link =
              row.destination && targetLink(row.destination, projectId);
            return (
              <li key={row.id} className="flex items-start gap-3 py-4">
                <Bot aria-hidden className="mt-1 size-5 shrink-0 text-muted" />
                <div className="min-w-0 grow">
                  <div className="flex flex-wrap items-center gap-2">
                    <h3 className="break-words font-medium">{row.title}</h3>
                    {row.level === 30 && (
                      <StatusBadge tone="warning">重要</StatusBadge>
                    )}
                    {row.level === 10 && <StatusBadge>低关注</StatusBadge>}
                  </div>
                  <div className="mt-1 flex flex-wrap items-center gap-3 text-xs text-muted">
                    <span>{row.source_name}</span>
                    <time dateTime={row.created_at}>
                      {formatDate(row.created_at, settings.timezone)}
                    </time>
                    {link ? (
                      <Link className="link" to={link.to}>
                        {link.label}
                      </Link>
                    ) : (
                      row.has_target && <span>目标不可用</span>
                    )}
                  </div>
                  {row.details && (
                    <details className="mt-2 text-sm">
                      <summary className="cursor-pointer text-muted">
                        详情
                      </summary>
                      <MarkdownView
                        source={row.details}
                        navigation={false}
                        compact
                      />
                    </details>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
        {feed.hasNextPage && (
          <Button
            variant="outline"
            pending={feed.isFetchingNextPage}
            onClick={() => void feed.fetchNextPage()}
          >
            加载更多
          </Button>
        )}
      </AsyncBoundary>
    </section>
  );
}
