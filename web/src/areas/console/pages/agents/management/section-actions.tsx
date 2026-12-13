import type { ReactNode } from "react";
import { Link, useSearchParams } from "react-router";
import { Button } from "@/components/button";
import { Pencil } from "lucide-react";
import styles from "./management.module.css";

export function SectionHeader({
  title,
  editing,
  count,
  children,
  pending,
}: {
  title: string;
  editing?: boolean;
  count?: number;
  children?: ReactNode;
  pending?: boolean;
}) {
  const [params] = useSearchParams();
  const tab = params.get("tab") ?? "basic";
  return (
    <header className={styles.sectionTools}>
      <div className="flex items-center gap-3">
        <h2>{title}</h2>
        {count !== undefined && (
          <span className="text-xs text-muted tabular-nums">{count} / 32</span>
        )}
      </div>
      <div className="flex flex-wrap items-center gap-2">
        {children}
        {editing !== undefined && (
          <Button
            variant="outline"
            role="link"
            nativeButton={false}
            disabled={pending}
            render={
              pending ? (
                <span />
              ) : (
                <Link to={editing ? `?tab=${tab}` : `?tab=${tab}&view=edit`} />
              )
            }
          >
            {!editing && <Pencil className="size-4" />}
            {editing ? "退出编辑" : "编辑配置"}
          </Button>
        )}
      </div>
    </header>
  );
}

export function ConfigActions({
  onCancel,
  dirty,
  pending,
  blocked,
  children,
}: {
  onCancel: () => void;
  dirty: boolean;
  pending: boolean;
  blocked: boolean;
  children: ReactNode;
}) {
  return (
    <div className="agent-config-actions">
      <span className="text-xs text-muted" role="status">
        {blocked
          ? "请先核实保存结果"
          : pending
            ? "正在保存…"
            : dirty
              ? "有未保存的修改"
              : "当前配置已保存"}
      </span>
      <div className="flex flex-wrap items-center gap-2">
        <Button
          type="button"
          variant="outline"
          disabled={pending || blocked || !dirty}
          onClick={onCancel}
        >
          取消修改
        </Button>
        {children}
      </div>
    </div>
  );
}
