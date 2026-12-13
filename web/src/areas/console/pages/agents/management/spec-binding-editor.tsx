import { ConfigActions } from "./section-actions";
import { useState } from "react";
import { Link } from "react-router";
import type { ApiResponse } from "@/api/client";
import { Button } from "@/components/button";
import { Field, Select } from "@/components/fields";
import { AsyncBoundary } from "@/components/feedback";
import styles from "./management.module.css";
import { useApiQuery } from "@/hooks/use-api";
import { PoolSettings } from "@/features/agents/cloud/spec-binding-editor";
import { cloudComputerModeNames, type AgentDefinition } from "@/types/agents";
import type { SpecBinding, SandboxSpec } from "@/types/cloud-computer";
import {
  agentAdminRoot,
  sandboxAdminRoot,
} from "@/features/agents/data/agent-api";
import { useCloudSave } from "@/features/agents/cloud/use-cloud-save";

export function CloudSpecBindingEditor({
  agent,
  onSaved,
  readOnly = false,
}: {
  agent?: ApiResponse<AgentDefinition>;
  onSaved: () => void;
  readOnly?: boolean;
}) {
  const path = agent
    ? `${agentAdminRoot}/definitions/${agent.data.id}/cloud-computer-spec`
    : `${agentAdminRoot}/cloud-computer-spec`;
  const query = useApiQuery<SpecBinding>(["cloud-spec-binding", path], path);
  const refresh = () => {
    void query.refetch();
    onSaved();
  };
  return (
    <div className="space-y-6">
      {agent &&
        (readOnly ? (
          <section className="border-b border-border-subtle pb-5">
            <dl className={styles.facts}>
              <div>
                <dt>分配模式</dt>
                <dd>
                  {cloudComputerModeNames[agent.data.cloud_computer_mode]}
                </dd>
              </div>
              {agent.data.cloud_computer_mode === "shared_pool" && (
                <div>
                  <dt>池容量</dt>
                  <dd>{agent.data.pool_capacity} 台</dd>
                </div>
              )}
            </dl>
            <Link
              className="mt-4 inline-block text-sm text-primary"
              to={`/admin/cloud-computers?pool_agent_id=${agent.data.id}`}
            >
              查看云电脑
            </Link>
          </section>
        ) : (
          <PoolSettings embedded initial={agent} onSaved={refresh} />
        ))}
      <AsyncBoundary
        loading={query.isPending}
        error={query.error}
        onRetry={() => query.refetch()}
      >
        {query.data &&
          (readOnly ? (
            <section className="space-y-4">
              <h3>云电脑创建规格</h3>
              <SpecSummary spec={query.data.data.spec} />
            </section>
          ) : (
            <BindingForm
              key={path}
              agentId={agent?.data.id}
              path={path}
              initial={query.data}
              onSaved={refresh}
            />
          ))}
      </AsyncBoundary>
    </div>
  );
}
export function SpecSummary({ spec }: { spec: SandboxSpec | null }) {
  if (!spec) return <p>尚未选择沙箱规格</p>;
  const n = spec.network;
  return (
    <dl className={styles.facts}>
      {[
        ["规格", spec.name],
        ["版本", spec.config_version],
        ["容器镜像", spec.image],
        ["CPU（毫核）", spec.cpu_millicores],
        ["内存（MiB）", spec.memory_mib],
        ["默认网络策略", n.default_action === "allow" ? "允许" : "禁止"],
        ["网络预设", n.preset_ids.join("、") || "无"],
        ["允许的目标", n.allow_targets.join("、") || "无"],
        ["禁止的目标", n.deny_targets.join("、") || "无"],
      ].map(([k, v]) => (
        <div key={k}>
          <dt>{k}</dt>
          <dd className="break-all">{v}</dd>
        </div>
      ))}
    </dl>
  );
}
export function SpecPicker({
  value,
  onChange,
  showSummary = false,
}: {
  value: string;
  onChange: (id: string) => void;
  showSummary?: boolean;
}) {
  const q = useApiQuery<SandboxSpec[]>(
    ["sandbox-specs"],
    sandboxAdminRoot + "/specs",
  );
  return (
    <AsyncBoundary
      loading={q.isPending}
      error={q.error}
      onRetry={() => q.refetch()}
    >
      <Field label="沙箱规格" hint="可选。新建云电脑时使用所选规格。">
        <Select value={value} onValueChange={onChange}>
          <option value="">尚未选择</option>
          {q.data?.data.map((v) => (
            <option value={v.id} key={v.id}>
              {v.name}
            </option>
          ))}
        </Select>
      </Field>
      {showSummary && (
        <SpecSummary spec={q.data?.data.find((v) => v.id === value) ?? null} />
      )}
      {q.data?.data.length === 0 && (
        <Link to="/admin/sandboxes?tab=specs">创建沙箱规格</Link>
      )}
    </AsyncBoundary>
  );
}
function BindingForm({
  agentId,
  path,
  initial,
  onSaved,
}: {
  path: string;
  agentId?: string;
  initial: ApiResponse<SpecBinding>;
  onSaved: () => void;
}) {
  const [value, setValue] = useState(initial.data.spec_id ?? ""),
    [baseline, setBaseline] = useState(value);
  const dirty = value !== baseline;
  const save = useCloudSave({
    path,
    initial,
    onSaved,
    dirty,
    commandName: "cloud_spec_binding.update",
    scope: agentId ? `cloud_spec_binding:${agentId}` : "cloud_spec_binding",
    adopt(v) {
      setValue(v.spec_id ?? "");
      setBaseline(v.spec_id ?? "");
    },
  });
  return (
    <section className="space-y-5">
      <h3>云电脑创建规格</h3>
      {save.recovery}
      <fieldset disabled={save.pending || save.blocked} className="space-y-4">
        <SpecPicker value={value} onChange={setValue} showSummary />
      </fieldset>
      <ConfigActions
        onCancel={() => setValue(baseline)}
        dirty={dirty}
        pending={save.pending}
        blocked={save.blocked}
      >
        <Button
          disabled={!dirty || save.blocked}
          pending={save.pending}
          onClick={() => void save.save({ spec_id: value || null })}
        >
          保存规格选择
        </Button>
      </ConfigActions>
    </section>
  );
}
