import { useState } from "react";
import { Field, Input, Select, Textarea } from "@/components/fields";
import { formatBytes } from "@/lib/utils";

export function fileError(file: File) {
  if (!file.size) return "文件内容不能为空";
  if (file.size > 64 * 1024) return "文件大小不能超过 64 KiB";
  if (
    !file.name.trim() ||
    file.name === "." ||
    file.name === ".." ||
    /[\\/\p{Cc}]/u.test(file.name) ||
    [...file.name].length > 255
  )
    return "请使用不含路径或控制字符的文件名，最多 255 个字符";
}

export async function fileMaterial(file: File) {
  const data = await new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      const url = String(reader.result);
      resolve(url.slice(url.lastIndexOf(",") + 1));
    };
    reader.onerror = () => reject(new Error("无法读取文件，请重新选择"));
    reader.readAsDataURL(file);
  });
  return { file_name: file.name, file: data };
}

export function SecretFileField({
  initialName,
  file,
  onChange,
}: {
  initialName?: string;
  file: File | null;
  onChange: (file: File | null) => void;
}) {
  const [source, setSource] = useState("upload");
  const [name, setName] = useState(initialName ?? "config");
  const [text, setText] = useState("");
  const feedback = {
    hint:
      (file ? formatBytes(file.size) + " / " : "最大 ") +
      "64 KiB。保存后仅显示文件名和大小，无法查看或下载内容。",
    error: file ? fileError(file) : undefined,
  };
  return (
    <>
      <Field label="内容来源">
        <Select
          value={source}
          onValueChange={(next) => {
            setSource(next);
            setText("");
            onChange(null);
          }}
        >
          <option value="upload">上传文件</option>
          <option value="text">粘贴文本</option>
        </Select>
      </Field>
      <p className="text-xs text-muted">
        助手通过 file_path 使用运行账号的个人文件凭据。例如，可将 KUBECONFIG
        映射到临时文件路径。
      </p>
      {source === "upload" ? (
        <Field label="凭据文件" required {...feedback}>
          <Input
            type="file"
            required={!file}
            className="file:mr-3 file:cursor-pointer file:text-primary"
            onChange={(e) => onChange(e.target.files?.[0] ?? null)}
          />
        </Field>
      ) : (
        <>
          <Field label="文件名" required>
            <Input
              value={name}
              required
              onChange={(e) => {
                setName(e.target.value);
                onChange(new File([text], e.target.value));
              }}
            />
          </Field>
          <Field label="文件内容" required {...feedback}>
            <Textarea
              value={text}
              spellCheck={false}
              autoComplete="off"
              required
              rows={7}
              className="font-mono"
              onChange={(e) => {
                setText(e.target.value);
                onChange(new File([e.target.value], name));
              }}
            />
          </Field>
        </>
      )}
    </>
  );
}
