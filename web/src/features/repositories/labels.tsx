import { useState } from "react";
import { request } from "@/api/client";
import { Button } from "@/components/button";
import { AsyncBoundary, ErrorNotice } from "@/components/feedback";
import { StandaloneInput, StandaloneSelect } from "@/components/fields";
import { Drawer, OverlayCancelButton } from "@/components/overlays";
import { useApiQuery } from "@/hooks/use-api";
import { useSubmission } from "@/hooks/use-form";
import { useUnsaved } from "@/hooks/use-unsaved";
import type { ProjectRepository } from "@/types/integrations";
import {
  ProjectLabelBadges,
  labelNeedsReload,
  useProjectLabels,
} from "@/features/collaboration/project-labels";
export function RepositoryLabelFilter({
  projectId,
  value,
  onChange,
}: {
  projectId: string;
  value: string;
  onChange: (code: string) => void;
}) {
  const query = useProjectLabels(projectId, "project_repository");
  return (
    <div>
      <StandaloneSelect
        className="w-50"
        aria-label="标签筛选"
        value={value}
        onValueChange={onChange}
      >
        <option value="">全部标签</option>
        {query.data?.data.items.map((label) => (
          <option key={label.id} value={label.code}>
            {label.name} · {label.code}
          </option>
        ))}
      </StandaloneSelect>
      {query.error && (
        <Button
          size="sm"
          variant="outline"
          onClick={() => void query.refetch()}
        >
          重新加载标签
        </Button>
      )}
    </div>
  );
}
export function RepositoryLabelPicker({
  projectId,
  repository,
  onClose,
  onSaved,
}: {
  projectId: string;
  repository: ProjectRepository;
  onClose: () => void;
  onSaved: () => Promise<void>;
}) {
  const labels = useProjectLabels(projectId, "project_repository");
  const detail = useApiQuery<ProjectRepository>(
    ["repository", projectId, repository.id],
    `/projects/${projectId}/repositories/${repository.id}`,
  );
  const [draft, setDraft] = useState<{
    ids: string[];
    original: string[];
    etag: string;
  } | null>(null);
  const [search, setSearch] = useState("");
  const [reloading, setReloading] = useState(false);
  const submission = useSubmission();
  const current = detail.data?.data;
  const original =
    draft?.original ?? (current?.labels ?? []).map((item) => item.id);
  const selected = draft?.ids ?? original;
  const dirty =
    [...selected].sort().join(",") !== [...original].sort().join(",");
  const release = useUnsaved(dirty, submission.pending);
  async function save() {
    if (!current || submission.pending || labelNeedsReload(submission.error))
      return;
    const ok = await submission.run(async () => {
      await request(
        `/projects/${projectId}/repositories/${repository.id}/labels`,
        {
          method: "PUT",
          etag: draft?.etag || detail.data?.etag || current.etag,
          body: { label_ids: selected },
        },
      );
    });
    if (ok) {
      release();
      onClose();
      await onSaved();
    }
  }
  async function reload() {
    setReloading(true);
    try {
      const [a, b] = await Promise.all([detail.refetch(), labels.refetch()]);
      if (!a.error && !b.error) {
        setDraft(null);
        submission.setError(null);
      }
    } finally {
      setReloading(false);
    }
  }
  return (
    <Drawer
      open
      title="设置仓库标签"
      description={repository.full_path}
      onClose={onClose}
      dirty={dirty}
      pending={submission.pending || reloading}
      footer={
        <>
          <OverlayCancelButton />
          <Button
            disabled={
              !current ||
              !labels.data ||
              !!detail.error ||
              !!labels.error ||
              submission.pending ||
              reloading ||
              labelNeedsReload(submission.error)
            }
            onClick={() => void save()}
          >
            保存
          </Button>
        </>
      }
    >
      <AsyncBoundary
        loading={detail.isPending || labels.isPending}
        error={detail.error || labels.error}
        onRetry={() => void reload()}
      >
        <StandaloneInput
          aria-label="搜索标签"
          placeholder="搜索名称或编码"
          value={search}
          onChange={(event) => setSearch(event.target.value)}
        />
        <div className="mt-4 grid gap-3">
          {labels.data?.data.items
            .filter((label) =>
              `${label.name} ${label.code}`
                .toLowerCase()
                .includes(search.toLowerCase()),
            )
            .map((label) => (
              <label
                key={label.id}
                className="flex items-center gap-3 rounded-md border border-border-subtle p-3"
              >
                <input
                  type="checkbox"
                  className="size-4 accent-primary"
                  checked={selected.includes(label.id)}
                  onChange={(event) =>
                    setDraft({
                      ids: event.target.checked
                        ? [...selected, label.id]
                        : selected.filter((id) => id !== label.id),
                      original,
                      etag: draft?.etag || detail.data?.etag || current!.etag,
                    })
                  }
                />
                <span className="min-w-0">
                  <ProjectLabelBadges labels={[label]} />
                  <span className="mt-1 block break-all text-xs text-muted">
                    {label.code}
                  </span>
                </span>
              </label>
            ))}
        </div>
        {labels.data?.data.items.length === 0 && (
          <p className="mt-4 text-sm text-muted">
            暂无标签，请先在“管理标签”中新建。
          </p>
        )}
        <p className="mt-4 text-xs text-muted">
          已选 {selected.length} 个标签；取消全部选择可清空。
        </p>
        <ErrorNotice error={submission.error} />
        {labelNeedsReload(submission.error) && (
          <Button variant="outline" onClick={() => void reload()}>
            重新加载并核实当前标签
          </Button>
        )}
      </AsyncBoundary>
    </Drawer>
  );
}
