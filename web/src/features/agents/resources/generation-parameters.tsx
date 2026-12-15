import { Button } from "@/components/button";
import { Field, Input, Select, Textarea } from "@/components/fields";
import { parseParameterObject } from "@/features/models/model-parameters";
import type { JsonObject, ModelDefinition } from "@/types/models";

const numericFields = [
  ["temperature", "Temperature", 0, 2],
  ["top_p", "Top P", 0, 1],
  ["max_output_tokens", "单次最大输出（Token）", 1, 2000000],
] as const;

export function generationDraft(
  values: JsonObject,
  windowLimit?: number | null,
) {
  const format = values.response_format as JsonObject | undefined;
  return {
    windowLimit: String(windowLimit ?? ""),
    temperature: String(values.temperature ?? ""),
    top_p: String(values.top_p ?? ""),
    max_output_tokens: String(values.max_output_tokens ?? ""),
    stop: (values.stop ?? []) as string[],
    format: String(format?.type ?? "text"),
    schema: format?.schema ? JSON.stringify(format.schema, null, 2) : "",
  };
}

type GenerationDraft = ReturnType<typeof generationDraft>;

export function generationParameters(
  draft: GenerationDraft,
  modelLimit?: number,
) {
  const parameters: JsonObject = {};
  if (draft.format === "json_schema") {
    try {
      parameters.response_format = {
        type: "json_schema",
        schema: parseParameterObject(draft.schema),
      };
    } catch {
      throw new Error("请在 JSON Schema 中输入有效的 JSON 对象");
    }
  } else if (draft.format === "json_object") {
    parameters.response_format = { type: "json_object" };
  }
  for (const [key, label, min, max] of numericFields) {
    const raw = draft[key].trim();
    if (!raw) continue;
    const value = Number(raw);
    const upper = key === "max_output_tokens" ? (modelLimit ?? max) : max;
    if (
      !Number.isFinite(value) ||
      value < min ||
      value > upper ||
      (key === "max_output_tokens" && !Number.isInteger(value))
    ) {
      throw new Error(
        label +
          " 必须在 " +
          min +
          " 至 " +
          upper +
          " 之间" +
          (key === "max_output_tokens" ? "，且为整数" : ""),
      );
    }
    parameters[key] = value;
  }
  if (draft.stop.length) {
    if (
      draft.stop.length > 4 ||
      draft.stop.some(
        (value) =>
          !value.length || new TextEncoder().encode(value).length > 128,
      )
    ) {
      throw new Error("最多可设置 4 个停止词，每个停止词须为 1 至 128 字节");
    }
    parameters.stop = draft.stop;
  }
  return parameters;
}

type ModelLimits = Pick<
  ModelDefinition,
  "context_window" | "max_output_tokens"
>;

function contextBudget(draft: GenerationDraft, model: ModelLimits) {
  const raw = draft.windowLimit.trim();
  const window = raw ? Number(raw) : model.context_window;
  const output = Number(
    draft.max_output_tokens.trim() || model.max_output_tokens,
  );
  if (!Number.isInteger(window) || window < 1 || window > model.context_window)
    return { error: "助手上下文窗口必须为正整数，且不能超过模型上限。" };
  if (
    !Number.isInteger(output) ||
    output < 1 ||
    output > model.max_output_tokens
  )
    return { error: "单次最大输出必须为正整数，且不能超过模型的最大输出。" };
  if (output >= window)
    return {
      error: "单次最大输出必须小于助手上下文窗口，请调低输出或增大窗口。",
    };
  // Preview the same integer token budgets as agentcore.ResolveContextBudget.
  const input = window - output;
  const headroom = Math.min(65536, Math.floor(input / 10));
  return {
    limit: raw ? window : null,
    threshold: Math.min(Math.floor((window * 80) / 100), input - headroom),
  };
}

export function bindingParameters(draft: GenerationDraft, model?: ModelLimits) {
  if (!model) throw new Error("请等待模型配置加载完成。");
  const generation_parameters = generationParameters(
    draft,
    model.max_output_tokens,
  );
  const budget = contextBudget(draft, model);
  if ("error" in budget) throw new Error(budget.error);
  return { context_window_limit: budget.limit, generation_parameters };
}

