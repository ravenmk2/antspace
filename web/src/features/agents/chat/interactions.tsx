import { useEffect, useId, useState } from "react";
import {
  ChevronLeft,
  ChevronRight,
  ChevronDown,
  ChevronUp,
  ArrowUp,
  ShieldCheck,
} from "lucide-react";
import { Button } from "@/components/button";
import { AsyncBoundary, Notice } from "@/components/feedback";
import { useApiQuery } from "@/hooks/use-api";
import { useUnsaved } from "@/hooks/use-unsaved";
import type { ApiResponse } from "@/api/client";
import type {
  AnswerReceipt,
  DecisionReceipt,
  Interaction,
  Question,
  QuestionAnswer,
} from "@/types/agents";
import { agentRoot } from "../data/agent-api";
import { useAgentCommand, useCommandResult } from "../data/agent-runtime";
import { recommendedLabel } from "./question-content";

const statusNames: Record<Interaction["status"], string> = {
  waiting: "等待回答",
  continued: "可补充回答",
  reply_queued: "回答已排队",
  answered: "已回答",
  cancelled: "已关闭",
  pending: "等待批准",
  approved_once: "已批准本次操作",
  rejected: "已拒绝",
  expired: "审批已过期",
  unavailable: "无法取得人工授权",
};
export function emptyAnswer(questions: Question[]): QuestionAnswer {
  return {
    answers: questions.map((question) => ({
      status: "answered" as const,
      question_id: question.id,
      option_ids: [],
      text: null,
    })),
  };
}
export function validAnswer(questions: Question[], answer: QuestionAnswer) {
  return questions.every((question) => {
    const value = answer.answers.find(
      (item) => item.question_id === question.id,
    );
    return (
      value &&
      (value.status === "skipped" ||
        (value.option_ids.length > 0 && Boolean(question.options?.length)) ||
        Boolean(value.text?.trim()))
    );
  });
}
export function QuestionFields({
  questions,
  answer,
  onChange,
  disabled = false,
  page,
}: {
  questions: Question[];
  answer: QuestionAnswer;
  onChange: (answer: QuestionAnswer) => void;
  disabled?: boolean;
  page?: number;
}) {
  const groupId = useId();
  function patch(
    id: string,
    values: Partial<QuestionAnswer["answers"][number]>,
  ) {
    onChange({
      answers: questions.map((question) => {
        const old = answer.answers.find(
          (value) => value.question_id === question.id,
        ) ?? {
          status: "answered" as const,
          question_id: question.id,
          option_ids: [],
          text: null,
        };
        return question.id === id
          ? { ...old, status: "answered", ...values }
          : old;
      }),
    });
  }
  return (
    <fieldset disabled={disabled} className="agent-question-form">
      {questions.map((question, index) => {
        if (page !== undefined && index !== page) return null;
        const value = answer.answers.find(
          (item) => item.question_id === question.id,
        );
        return (
          <section key={question.id} className="agent-question-fields">
            <h3 className="agent-question-prompt">
              {questions.length > 1 && `${index + 1}. `}
              {question.question}
              {question.multi_select && (
                <span className="agent-question-type">可多选</span>
              )}
            </h3>
            {(question.options ?? []).map((option, optionIndex) => (
              <label
                key={option.id}
                className="agent-question-option"
                data-selected={value?.option_ids.includes(option.id) ?? false}
              >
                <input
                  className="agent-question-choice"
                  type={question.multi_select ? "checkbox" : "radio"}
                  name={`${groupId}-${question.id}`}
                  value={option.id}
                  checked={value?.option_ids.includes(option.id) ?? false}
                  onChange={(event) =>
                    patch(question.id, {
                      option_ids: question.multi_select
                        ? event.target.checked
                          ? [...(value?.option_ids ?? []), option.id]
                          : (value?.option_ids ?? []).filter(
                              (id) => id !== option.id,
                            )
                        : [option.id],
                    })
                  }
                />
                {!question.multi_select && (
                  <span className="agent-question-number" aria-hidden>
                    {optionIndex + 1}
                  </span>
                )}
                <span className="agent-question-option-copy">
                  <span className="agent-question-option-label">
                    {recommendedLabel(option.label).text}
                    {recommendedLabel(option.label, option.recommended)
                      .recommended && (
                      <span className="agent-question-recommended">推荐</span>
                    )}
                  </span>
                  {option.description && (
                    <span className="agent-question-description">
                      {option.description}
                    </span>
                  )}
                </span>
              </label>
            ))}
            <button
              type="button"
              onClick={() =>
                patch(question.id, {
                  status: "skipped",
                  option_ids: [],
                  text: null,
                })
              }
              aria-pressed={value?.status === "skipped"}
            >
              {value?.status === "skipped" ? "已跳过此题" : "跳过此题"}
            </button>
            {!question.options?.length && (
              <textarea
                className="agent-question-answer"
                aria-label="你的回答"
                placeholder="写下你的回答…"
                rows={3}
                maxLength={4000}
                value={value?.text ?? ""}
                onChange={(event) =>
                  patch(question.id, {
                    text: event.target.value || null,
                  })
                }
              />
            )}
            {Boolean(question.options?.length) && (
              <div className="agent-question-custom-row">
                <span className="agent-question-custom-marker" aria-hidden>
                  ＋
                </span>
                <textarea
                  className="agent-question-answer agent-question-custom"
                  aria-label="补充说明"
                  placeholder="其他想法或补充说明（可选）"
                  rows={1}
                  maxLength={4000}
                  value={value?.text ?? ""}
                  onChange={(event) =>
                    patch(question.id, {
                      text: event.target.value || null,
                    })
                  }
                />
              </div>
            )}
          </section>
        );
      })}
    </fieldset>
  );
}
export function InteractionCard({
  id,
  sessionId,
  status,
  canAnswer,
  canApprove,
  archived,
  onChanged,
}: {
  id: string;
  sessionId: string;
  status: string;
  canAnswer: boolean;
  canApprove: boolean;
  archived: boolean;
  onChanged: () => void;
}) {
  const query = useApiQuery<Interaction>(
    ["agent-session", sessionId, "interaction", id, status],
    `${agentRoot}/interactions/${id}`,
    {
      placeholderData: (previous) =>
        previous?.data.id === id ? previous : undefined,
    },
  );
  return (
    <section id={`interaction-${id}`} className="agent-interaction-card">
      <AsyncBoundary
        loading={query.isPending}
        error={query.error}
        onRetry={() => query.refetch()}
      >
        {query.data && (
          <InteractionEditor
            key={id}
            initial={query.data}
            sessionId={sessionId}
            canAnswer={canAnswer && !archived && !query.isPlaceholderData}
            canApprove={canApprove && !archived && !query.isPlaceholderData}
            onChanged={() => {
              void query.refetch();
              onChanged();
            }}
          />
        )}
      </AsyncBoundary>
    </section>
  );
}
function InteractionEditor({
  initial,
  sessionId,
  canAnswer,
  canApprove,
  onChanged,
}: {
  initial: ApiResponse<Interaction>;
  sessionId: string;
  canAnswer: boolean;
  canApprove: boolean;
  onChanged: () => void;
}) {
  const interaction = initial.data;
  const [page, setPage] = useState(0);
  const [minimized, setMinimized] = useState(false);
  const [answer, setAnswer] = useState<QuestionAnswer>(() =>
      interaction.kind === "question"
        ? emptyAnswer(interaction.questions)
        : { answers: [] },
    ),
    [notice, setNotice] = useState(""),
    [now, setNow] = useState(Date.now());
  const action = useAgentCommand<AnswerReceipt | DecisionReceipt>(
    `session:${sessionId}:interaction:${interaction.id}`,
  );
  const editable =
    interaction.kind === "question"
      ? canAnswer && ["waiting", "continued"].includes(interaction.status)
      : canApprove &&
        interaction.status === "pending" &&
        (!interaction.expires_at ||
          now < new Date(interaction.expires_at).getTime());
  useUnsaved(
    editable &&
      answer.answers.some((item) => item.option_ids.length || item.text),
    action.pending || action.uncertain,
  );
  useEffect(() => {
    if (!editable || !interaction.expires_at) return;
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [editable, interaction.expires_at]);
  useCommandResult(action.state, (result) => {
    setAnswer(
      interaction.kind === "question"
        ? emptyAnswer(interaction.questions)
        : { answers: [] },
    );
    setNotice(
      "delivery" in result
        ? result.delivery === "tool_result"
          ? "回答已提交，继续当前对话。"
          : result.queue_paused
            ? "补充回答已加入暂停队列，恢复队列后处理。"
            : "补充回答已排队。"
        : "决定已受理，实际执行仍会检查当前权限。",
    );
    action.command.reset();
    onChanged();
  });
  function submit(
    body: QuestionAnswer | { decision: "approve_once" | "reject" },
  ) {
    if (!editable) return;
    void action.command.run({
      domain: agentRoot,
      path: `/interactions/${interaction.id}/${interaction.kind === "question" ? "answers" : "decisions"}`,
      command:
        interaction.kind === "question"
          ? "interaction.answer"
          : "interaction.decide",
      scope: `interaction:${interaction.id}`,
      options: { method: "POST", etag: initial.etag, body },
    });
  }
  return (
    <div data-kind={interaction.kind} data-minimized={minimized}>
      <div className="agent-interaction-heading">
        {interaction.kind === "question" ? (
          <span className="agent-question-wait-dot" aria-hidden />
        ) : (
          <ShieldCheck className="size-4" />
        )}
        <h2 className="text-sm font-semibold">
          {interaction.kind === "question"
            ? statusNames[interaction.status]
            : "需要批准的操作"}
        </h2>
        {interaction.kind !== "question" && (
          <span className="ml-auto text-xs text-muted">
            {statusNames[interaction.status]}
          </span>
        )}
        {interaction.kind === "question" && (
          <>
            <span className="agent-question-hint">
              {!interaction.expires_at ||
              interaction.status === "continued" ||
              now >= new Date(interaction.expires_at).getTime()
                ? ""
                : `等待至 ${new Date(interaction.expires_at).toLocaleTimeString()}`}
            </span>
            <button
              type="button"
              className="agent-question-minimize"
              aria-label={minimized ? "展开提问" : "收起提问"}
              aria-expanded={!minimized}
              onClick={() => setMinimized(!minimized)}
            >
              {minimized ? <ChevronUp /> : <ChevronDown />}
            </button>
          </>
        )}
      </div>
      <div
        className="agent-interaction-body"
        hidden={interaction.kind === "question" && minimized}
      >
        {notice && <Notice>{notice}</Notice>}
        {action.recovery}
        {interaction.kind === "question" ? (
          <>
            <QuestionFields
              questions={interaction.questions}
              page={page}
              answer={interaction.answer ?? answer}
              onChange={setAnswer}
              disabled={!editable || action.pending || action.uncertain}
            />
            {editable && (
              <div className="agent-question-footer">
                {interaction.kind === "question" &&
                  interaction.questions.length > 0 && (
                    <div className="agent-question-pagination">
                      <button
                        type="button"
                        className="agent-question-page-button"
                        aria-label="上一题"
                        disabled={page === 0}
                        onClick={() => setPage(page - 1)}
                      >
                        <ChevronLeft />
                      </button>
                      <span>
                        {page + 1} / {interaction.questions.length}
                      </span>
                      <button
                        type="button"
                        className="agent-question-page-button"
                        aria-label="查看下一题"
                        disabled={page === interaction.questions.length - 1}
                        onClick={() => setPage(page + 1)}
                      >
                        <ChevronRight />
                      </button>
                    </div>
                  )}
                <button
                  type="button"
                  className="agent-question-skip"
                  disabled={action.pending || action.uncertain}
                  onClick={() =>
                    submit({
                      answers: interaction.questions.map((q) => ({
                        status: "skipped",
                        question_id: q.id,
                        option_ids: [],
                        text: null,
                      })),
                    })
                  }
                >
                  跳过全部问题
                </button>
                <button
                  type="button"
                  className="agent-question-submit"
                  disabled={
                    action.pending ||
                    action.uncertain ||
                    (page === interaction.questions.length - 1
                      ? !validAnswer(interaction.questions, answer)
                      : !validAnswer([interaction.questions[page]], answer))
                  }
                  onClick={() =>
                    page < interaction.questions.length - 1
                      ? setPage(page + 1)
                      : submit(answer)
                  }
                >
                  {action.pending
                    ? "提交中…"
                    : page < interaction.questions.length - 1
                      ? "下一题"
                      : "提交回答"}
                  <ArrowUp aria-hidden />
                </button>
              </div>
            )}
          </>
        ) : (
          <>
            <p className="whitespace-pre-wrap break-words text-sm leading-7">
              {interaction.action.summary}
            </p>
            {interaction.action.tool_key === "exec_cred" && (
              <p className="text-sm text-warning">
                命令及其子进程可读取所选凭据。请确认程序和目标可信，参数中的密钥可能出现在进程列表中。HTTP
                不加密凭据，请仅在受保护的链路上使用。
                {interaction.action.arguments.output === "redacted"
                  ? "输出会在脱敏后返回助手，仍可能包含敏感信息。"
                  : "仅返回执行状态。"}
              </p>
            )}
            <details
              open={interaction.action.tool_key === "exec_cred" || undefined}
            >
              <summary className="cursor-pointer text-xs text-muted">
                查看本次工具与参数
              </summary>
              <p className="mt-3 font-mono text-xs">
                {interaction.action.tool_key}
              </p>
              <pre className="mt-2 max-h-64 overflow-auto rounded-lg border bg-surface p-3 text-xs">
                {JSON.stringify(interaction.action.arguments, null, 2)}
              </pre>
            </details>
            <p className="text-xs text-muted">
              {interaction.expires_at
                ? `仅批准此调用，截止 ${new Date(interaction.expires_at).toLocaleString()}。过期决定不能执行。`
                : "仅批准此调用，审批等待无期限。"}
            </p>
            {editable && (
              <div className="agent-interaction-actions">
                <Button
                  pending={action.pending}
                  disabled={action.uncertain}
                  onClick={() => submit({ decision: "approve_once" })}
                >
                  批准本次操作
                </Button>
                <Button
                  variant="outline"
                  disabled={action.pending || action.uncertain}
                  onClick={() => submit({ decision: "reject" })}
                >
                  拒绝
                </Button>
              </div>
            )}
          </>
        )}
        {action.state.phase === "failed" && (
          <Button variant="outline" onClick={onChanged}>
            重新读取当前状态
          </Button>
        )}
      </div>
    </div>
  );
}
