import type {
  BackupEncryptMode,
  WebDAVBackupFile,
  WebDAVBackupStatus,
} from "@/api";

import { useEffect, useState } from "react";
import toast from "react-hot-toast";

import {
  generateBackupAgeKeypair,
  getWebDAVBackupFiles,
  getWebDAVBackupStatus,
  restoreWebDAVBackup,
  saveWebDAVBackup,
  uploadWebDAVBackup,
} from "@/api";
import {
  AgeKeygenModal,
  type GeneratedAgeKeypair,
} from "@/pages/config/age-keygen-modal";
import { Field, SubHeading } from "@/pages/config/section";
import { Button } from "@/shadcn-bridge/heroui/button";
import { Input, Textarea } from "@/shadcn-bridge/heroui/input";
import {
  Modal,
  ModalBody,
  ModalContent,
  ModalFooter,
  ModalHeader,
} from "@/shadcn-bridge/heroui/modal";

const INTERVALS: Array<[number, string]> = [
  [0, "关闭"],
  [6, "每 6 小时"],
  [12, "每 12 小时"],
  [24, "每天"],
  [168, "每周"],
];

const ENCRYPT_MODES: Array<[BackupEncryptMode, string]> = [
  ["none", "不加密（精简 JSON）"],
  ["age_pubkey", "age 公钥加密（推荐，面板不存私钥）"],
  ["age_passphrase", "age 口令加密"],
];

const SELECT_CLASS =
  "select-chevron h-10 w-full rounded-md border border-divider bg-background pl-3 text-sm";

function formatTime(ms: number): string {
  if (!ms) return "未知时间";

  return new Date(ms).toLocaleString("zh-CN", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  });
}

