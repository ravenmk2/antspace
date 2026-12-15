import { ConfigActions, SectionHeader } from "./section-actions";
import { useState } from "react";
import { useQueries } from "@tanstack/react-query";
import { request, type ApiResponse } from "@/api/client";
import { Button } from "@/components/button";
import { Field, Select } from "@/components/fields";
import {
  AsyncBoundary,
  ErrorNotice,
  Notice,
  StatusBadge,
} from "@/components/feedback";
import styles from "./management.module.css";
import { useApiQuery } from "@/hooks/use-api";
import type { ModelDefinition, ModelSummary } from "@/types/models";
import type { ModelBindingWrite, ModelBindings } from "@/types/agents";
import { agentAdminRoot, agentKeys } from "@/features/agents/data/agent-api";
import { useResourceSave } from "@/features/agents/resources/admin-shared";
import { ResourcePicker } from "./resource-picker";

import {
  GenerationFields,
  generationDraft,
  bindingParameters,
} from "@/features/agents/resources/generation-parameters";
type DraftBinding = Omit<
  ModelBindingWrite,
  "generation_parameters" | "context_window_limit"
> & {
  generation: ReturnType<typeof generationDraft>;
};
function draftFrom(data: ModelBindings) {
  return {
    items: data.items.map(
      ({
        generation_parameters,
        context_window_limit,
        ...item
      }): DraftBinding => ({
        ...item,
        generation: generationDraft(
          generation_parameters,
          context_window_limit,
        ),
      }),
    ),
    defaultModelId:
      data.items.find((item) => item.id === data.default_model_binding_id)
        ?.model_definition_id ?? "",
  };
}
export function AgentModelBindings({
  agentId,
  onSaved,
  readOnly = false,
}: {
  agentId: string;
  onSaved: () => void;
  readOnly?: boolean;
}) {
  const path = `${agentAdminRoot}/definitions/${agentId}/model-bindings`;
  const query = useApiQuery<ModelBindings>(
    [...agentKeys, agentId, "model-bindings"],
    path,
  );
  return (
    <AsyncBoundary
      loading={query.isPending}
      error={query.error}
      onRetry={() => query.refetch()}
    >
      {query.data && (
        <ModelBindingsForm
          key={`${agentId}:${readOnly ? query.data.etag : "edit"}`}
          initial={query.data}
          path={path}
          onSaved={onSaved}
          readOnly={readOnly}
        />
      )}
    </AsyncBoundary>
  );
}
function ModelBindingsForm({
  initial,
  path,
  onSaved,
  readOnly = false,
}: {
  initial: ApiResponse<ModelBindings>;
  path: string;
  onSaved: () => void;
  readOnly?: boolean;
}) {
  const [draft, setDraft] = useState(() => draftFrom(initial.data)),
    [baseline, setBaseline] = useState(() =>
      JSON.stringify(draftFrom(initial.data)),
    );
  const [picking, setPicking] = useState(false),
    [adding, setAdding] = useState(false),
    [error, setError] = useState<unknown>();
  const details = useQueries({
    queries: draft.items.map((item) => ({
      queryKey: [
        "model-management",
        "binding-detail",
        item.model_definition_id,
      ],
      queryFn: ({ signal }: { signal: AbortSignal }) =>
        request<ModelDefinition>(
          `/admin/models/definitions/${item.model_definition_id}`,
          { signal },
        ),
      retry: false,
    })),
  });
  const save = useResourceSave({
    enabled: !readOnly,
    path,
    method: "PUT",
    initial,
    dirty: JSON.stringify(draft) !== baseline,
    adopt: (data) => {
      const next = draftFrom(data);
      setDraft(next);
      setBaseline(JSON.stringify(next));
    },
    complete: onSaved,
  });
  const locked = save.pending || save.blocked || adding;
  function update(index: number, patch: Partial<DraftBinding>) {
    setDraft((current) => ({
      ...current,
      items: current.items.map((item, i) =>
        i === index ? { ...item, ...patch } : item,
      ),
    }));
  }
  async function choose(model: ModelSummary) {
    if (adding) return;
    setAdding(true);
    setError(undefined);
    try {
      const detail = await request<ModelDefinition>(
        `/admin/models/definitions/${model.id}`,
      );
      const options = detail.data.thinking_options.map((option) => option.key);
      setDraft((current) => ({
        defaultModelId: current.defaultModelId || model.id,
        items: [
          ...current.items,
          {
            model_definition_id: model.id,
            thinking_options: options,
            default_thinking: options[0] ?? "",
            generation: generationDraft({}),
          },
        ],
      }));
      setPicking(false);
    } catch (failure) {
      setError(failure);
    } finally {
      setAdding(false);
    }
  }
  function submit() {
    setError(undefined);
    try {
      const items = draft.items.map(({ generation, ...item }, index) => ({
        model_definition_id: item.model_definition_id,
        thinking_options: item.thinking_options,
        default_thinking: item.default_thinking,
        ...bindingParameters(generation, details[index].data?.data),
      }));
      const selected = items.find(
        (item) => item.model_definition_id === draft.defaultModelId,
      );
      if (!selected) throw new Error("请选择默认模型。");
      void save.save({
        items,
        default_model_id: selected.model_definition_id,
        default_thinking_option_key: selected.default_thinking,
      });
    } catch (failure) {
      setError(failure);
    }
  }
  return (
    <>
      <SectionHeader
        title="模型"
        editing={!readOnly}
        pending={save.pending}
        count={draft.items.length}
      >
        {!readOnly && (
          <Button
            variant="outline"
            disabled={locked || draft.items.length >= 32}
            onClick={() => setPicking(true)}
          >
            添加模型
          </Button>
        )}
      </SectionHeader>
      <div className={styles.body}>
        <div className={styles.stack}>
          <p className={styles.hint}>
            会话开始前可在白名单中选择；首次有效输入后锁定模型，思考档位可在后续轮次调整。
          </p>

          {save.recovery}
          <ErrorNotice error={error} />
          {!draft.items.length && (
            <Notice>尚未绑定模型。助手启用前需要一个有效的默认模型。</Notice>
          )}
          <div className="min-w-0">
            <fieldset disabled={locked} className="min-w-0 divide-y">
              {draft.items.map((item, index) => {
                const model = details[index].data?.data;
                return (
                  <section
                    key={item.model_definition_id}
                    className="space-y-4 py-4 first:pt-0"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-4">
                      <div>
                        <h3 className="break-words font-semibold">
                          {model?.name ?? `模型 ${item.model_definition_id}`}
                        </h3>
                        {model?.model_id && model.model_id !== model.name && (
                          <p className="mt-1 break-all text-xs text-muted">
                            {model.model_id}
                          </p>
                        )}
                      </div>
                      {readOnly ? (
                        draft.defaultModelId === item.model_definition_id && (
                          <StatusBadge tone="info">默认模型</StatusBadge>
                        )
                      ) : (
                        <div className="flex items-center gap-4">
                          <label className="flex items-center gap-2 text-sm">
                            <input
                              type="radio"
                              name="default_model"
                              checked={
                                draft.defaultModelId ===
                                item.model_definition_id
                              }
                              onChange={() =>
                                setDraft({
                                  ...draft,
                                  defaultModelId: item.model_definition_id,
                                })
                              }
                            />
                            默认模型
                          </label>
                          <Button
                            variant="ghost"
                            onClick={() =>
                              setDraft((current) => ({
                                items: current.items.filter(
                                  (_, i) => i !== index,
                                ),
                                defaultModelId:
                                  current.defaultModelId ===
                                  item.model_definition_id
                                    ? (current.items.find((_, i) => i !== index)
                                        ?.model_definition_id ?? "")
                                    : current.defaultModelId,
                              }))
                            }
                          >
                            移除
                          </Button>
                        </div>
                      )}
                    </div>
                    <AsyncBoundary
                      loading={details[index].isPending}
                      error={details[index].error}
                      onRetry={() => details[index].refetch()}
                    >
                      {model &&
                        model.thinking_options.length > 0 &&
                        (readOnly ? (
                          <dl className={styles.facts}>
                            <div>
                              <dt>允许的思考选项</dt>
                              <dd>
                                {item.thinking_options
                                  .map(
                                    (key) =>
                                      model.thinking_options.find(
                                        (option) => option.key === key,
                                      )?.label ?? key,
                                  )
                                  .join("、") || "未指定"}
                              </dd>
                            </div>
                            <div>
                              <dt>默认思考选项</dt>
                              <dd>
                                {model.thinking_options.find(
                                  (option) =>
                                    option.key === item.default_thinking,
                                )?.label ??
                                  (item.default_thinking || "未指定")}
                              </dd>
                            </div>
                          </dl>
                        ) : (
                          <div className={styles.facts}>
                            <div>
                              <p className="mb-2 text-xs font-medium">
                                允许的思考选项
                              </p>
                              <div className="flex flex-wrap gap-4">
                                {model.thinking_options.map((option) => (
                                  <label
                                    key={option.key}
                                    className="flex items-center gap-2 text-sm"
                                  >
                                    <input
                                      type="checkbox"
                                      checked={item.thinking_options.includes(
                                        option.key,
                                      )}
                                      onChange={(event) => {
                                        const next = event.target.checked
                                          ? [
                                              ...item.thinking_options,
                                              option.key,
                                            ]
                                          : item.thinking_options.filter(
                                              (key) => key !== option.key,
                                            );
                                        update(index, {
                                          thinking_options: next,
                                          default_thinking: next.includes(
                                            item.default_thinking,
                                          )
                                            ? item.default_thinking
                                            : (next[0] ?? ""),
                                        });
                                      }}
                                    />
                                    {option.label}
                                  </label>
                                ))}
                              </div>
                            </div>
                            {item.thinking_options.length > 0 && (
                              <Field label="默认思考选项">
                                <Select
                                  name={`thinking-${index}`}
                                  value={item.default_thinking}
                                  onValueChange={(value) =>
                                    update(index, { default_thinking: value })
                                  }
                                >
                                  {model.thinking_options
                                    .filter((option) =>
                                      item.thinking_options.includes(
                                        option.key,
                                      ),
                                    )
                                    .map((option) => (
                                      <option
                                        key={option.key}
                                        value={option.key}
                                      >
                                        {option.label}
                                      </option>
                                    ))}
                                </Select>
                              </Field>
                            )}
                          </div>
                        ))}
                    </AsyncBoundary>
                    {readOnly ? (
                      <GenerationSummary
                        draft={item.generation}
                        modelLimit={model?.max_output_tokens}
                        modelWindow={model?.context_window}
                      />
                    ) : (
                      <GenerationFields
                        draft={item.generation}
                        readOnly={false}
                        model={model}
                        structuredOutput={
                          model?.declared_capabilities.structured_output ===
                          "supported"
                        }
                        onChange={(generation) => update(index, { generation })}
                      />
                    )}
                  </section>
                );
              })}
            </fieldset>
          </div>
          {!readOnly && (
            <ConfigActions
              onCancel={() => setDraft(JSON.parse(baseline) as typeof draft)}
              dirty={JSON.stringify(draft) !== baseline}
              pending={save.pending || adding}
              blocked={save.blocked}
            >
              <Button
                pending={save.pending}
                disabled={locked || JSON.stringify(draft) === baseline}
                onClick={submit}
              >
                保存本分区
              </Button>
            </ConfigActions>
          )}
          {picking && (
            <ResourcePicker<ModelSummary>
              title="选择模型"
              path="/admin/models/definitions?enabled=true"
              identify={(item) => item.id}
              label={(item) => item.name}
              description={(item) => `${item.model_id} · ${item.protocol}`}
              disabled={(item) =>
                adding ||
                draft.items.some(
                  (current) => current.model_definition_id === item.id,
                )
              }
              onChoose={(item) => void choose(item)}
              onClose={() => {
                if (!adding) setPicking(false);
              }}
            />
          )}
        </div>
      </div>
    </>
  );
}

