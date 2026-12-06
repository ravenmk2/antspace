import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { ApiError, request } from "@/api/client";
import { resourceCodeSchema } from "@/domain/validation";
import { Button } from "@/components/button";
import { AsyncBoundary, ErrorNotice } from "@/components/feedback";
import { Field, Input, StandaloneSelect } from "@/components/fields";
import {
  ConfirmDialog,
  Drawer,
  OverlayCancelButton,
} from "@/components/overlays";
import { OverlayPresence } from "@/components/overlay-presence";
import { useApiQuery } from "@/hooks/use-api";
import { useFormErrors, useSubmission } from "@/hooks/use-form";
import { useUnsaved } from "@/hooks/use-unsaved";
import type {
  ProjectLabel,
  ProjectLabelDefinition,
} from "@/types/integrations";

const objectTypes = [{ value: "project_repository", name: "项目仓库" }];
function typeName(value: string) {
  return objectTypes.find((type) => type.value === value)?.name ?? value;
}

type LabelList = {
  items: ProjectLabelDefinition[];
  mutation_version: string;
};
export function useProjectLabels(projectId: string, objectType = "") {
  return useApiQuery<LabelList>(
    ["project-labels", projectId, objectType],
    `/projects/${projectId}/labels${objectType ? "?object_type=" + objectType : ""}`,
  );
}
export function ProjectLabelBadges({
  labels = [],
}: {
  labels?: ProjectLabel[];
}) {
  return (
    <span className="flex flex-wrap gap-1.5">
      {labels.map((label) => (
        <span
          key={label.id}
          title={label.code}
          className="inline-flex max-w-full items-center gap-1.5 rounded-md border border-border-subtle bg-surface-subtle px-2 py-1 text-xs text-foreground"
        >
          <span
            aria-hidden
            className="size-2 shrink-0 rounded-full"
            style={{ backgroundColor: label.color }}
          />
          <span className="break-all">{label.name}</span>
        </span>
      ))}
    </span>
  );
}
export function labelNeedsReload(error: unknown) {
  return (
    error instanceof ApiError &&
    (error.uncertain ||
      ["VERSION_CONFLICT", "PRECONDITION_REQUIRED"].includes(error.code))
  );
}

export function ProjectLabelManager({
  projectId,
  onClose,
  onSaved,
}: {
  projectId: string;
  onClose: () => void;
  onSaved?: () => Promise<void>;
}) {
  const client = useQueryClient();
  const query = useProjectLabels(projectId);
  const [edit, setEdit] = useState<ProjectLabelDefinition | "new" | null>(null);
  const [remove, setRemove] = useState<
    (ProjectLabelDefinition & { version: string }) | null
  >(null);
  const submission = useSubmission();
  async function refresh() {
    await Promise.all(
      ["project-labels", "repository", "repositories"].map((key) =>
        client.invalidateQueries({ queryKey: [key, projectId] }),
      ),
    );
    await onSaved?.();
  }
  async function deleteLabel() {
    if (!remove || !query.data || submission.pending || submission.uncertain)
      return;
    const ok = await submission.run(async () => {
      await request(`/projects/${projectId}/labels/${remove.id}`, {
        method: "DELETE",
        etag: remove.version,
      });
    });
    if (ok) {
      setRemove(null);
      await refresh();
    }
  }
  return (
    <>
      <Drawer
        open
        wide
        title="管理项目标签"
        description="标签在当前项目内共享，编码供程序读取。"
        onClose={onClose}
        footer={<OverlayCancelButton>关闭</OverlayCancelButton>}
      >
        <Button onClick={() => setEdit("new")} disabled={!query.data}>
          新建标签
        </Button>
        <AsyncBoundary
          loading={query.isPending}
          error={query.error}
          onRetry={() => void query.refetch()}
        >
          <ul className="mt-4 divide-y divide-border-subtle">
            {query.data?.data.items.map((label) => (
              <li
                key={label.id}
                className="flex items-center justify-between gap-4 py-3"
              >
                <div className="min-w-0">
                  <ProjectLabelBadges labels={[label]} />
                  <p className="mt-1 break-all text-xs text-muted">
                    {label.code} ·{" "}
                    {label.target_mode === "all"
                      ? "全部对象类型"
                      : label.target_types.map(typeName).join("、")}{" "}
                    · {label.object_count} 个对象
                  </p>
                </div>
                <div className="flex shrink-0 gap-2">
                  <Button
                    size="sm"
                    variant="outline"
                    aria-label={`编辑标签 ${label.name}`}
                    onClick={() => setEdit(label)}
                  >
                    编辑
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    aria-label={`删除标签 ${label.name}`}
                    onClick={() => {
                      submission.setError(null);
                      setRemove({
                        ...label,
                        version: query.data!.data.mutation_version,
                      });
                    }}
                  >
                    删除
                  </Button>
                </div>
              </li>
            ))}
          </ul>
          {query.data?.data.items.length === 0 && (
            <p className="py-6 text-sm text-muted">暂无项目标签。</p>
          )}
        </AsyncBoundary>
      </Drawer>
      <OverlayPresence>
        {edit && (
          <ProjectLabelEditor
            projectId={projectId}
            label={edit === "new" ? null : edit}
            version={query.data?.data.mutation_version ?? ""}
            onClose={() => setEdit(null)}
            onSaved={refresh}
          />
        )}
      </OverlayPresence>
      <ConfirmDialog
        open={!!remove}
        danger
        title="删除项目标签"
        description={remove?.name}
        pending={submission.pending}
        confirmDisabled={labelNeedsReload(submission.error)}
        onClose={() => setRemove(null)}
        onConfirm={() => void deleteLabel()}
        confirmLabel="删除标签"
      >
        <p>将从 {remove?.object_count ?? 0} 个对象移除此标签。</p>
        <ErrorNotice error={submission.error} />
        {labelNeedsReload(submission.error) && (
          <Button
            variant="outline"
            onClick={async () => {
              const result = await query.refetch();
              if (!result.error) {
                setRemove(null);
                submission.setError(null);
              }
            }}
          >
            重新加载并核实
          </Button>
        )}
      </ConfirmDialog>
    </>
  );
}

