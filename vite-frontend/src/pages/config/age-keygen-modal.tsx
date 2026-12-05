import { useEffect, useState } from "react";
import toast from "react-hot-toast";

import { Button } from "@/shadcn-bridge/heroui/button";
import {
  Modal,
  ModalBody,
  ModalContent,
  ModalFooter,
  ModalHeader,
} from "@/shadcn-bridge/heroui/modal";

export interface GeneratedAgeKeypair {
  publicKey: string;
  secretKey: string;
}

function previewKey(key: string): string {
  if (key.length <= 44) return key;

  return `${key.slice(0, 22)}...${key.slice(-14)}（共 ${key.length} 字符）`;
}

export function AgeKeygenModal({
  keypair,
  onClose,
}: {
  keypair: GeneratedAgeKeypair | null;
  onClose: () => void;
}) {
  const [showFullPub, setShowFullPub] = useState(false);
  const [showFullSec, setShowFullSec] = useState(false);

  useEffect(() => {
    setShowFullPub(false);
    setShowFullSec(false);
  }, [keypair]);

  const copy = async (text: string, label: string) => {
    try {
      await navigator.clipboard.writeText(text);
      toast.success(`已复制${label}`);
    } catch {
      toast.error("复制失败，请手动选中复制");
    }
  };

  const downloadKeyfile = () => {
    if (!keypair) return;
    const body = [
      "# FLUX age post-quantum hybrid keypair (age v1.3+)",
      `# generated: ${new Date().toISOString()}`,
      `# public key: ${keypair.publicKey}`,
      keypair.secretKey,
      "",
    ].join("\n");
    const blob = new Blob([body], { type: "text/plain;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");

    a.href = url;
    a.download = "flux-age-key.txt";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
    toast.success("已下载密钥文件 flux-age-key.txt");
  };

  return (
    <Modal
      classNames={{
        base: "!w-[calc(100%-32px)] !mx-auto sm:!w-full max-h-[85dvh] overflow-hidden",
      }}
      isOpen={Boolean(keypair)}
      scrollBehavior="inside"
      size="lg"
      onOpenChange={(open) => !open && onClose()}
    >
      <ModalContent>
        <ModalHeader closable>保存你的 age 后量子混合密钥对</ModalHeader>
        <ModalBody className="space-y-4">
          <div className="rounded-lg border border-warning-200 bg-warning-50 px-3 py-2 text-xs leading-5 text-warning-800 dark:border-warning-900/40 dark:bg-warning-950/30 dark:text-warning-200">
            本密钥采用 <strong>ML-KEM-768 + X25519 后量子混合方案</strong>
            。私钥仅在此弹窗显示一次，面板<strong>不会保存私钥</strong>
            （只使用公钥加密备份）。丢失私钥将无法解密已加密的 `.json.age`
            备份，请立即保存到密码管理器或下载为密钥文件（离线解密需 `age
            v1.3+`）。
          </div>

          {keypair ? (
            <div className="space-y-3">
              <div className="space-y-1.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs font-medium text-default-700 dark:text-default-300">
                    公钥（用于加密，已自动填入）
                  </span>
                  <div className="flex items-center gap-1.5">
                    {keypair.publicKey.length > 44 ? (
                      <Button
                        size="sm"
                        variant="light"
                        onPress={() => setShowFullPub((v) => !v)}
                      >
                        {showFullPub ? "收起" : "展开全部"}
                      </Button>
                    ) : null}
                    <Button
                      size="sm"
                      variant="flat"
                      onPress={() => void copy(keypair.publicKey, "公钥")}
                    >
                      复制公钥
                    </Button>
                  </div>
                </div>
                <div
                  className={
                    showFullPub
                      ? "max-h-32 overflow-y-auto break-all rounded-md border border-divider bg-default-100/60 p-2.5 font-mono text-xs text-foreground"
                      : "break-all rounded-md border border-divider bg-default-100/60 px-2.5 py-2 font-mono text-xs text-foreground"
                  }
                >
                  {showFullPub
                    ? keypair.publicKey
                    : previewKey(keypair.publicKey)}
                </div>
              </div>

              <div className="space-y-1.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs font-medium text-danger-600 dark:text-danger-400">
                    私钥（恢复或 age v1.3+ `age -d` 离线解密时使用）
                  </span>
                  <div className="flex items-center gap-1.5">
                    {keypair.secretKey.length > 44 ? (
                      <Button
                        size="sm"
                        variant="light"
                        onPress={() => setShowFullSec((v) => !v)}
                      >
                        {showFullSec ? "收起" : "展开全部"}
                      </Button>
                    ) : null}
                    <Button
                      color="warning"
                      size="sm"
                      variant="flat"
                      onPress={() => void copy(keypair.secretKey, "私钥")}
                    >
                      复制私钥
                    </Button>
                  </div>
                </div>
                <div
                  className={
                    showFullSec
                      ? "max-h-32 overflow-y-auto break-all rounded-md border border-warning-300/60 bg-warning-50/40 p-2.5 font-mono text-xs text-foreground dark:bg-warning-950/20"
                      : "break-all rounded-md border border-warning-300/60 bg-warning-50/40 px-2.5 py-2 font-mono text-xs text-foreground dark:bg-warning-950/20"
                  }
                >
                  {showFullSec
                    ? keypair.secretKey
                    : previewKey(keypair.secretKey)}
                </div>
              </div>
            </div>
          ) : null}
        </ModalBody>
        <ModalFooter className="flex-wrap gap-2">
          {keypair ? (
            <Button size="sm" variant="flat" onPress={downloadKeyfile}>
              下载密钥文件 (.txt)
            </Button>
          ) : null}
          <Button color="primary" size="sm" onPress={onClose}>
            我已妥善保存私钥
          </Button>
        </ModalFooter>
      </ModalContent>
    </Modal>
  );
}