export function GenerationFields({
  draft,
  model,
  structuredOutput,
  readOnly,
  onChange,
}: {
  draft: GenerationDraft;
  model?: ModelLimits;
  structuredOutput: boolean;
  readOnly: boolean;
  onChange: (value: GenerationDraft) => void;
}) {
  const budget = model && contextBudget(draft, model);
  return (
    <div className="space-y-4">
      <h4 className="text-sm font-medium">上下文与输出限制</h4>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="助手上下文窗口（Token）">
          <Input
            value={draft.windowLimit}
            readOnly={readOnly}
            inputMode="numeric"
            placeholder={String(model?.context_window ?? "模型上限")}
            onChange={(e) =>
              onChange({ ...draft, windowLimit: e.target.value })
            }
          />
        </Field>
        <Field label="单次最大输出（Token）">
          <Input
            value={draft.max_output_tokens}
            readOnly={readOnly}
            inputMode="numeric"
            placeholder={String(model?.max_output_tokens ?? "模型上限")}
            onChange={(e) =>
              onChange({ ...draft, max_output_tokens: e.target.value })
            }
          />
        </Field>
      </div>
      <div className="space-y-1 text-xs text-muted">
        <p>
          输入和预留输出共用此窗口。留空沿用模型上限
          {model && `（${model.context_window.toLocaleString()} Token）`}。
        </p>
        {budget &&
          ("error" in budget ? (
            <p className="text-danger">{budget.error}</p>
          ) : (
            <p>预计自动压缩阈值 {budget.threshold.toLocaleString()} Token</p>
          ))}
      </div>
      <h4 className="text-sm font-medium">生成参数</h4>
      <div className="grid gap-4 sm:grid-cols-2">
        {numericFields
          .filter(([key]) => key !== "max_output_tokens")
          .map(([key, label]) => (
            <Field key={key} label={label}>
              <Input
                value={draft[key]}
                readOnly={readOnly}
                inputMode="decimal"
                placeholder="提供商默认"
                onChange={(e) => onChange({ ...draft, [key]: e.target.value })}
              />
            </Field>
          ))}
      </div>
      {(structuredOutput || draft.format !== "text") && (
        <Field label="回复格式">
          <Select
            value={draft.format}
            disabled={readOnly}
            onValueChange={(format) => onChange({ ...draft, format })}
          >
            <option value="text">文本</option>
            <option value="json_object" disabled={!structuredOutput}>
              JSON 对象
            </option>
            <option value="json_schema" disabled={!structuredOutput}>
              JSON Schema
            </option>
          </Select>
        </Field>
      )}
      {draft.format === "json_schema" && (
        <Field label="JSON Schema" required>
          <Textarea
            rows={6}
            className="font-mono"
            value={draft.schema}
            readOnly={readOnly || !structuredOutput}
            onChange={(event) =>
              onChange({ ...draft, schema: event.target.value })
            }
          />
        </Field>
      )}
      {draft.stop.map((value, index) => (
        <div className="flex items-end gap-3" key={index}>
          <Field label={"停止词 " + (index + 1)} className="flex-1">
            <Textarea
              rows={2}
              value={value}
              readOnly={readOnly}
              onChange={(e) =>
                onChange({
                  ...draft,
                  stop: draft.stop.map((word, i) =>
                    i === index ? e.target.value : word,
                  ),
                })
              }
            />
          </Field>
          {!readOnly && (
            <Button
              variant="ghost"
              aria-label={"移除停止词 " + (index + 1)}
              onClick={() =>
                onChange({
                  ...draft,
                  stop: draft.stop.filter((_, i) => i !== index),
                })
              }
            >
              移除
            </Button>
          )}
        </div>
      ))}
      {!readOnly && draft.stop.length < 4 && (
        <Button
          variant="outline"
          size="sm"
          onClick={() => onChange({ ...draft, stop: [...draft.stop, ""] })}
        >
          添加停止词
        </Button>
      )}
    </div>
  );
}