function GenerationSummary({
  draft,
  modelLimit,
  modelWindow,
}: {
  draft: DraftBinding["generation"];
  modelLimit?: number;
  modelWindow?: number;
}) {
  const format =
    draft.format === "json_schema"
      ? "JSON Schema"
      : draft.format === "json_object"
        ? "JSON 对象"
        : "文本";
  return (
    <details>
      <summary className="cursor-pointer text-sm font-medium">生成参数</summary>
      <dl className={`${styles.facts} mt-4`}>
        <div>
          <dt>Temperature</dt>
          <dd>{draft.temperature || "提供商默认"}</dd>
        </div>
        <div>
          <dt>Top P</dt>
          <dd>{draft.top_p || "提供商默认"}</dd>
        </div>
        <div>
          <dt>助手上下文窗口（Token）</dt>
          <dd>
            {draft.windowLimit ||
              (modelWindow
                ? `模型上限（${modelWindow.toLocaleString()}）`
                : "模型上限")}
          </dd>
        </div>
        <div>
          <dt>单次最大输出（Token）</dt>
          <dd>
            {draft.max_output_tokens ||
              (modelLimit
                ? `模型上限（${modelLimit.toLocaleString()}）`
                : "模型上限")}
          </dd>
        </div>
        <div>
          <dt>回复格式</dt>
          <dd>{format}</dd>
        </div>
        {draft.format === "json_schema" && (
          <div className="col-span-full">
            <dt>JSON Schema</dt>
            <dd className="font-mono text-xs whitespace-pre-wrap">
              {draft.schema}
            </dd>
          </div>
        )}
        {draft.stop.map((word, index) => (
          <div key={index}>
            <dt>停止词 {index + 1}</dt>
            <dd className="whitespace-pre-wrap">{word}</dd>
          </div>
        ))}
      </dl>
    </details>
  );
}