function ProjectLabelEditor({
  projectId,
  label,
  version,
  onClose,
  onSaved,
}: {
  projectId: string;
  label: ProjectLabelDefinition | null;
  version: string;
  onClose: () => void;
  onSaved: () => Promise<void>;
}) {
  const [code, setCode] = useState(label?.code ?? "");
  const [name, setName] = useState(label?.name ?? "");
  const [color, setColor] = useState(label?.color ?? "#3B82F6");
  const [mode, setMode] = useState(label?.target_mode ?? "");
  const [types, setTypes] = useState<string[]>(label?.target_types ?? []);
  const [etag, setEtag] = useState(version);
  const [reloading, setReloading] = useState(false);
  const form = useFormErrors();
  const submission = useSubmission();
  const dirty =
    mode !== (label?.target_mode ?? "") ||
    (mode === "selected" &&
      types.join(",") !== (label?.target_types ?? []).join(",")) ||
    code !== (label?.code ?? "") ||
    name !== (label?.name ?? "") ||
    color !== (label?.color ?? "#3B82F6");
  const release = useUnsaved(dirty, submission.pending);
  async function save() {
    if (submission.pending || labelNeedsReload(submission.error)) return;
    if (
      !form.validate({
        target_mode: mode ? "" : "请选择适用范围",
        target_types:
          mode !== "selected" || types.length ? "" : "请至少选择一种对象类型",
        code: resourceCodeSchema.safeParse(code).success
          ? ""
          : "1–64 位小写字母、数字、_ 或 -，以字母或数字开头",
        name:
          name.trim() && [...name.trim()].length <= 100
            ? ""
            : "请输入 1–100 字符的名称",
        color: /^#[0-9a-fA-F]{6}$/.test(color) ? "" : "请输入 #RRGGBB 颜色",
      })
    )
      return;
    const ok = await submission.run(
      async () => {
        await request(
          `/projects/${projectId}/labels${label ? `/${label.id}` : ""}`,
          {
            method: label ? "PATCH" : "POST",
            etag,
            body: {
              ...(label ? {} : { code }),
              name,
              color,
              target_mode: mode,
              target_types: mode === "selected" ? types : [],
            },
          },
        );
      },
      (error) => {
        if (error instanceof ApiError && error.code === "LABEL_SCOPE_IN_USE") {
          const counts = error.details.map(
            (d) =>
              typeName(String(d.context?.object_type)) +
              " " +
              d.context?.count +
              " 个",
          );
          form.setError("请先解除超出适用范围的绑定：" + counts.join("、"));
        } else
          form.show(error, [
            "code",
            "name",
            "color",
            "target_mode",
            "target_types",
          ]);
      },
    );
    if (ok) {
      release();
      onClose();
      await onSaved();
    }
  }
  async function reload() {
    setReloading(true);
    try {
      const current = await request<LabelList>(`/projects/${projectId}/labels`);
      setEtag(current.data.mutation_version);
      submission.setError(null);
      form.clear();
      if (label) {
        const fresh = current.data.items.find((item) => item.id === label.id);
        if (!fresh) {
          release();
          onClose();
        } else {
          setMode(fresh.target_mode);
          setTypes(fresh.target_types);
          setName(fresh.name);
          setColor(fresh.color);
        }
      }
    } catch (error) {
      submission.setError(error);
    } finally {
      setReloading(false);
    }
  }
  return (
    <Drawer
      open
      title={label ? "编辑项目标签" : "新建项目标签"}
      onClose={onClose}
      dirty={dirty}
      pending={submission.pending || reloading}
      footer={
        <>
          <OverlayCancelButton />
          <Button
            type="submit"
            form="repository-label-form"
            disabled={
              submission.pending ||
              reloading ||
              labelNeedsReload(submission.error)
            }
          >
            保存
          </Button>
        </>
      }
    >
      <form
        id="repository-label-form"
        ref={form.formRef}
        className="grid gap-5"
        onSubmit={(event) => {
          event.preventDefault();
          void save();
        }}
      >
        <Field
          label="编码"
          error={form.fields.code}
          hint="创建后不可修改，用于程序识别标签。"
        >
          <Input
            name="code"
            value={code}
            readOnly={!!label}
            maxLength={64}
            onChange={(event) => setCode(event.target.value)}
          />
        </Field>
        <Field label="名称" error={form.fields.name}>
          <Input
            name="name"
            value={name}
            maxLength={100}
            onChange={(event) => setName(event.target.value)}
          />
        </Field>
        <Field label="适用范围" error={form.fields.target_mode}>
          <StandaloneSelect
            name="target_mode"
            value={mode}
            onValueChange={setMode}
            aria-label="适用范围"
          >
            <option value="">请选择适用范围</option>
            <option value="all">全部对象类型（含后续接入的类型）</option>
            <option value="selected">指定对象类型</option>
          </StandaloneSelect>
        </Field>
        {mode === "selected" && (
          <fieldset className="grid gap-2">
            <legend>适用对象类型</legend>
            {objectTypes.map((type) => (
              <label key={type.value} className="flex items-center gap-2">
                <input
                  type="checkbox"
                  name="target_types"
                  checked={types.includes(type.value)}
                  onChange={(e) =>
                    setTypes(
                      e.target.checked
                        ? [...types, type.value].sort()
                        : types.filter((k) => k !== type.value),
                    )
                  }
                />
                {type.name}
              </label>
            ))}
            {form.fields.target_types && (
              <p role="alert">{form.fields.target_types}</p>
            )}
          </fieldset>
        )}
        <Field label="颜色" error={form.fields.color}>
          <Input
            name="color"
            value={color}
            maxLength={7}
            onChange={(event) => setColor(event.target.value)}
          />
        </Field>
        <div
          className="flex flex-wrap gap-2"
          role="group"
          aria-label="预设颜色"
        >
          {[
            "#3B82F6",
            "#10B981",
            "#F59E0B",
            "#EF4444",
            "#8B5CF6",
            "#64748B",
          ].map((value) => (
            <button
              key={value}
              type="button"
              aria-label={`选择颜色 ${value}`}
              aria-pressed={color.toUpperCase() === value}
              className="size-8 rounded-md border-2 border-border aria-pressed:outline-2 aria-pressed:outline-offset-2 aria-pressed:outline-primary focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-primary"
              style={{ backgroundColor: value }}
              onClick={() => setColor(value)}
            />
          ))}
        </div>
        <ProjectLabelBadges
          labels={[
            {
              id: "preview",
              code,
              name: name || "标签预览",
              color: /^#[0-9a-fA-F]{6}$/.test(color) ? color : "#64748B",
            },
          ]}
        />
        <ErrorNotice error={form.error || submission.error} />
        {labelNeedsReload(submission.error) && (
          <Button variant="outline" onClick={() => void reload()}>
            重新加载并核实当前标签定义
          </Button>
        )}
      </form>
    </Drawer>
  );
}
