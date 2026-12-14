import { ConfigActions } from "./section-actions";
import { useRef, useState } from "react";
import type { ApiResponse } from "@/api/client";
import { Button } from "@/components/button";
import { Field, Input } from "@/components/fields";
import styles from "./management.module.css";
import { Switch } from "@/components/ui/switch";
import type { AgentDefinition, RuntimePolicy } from "@/types/agents";
import { agentAdminRoot } from "@/features/agents/data/agent-api";
import { useResourceSave } from "@/features/agents/resources/admin-shared";
// The last value restores a finite budget when disabling unlimited mode.
// Parallelism is always finite.
const limitGroups: {
  title: string;
  description: string;
  fields: [keyof RuntimePolicy, string, number, number, number?][];
}[] = [
  {
    title: "累计用量",
    description: "主任务和每个子任务分别计量。无限制时仍会统计实际用量。",
    fields: [
      ["max_input_tokens", "输入 Token 预算", 1, 1_000_000_000, 10_000_000],
      ["max_output_tokens", "输出 Token 预算", 1, 10_000_000, 1_000_000],
      ["max_steps", "最大推理步数", 1, 1000, 100],
      ["max_model_calls", "模型调用上限", 1, 10_000, 200],
      ["max_tool_calls", "工具调用上限", 1, 10_000, 500],
      ["max_children", "累计子任务数量", 0, 100, 10],
      [
        "max_model_retries",
        "模型 API 自动重试次数",
        0,
        Number.MAX_SAFE_INTEGER,
        5,
      ],
    ],
  },
  {
    title: "并发限制",
    description: "达到上限后等待空位。并行工具数按单次运行的同一批工具计算。",
    fields: [
      ["max_parallel_children", "同时运行子任务数量", 1, 20],
      ["max_parallel_tools", "同时执行的工具数", 1, 20],
    ],
  },
  {
    title: "等待与截止",
    description:
      "主任务与子任务共用运行截止时间。运行到期时，等待中的交互也会结束。",
    fields: [
      ["run_timeout_seconds", "运行期限（秒）", 60, 86400, 3600],
      ["queue_timeout_seconds", "排队期限（秒）", 60, 86400, 1800],
      ["question_timeout_seconds", "问题等待期限（秒）", 5, 600, 120],
      ["approval_timeout_seconds", "审批期限（秒）", 15, 900, 180],
    ],
  },
];
export function AgentRuntimePolicy({
  initial,
  onSaved,
  readOnly = false,
}: {
  initial: ApiResponse<AgentDefinition>;
  onSaved: () => void;
  readOnly?: boolean;
}) {
  const [draft, setDraft] = useState(initial.data.runtime_policy),
    [baseline, setBaseline] = useState(initial.data.runtime_policy);
  const finite = useRef<Partial<RuntimePolicy>>({});
  const dirty = JSON.stringify(draft) !== JSON.stringify(baseline);
  const save = useResourceSave({
    enabled: !readOnly,
    path: `${agentAdminRoot}/definitions/${initial.data.id}`,
    initial,
    dirty,
    adopt: (value) => {
      setDraft(value.runtime_policy);
      setBaseline(value.runtime_policy);
      finite.current = {};
    },
    complete: onSaved,
  });
  return (
    <form
      className="space-y-6"
      onSubmit={(event) => {
        event.preventDefault();
        void save.save({ runtime_policy: draft });
      }}
    >
      {save.recovery}
      <p className={styles.hint}>
        修改对新运行生效，已入队的消息保留原排队期限。
      </p>
      <div className="space-y-6">
        {limitGroups.map((group) => (
          <fieldset
            key={group.title}
            disabled={save.pending || save.blocked}
            className={styles.budgetGroup}
          >
            <legend>{group.title}</legend>
            <p>{group.description}</p>
            <div className={readOnly ? undefined : styles.facts}>
              {group.fields
                .filter(
                  ([key]) =>
                    initial.data.agent_type !== "service" ||
                    (key !== "approval_timeout_seconds" &&
                      key !== "question_timeout_seconds"),
                )
                .map(([key, label, min, max, fallback]) => {
                  const retries = key === "max_model_retries";
                  const unlimited = fallback !== undefined && draft[key] === -1;
                  return readOnly ? (
                    <dl key={key} className={styles.budgetRow}>
                      <dt>{label}</dt>
                      <dd>
                        {unlimited ? "无限制" : draft[key].toLocaleString()}
                      </dd>
                    </dl>
                  ) : (
                    <Field
                      key={key}
                      label={label}
                      hint={
                        retries
                          ? "每步单独计数，设为 0 关闭重试。"
                          : key === "max_children"
                            ? "0–100，设为 0 禁止委派。完成后累计数量不减少。"
                            : `${min.toLocaleString()}–${max.toLocaleString()}`
                      }
                    >
                      <div className="flex items-center gap-3">
                        <Input
                          className="min-w-0 flex-1"
                          placeholder={unlimited ? "无限制" : undefined}
                          required
                          type="number"
                          min={min}
                          max={max}
                          step={1}
                          name={key}
                          disabled={unlimited}
                          value={
                            unlimited || Number.isNaN(draft[key])
                              ? ""
                              : draft[key]
                          }
                          onChange={(event) =>
                            setDraft({
                              ...draft,
                              [key]: event.target.valueAsNumber,
                            })
                          }
                        />
                        {fallback !== undefined && (
                          <div className="flex shrink-0 items-center gap-2 text-sm">
                            <Switch
                              aria-label={`${label}无限制`}
                              checked={unlimited}
                              disabled={save.pending || save.blocked}
                              onCheckedChange={(checked) => {
                                if (
                                  checked &&
                                  draft[key] >= min &&
                                  draft[key] <= max
                                )
                                  finite.current[key] = draft[key];
                                setDraft({
                                  ...draft,
                                  [key]: checked
                                    ? -1
                                    : (finite.current[key] ??
                                      (baseline[key] === -1
                                        ? fallback
                                        : baseline[key])),
                                });
                              }}
                            />
                            <span>无限制</span>
                          </div>
                        )}
                      </div>
                    </Field>
                  );
                })}
            </div>
          </fieldset>
        ))}
      </div>
      {!readOnly && (
        <ConfigActions
          onCancel={() => {
            finite.current = {};
            setDraft(baseline);
          }}
          dirty={dirty}
          pending={save.pending}
          blocked={save.blocked}
        >
          <Button
            type="submit"
            pending={save.pending}
            disabled={!dirty || save.blocked}
          >
            保存本分区
          </Button>
        </ConfigActions>
      )}
    </form>
  );
}
