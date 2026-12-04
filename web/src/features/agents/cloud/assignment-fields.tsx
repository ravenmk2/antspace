import { Field, Input, Select } from "@/components/fields";
import { cloudComputerModeNames, type CloudComputerMode } from "@/types/agents";

export function AssignmentFields({
  mode,
  capacity,
  setMode,
  setCapacity,
  disabled,
  capacityError,
}: {
  mode: CloudComputerMode;
  capacity: number;
  setMode: (mode: CloudComputerMode) => void;
  setCapacity: (capacity: number) => void;
  disabled?: boolean;
  capacityError?: string;
}) {
  return (
    <>
      <Field
        label="云电脑分配模式"
        hint={
          mode === "shared_pool"
            ? "不同用户轮流使用同一台电脑及其持久工作环境。"
            : mode === "user_dedicated"
              ? "每位用户在此助手中有一台专属电脑，多个会话可并行使用。"
              : "同一用户的多个助手和会话复用其个人电脑。"
        }
      >
        <Select
          value={mode}
          disabled={disabled || mode === "personal"}
          onValueChange={(value) =>
            setMode(value === "shared_pool" ? "shared_pool" : "user_dedicated")
          }
        >
          {(mode === "personal"
            ? (["personal"] as const)
            : (["user_dedicated", "shared_pool"] as const)
          ).map((value) => (
            <option key={value} value={value}>
              {cloudComputerModeNames[value]}
            </option>
          ))}
        </Select>
      </Field>
      {mode === "shared_pool" && (
        <Field
          label="池容量"
          error={capacityError}
          hint="缩小容量会停止扩容，现有电脑继续保留。"
        >
          <Input
            className="max-w-48"
            type="number"
            name="pool_capacity"
            min={1}
            max={100}
            required
            value={capacity || ""}
            disabled={disabled}
            onChange={(e) => setCapacity(Number(e.target.value))}
          />
        </Field>
      )}
    </>
  );
}