function formatSize(bytes: number): string {
  if (!bytes || bytes <= 0) return "";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;

  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

/** 备份与恢复 → 上传到 WebDAV. */
export function WebDAVBackup() {
  const [status, setStatus] = useState<WebDAVBackupStatus | null>(null);
  const [url, setUrl] = useState("");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [dir, setDir] = useState("flux-backup");
  const [encryptMode, setEncryptMode] = useState<BackupEncryptMode>("none");
  const [ageRecipients, setAgeRecipients] = useState("");
  const [encryptPassword, setEncryptPassword] = useState("");
  const [intervalHours, setIntervalHours] = useState(0);
  const [keepCount, setKeepCount] = useState("7");
  const [monthlyLimitMb, setMonthlyLimitMb] = useState("500");
  const [saving, setSaving] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [generatingKey, setGeneratingKey] = useState(false);
  const [generatedKeypair, setGeneratedKeypair] =
    useState<GeneratedAgeKeypair | null>(null);
  const [restoreOpen, setRestoreOpen] = useState(false);

  const apply = (s: WebDAVBackupStatus) => {
    setStatus(s);
    setUrl(s.url);
    setUsername(s.username);
    setDir(s.dir || "flux-backup");
    setEncryptMode(s.encryptMode || "none");
    setAgeRecipients(s.ageRecipients || "");
    setIntervalHours(s.intervalHours);
    setKeepCount(String(s.keepCount || 7));
    setMonthlyLimitMb(String(s.monthlyLimitMb ?? 500));
    setPassword("");
    setEncryptPassword("");
  };

  useEffect(() => {
    void getWebDAVBackupStatus().then((res) => {
      if (res.code === 0 && res.data) apply(res.data);
    });
  }, []);

  if (!status) return null;

  const parsedKeepCount = Number(keepCount);
  const parsedMonthlyLimit = Number(monthlyLimitMb);
  const dirty =
    url.trim() !== status.url ||
    username.trim() !== status.username ||
    password !== "" ||
    (dir.trim() || "flux-backup") !== (status.dir || "flux-backup") ||
    encryptMode !== (status.encryptMode || "none") ||
    ageRecipients.trim() !== (status.ageRecipients || "").trim() ||
    encryptPassword !== "" ||
    intervalHours !== status.intervalHours ||
    parsedKeepCount !== (status.keepCount || 7) ||
    parsedMonthlyLimit !== (status.monthlyLimitMb ?? 500);

  const save = async (patch: {
    clearConfig?: boolean;
    clearPassword?: boolean;
    clearEncryptPassword?: boolean;
  }): Promise<boolean> => {
    if (
      !patch.clearConfig &&
      (!Number.isInteger(parsedKeepCount) ||
        parsedKeepCount < 1 ||
        parsedKeepCount > 90)
    ) {
      toast.error("保留份数需为 1–90 的整数");

      return false;
    }
    if (
      !patch.clearConfig &&
      (!Number.isInteger(parsedMonthlyLimit) ||
        parsedMonthlyLimit < 0 ||
        (parsedMonthlyLimit > 0 &&
          (parsedMonthlyLimit < 10 || parsedMonthlyLimit > 102400)))
    ) {
      toast.error("每月流量上限请填写 0（不限）或 10–102400 的整数");

      return false;
    }
    setSaving(true);
    try {
      const nextMode = patch.clearEncryptPassword ? "none" : encryptMode;
      const res = await saveWebDAVBackup({
        url: url.trim(),
        username: username.trim(),
        password,
        dir: dir.trim() || "flux-backup",
        encryptMode: nextMode,
        ageRecipients: ageRecipients.trim(),
        encryptPassword,
        intervalHours,
        keepCount: Number.isInteger(parsedKeepCount) ? parsedKeepCount : 7,
        monthlyLimitMb: Number.isInteger(parsedMonthlyLimit)
          ? parsedMonthlyLimit
          : 500,
        ...patch,
      });

      if (res.code !== 0 || !res.data) {
        toast.error(res.msg || "保存失败");

        return false;
      }
      apply(res.data);
      toast.success(
        patch.clearConfig ? "已清除 WebDAV 配置" : "WebDAV 配置已保存",
      );

      return true;
    } finally {
      setSaving(false);
    }
  };

  const handleGenerateKeypair = async () => {
    setGeneratingKey(true);
    try {
      const res = await generateBackupAgeKeypair();

      if (res.code !== 0 || !res.data?.publicKey) {
        toast.error(res.msg || "生成 age 密钥对失败");

        return;
      }
      setAgeRecipients((prev) =>
        prev.trim()
          ? `${prev.trim()}\n${res.data.publicKey}`
          : res.data.publicKey,
      );
      setGeneratedKeypair(res.data);
    } finally {
      setGeneratingKey(false);
    }
  };

  const upload = async () => {
    if (dirty && !(await save({}))) return;
    setUploading(true);
    try {
      const res = await uploadWebDAVBackup();

      if (res.code !== 0 || !res.data) {
        toast.error(res.msg || "上传失败");
        void getWebDAVBackupStatus().then((s) => {
          if (s.code === 0 && s.data) setStatus(s.data);
        });

        return;
      }
      setStatus(res.data.status);
      if (res.data.result.uploaded) {
        toast.success(res.data.result.message || "已上传到 WebDAV");
      } else {
        toast(res.data.result.message);
      }
    } finally {
      setUploading(false);
    }
  };

  const failed = status.lastError !== "";
  const limitMb = status.monthlyLimitMb ?? 500;
  const usedBytes = status.monthUploadedBytes || 0;
  const usedPct =
    limitMb > 0
      ? Math.min(100, Math.round((usedBytes / (limitMb * 1024 * 1024)) * 100))
      : 0;

  return (
    <>
      <SubHeading>同步到 WebDAV</SubHeading>
      {status.configured && status.lastAt > 0 && (
        <p className="flex flex-wrap items-center gap-x-1 text-xs text-default-500">
          <span
            className={`mr-1 inline-block h-2 w-2 rounded-full ${failed ? "bg-danger" : "bg-success"}`}
          />
          {failed
            ? `上次上传失败（${formatTime(status.lastAt)}）：${status.lastError}`
            : `上次上传 ${formatTime(status.lastUpload || status.lastAt)} 成功${status.lastFile ? `（${status.lastFile}${status.lastSize > 0 ? `，${formatSize(status.lastSize)}` : ""}）` : ""}`}
        </p>
      )}
      {status.configured && (
        <div className="space-y-1.5 rounded-md border border-divider bg-default-100/40 px-3 py-2 text-xs text-default-600 dark:text-default-400">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>
              本月流量（{status.monthKey || "当月"}）：已用{" "}
              {formatSize(usedBytes) || "0 B"}
              {limitMb > 0 ? ` / ${limitMb} MB` : "（不限上限）"}
            </span>
            {limitMb > 0 ? (
              <span
                className={
                  usedPct >= 100
                    ? "font-medium text-danger"
                    : usedPct >= 80
                      ? "font-medium text-warning"
                      : "text-default-500"
                }
              >
                {usedPct}%
              </span>
            ) : null}
          </div>
          {limitMb > 0 ? (
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-default-200">
              <div
                className={`h-full transition-all ${
                  usedPct >= 100
                    ? "bg-danger"
                    : usedPct >= 80
                      ? "bg-warning"
                      : "bg-primary"
                }`}
                style={{ width: `${usedPct}%` }}
              />
            </div>
          ) : null}
        </div>
      )}

      <Field
        help="填入 WebDAV 服务地址（如坚果云 https://dav.jianguoyun.com/dav/ 或自建 Alist / Nextcloud WebDAV 地址）"
        label="WebDAV 地址"
      >
        <Input
          aria-label="WebDAV 地址"
          autoComplete="off"
          placeholder="https://dav.jianguoyun.com/dav/"
          value={url}
          variant="bordered"
          onChange={(e) => setUrl(e.target.value)}
        />
      </Field>

      <Field label="用户名（可选）">
        <Input
          aria-label="WebDAV 用户名"
          autoComplete="off"
          placeholder="例如：user@example.com"
          value={username}
          variant="bordered"
          onChange={(e) => setUsername(e.target.value)}
        />
      </Field>

      <Field
        help={
          status.passwordSet ? (
            <>
              已保存，留空不修改 ·{" "}
              <button
                className="text-danger"
                type="button"
                onClick={() => void save({ clearPassword: true })}
              >
                清除密码
              </button>
            </>
          ) : (
            "填写 WebDAV 登录密码或应用专用密码，保存后不再显示"
          )
        }
        label="密码 / 应用密码"
      >
        <Input
          aria-label="WebDAV 密码"
          autoComplete="new-password"
          placeholder={
            status.passwordSet ? "已设置（留空保持不变）" : "应用密码"
          }
          type="password"
          value={password}
          variant="bordered"
          onChange={(e) => setPassword(e.target.value)}
        />
      </Field>

      <Field
        help="将使用精简 JSON 在 WebDAV 下自动创建该目录并上传 .json 或 .json.age 备份文件（默认 flux-backup）"
        label="远程目录"
      >
        <Input
          aria-label="WebDAV 远程目录"
          autoComplete="off"
          placeholder="flux-backup"
          value={dir}
          variant="bordered"
          onChange={(e) => setDir(e.target.value)}
        />
      </Field>

      <Field
        help="推荐使用 age 后量子混合公钥（age1pq1...）：面板仅保存公钥，上传生成标准 .json.age 文件（age v1.3+ 可离线解密）。"
        label="备份加密方式"
      >
        <select
          aria-label="WebDAV 加密方式"
          className={SELECT_CLASS}
          value={encryptMode}
          onChange={(e) => setEncryptMode(e.target.value as BackupEncryptMode)}
        >
          {ENCRYPT_MODES.map(([m, label]) => (
            <option key={m} value={m}>
              {label}
            </option>
          ))}
        </select>
      </Field>

      {encryptMode === "age_pubkey" ? (
        <Field
          help="支持后量子混合公钥（age1pq1...）或经典 X25519 公钥（age1...），可每行一个多个接收方（二者不可混用）。"
          label="age 公钥列表"
        >
          <div className="space-y-2">
            <Textarea
              aria-label="age 公钥列表"
              maxRows={4}
              minRows={2}
              placeholder="age1pq1..."
              value={ageRecipients}
              variant="bordered"
              onChange={(e) => setAgeRecipients(e.target.value)}
            />
            <Button
              isLoading={generatingKey}
              size="sm"
              variant="flat"
              onPress={() => void handleGenerateKeypair()}
            >
              生成后量子 age 密钥对
            </Button>
          </div>
        </Field>
      ) : null}

      {encryptMode === "age_passphrase" ? (
        <Field
          help={
            status.encryptPasswordSet ? (
              <>
                已设置口令，留空不修改；恢复时要输入 ·{" "}
                <button
                  className="text-danger"
                  type="button"
                  onClick={() => void save({ clearEncryptPassword: true })}
                >
                  改为不加密
                </button>
              </>
            ) : (
              "填写后将生成标准 age 口令加密文件（.json.age），支持本面板或 age CLI 解密"
            )
          }
          label="age 加密口令"
        >
          <Input
            aria-label="age 加密口令"
            autoComplete="new-password"
            placeholder={
              status.encryptPasswordSet
                ? "已设置（留空保持不变）"
                : "输入加密口令"
            }
            type="password"
            value={encryptPassword}
            variant="bordered"
            onChange={(e) => setEncryptPassword(e.target.value)}
          />
        </Field>
      ) : null}

      <Field label="自动上传">
        <select
          aria-label="WebDAV 自动上传"
          className={SELECT_CLASS}
          value={intervalHours}
          onChange={(e) => setIntervalHours(Number(e.target.value))}
        >
          {INTERVALS.map(([h, label]) => (
            <option key={h} value={h}>
              {label}
            </option>
          ))}
        </select>
      </Field>

      <Field
        help="每次上传生成独立时间戳文件，超出份数时自动删除最旧的备份（1–90）"
        label="保留历史份数"
      >
        <Input
          aria-label="WebDAV 保留份数"
          max={90}
          min={1}
          placeholder="7"
          type="number"
          value={keepCount}
          variant="bordered"
          onChange={(e) => setKeepCount(e.target.value)}
        />
      </Field>

      <Field
        help="控制每月累计上传至 WebDAV 的流量上限（默认 500 MB，每月 1 日自动重置；填 0 表示不限制）"
        label="每月流量上限 (MB)"
      >
        <Input
          aria-label="WebDAV 每月流量上限 (MB)"
          max={102400}
          min={0}
          placeholder="500"
          type="number"
          value={monthlyLimitMb}
          variant="bordered"
          onChange={(e) => setMonthlyLimitMb(e.target.value)}
        />
      </Field>

      <div className="flex flex-wrap gap-2">
        <Button
          color="primary"
          isDisabled={!status.configured && url.trim() === ""}
          isLoading={uploading}
          size="sm"
          onPress={() => void upload()}
        >
          立即上传
        </Button>
        {dirty && (
          <Button
            isLoading={saving}
            size="sm"
            variant="flat"
            onPress={() => void save({})}
          >
            保存
          </Button>
        )}
        {status.configured && (
          <>
            <Button
              size="sm"
              variant="flat"
              onPress={() => setRestoreOpen(true)}
            >
              从 WebDAV 恢复
            </Button>
            <Button
              color="danger"
              isDisabled={saving}
              size="sm"
              variant="light"
              onPress={() => void save({ clearConfig: true })}
            >
              清除配置
            </Button>
          </>
        )}
      </div>

      <AgeKeygenModal
        keypair={generatedKeypair}
        onClose={() => setGeneratedKeypair(null)}
      />

      {restoreOpen && (
        <WebDAVRestoreModal
          encryptMode={status.encryptMode}
          onClose={() => setRestoreOpen(false)}
        />
      )}
    </>
  );
}

function WebDAVRestoreModal({
  encryptMode,
  onClose,
}: {
  encryptMode: BackupEncryptMode;
  onClose: () => void;
}) {
  const [files, setFiles] = useState<WebDAVBackupFile[] | null>(null);
  const [file, setFile] = useState("");
  const [password, setPassword] = useState("");
  const [restoring, setRestoring] = useState(false);

  useEffect(() => {
    void getWebDAVBackupFiles().then((res) => {
      if (res.code !== 0) {
        toast.error(res.msg || "获取 WebDAV 备份列表失败");
        onClose();

        return;
      }
      const list = res.data ?? [];

      setFiles(list);
      setFile(list[0]?.name ?? "");
    });
  }, []);

  const restore = async () => {
    setRestoring(true);
    try {
      const res = await restoreWebDAVBackup({ file, password });

      if (res.code !== 0) {
        toast.error(res.msg || "恢复失败");

        return;
      }
      toast.success("恢复完成，正在刷新页面");
      window.setTimeout(() => window.location.reload(), 1500);
      onClose();
    } finally {
      setRestoring(false);
    }
  };

  const looksEncrypted =
    file.endsWith(".age") || (encryptMode && encryptMode !== "none");

  return (
    <Modal
      isOpen
      classNames={{
        base: "!w-[calc(100%-32px)] !mx-auto sm:!w-full overflow-hidden",
      }}
      onOpenChange={(open) => !open && onClose()}
    >
      <ModalContent>
        <ModalHeader>从 WebDAV 恢复</ModalHeader>
        <ModalBody className="space-y-4">
          <Field label="备份文件">
            <select
              aria-label="WebDAV 备份文件"
              className={SELECT_CLASS}
              disabled={!files}
              value={file}
              onChange={(e) => setFile(e.target.value)}
            >
              {!files && <option>正在加载...</option>}
              {files && files.length === 0 && (
                <option value="">目录下暂无备份文件</option>
              )}
              {files?.map((f, i) => {
                const sz = formatSize(f.size);

                return (
                  <option key={f.name} value={f.name}>
                    {formatTime(f.modifiedAt)} · {f.name}
                    {sz ? ` (${sz})` : ""}
                    {i === 0 ? "（最新）" : ""}
                  </option>
                );
              })}
            </select>
          </Field>
          <Field
            help={
              looksEncrypted
                ? "公钥加密填 AGE-SECRET-KEY-PQ-1... / AGE-SECRET-KEY-1... 私钥；口令加密填口令或旧版密码"
                : "未加密 .json 备份请留空；如该文件实际已加密，请填私钥或口令"
            }
            label="解密私钥 / 口令（age 或旧版密码）"
          >
            <Textarea
              aria-label="WebDAV 解密私钥或口令"
              maxRows={4}
              minRows={2}
              placeholder="AGE-SECRET-KEY-PQ-1... / AGE-SECRET-KEY-1... 或解密口令（未加密留空）"
              value={password}
              variant="bordered"
              onChange={(e) => setPassword(e.target.value)}
            />
          </Field>
          <p className="text-xs text-default-500">
            恢复会覆盖面板里的全部数据（WebDAV / Gist
            设置除外），之后可能需要重新登录
          </p>
        </ModalBody>
        <ModalFooter>
          <Button variant="light" onPress={onClose}>
            取消
          </Button>
          <Button
            color="primary"
            isDisabled={!file}
            isLoading={restoring}
            onPress={() => void restore()}
          >
            恢复
          </Button>
        </ModalFooter>
      </ModalContent>
    </Modal>
  );
}
