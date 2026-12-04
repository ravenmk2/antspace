import { request } from "@/api/client";
import { useSession } from "@/app/auth";
import { Button } from "@/components/button";
import { CopyButton } from "@/components/copy-button";
import { ErrorNotice } from "@/components/feedback";
import { Panel } from "@/components/layout";
import { ConfirmDialog } from "@/components/overlays";
import { useMutation, useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

type Binding = {
  id: string;
  corp_id: string;
  staff_id: string;
  bound_at: string;
};
type Code = { code: string; expires_at: string };
export function AccountBindings() {
  const user = useSession().user;
  const [code, setCode] = useState<Code | null>(null);
  const [removing, setRemoving] = useState<Binding | null>(null);
  const bindings = useQuery({
    queryKey: ["dingtalk-bindings", user.id],
    queryFn: async () =>
      (await request<Binding[]>("/account/dingtalk-bindings")).data,
  });
  const refresh = useMutation({
    mutationFn: async () =>
      (
        await request<Code>("/account/identification-code", {
          body: { purpose: "dingtalk_corp_staff" },
        })
      ).data,
    onSuccess: setCode,
  });
  const remove = useMutation({
    mutationFn: async (id: string) => {
      await request("/account/dingtalk-bindings/" + id, { method: "DELETE" });
    },
    onSuccess: async () => {
      setRemoving(null);
      await bindings.refetch();
    },
  });
  useEffect(() => {
    if (!code) return;
    const timer = window.setTimeout(
      () => setCode(null),
      Math.max(0, Date.parse(code.expires_at) - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [code]);
  const command = code ? "/绑定 " + code.code : "";
  return (
    <Panel title="钉钉企业绑定" bodyClassName="space-y-4">
      <p className="text-sm text-muted">
        刷新用户识别码后，私聊企业机器人发送绑定命令。识别码十分钟内有效，使用一次即失效。
      </p>
      <Button disabled={refresh.isPending} onClick={() => refresh.mutate()}>
        刷新识别码
      </Button>
      {code && (
        <div className="flex items-center gap-2">
          <code className="select-all">{command}</code>
          <CopyButton value={command} label="复制绑定命令" />
        </div>
      )}
      <ErrorNotice error={refresh.error ?? bindings.error} />
      {bindings.isPending && (
        <p className="text-sm text-muted">正在读取绑定…</p>
      )}
      {bindings.data?.length === 0 && (
        <p className="text-sm text-muted">尚未绑定钉钉企业。</p>
      )}
      {bindings.data?.map((b) => (
        <div
          key={b.id}
          className="flex items-center justify-between gap-3 border-t pt-3"
        >
          <div className="min-w-0 break-all text-sm">
            <p>企业 {b.corp_id}</p>
            <p className="text-muted">员工 {b.staff_id}</p>
          </div>
          <Button
            onClick={() => {
              remove.reset();
              setRemoving(b);
            }}
          >
            解绑
          </Button>
        </div>
      ))}
      <ConfirmDialog
        open={removing !== null}
        title="解除企业绑定"
        description={removing?.corp_id ?? ""}
        confirmLabel="解除绑定"
        danger
        pending={remove.isPending}
        onClose={() => setRemoving(null)}
        onConfirm={() => {
          if (removing) remove.mutate(removing.id);
        }}
      >
        <p>解绑后，在该钉钉企业使用以本人身份运行的助手需要重新绑定。</p>
        <ErrorNotice error={remove.error} />
      </ConfirmDialog>
    </Panel>
  );
}
