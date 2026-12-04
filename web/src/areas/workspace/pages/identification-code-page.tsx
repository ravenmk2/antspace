import { request } from "@/api/client";
import { useAuth, useSession } from "@/app/auth";
import { Button } from "@/components/button";
import { CopyButton } from "@/components/copy-button";
import { ErrorNotice } from "@/components/feedback";
import { PageHeader, Panel } from "@/components/layout";
import { Field, Select } from "@/components/fields";
import { formatDate } from "@/lib/utils";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

const endpoint = "/account/identification-code";
type CodeStatus = { purpose: string; expires_at: string };
type Status = {
  current: CodeStatus | null;
  purposes: { value: string; label: string }[];
};
type IssuedCode = CodeStatus & { code: string };

export default function IdentificationCodePage() {
  const userId = useSession().user.id;
  const { settings } = useAuth();
  const client = useQueryClient();
  const [issued, setIssued] = useState<IssuedCode | null>(null);
  const [selected, setSelected] = useState("");
  const queryKey = ["identification-code", userId];
  const status = useQuery({
    queryKey,
    queryFn: async ({ signal }) =>
      (await request<Status>(endpoint, { signal })).data,
    staleTime: 0,
  });
  const refresh = useMutation({
    mutationFn: async (purpose: string) =>
      (await request<IssuedCode>(endpoint, { body: { purpose } })).data,
    onSuccess: async (code) => {
      await client.cancelQueries({ queryKey, exact: true });
      client.setQueryData<Status>(
        queryKey,
        (previous) =>
          previous && {
            ...previous,
            current: { purpose: code.purpose, expires_at: code.expires_at },
          },
      );
      setIssued(code);
    },
    gcTime: 0,
  });

  const purposes = status.data?.purposes ?? [];
  const choice = selected || purposes[0]?.value || "";
  const current = status.data?.current;
  const expiresAt = current?.expires_at;
  const currentLabel =
    purposes.find((p) => p.value === current?.purpose)?.label ??
    current?.purpose;
  useEffect(() => {
    if (!expiresAt) return;
    const timer = window.setTimeout(
      () => {
        setIssued((current) =>
          current?.expires_at === expiresAt ? null : current,
        );
        client.setQueryData<Status>(
          ["identification-code", userId],
          (previous) =>
            previous?.current?.expires_at === expiresAt
              ? { ...previous, current: null }
              : previous,
        );
      },
      Math.max(0, Date.parse(expiresAt) - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [client, expiresAt, userId]);

  return (
    <div className="page">
      <PageHeader title="用户识别码" />
      <div className="max-w-[680px]">
        <Panel title="刷新识别码" bodyClassName="space-y-4">
          <p className="text-sm text-muted">
            选择本次验证的用途。每次刷新都会替换上一个识别码，识别码十分钟内有效，使用一次后失效。
          </p>
          <div className="flex flex-wrap items-end gap-3">
            <Field label="用途" className="min-w-48">
              <Select
                value={choice}
                onValueChange={setSelected}
                disabled={!purposes.length || refresh.isPending}
              >
                {purposes.map((p) => (
                  <option key={p.value} value={p.value}>
                    {p.label}
                  </option>
                ))}
              </Select>
            </Field>
            <Button
              disabled={!choice}
              pending={refresh.isPending}
              onClick={() => refresh.mutate(choice)}
            >
              刷新识别码
            </Button>
          </div>
          {expiresAt && (
            <div className="space-y-1" role="status">
              <p className="text-sm">当前识别码用途：{currentLabel}</p>
              {issued?.purpose === current?.purpose &&
                issued?.expires_at === expiresAt && (
                  <div className="flex items-center gap-2">
                    <code className="select-all">{issued.code}</code>
                    <CopyButton value={issued.code} label="复制识别码" />
                  </div>
                )}
              <p className="text-sm text-muted">
                失效时间：
                <time dateTime={expiresAt}>
                  {formatDate(expiresAt, settings.timezone, "long")}
                </time>
              </p>
            </div>
          )}
          <ErrorNotice error={refresh.error ?? status.error} />
        </Panel>
      </div>
    </div>
  );
}
