import type {
  CFPoolApiItem,
  InboundApiItem,
  KernelApiItem,
  KernelCapabilitiesApiData,
  NodeApiItem,
} from "@/api/types";

import { AlertTriangle, ChevronDown, ChevronRight, Copy } from "lucide-react";
import { useMemo, useState } from "react";
import toast from "react-hot-toast";

import {
  ACME_DNS_LABELS,
  CERT_MODE_LABELS,
  CF_HTTP_PORTS,
  CF_HTTPS_PORTS,
  MIERU_HANDSHAKE_LABELS,
  MIERU_MUX_LABELS,
  PROTOCOL_LABELS,
  SECURITY_LABELS,
  TRANSPORT_LABELS,
  TSUBASA_LOOK_LABELS,
  type InboundForm,
  applyPreset,
  extractCustomEntryPorts,
  isAutoName,
  isCFProxyPort,
  passwordProtocols,
  presetsFor,
  protocolCap,
  REALITY_RECOMMENDED_DOMAINS,
  sniOptionalProtocols,
  ssSubscriptionUsersAllowed,
  toPayload,
  usernameProtocols,
  UTLS_FINGERPRINT_OPTIONS,
  uuidProtocols,
  visionAllowed,
  vlessEncAllowed,
} from "./presets";
import { DROP_NOTICE, savedDespiteDrop } from "./save-recovery";
import { OutboundIPSelect } from "./outbound-ip-select";

import { createInbound, updateInbound } from "@/api";
import { Button } from "@/shadcn-bridge/heroui/button";
import { Input, Textarea } from "@/shadcn-bridge/heroui/input";
import {
  Modal,
  ModalBody,
  ModalContent,
  ModalFooter,
  ModalHeader,
} from "@/shadcn-bridge/heroui/modal";
import { Select, SelectItem } from "@/shadcn-bridge/heroui/select";
import { Switch } from "@/shadcn-bridge/heroui/switch";

interface Props {
  isOpen: boolean;
  onOpenChange: (open: boolean) => void;
  caps: KernelCapabilitiesApiData | null;
  nodes: NodeApiItem[];
  kernels: KernelApiItem[];
  cfPools: CFPoolApiItem[];
  /** All inbounds, to confirm a save whose answer was lost. */
  inbounds: InboundApiItem[];
  initial: InboundForm;
  onSaved: () => void;
  onInstallKernel: (nodeId: number, kernelType: string) => void;
}

const XHTTP_MODES = ["auto", "packet-up", "stream-up", "stream-one"];

export function eligibleNodes(nodes: NodeApiItem[]): NodeApiItem[] {
  return nodes.filter(
    (n) => Number(n.isRemote ?? 0) !== 1 && n.forwardMode !== "nftables",
  );
}

/**
 * The node's IPv4 or IPv6 address for the share address: its own field,
 * else its server IP when that is of the family (as the panel resolves it).
 */
function nodeFamilyIP(node: NodeApiItem | undefined, v6: boolean): string {
  for (const raw of [
    v6 ? node?.serverIpV6 : node?.serverIpV4,
    node?.serverIp,
  ]) {
    const host = String(raw ?? "")
      .trim()
      .replace(/^\[|\]$/g, "");

    if (v6 ? host.includes(":") : /^\d{1,3}(\.\d{1,3}){3}$/.test(host))
      return host;
  }

  return "";
}

function isPortInRangeSpec(port: number, spec: string): boolean {
  const trimmed = spec.trim();

  if (!trimmed) return true;
  let hasValid = false;

  for (const raw of trimmed.split(",")) {
    const part = raw.trim();

    if (!part) continue;
    if (part.includes("-")) {
      const bounds = part.split("-", 2).map((s) => Number(s.trim()));

      if (bounds.length !== 2) continue;
      const [a, b] = bounds;

      if (
        !Number.isInteger(a) ||
        !Number.isInteger(b) ||
        a < 1 ||
        b < 1 ||
        a > 65535 ||
        b > 65535
      ) {
        continue;
      }
      hasValid = true;
      const lo = Math.min(a, b);
      const hi = Math.max(a, b);

      if (port >= lo && port <= hi) return true;
    } else {
      const p = Number(part);

      if (!Number.isInteger(p) || p < 1 || p > 65535) continue;
      hasValid = true;
      if (port === p) return true;
    }
  }

  return !hasValid;
}

/** Templates shown before "更多模板". */
const PRESETS_SHOWN = 3;

export function InboundFormModal({
  isOpen,
  onOpenChange,
  caps,
  nodes,
  kernels,
  cfPools,
  inbounds,
  initial,
  onSaved,
  onInstallKernel,
}: Props) {
  const [form, setForm] = useState<InboundForm>(initial);
  const [initialKey, setInitialKey] = useState(initial);
  const [saving, setSaving] = useState(false);
  // New inbounds show only the essentials; editing opens the details.
  const advancedOpen = (f: InboundForm) =>
    Boolean(f.id) ||
    f.outboundIpStrategy !== "auto" ||
    Boolean(f.outboundBindIp.trim());
  const [showAdvanced, setShowAdvanced] = useState(() => advancedOpen(initial));
  const [showAllPresets, setShowAllPresets] = useState(false);
  const isEdit = Boolean(initial.id);
  const selectedNode = nodes.find((node) => String(node.id) === form.nodeId);
  const selectedNodePortRange = String(selectedNode?.port ?? "").trim();
  const enteredPort = form.port.trim() ? Number(form.port) : NaN;
  const portOutsideServerRange =
    Boolean(selectedNodePortRange) &&
    Number.isInteger(enteredPort) &&
    enteredPort >= 1 &&
    enteredPort <= 65535 &&
    !isPortInRangeSpec(enteredPort, selectedNodePortRange);
  const rateConfigured =
    Boolean(Number(form.rateUpMbps)) || Boolean(Number(form.rateDownMbps));
  const agentBelowRateMin = (() => {
    const v = selectedNode?.version?.trim().split(/\s+/)[0]?.replace(/^v/i, "");

    if (!v) return false;
    const parts = v.split(".").map(Number);

    if (parts.length < 3 || parts.slice(0, 3).some(Number.isNaN)) return false;
    const [maj, min, pat] = parts;

    return maj < 3 || (maj === 3 && (min < 6 || (min === 6 && pat < 4)));
  })();
  const shareV4 = nodeFamilyIP(selectedNode, false);
  const shareV6 = nodeFamilyIP(selectedNode, true);

  // Reset when the parent opens the modal with a different item.
  if (initialKey !== initial) {
    setInitialKey(initial);
    setForm(initial);
    setShowAdvanced(advancedOpen(initial));
    setShowAllPresets(false);
  }

  const set = <K extends keyof InboundForm>(key: K, value: InboundForm[K]) =>
    setForm((prev) => ({ ...prev, [key]: value }));

  const implementedKernels = useMemo(
    () => (caps?.kernels ?? []).filter((k) => k.implemented && !k.relay),
    [caps],
  );
  const kernelInfo = caps?.kernels.find((k) => k.type === form.kernelType);
  const installedKernel = kernels.find(
    (k) => String(k.nodeId) === form.nodeId && k.kernelType === form.kernelType,
  );
  // snell-server 6.x only serves v6 clients, so new inbounds default to it.
  const defaultSnellVersion =
    form.kernelType === "snell" && installedKernel?.version?.startsWith("6.")
      ? "6"
      : "5";
  // NaïveProxy needs a certificate clients trust, so no self-signed option.
  const certModes = (kernelInfo?.certModes ?? ["self", "file"]).filter(
    (m) => !(form.protocol === "naive" && m === "self"),
  );
  const certMode = certModes.includes(form.certMode)
    ? form.certMode
    : (certModes[0] ?? "self");
  const pCap = protocolCap(caps, form.kernelType, form.protocol);
  const transports = pCap?.transports ?? [];
  const securities =
    transports.find((t) => t.type === form.transportType)?.securities ?? [];

  const fingerprintValue = form.fingerprint.trim() || "chrome";
  const fingerprintOptions = UTLS_FINGERPRINT_OPTIONS.some(
    (opt) => opt.key === fingerprintValue,
  )
    ? UTLS_FINGERPRINT_OPTIONS
    : [
        ...UTLS_FINGERPRINT_OPTIONS,
        { key: fingerprintValue, label: fingerprintValue },
      ];
  const renderFingerprintSelect = () => (
    <Select
      label="客户端指纹 (uTLS)"
      selectedKeys={[fingerprintValue]}
      onSelectionChange={(keys) =>
        set("fingerprint", String(Array.from(keys)[0] ?? "chrome"))
      }
    >
      {fingerprintOptions.map((opt) => (
        <SelectItem key={opt.key} textValue={opt.label}>
          {opt.label}
        </SelectItem>
      ))}
    </Select>
  );

  // Reality / ShadowTLS borrow a public site's name; it must never leak into
  // a TLS SNI (a self-signed cert would be issued for it), and vice versa.
  const borrowed = (t: string) => t === "reality" || t === "shadowtls";
  const nextSni = (prevSecurity: string, prevSni: string, security: string) => {
    if (borrowed(security)) {
      return borrowed(prevSecurity) && prevSni
        ? prevSni
        : (caps?.defaults.realitySni ?? "");
    }

    return borrowed(prevSecurity) ? "" : prevSni;
  };

  const changeKernel = (kernelType: string) => {
    const info = caps?.kernels.find((k) => k.type === kernelType);
    const first = presetsFor(caps, kernelType)[0];

    setForm((prev) => {
      const next: InboundForm = {
        ...prev,
        kernelType,
        ssSubscriptionUsers: kernelType === "xray" && prev.ssSubscriptionUsers,
        outboundBindIp:
          kernelType === "xray" || kernelType === "singbox"
            ? prev.outboundBindIp
            : "",
        outboundIpStrategy:
          kernelType === "xray" ||
          kernelType === "singbox" ||
          kernelType === "mieru"
            ? prev.outboundIpStrategy
            : "auto",
      };

      if (info?.protocols?.some((p) => p.protocol === prev.protocol)) {
        return next;
      }
      if (first) return applyPreset(next, first, caps);
      const proto = info?.protocols?.[0];

      return {
        ...next,
        protocol: proto?.protocol ?? prev.protocol,
        transportType: proto?.transports[0]?.type ?? "tcp",
        securityType: proto?.transports[0]?.securities[0] ?? "none",
      };
    });
  };

  const pickSecurity = (secs: string[], current: string) =>
    secs.includes(current) ? current : (secs[0] ?? "none");

  const supportsCdn = (protocol: string, transport: string, security: string) =>
    ["vless", "vmess", "trojan"].includes(protocol) &&
    ["ws", "grpc", "xhttp"].includes(transport) &&
    (security === "tls" || security === "none");
  const cdnSupported = supportsCdn(
    form.protocol,
    form.transportType,
    form.securityType,
  );

  const cdnPortWarnings = useMemo(() => {
    if (!cdnSupported || !form.cdnEnabled) return [];

    const warnings: string[] = [];
    const listenRaw = form.port.trim();
    const listenPort = listenRaw ? Number(listenRaw) : 0;
    const validListenPort =
      Number.isInteger(listenPort) && listenPort >= 1 && listenPort <= 65535;
    const edgeRaw = form.cdnEdgePort.trim();
    const manualEdgePort = edgeRaw ? Number(edgeRaw) : 0;
    const validManualEdge =
      Number.isInteger(manualEdgePort) &&
      manualEdgePort >= 1 &&
      manualEdgePort <= 65535;
    const effectiveEdgePort = validManualEdge
      ? manualEdgePort
      : validListenPort && isCFProxyPort(listenPort)
        ? listenPort
        : 443;
    const domainLabel =
      form.cdnDomain.trim() || form.sni.trim() || "该 CF 域名";

    if (validListenPort && !isCFProxyPort(listenPort)) {
      warnings.push(
        `源站监听端口 ${listenPort} 不在 Cloudflare 支持的代理端口白名单内（HTTPS：${CF_HTTPS_PORTS.join("/")}；HTTP：${CF_HTTP_PORTS.join("/")}）。不能留空直连回源，必须在 Cloudflare 控制台为 ${domainLabel} 配置 Origin Rules（将边缘端口 ${effectiveEdgePort} 回源重写为 ${listenPort}），否则回源会直接报 521。`,
      );
    }

    if (validManualEdge && validListenPort && manualEdgePort !== listenPort) {
      warnings.push(
        `CF 边缘端口（${manualEdgePort}）与源站监听端口（${listenPort}）不一致，需在 Cloudflare Origin Rules 中将 ${manualEdgePort} 回源重写为 ${listenPort}，否则原域名兜底节点及未写端口的自定义优选连接将报 521。`,
      );
    }

    const poolAndCustomPorts = new Set<number>();
    const selectedPool = form.cdnPoolId
      ? cfPools.find((p) => String(p.id) === form.cdnPoolId)
      : undefined;

    if (selectedPool) {
      const defPort =
        selectedPool.defaultPort >= 1 && selectedPool.defaultPort <= 65535
          ? selectedPool.defaultPort
          : 443;

      if ((selectedPool.entries ?? []).length > 0) {
        for (const e of selectedPool.entries) {
          if (e.port >= 1 && e.port <= 65535) {
            poolAndCustomPorts.add(e.port);
          }
        }
      }
      poolAndCustomPorts.add(defPort);
    }

    if (form.cdnCustomEntries.trim()) {
      for (const p of extractCustomEntryPorts(
        form.cdnCustomEntries,
        effectiveEdgePort,
      )) {
        poolAndCustomPorts.add(p);
      }
    }

    const mismatchPorts = Array.from(poolAndCustomPorts)
      .filter((p) => validListenPort && p !== listenPort)
      .sort((a, b) => a - b);

    if (mismatchPorts.length > 0) {
      const poolPortText = mismatchPorts.join(" / ");
      const primaryPort = mismatchPorts.includes(443) ? 443 : mismatchPorts[0];

      warnings.push(
        `当前入站监听端口为 ${listenPort}，但所选 CF 优选池/优选地址使用 ${poolPortText} 端口（通常为 443）。Cloudflare 默认会按 ${primaryPort} 回源到源站：请将源站端口改为 ${primaryPort}，或在 Cloudflare 控制台为 ${domainLabel} 配置 Origin Rules（将目标端口 ${primaryPort} 重写为 ${listenPort}），否则优选节点会报 521。`,
      );
    }

    return warnings;
  }, [
    cdnSupported,
    cfPools,
    form.cdnCustomEntries,
    form.cdnDomain,
    form.cdnEdgePort,
    form.cdnEnabled,
    form.cdnPoolId,
    form.port,
    form.sni,
  ]);

  const changeProtocol = (protocol: string) => {
    const cap = protocolCap(caps, form.kernelType, protocol);
    const transport = cap?.transports.some((t) => t.type === form.transportType)
      ? form.transportType
      : (cap?.transports[0]?.type ?? "tcp");
    const secs =
      cap?.transports.find((t) => t.type === transport)?.securities ?? [];

    setForm((prev) => {
      const security = pickSecurity(secs, prev.securityType);
      const keepCdn = supportsCdn(protocol, transport, security);

      return {
        ...prev,
        protocol,
        ssSubscriptionUsers:
          protocol === "shadowsocks" && prev.ssSubscriptionUsers,
        transportType: transport,
        securityType: security,
        sni: nextSni(prev.securityType, prev.sni, security),
        cdnEnabled: keepCdn ? prev.cdnEnabled : false,
        name:
          prev.name.trim() && isAutoName(prev.name)
            ? (PROTOCOL_LABELS[protocol] ?? protocol)
            : prev.name,
      };
    });
  };

  const changeTransport = (transportType: string) => {
    const secs =
      transports.find((t) => t.type === transportType)?.securities ?? [];

    setForm((prev) => {
      const security = pickSecurity(secs, prev.securityType);
      const keepCdn = supportsCdn(prev.protocol, transportType, security);

      return {
        ...prev,
        transportType,
        securityType: security,
        sni: nextSni(prev.securityType, prev.sni, security),
        cdnEnabled: keepCdn ? prev.cdnEnabled : false,
      };
    });
  };

  const changeSecurity = (securityType: string) => {
    setForm((prev) => {
      const keepCdn = supportsCdn(
        prev.protocol,
        prev.transportType,
        securityType,
      );

      return {
        ...prev,
        securityType,
        sni: nextSni(prev.securityType, prev.sni, securityType),
        cdnEnabled: keepCdn ? prev.cdnEnabled : false,
      };
    });
  };

  const validate = (): string | null => {
    if (!form.nodeId) return "请选择服务器";
    if (!installedKernel) return "该服务器还没有安装所选内核";
    if (!form.name.trim()) return "请输入名称";
    if (form.shareAddressMode === "custom" && !form.shareHost.trim())
      return "请输入自定义分享地址";
    if (form.shareAddressMode === "ipv4" && !shareV4)
      return "请先在服务器设置 IPv4 地址";
    if (form.shareAddressMode === "ipv6" && !shareV6)
      return "请先在服务器设置 IPv6 地址";
    if (form.shareAddressMode === "dual" && (!shareV4 || !shareV6))
      return "双栈导出需要服务器同时设置 IPv4 和 IPv6 地址";
    if (form.port.trim()) {
      const port = Number(form.port);

      if (!Number.isInteger(port) || port < 1 || port > 65535) {
        return "端口必须在 1-65535 之间";
      }
    }
    if (form.sharePort.trim()) {
      const sp = Number(form.sharePort);

      if (!Number.isInteger(sp) || sp < 1 || sp > 65535) {
        return "分享端口必须在 1-65535 之间";
      }
    }
    if (
      form.securityType === "tls" &&
      !form.sni.trim() &&
      !(form.cdnEnabled && form.cdnDomain.trim()) &&
      !sniOptionalProtocols.includes(form.protocol)
    ) {
      return "TLS 需要填写域名";
    }
    if (form.securityType === "tls" && certMode === "acme") {
      if (!form.sni.trim()) return "自动申请证书需要填写解析到该服务器的域名";
      const needKey = !(isEdit && form.acmeDnsSet);

      if (form.acmeDns === "cloudflare" && needKey && !form.acmeDnsKey.trim()) {
        return "请填写 Cloudflare API Token";
      }
      if (
        form.acmeDns === "alidns" &&
        needKey &&
        (!form.acmeDnsKey.trim() || !form.acmeDnsSecret.trim())
      ) {
        return "请填写阿里云 AccessKey ID 和 Secret";
      }
    }
    if (form.protocol === "hysteria2" && form.portHopping.trim()) {
      const m = form.portHopping.trim().match(/^(\d+)\s*[-:]\s*(\d+)$/);

      if (
        !m ||
        Number(m[1]) < 1024 ||
        Number(m[2]) > 65535 ||
        Number(m[1]) >= Number(m[2])
      ) {
        return "端口跳跃格式为 起始-结束（1024-65535），例如 20000-30000";
      }
    }
    if (form.protocol === "hysteria2" && form.obfsPassword.trim()) {
      const pw = form.obfsPassword.trim();

      if (pw.length > 128 || /[\s,"]/.test(pw)) {
        return "Salamander 混淆密码不能包含空白、逗号或引号，且长度不超过 128";
      }
    }
    if (form.protocol === "mieru" && form.mieruMtu.trim()) {
      const mtu = Number(form.mieruMtu);

      if (!Number.isInteger(mtu) || mtu < 1280 || mtu > 1500) {
        return "Mieru MTU 应在 1280-1500 之间";
      }
    }
    if (form.securityType === "tls" && certMode === "file") {
      if (!form.certFile.trim() || !form.keyFile.trim()) {
        return "请填写证书和私钥在服务器上的路径";
      }
    }
    if (form.securityType === "tls" && certMode === "pem") {
      const hasAny = form.certPem.trim() !== "" || form.keyPem.trim() !== "";
      const hasBoth = form.certPem.trim() !== "" && form.keyPem.trim() !== "";

      if (hasAny && !hasBoth) {
        return "请同时填写 PEM 证书和私钥内容";
      }
      if ((!isEdit || !form.certPemSet) && !hasBoth) {
        return "请粘贴 PEM 证书和私钥内容";
      }
    }
    if (form.cdnEnabled) {
      if (!cdnSupported) {
        return "当前协议或传输方式不支持 Cloudflare CDN";
      }
      if (!form.cdnDomain.trim() && !form.sni.trim()) {
        return "开启 Cloudflare CDN 需要填写已开启橙色云的域名";
      }
      if (form.cdnEdgePort.trim()) {
        const edgePort = Number(form.cdnEdgePort);

        if (!Number.isInteger(edgePort) || edgePort < 1 || edgePort > 65535) {
          return "Cloudflare 边缘端口必须在 1-65535 之间";
        }
      }
      if (form.cdnOnlyCfOrigin && selectedNode?.nftError) {
        return `该服务器无法使用 Cloudflare 回源白名单：${selectedNode.nftError}`;
      }
    }
    if (form.protocol !== "tsubasa" && form.extra.trim()) {
      try {
        const parsed = JSON.parse(form.extra);

        if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
          return "高级配置必须是 JSON 对象";
        }
      } catch {
        return "高级配置不是合法的 JSON";
      }
    }

    return null;
  };

  const submit = async () => {
    const err = validate();

    if (err) {
      toast.error(err);
      // The field may be in the folded section.
      setShowAdvanced(true);

      return;
    }
    setSaving(true);
    try {
      const payload = toPayload({
        ...form,
        sni: form.sni.trim() || (form.cdnEnabled ? form.cdnDomain.trim() : ""),
        certMode,
        snellVersion: form.snellVersion || defaultSnellVersion,
      });
      const res = isEdit
        ? await updateInbound(payload)
        : await createInbound(payload);

      if (res.code !== 0) {
        const prev = inbounds.find((i) => i.id === form.id);

        if (
          isEdit &&
          prev &&
          (await savedDespiteDrop(res, prev.id, prev.updatedTime))
        ) {
          toast.success(DROP_NOTICE, { duration: 6000 });
          onOpenChange(false);
          onSaved();

          return;
        }
        toast.error(res.msg || "保存失败");

        return;
      }
      if (res.msg && res.msg !== "操作成功") {
        toast(res.msg, { icon: "⚠️", duration: 6000 });
      } else {
        toast.success(isEdit ? "已保存并下发" : "已创建并下发");
      }
      onOpenChange(false);
      onSaved();
    } finally {
      setSaving(false);
    }
  };

  const nodeOptions = eligibleNodes(nodes);

  return (
    <Modal
      classNames={{
        base: "!w-[calc(100%-32px)] !mx-auto sm:!w-full overflow-hidden",
      }}
      isOpen={isOpen}
      placement="center"
      scrollBehavior="inside"
      size="2xl"
      onOpenChange={onOpenChange}
    >
      <ModalContent>
        {(onClose) => (
          <>
            <ModalHeader>
              <h2 className="text-base font-semibold">
                {isEdit ? "编辑入站" : "新建入站"}
              </h2>
            </ModalHeader>
            <ModalBody>
              <div className="space-y-4">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <Select
                    isDisabled={isEdit}
                    label="服务器"
                    placeholder="选择服务器"
                    selectedKeys={form.nodeId ? [form.nodeId] : []}
                    onSelectionChange={(keys) =>
                      setForm((prev) => ({
                        ...prev,
                        nodeId: String(Array.from(keys)[0] ?? ""),
                        outboundBindIp: "",
                      }))
                    }
                  >
                    {nodeOptions.map((n) => (
                      <SelectItem
                        key={String(n.id)}
                        textValue={
                          n.status === 1 ? n.name : `${n.name}（离线）`
                        }
                      >
                        {n.status === 1 ? n.name : `${n.name}（离线）`}
                      </SelectItem>
                    ))}
                  </Select>
                  <Select
                    isDisabled={isEdit}
                    label="内核"
                    selectedKeys={[form.kernelType]}
                    onSelectionChange={(keys) =>
                      changeKernel(String(Array.from(keys)[0] ?? "xray"))
                    }
                  >
                    {implementedKernels.map((k) => (
                      <SelectItem key={k.type} textValue={k.name}>
                        {k.name}
                      </SelectItem>
                    ))}
                  </Select>
                </div>

                {form.nodeId && !installedKernel && (
                  <div className="flex items-center justify-between gap-3 rounded-lg bg-warning/10 px-3 py-2 text-sm">
                    <span className="text-warning-700 dark:text-warning-400">
                      该服务器还没有安装 {kernelInfo?.name ?? form.kernelType}
                    </span>
                    <Button
                      color="warning"
                      size="sm"
                      variant="flat"
                      onPress={() =>
                        onInstallKernel(Number(form.nodeId), form.kernelType)
                      }
                    >
                      去安装
                    </Button>
                  </div>
                )}

                {!isEdit && (
                  <div>
                    <p className="mb-1.5 text-sm text-default-600">模板</p>
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                      {(() => {
                        const all = presetsFor(caps, form.kernelType);
                        const isActive = (p: (typeof all)[number]) =>
                          form.protocol === p.protocol &&
                          form.transportType === p.transport &&
                          form.securityType === p.security &&
                          Boolean(p.cdnDefault) === form.cdnEnabled;
                        // Keep a chosen template in view even when folded.
                        const folded =
                          !showAllPresets &&
                          all.length > PRESETS_SHOWN + 1 &&
                          !all.slice(PRESETS_SHOWN).some(isActive);
                        const shown = folded
                          ? all.slice(0, PRESETS_SHOWN)
                          : all;

                        return (
                          <>
                            {shown.map((p) => (
                              <button
                                key={p.key}
                                className={`rounded-lg border px-3 py-2 text-left transition-colors ${
                                  isActive(p)
                                    ? "border-foreground"
                                    : "border-divider hover:bg-default-50"
                                }`}
                                type="button"
                                onClick={() =>
                                  setForm((prev) => applyPreset(prev, p, caps))
                                }
                              >
                                <div className="text-sm">{p.label}</div>
                                <div className="truncate text-xs text-default-400">
                                  {p.description}
                                </div>
                              </button>
                            ))}
                            {folded && (
                              <button
                                className="flex items-center gap-1 rounded-lg border border-dashed border-divider px-3 py-2 text-left text-sm text-default-500 transition-colors hover:bg-default-50 hover:text-foreground"
                                type="button"
                                onClick={() => setShowAllPresets(true)}
                              >
                                更多模板（{all.length - PRESETS_SHOWN}）
                                <ChevronDown className="h-4 w-4" />
                              </button>
                            )}
                          </>
                        );
                      })()}
                    </div>
                  </div>
                )}

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <Input
                    label="名称"
                    placeholder="例如：东京-Reality"
                    value={form.name}
                    variant="bordered"
                    onChange={(e) => set("name", e.target.value)}
                  />
                  <Input
                    description={
                      form.cdnEnabled
                        ? "独立主机 443 未被占用时推荐直接用 443，兼容所有 443 优选池且免配 Origin Rules"
                        : undefined
                    }
                    label="端口"
                    placeholder={
                      selectedNodePortRange
                        ? `留空在 ${selectedNodePortRange} 内随机`
                        : "留空随机"
                    }
                    type="number"
                    value={form.port}
                    variant="bordered"
                    onChange={(e) => set("port", e.target.value)}
                  />
                </div>
                {portOutsideServerRange && (
                  <p className="text-xs text-warning">
                    端口 {enteredPort} 不在服务器可用端口范围（
                    {selectedNodePortRange}）内，请确认防火墙或 NAT 已放行
                  </p>
                )}

                {(form.protocol === "socks" || form.protocol === "http") && (
                  <p className="text-xs text-warning">
                    {PROTOCOL_LABELS[form.protocol]}
                    不加密，流量和密码都是明文，适合内网或经加密线路中转后使用
                  </p>
                )}
                {form.securityType === "tls" && (
                  <div className="space-y-3 rounded-lg border border-divider p-3">
                    <p className="text-sm font-medium">TLS</p>
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                      <Input
                        label="域名 (SNI)"
                        placeholder={
                          sniOptionalProtocols.includes(form.protocol) &&
                          certMode === "self"
                            ? "留空使用 www.bing.com（自签）"
                            : "node.example.com"
                        }
                        value={form.sni}
                        variant="bordered"
                        onChange={(e) => {
                          const next = e.target.value;

                          setForm((prev) => ({
                            ...prev,
                            sni: next,
                            cdnDomain:
                              prev.cdnEnabled &&
                              (!prev.cdnDomain || prev.cdnDomain === prev.sni)
                                ? next
                                : prev.cdnDomain,
                          }));
                        }}
                      />
                      <Select
                        label="证书"
                        selectedKeys={[certMode]}
                        onSelectionChange={(keys) =>
                          set(
                            "certMode",
                            String(Array.from(keys)[0] ?? certMode),
                          )
                        }
                      >
                        {certModes.map((m) => (
                          <SelectItem
                            key={m}
                            textValue={CERT_MODE_LABELS[m] ?? m}
                          >
                            {CERT_MODE_LABELS[m] ?? m}
                          </SelectItem>
                        ))}
                      </Select>
                    </div>
                    {certMode === "acme" && (
                      <div className="space-y-3">
                        <p className="text-xs text-default-500">
                          由 sing-box 向 Let&apos;s Encrypt
                          申请并自动续期，域名需要解析到该服务器。 HTTP
                          验证要求服务器 80 端口可从公网访问；用 DNS
                          验证则不需要。
                        </p>
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <Input
                            label="邮箱（可选）"
                            placeholder="用于证书到期提醒"
                            value={form.acmeEmail}
                            variant="bordered"
                            onChange={(e) => set("acmeEmail", e.target.value)}
                          />
                          <Select
                            label="验证方式"
                            selectedKeys={[form.acmeDns || "http"]}
                            onSelectionChange={(keys) => {
                              const v = String(Array.from(keys)[0] ?? "http");

                              setForm((prev) => ({
                                ...prev,
                                acmeDns: v === "http" ? "" : v,
                                acmeDnsKey: "",
                                acmeDnsSecret: "",
                                acmeDnsSet: false,
                              }));
                            }}
                          >
                            {Object.entries(ACME_DNS_LABELS).map(
                              ([k, label]) => (
                                <SelectItem key={k || "http"} textValue={label}>
                                  {label}
                                </SelectItem>
                              ),
                            )}
                          </Select>
                        </div>
                        {form.acmeDns && (
                          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                            <Input
                              label={
                                form.acmeDns === "cloudflare"
                                  ? "API Token"
                                  : "AccessKey ID"
                              }
                              placeholder={
                                form.acmeDnsSet
                                  ? "已保存，留空不修改"
                                  : undefined
                              }
                              type="password"
                              value={form.acmeDnsKey}
                              variant="bordered"
                              onChange={(e) =>
                                set("acmeDnsKey", e.target.value)
                              }
                            />
                            {form.acmeDns === "alidns" && (
                              <Input
                                label="AccessKey Secret"
                                placeholder={
                                  form.acmeDnsSet
                                    ? "已保存，留空不修改"
                                    : undefined
                                }
                                type="password"
                                value={form.acmeDnsSecret}
                                variant="bordered"
                                onChange={(e) =>
                                  set("acmeDnsSecret", e.target.value)
                                }
                              />
                            )}
                          </div>
                        )}
                      </div>
                    )}
                    {certMode === "file" && (
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                        <Input
                          label="证书路径"
                          placeholder="/etc/ssl/fullchain.pem"
                          value={form.certFile}
                          variant="bordered"
                          onChange={(e) => set("certFile", e.target.value)}
                        />
                        <Input
                          label="私钥路径"
                          placeholder="/etc/ssl/privkey.pem"
                          value={form.keyFile}
                          variant="bordered"
                          onChange={(e) => set("keyFile", e.target.value)}
                        />
                      </div>
                    )}
                    {certMode === "pem" && (
                      <div className="space-y-3">
                        <p className="text-xs text-default-500">
                          可直接粘贴 Cloudflare 15 年源服务器证书（Origin
                          Certificate）或任意受信任证书的 PEM
                          文本，保存后直接随配置内联下发到节点，无需登录服务器放文件。
                        </p>
                        <Textarea
                          label="证书内容 (PEM)"
                          minRows={3}
                          placeholder={
                            isEdit && form.certPemSet
                              ? "已保存证书，留空不修改"
                              : "-----BEGIN CERTIFICATE-----"
                          }
                          value={form.certPem}
                          variant="bordered"
                          onChange={(e) => set("certPem", e.target.value)}
                        />
                        <Textarea
                          label="私钥内容 (PEM)"
                          minRows={3}
                          placeholder={
                            isEdit && form.certPemSet
                              ? "已保存私钥，留空不修改"
                              : "-----BEGIN PRIVATE KEY-----"
                          }
                          value={form.keyPem}
                          variant="bordered"
                          onChange={(e) => set("keyPem", e.target.value)}
                        />
                      </div>
                    )}
                    {form.protocol !== "hysteria2" &&
                      form.protocol !== "tuic" &&
                      (form.protocol !== "naive" ? (
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <Input
                            label="ALPN（可选）"
                            placeholder="h2,http/1.1"
                            value={form.alpn}
                            variant="bordered"
                            onChange={(e) => set("alpn", e.target.value)}
                          />
                          {renderFingerprintSelect()}
                        </div>
                      ) : (
                        <Input
                          label="ALPN（可选）"
                          placeholder="h2,http/1.1"
                          value={form.alpn}
                          variant="bordered"
                          onChange={(e) => set("alpn", e.target.value)}
                        />
                      ))}
                    {form.protocol !== "naive" && (
                      <div className="space-y-3 border-t border-divider/60 pt-3">
                        <div className="flex items-start justify-between gap-3">
                          <div>
                            <p className="text-sm font-medium">
                              服务端 ECH（加密 ClientHello）
                            </p>
                            <p className="text-xs text-default-500">
                              TLS 1.3 加密真实 SNI，外层仅暴露公开域名（支持
                              Xray / sing-box 入站与 Mihomo / sing-box / Xray
                              客户端）
                            </p>
                          </div>
                          <Switch
                            isSelected={form.echEnabled}
                            size="sm"
                            onValueChange={(v) => set("echEnabled", v)}
                          />
                        </div>
                        {form.echEnabled && (
                          <div className="space-y-3">
                            {form.cdnEnabled && (
                              <p className="rounded-md bg-warning/10 px-2.5 py-2 text-xs text-warning-700 dark:text-warning-400">
                                提示：已启用 Cloudflare CDN 的节点在客户端连接
                                CF 边缘时使用下方「启用客户端
                                ECH」，服务端此处仅作用于直连/中转源站。
                              </p>
                            )}
                            <Input
                              description="握手外层明文展示的公开域名；若下方粘贴已有私钥将自动与私钥内嵌域名同步"
                              label="外层公开域名 (Public Name)"
                              placeholder="cloudflare-ech.com"
                              value={form.echPublicName}
                              variant="bordered"
                              onChange={(e) =>
                                set("echPublicName", e.target.value)
                              }
                            />
                            <Textarea
                              description="可留空由面板自动生成；重新生成密钥请使用列表菜单「重置凭据」"
                              label="ECH 服务端密钥（可选）"
                              minRows={2}
                              placeholder={
                                isEdit && form.echKeysSet
                                  ? "已保存服务端 ECH 密钥，留空不修改（修改公开域名后自动重新生成）"
                                  : "留空自动生成；支持粘贴 Base64 或 BEGIN ECH KEYS PEM"
                              }
                              value={form.echServerKeys}
                              variant="bordered"
                              onChange={(e) =>
                                set("echServerKeys", e.target.value)
                              }
                            />
                            {form.echConfigList && (
                              <div className="flex items-end gap-2">
                                <Input
                                  readOnly
                                  label="ECH ConfigList (客户端公钥)"
                                  value={form.echConfigList}
                                  variant="bordered"
                                />
                                <Button
                                  isIconOnly
                                  aria-label="复制 ECH ConfigList"
                                  size="sm"
                                  variant="bordered"
                                  onPress={() => {
                                    void navigator.clipboard
                                      ?.writeText(form.echConfigList)
                                      .then(() =>
                                        toast.success("已复制 ECH ConfigList"),
                                      )
                                      .catch(() =>
                                        toast.error("复制失败，请手动复制"),
                                      );
                                  }}
                                >
                                  <Copy className="h-4 w-4" />
                                </Button>
                              </div>
                            )}
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )}

                {cdnSupported && (
                  <div className="space-y-3 rounded-lg border border-divider p-3">
                    <div className="flex items-start justify-between gap-3">
                      <div>
                        <p className="text-sm font-medium">
                          Cloudflare CDN / 优选加速
                        </p>
                        <p className="text-xs text-default-500">
                          套 Cloudflare
                          橙色云回源并结合优选池展开多条高速节点；服务端无需装额外程序
                        </p>
                      </div>
                      <Switch
                        isSelected={form.cdnEnabled}
                        size="sm"
                        onValueChange={(v) =>
                          setForm((prev) => ({
                            ...prev,
                            cdnEnabled: v,
                            cdnDomain:
                              v && !prev.cdnDomain ? prev.sni : prev.cdnDomain,
                          }))
                        }
                      />
                    </div>
                    {form.cdnEnabled && (
                      <div className="space-y-3 pt-1">
                        <p className="rounded-md bg-warning/10 px-2.5 py-2 text-xs text-warning-700 dark:text-warning-400">
                          合规与安全建议：请使用备用 Cloudflare
                          账号与闲置域名并开启橙色云（自签证书在 CF 选
                          Full，粘贴 Origin PEM 选 Full
                          Strict）；建议配合分流屏蔽 BT
                          流量，避免大流量拉流触发风控。
                        </p>
                        {cdnPortWarnings.length > 0 && (
                          <div className="rounded-md border border-warning/40 bg-warning/10 px-3 py-2.5 text-xs text-warning-700 dark:text-warning-300 space-y-1.5">
                            <div className="flex items-start gap-2">
                              <AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" />
                              <div className="space-y-1">
                                <p className="font-semibold">
                                  端口不一致 / Origin Rules
                                  风险提示（不阻断保存）
                                </p>
                                <p className="text-warning-700/90 dark:text-warning-300/90">
                                  核心原理：Cloudflare
                                  默认按客户端连接的边缘端口（以及优选池使用的端口）以相同端口回源到源站；不一致时必须在
                                  Cloudflare Origin Rules 配置端口重写，否则会报
                                  521。
                                </p>
                                <ul className="list-disc pl-4 space-y-1">
                                  {cdnPortWarnings.map((msg, idx) => (
                                    <li key={idx}>{msg}</li>
                                  ))}
                                </ul>
                              </div>
                            </div>
                          </div>
                        )}
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <Input
                            description="已解析到该服务器并点亮橙色云的域名"
                            label="Cloudflare 域名"
                            placeholder="cdn.example.com"
                            value={form.cdnDomain}
                            variant="bordered"
                            onChange={(e) => {
                              const next = e.target.value;

                              setForm((prev) => ({
                                ...prev,
                                cdnDomain: next,
                                sni:
                                  prev.securityType === "tls" &&
                                  (!prev.sni || prev.sni === prev.cdnDomain)
                                    ? next
                                    : prev.sni,
                              }));
                            }}
                          />
                          <Select
                            label="绑定 CF 优选池"
                            selectedKeys={[form.cdnPoolId || "0"]}
                            onSelectionChange={(keys) => {
                              const v = String(Array.from(keys)[0] ?? "0");

                              set("cdnPoolId", v === "0" ? "" : v);
                            }}
                          >
                            <SelectItem
                              key="0"
                              textValue="不绑定（仅自定义或原域名）"
                            >
                              不绑定（仅自定义或原域名）
                            </SelectItem>
                            {cfPools.map((p) => (
                              <SelectItem
                                key={String(p.id)}
                                textValue={`${p.name}（${p.entryCount} 条）`}
                              >
                                {p.name}（{p.entryCount} 条
                                {p.enabled ? "" : " · 已停用"}）
                              </SelectItem>
                            ))}
                          </Select>
                        </div>
                        <Textarea
                          description="可选，单入站补充优选 IP / 优选域名，每行一条（支持 IP:端口#备注）"
                          label="额外自定义优选地址（可选）"
                          minRows={2}
                          placeholder={
                            "104.16.132.229:443#自选\ncf.877774.xyz:443#优选域名"
                          }
                          value={form.cdnCustomEntries}
                          variant="bordered"
                          onChange={(e) =>
                            set("cdnCustomEntries", e.target.value)
                          }
                        />
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <Input
                            description="仅用于原域名兜底节点（keepOriginHost）及未写端口的自定义优选条目，不影响已绑定优选池自带/默认端口（一般为 443）；留空自动"
                            label="CF 边缘端口（可选）"
                            placeholder="443 / 2053 / 8443"
                            type="number"
                            value={form.cdnEdgePort}
                            variant="bordered"
                            onChange={(e) => set("cdnEdgePort", e.target.value)}
                          />
                          <Select
                            label="边缘 TLS"
                            selectedKeys={[form.cdnEdgeTls]}
                            onSelectionChange={(keys) =>
                              set(
                                "cdnEdgeTls",
                                String(
                                  Array.from(keys)[0] ?? "auto",
                                ) as InboundForm["cdnEdgeTls"],
                              )
                            }
                          >
                            <SelectItem
                              key="auto"
                              textValue="自动（按边缘端口判断）"
                            >
                              自动（按边缘端口判断）
                            </SelectItem>
                            <SelectItem key="on" textValue="强制开启 TLS">
                              强制开启 TLS
                            </SelectItem>
                            <SelectItem
                              key="off"
                              textValue="关闭 TLS（80/8080 明文）"
                            >
                              关闭 TLS（80/8080 明文）
                            </SelectItem>
                          </Select>
                        </div>
                        <div className="flex items-start gap-2">
                          <Switch
                            isSelected={form.cdnKeepOriginHost}
                            size="sm"
                            onValueChange={(v) => set("cdnKeepOriginHost", v)}
                          />
                          <div>
                            <p className="text-sm">保留原域名兜底节点</p>
                            <p className="text-xs text-default-500">
                              绑定优选池后仍保留一条直接连接 CF
                              域名的节点用于兜底
                            </p>
                          </div>
                        </div>
                        <div className="flex items-start gap-2">
                          <Switch
                            isDisabled={
                              !!selectedNode?.nftError && !form.cdnOnlyCfOrigin
                            }
                            isSelected={form.cdnOnlyCfOrigin}
                            size="sm"
                            onValueChange={(v) => set("cdnOnlyCfOrigin", v)}
                          />
                          <div>
                            <p className="text-sm">
                              仅放行 Cloudflare 官方回源 IP（防扫保护）
                            </p>
                            <p className="text-xs text-default-500">
                              下发 nftables 白名单，仅允许 Cloudflare
                              官方回源网段访问该端口
                            </p>
                            {selectedNode?.nftError ? (
                              <p className="text-xs text-danger mt-0.5">
                                该服务器无法使用：{selectedNode.nftError}
                              </p>
                            ) : null}
                          </div>
                        </div>
                        <div className="space-y-3 border-t border-divider/60 pt-3">
                          <div className="flex items-start gap-2">
                            <Switch
                              isDisabled={form.cdnEdgeTls === "off"}
                              isSelected={
                                form.cdnEdgeTls !== "off" && form.cdnEchEnabled
                              }
                              size="sm"
                              onValueChange={(v) => set("cdnEchEnabled", v)}
                            />
                            <div>
                              <p className="text-sm">
                                启用客户端 ECH（隐藏 CDN 真实 SNI）
                              </p>
                              <p className="text-xs text-default-500">
                                Cloudflare 边缘原生支持 ECH：源站无需配置 ECH
                                密钥，Mihomo / sing-box / Xray
                                订阅自动开启加密握手
                              </p>
                            </div>
                          </div>
                          {form.cdnEdgeTls !== "off" && form.cdnEchEnabled && (
                            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                              <Input
                                description="DNS HTTPS 记录查询域名；Mihomo 留空默认使用 CDN 域名"
                                label="ECH 查询域名（可选）"
                                placeholder="cloudflare-ech.com 或留空"
                                value={form.cdnEchQuerySni}
                                variant="bordered"
                                onChange={(e) =>
                                  set("cdnEchQuerySni", e.target.value)
                                }
                              />
                              <Input
                                description="留空由 Mihomo/sing-box 自动查 DNS；Xray 分享链接默认用阿里 DoH"
                                label="ECH 配置或 DoH（可选）"
                                placeholder="https://dns.alidns.com/dns-query 或 Base64"
                                value={form.cdnEchConfigList}
                                variant="bordered"
                                onChange={(e) =>
                                  set("cdnEchConfigList", e.target.value)
                                }
                              />
                            </div>
                          )}
                        </div>
                      </div>
                    )}
                  </div>
                )}

                <button
                  aria-expanded={showAdvanced}
                  className="flex items-center gap-1 whitespace-nowrap text-sm text-default-500 hover:text-foreground"
                  type="button"
                  onClick={() => setShowAdvanced((v) => !v)}
                >
                  <ChevronRight
                    className={`h-4 w-4 transition-transform ${showAdvanced ? "rotate-90" : ""}`}
                  />
                  高级设置
                  {!showAdvanced && (
                    <span className="hidden text-xs text-default-400 sm:inline">
                      （协议、传输、UUID、密钥、监听、限速与中转；留空自动生成）
                    </span>
                  )}
                </button>
                {showAdvanced && (
                  <div className="space-y-4">
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                      <Select
                        label="协议"
                        selectedKeys={[form.protocol]}
                        onSelectionChange={(keys) =>
                          changeProtocol(String(Array.from(keys)[0] ?? "vless"))
                        }
                      >
                        {(kernelInfo?.protocols ?? []).map((p) => (
                          <SelectItem
                            key={p.protocol}
                            textValue={
                              PROTOCOL_LABELS[p.protocol] ?? p.protocol
                            }
                          >
                            {PROTOCOL_LABELS[p.protocol] ?? p.protocol}
                          </SelectItem>
                        ))}
                      </Select>
                      <Select
                        isDisabled={transports.length <= 1}
                        label="传输"
                        selectedKeys={[form.transportType]}
                        onSelectionChange={(keys) =>
                          changeTransport(String(Array.from(keys)[0] ?? "tcp"))
                        }
                      >
                        {transports.map((t) => (
                          <SelectItem
                            key={t.type}
                            textValue={TRANSPORT_LABELS[t.type] ?? t.type}
                          >
                            {TRANSPORT_LABELS[t.type] ?? t.type}
                          </SelectItem>
                        ))}
                      </Select>
                      <Select
                        isDisabled={securities.length <= 1}
                        label="安全"
                        selectedKeys={[form.securityType]}
                        onSelectionChange={(keys) =>
                          changeSecurity(String(Array.from(keys)[0] ?? "none"))
                        }
                      >
                        {securities.map((s) => (
                          <SelectItem
                            key={s}
                            textValue={SECURITY_LABELS[s] ?? s}
                          >
                            {SECURITY_LABELS[s] ?? s}
                          </SelectItem>
                        ))}
                      </Select>
                    </div>

                    {uuidProtocols.includes(form.protocol) && (
                      <Input
                        label="UUID"
                        placeholder="留空自动生成"
                        value={form.uuid}
                        variant="bordered"
                        onChange={(e) => set("uuid", e.target.value)}
                      />
                    )}
                    {vlessEncAllowed(form) && (
                      <div className="flex items-start gap-2">
                        <Switch
                          isSelected={form.vlessEnc}
                          size="sm"
                          onValueChange={(v) => set("vlessEnc", v)}
                        />
                        <div>
                          <p className="text-sm">
                            VLESS Encryption（抗量子加密）
                          </p>
                          <p className="text-xs text-default-500">
                            不用证书也能防探测，密钥自动生成。客户端需要 Xray
                            25.9+（v2rayN 等）、Mihomo 或 Surge
                            6+；sing-box、Loon 等客户端的订阅里会略过它
                          </p>
                        </div>
                      </div>
                    )}
                    {visionAllowed(form) && (
                      <div className="flex items-center gap-2">
                        <Switch
                          isSelected={form.flowVision}
                          size="sm"
                          onValueChange={(v) => set("flowVision", v)}
                        />
                        <span className="text-sm">启用 XTLS Vision 流控</span>
                      </div>
                    )}
                    {form.protocol === "shadowsocks" && (
                      <Select
                        label="加密方式"
                        selectedKeys={[form.method]}
                        onSelectionChange={(keys) =>
                          setForm((prev) => {
                            const next = {
                              ...prev,
                              method: String(
                                Array.from(keys)[0] ?? prev.method,
                              ),
                              password: "",
                            };

                            return {
                              ...next,
                              ssSubscriptionUsers:
                                ssSubscriptionUsersAllowed(next) &&
                                prev.ssSubscriptionUsers,
                            };
                          })
                        }
                      >
                        {(caps?.ssMethods ?? []).map((m) => (
                          <SelectItem key={m} textValue={m}>
                            {m}
                          </SelectItem>
                        ))}
                      </Select>
                    )}
                    {usernameProtocols.includes(form.protocol) && (
                      <Input
                        label="用户名"
                        placeholder="留空自动生成"
                        value={form.username}
                        variant="bordered"
                        onChange={(e) => set("username", e.target.value)}
                      />
                    )}
                    {ssSubscriptionUsersAllowed(form) && (
                      <div className="space-y-1.5">
                        <Switch
                          isSelected={form.ssSubscriptionUsers}
                          size="sm"
                          onValueChange={(v) => set("ssSubscriptionUsers", v)}
                        >
                          每个订阅使用独立密码
                        </Switch>
                        <p className="text-xs text-default-500">
                          同一端口按分发订阅统计流量、执行额度。开启后旧共享密码失效，客户端需刷新订阅。
                          {form.method.startsWith("2022-") &&
                            " 客户端必须支持 SS2022 多用户密钥。"}
                        </p>
                      </div>
                    )}
                    {passwordProtocols.includes(form.protocol) &&
                      !form.ssSubscriptionUsers && (
                        <Input
                          description={
                            form.protocol === "shadowsocks" &&
                            form.method.startsWith("2022-")
                              ? "SS2022 需要 base64 密钥，建议留空自动生成"
                              : undefined
                          }
                          label={form.protocol === "snell" ? "PSK" : "密码"}
                          placeholder="留空自动生成"
                          value={form.password}
                          variant="bordered"
                          onChange={(e) => set("password", e.target.value)}
                        />
                      )}

                    {form.protocol === "snell" && (
                      <Select
                        description={
                          form.kernelType === "singbox"
                            ? "客户端使用的协议版本；sing-box 内置 Snell 需要 1.14 及以上，v6 的 PSK 至少 12 位"
                            : "客户端使用的协议版本，要和服务器上的 Snell 一致：v4 / v5 用 5.x（也可 4.x 跑 v4），v6 用 6.0.0（只接受 v6 客户端）"
                        }
                        label="Snell 版本"
                        selectedKeys={[
                          form.snellVersion || defaultSnellVersion,
                        ]}
                        onSelectionChange={(keys) =>
                          set(
                            "snellVersion",
                            String(Array.from(keys)[0] ?? "5"),
                          )
                        }
                      >
                        {["6", "5", "4"].map((v) => (
                          <SelectItem key={v} textValue={`v${v}`}>
                            {`v${v}`}
                          </SelectItem>
                        ))}
                      </Select>
                    )}
                    {form.protocol === "snell" && form.snellVersion === "6" && (
                      <Select
                        description="客户端要选同样的模式；unshaped 不做流量整形，更快但更容易被识别"
                        label="流量整形"
                        selectedKeys={[form.snellMode || "default"]}
                        onSelectionChange={(keys) => {
                          const v = String(Array.from(keys)[0] ?? "default");

                          set("snellMode", v === "default" ? "" : v);
                        }}
                      >
                        <SelectItem key="default" textValue="默认">
                          默认
                        </SelectItem>
                        <SelectItem key="unshaped" textValue="unshaped">
                          unshaped
                        </SelectItem>
                      </Select>
                    )}
                    {form.protocol === "wireguard" && (
                      <div className="space-y-2">
                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                          <Input
                            description="服务端用同一网段的 .1"
                            label="客户端地址"
                            placeholder="10.66.66.2"
                            value={form.wgPeerAddress}
                            variant="bordered"
                            onChange={(e) =>
                              set("wgPeerAddress", e.target.value)
                            }
                          />
                          <Input
                            label="MTU"
                            placeholder="1420"
                            value={form.wgMtu}
                            variant="bordered"
                            onChange={(e) => set("wgMtu", e.target.value)}
                          />
                        </div>
                        <p className="text-xs text-default-500">
                          密钥自动生成，所有人共用一份客户端配置（在“分享”里）；需要更换时用“换密钥”
                        </p>
                      </div>
                    )}
                    {form.protocol === "mieru" && (
                      <div className="space-y-3">
                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                          <Input
                            description="范围 1280-1500（仅 UDP 生效）"
                            label="MTU"
                            placeholder="1400"
                            type="number"
                            value={form.mieruMtu}
                            variant="bordered"
                            onChange={(e) => set("mieruMtu", e.target.value)}
                          />
                          <Select
                            description="写入分享链接与 Clash 配置"
                            label="多路复用"
                            selectedKeys={[
                              form.mieruMultiplexing || "MULTIPLEXING_LOW",
                            ]}
                            onSelectionChange={(keys) =>
                              set(
                                "mieruMultiplexing",
                                String(
                                  Array.from(keys)[0] ?? "MULTIPLEXING_LOW",
                                ),
                              )
                            }
                          >
                            {Object.entries(MIERU_MUX_LABELS).map(
                              ([k, label]) => (
                                <SelectItem key={k} textValue={label}>
                                  {label}
                                </SelectItem>
                              ),
                            )}
                          </Select>
                          <Select
                            description="客户端握手模式"
                            label="握手模式"
                            selectedKeys={[
                              form.mieruHandshakeMode || "HANDSHAKE_STANDARD",
                            ]}
                            onSelectionChange={(keys) =>
                              set(
                                "mieruHandshakeMode",
                                String(
                                  Array.from(keys)[0] ?? "HANDSHAKE_STANDARD",
                                ),
                              )
                            }
                          >
                            {Object.entries(MIERU_HANDSHAKE_LABELS).map(
                              ([k, label]) => (
                                <SelectItem key={k} textValue={label}>
                                  {label}
                                </SelectItem>
                              ),
                            )}
                          </Select>
                        </div>
                        <p className="text-xs text-default-500">
                          无需域名与证书；支持 Mihomo / Stash / Mieru
                          官方客户端（mierus://），sing-box / Surge /
                          Shadowrocket / Loon
                          订阅会自动跳过。服务端与客户端系统时钟误差需在 1
                          分钟内。
                        </p>
                      </div>
                    )}
                    {form.protocol === "tsubasa" && (
                      <div className="space-y-3">
                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                          <Input
                            description="IPv4 /24 必填，可选逗号加 IPv6 CIDR；留空自动分配不冲突网段"
                            label="隧道网段 (tun-addr)"
                            placeholder="10.9.0.1/24 或 10.9.0.1/24,fd09::1/64"
                            value={form.tsubasaTunAddr}
                            variant="bordered"
                            onChange={(e) =>
                              set("tsubasaTunAddr", e.target.value)
                            }
                          />
                          <Select
                            description="QUIC 伪装需要客户端与服务端配合，无需域名证书"
                            label="伪装模式"
                            selectedKeys={[form.tsubasaLook || ""]}
                            onSelectionChange={(keys) =>
                              set(
                                "tsubasaLook",
                                String(Array.from(keys)[0] ?? ""),
                              )
                            }
                          >
                            {Object.entries(TSUBASA_LOOK_LABELS).map(
                              ([k, label]) => (
                                <SelectItem key={k} textValue={label}>
                                  {label}
                                </SelectItem>
                              ),
                            )}
                          </Select>
                        </div>
                        {form.tsubasaLook === "quic" && (
                          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                            <Input
                              description="外部探测连接该端口时的回落站点（host:port，可选）"
                              label="伪装回落站点"
                              placeholder="www.example.org:443"
                              value={form.tsubasaLookSite}
                              variant="bordered"
                              onChange={(e) =>
                                set("tsubasaLookSite", e.target.value)
                              }
                            />
                            <Input
                              description="写入 tsubasa:// 链接的 SNI（留空默认取伪装站点域名）"
                              label="客户端 SNI"
                              placeholder="可选"
                              value={form.tsubasaSni}
                              variant="bordered"
                              onChange={(e) =>
                                set("tsubasaSni", e.target.value)
                              }
                            />
                          </div>
                        )}
                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                          <Input
                            description="如 100M、500K、1G，留空由 Tsubasa 自动探测"
                            label="最大速率 (max-rate)"
                            placeholder="可选，如 100M"
                            value={form.tsubasaMaxRate}
                            variant="bordered"
                            onChange={(e) =>
                              set("tsubasaMaxRate", e.target.value)
                            }
                          />
                          <Input
                            description="额外的直连/转发 IP 或 IP:端口（逗号分隔）"
                            label="额外入口 (also)"
                            placeholder="可选，如 2001:db8::1,198.51.100.2:8443"
                            value={form.tsubasaAlso}
                            variant="bordered"
                            onChange={(e) => set("tsubasaAlso", e.target.value)}
                          />
                        </div>
                        <Textarea
                          description="透传到 exit.toml 的额外键值（每行 key = value，受管字段不可覆盖）"
                          label="高级配置 (TOML)"
                          minRows={2}
                          placeholder={'idle = "5m"\nconn-window = "128M"'}
                          value={form.tsubasaExtra}
                          variant="bordered"
                          onChange={(e) => set("tsubasaExtra", e.target.value)}
                        />
                        <p className="text-xs text-default-500">
                          需要 Linux 服务器拥有 root / CAP_NET_ADMIN 权限与
                          /dev/net/tun
                          设备（不支持轻量模式与无特权容器）；最多支持 63
                          个订阅用户（含默认账号共 64 个），通过 Unix Socket
                          实现零断流热重载与精确用户流量计费。订阅支持 yamabiko
                          客户端（?format=tsubasa）、Base64 与 Clash / Mihomo
                          导出（需 Mihomo Alpha 或 Bettbox v1.20.7+，仅走
                          UDP）；Stash / sing-box / Surge / Shadowrocket / Loon
                          / Quantumult X 会自动跳过。
                        </p>
                      </div>
                    )}
                    {form.protocol === "hysteria2" && (
                      <Input
                        description="非客户端访问时返回此网站内容，留空不伪装"
                        label="伪装网站（可选）"
                        placeholder="https://www.bing.com"
                        value={form.masquerade}
                        variant="bordered"
                        onChange={(e) => set("masquerade", e.target.value)}
                      />
                    )}
                    {form.protocol === "hysteria2" && (
                      <Input
                        description="留空不启用；启用后流量经 Salamander 混淆，需客户端支持（启用后上方网页伪装将失效）"
                        endContent={
                          <button
                            className="whitespace-nowrap text-xs text-primary hover:underline"
                            type="button"
                            onClick={() => {
                              const chars =
                                "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789";
                              const bytes = new Uint8Array(16);

                              crypto.getRandomValues(bytes);
                              set(
                                "obfsPassword",
                                Array.from(
                                  bytes,
                                  (b) => chars[b % chars.length],
                                ).join(""),
                              );
                            }}
                          >
                            随机生成
                          </button>
                        }
                        label="Salamander 混淆密码（可选）"
                        placeholder="留空不启用"
                        value={form.obfsPassword}
                        variant="bordered"
                        onChange={(e) => set("obfsPassword", e.target.value)}
                      />
                    )}
                    {form.protocol === "hysteria2" && (
                      <Input
                        description="客户端在这段 UDP 端口间随机切换，缓解运营商对单端口 UDP 的限速；服务器上由 nftables 转到入站端口。经中转连接时不跳跃"
                        label="端口跳跃（可选）"
                        placeholder="例如 20000-30000"
                        value={form.portHopping}
                        variant="bordered"
                        onChange={(e) => set("portHopping", e.target.value)}
                      />
                    )}

                    {(form.transportType === "ws" ||
                      form.transportType === "xhttp") && (
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                        <Input
                          label="路径"
                          placeholder="留空随机"
                          value={form.path}
                          variant="bordered"
                          onChange={(e) => set("path", e.target.value)}
                        />
                        <Input
                          label="Host（可选）"
                          value={form.host}
                          variant="bordered"
                          onChange={(e) => set("host", e.target.value)}
                        />
                      </div>
                    )}
                    {form.transportType === "xhttp" && (
                      <Select
                        label="XHTTP 模式"
                        selectedKeys={[form.xhttpMode]}
                        onSelectionChange={(keys) =>
                          set(
                            "xhttpMode",
                            String(Array.from(keys)[0] ?? "auto"),
                          )
                        }
                      >
                        {XHTTP_MODES.map((m) => (
                          <SelectItem key={m} textValue={m}>
                            {m}
                          </SelectItem>
                        ))}
                      </Select>
                    )}
                    {form.transportType === "grpc" && (
                      <Input
                        label="gRPC serviceName"
                        placeholder="grpc"
                        value={form.serviceName}
                        variant="bordered"
                        onChange={(e) => set("serviceName", e.target.value)}
                      />
                    )}

                    {form.securityType === "reality" && (
                      <div className="space-y-3 rounded-lg border border-divider p-3">
                        <p className="text-sm font-medium">Reality</p>
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <Input
                            description="客户端使用的 SNI，需是支持 TLS1.3 的大站"
                            label="伪装域名"
                            value={form.sni}
                            variant="bordered"
                            onChange={(e) => set("sni", e.target.value)}
                          />
                          <Input
                            description="留空则为 伪装域名:443"
                            label="目标地址 (dest)"
                            placeholder="www.example.com:443"
                            value={form.realityDest}
                            variant="bordered"
                            onChange={(e) => set("realityDest", e.target.value)}
                          />
                        </div>
                        <div className="space-y-1">
                          <p className="text-xs text-default-400">
                            推荐池（点击快速填入）：
                          </p>
                          <div className="flex flex-wrap gap-1.5">
                            {REALITY_RECOMMENDED_DOMAINS.map((domain) => (
                              <button
                                key={domain}
                                className={`rounded-md px-2 py-0.5 text-xs transition-colors font-mono ${
                                  form.sni === domain
                                    ? "bg-primary/10 text-primary font-medium"
                                    : "bg-default-100 text-default-600 hover:bg-default-200 hover:text-foreground"
                                }`}
                                type="button"
                                onClick={() => {
                                  set("sni", domain);
                                  if (
                                    !form.realityDest ||
                                    form.realityDest.endsWith(":443")
                                  ) {
                                    set("realityDest", `${domain}:443`);
                                  }
                                }}
                              >
                                {domain}
                              </button>
                            ))}
                          </div>
                        </div>
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <Input
                            label="私钥"
                            placeholder="留空自动生成"
                            value={form.realityPrivateKey}
                            variant="bordered"
                            onChange={(e) =>
                              set("realityPrivateKey", e.target.value)
                            }
                          />
                          <Input
                            label="shortId"
                            placeholder="留空自动生成，多个用逗号分隔"
                            value={form.realityShortIds}
                            variant="bordered"
                            onChange={(e) =>
                              set("realityShortIds", e.target.value)
                            }
                          />
                        </div>
                        {renderFingerprintSelect()}
                        {form.kernelType === "xray" && (
                          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                            <Input
                              description="低于此版本的客户端会被拒绝。保持 1.0.0 即可兼容 Mihomo / Clash 等客户端"
                              label="最低客户端版本"
                              placeholder="1.0.0"
                              value={form.realityMinClientVer}
                              variant="bordered"
                              onChange={(e) =>
                                set("realityMinClientVer", e.target.value)
                              }
                            />
                            <Select
                              description="向本机回落目标（如 Caddy/Nginx）发送 PROXY protocol 头版本，普通伪装保持 0"
                              label="回落 PROXY protocol (xver)"
                              selectedKeys={[form.realityXver || "0"]}
                              onSelectionChange={(keys) =>
                                set(
                                  "realityXver",
                                  String(Array.from(keys)[0] ?? "0"),
                                )
                              }
                            >
                              <SelectItem key="0" textValue="0（关闭，默认）">
                                0（关闭，默认）
                              </SelectItem>
                              <SelectItem key="1" textValue="1（PROXY v1）">
                                1（PROXY v1）
                              </SelectItem>
                              <SelectItem key="2" textValue="2（PROXY v2）">
                                2（PROXY v2）
                              </SelectItem>
                            </Select>
                          </div>
                        )}
                        <div className="flex items-start gap-2 pt-1">
                          <Switch
                            isSelected={form.realityNoSteal}
                            size="sm"
                            onValueChange={(v) => set("realityNoSteal", v)}
                          />
                          <div>
                            <p className="text-sm font-medium">
                              防偷跑流量（Strict SNI 保护）
                            </p>
                            <p className="text-xs text-default-500 leading-relaxed">
                              未认证连接回落至本机隔离端口嗅探
                              SNI，非白名单域名直接丢弃，防止 VPS 流量被借用偷跑
                            </p>
                          </div>
                        </div>
                        {form.realityNoSteal && (
                          <Input
                            description={`允许回落的目标域名。留空时默认：${form.sni || "伪装域名"}`}
                            label="SNI 白名单（可选）"
                            placeholder="留空默认仅允许伪装域名，多个用逗号隔开"
                            value={form.realityServerNames}
                            variant="bordered"
                            onChange={(e) =>
                              set("realityServerNames", e.target.value)
                            }
                          />
                        )}
                      </div>
                    )}

                    {form.securityType === "shadowtls" && (
                      <div className="space-y-3 rounded-lg border border-divider p-3">
                        <p className="text-sm font-medium">ShadowTLS v3</p>
                        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                          <Input
                            description="握手转发到该网站的 443 端口，需支持 TLS1.3"
                            label="伪装网站"
                            value={form.sni}
                            variant="bordered"
                            onChange={(e) => set("sni", e.target.value)}
                          />
                          <Input
                            label="ShadowTLS 密码"
                            placeholder="留空自动生成"
                            value={form.shadowTlsPassword}
                            variant="bordered"
                            onChange={(e) =>
                              set("shadowTlsPassword", e.target.value)
                            }
                          />
                        </div>
                        {renderFingerprintSelect()}
                      </div>
                    )}

                    <div className="space-y-3 border-t border-divider pt-4">
                      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                        <div className="space-y-3">
                          <Input
                            description="默认 :: 监听所有地址；127.0.0.1 仅本机（配合隧道中转或外部反代）"
                            label="监听地址"
                            value={form.listen}
                            variant="bordered"
                            onChange={(e) => set("listen", e.target.value)}
                          />
                          <Input
                            description="留空则与监听端口一致；配合外部 443 反代/CDN 时可填 443"
                            inputMode="numeric"
                            label="分享端口（可选）"
                            placeholder={form.port || "与监听端口一致"}
                            value={form.sharePort}
                            variant="bordered"
                            onChange={(e) =>
                              set(
                                "sharePort",
                                e.target.value.replace(/[^\d]/g, ""),
                              )
                            }
                          />
                        </div>
                        <div className="space-y-2">
                          <Select
                            disabledKeys={[
                              ...(shareV4 ? [] : ["ipv4"]),
                              ...(shareV6 ? [] : ["ipv6"]),
                              ...(shareV4 && shareV6 ? [] : ["dual"]),
                            ]}
                            label="分享地址"
                            selectedKeys={[form.shareAddressMode]}
                            onSelectionChange={(keys) =>
                              set(
                                "shareAddressMode",
                                String(
                                  Array.from(keys)[0] ?? "auto",
                                ) as InboundForm["shareAddressMode"],
                              )
                            }
                          >
                            <SelectItem
                              key="auto"
                              textValue="自动（服务器默认地址）"
                            >
                              自动（服务器默认地址）
                            </SelectItem>
                            <SelectItem
                              key="ipv4"
                              textValue={`服务器 IPv4${shareV4 ? ` · ${shareV4}` : "（未设置）"}`}
                            >
                              服务器 IPv4
                              {shareV4 ? ` · ${shareV4}` : "（未设置）"}
                            </SelectItem>
                            <SelectItem
                              key="ipv6"
                              textValue={`服务器 IPv6${shareV6 ? ` · ${shareV6}` : "（未设置）"}`}
                            >
                              服务器 IPv6
                              {shareV6 ? ` · ${shareV6}` : "（未设置）"}
                            </SelectItem>
                            <SelectItem
                              key="dual"
                              textValue={
                                shareV4 && shareV6
                                  ? `双栈同时导出（${shareV4} + ${shareV6}）`
                                  : "双栈同时导出（需同时设置 IPv4 与 IPv6）"
                              }
                            >
                              双栈同时导出
                              {shareV4 && shareV6
                                ? ` · ${shareV4} + ${shareV6}`
                                : "（需同时设置 IPv4 与 IPv6）"}
                            </SelectItem>
                            <SelectItem
                              key="custom"
                              textValue="自定义域名 / IP"
                            >
                              自定义域名 / IP
                            </SelectItem>
                          </Select>
                          {form.shareAddressMode === "custom" && (
                            <Input
                              aria-label="自定义分享地址"
                              placeholder="域名或 IP，不含端口"
                              value={form.shareHost}
                              variant="bordered"
                              onChange={(e) => set("shareHost", e.target.value)}
                            />
                          )}
                          <p className="text-xs text-default-500">
                            决定分享和订阅中的入口地址，与出站策略独立。IPv4 /
                            IPv6 随服务器设置更新；监听地址需支持对应类型。
                          </p>
                        </div>
                      </div>
                      <OutboundIPSelect
                        addresses={[
                          String(selectedNode?.serverIpV4 ?? ""),
                          String(selectedNode?.serverIpV6 ?? ""),
                          ...String(selectedNode?.extraIPs ?? "").split(
                            /[,;\s]+/,
                          ),
                        ]}
                        bindIp={form.outboundBindIp}
                        kernelType={form.kernelType}
                        value={form.outboundIpStrategy}
                        onBindIpChange={(value) => set("outboundBindIp", value)}
                        onChange={(value) => set("outboundIpStrategy", value)}
                      />
                      <div className="space-y-3 rounded-lg border border-divider p-3">
                        <p className="text-sm font-medium">中转相关</p>
                        <div className="flex items-start gap-2">
                          <Switch
                            isDisabled={form.acceptProxyProtocol}
                            isSelected={
                              form.relayOnly || form.acceptProxyProtocol
                            }
                            size="sm"
                            onValueChange={(v) => set("relayOnly", v)}
                          />
                          <div>
                            <p className="text-sm">仅通过中转提供</p>
                            <p className="text-xs text-default-500">
                              订阅和分享中不再给出这个节点的直连地址
                            </p>
                          </div>
                        </div>
                        <div className="flex items-start gap-2">
                          <Switch
                            isDisabled={
                              form.kernelType !== "xray" &&
                              !form.acceptProxyProtocol
                            }
                            isSelected={form.acceptProxyProtocol}
                            size="sm"
                            onValueChange={(v) => set("acceptProxyProtocol", v)}
                          />
                          <div>
                            <p className="text-sm">
                              获取真实客户端 IP（PROXY protocol）
                            </p>
                            <p className="text-xs text-default-500">
                              {form.kernelType === "xray"
                                ? "中转转发会附带客户端地址，节点的内核日志可见真实 IP。开启后直连将无法使用，自动变为仅中转"
                                : "目前只有 Xray 内核支持"}
                            </p>
                          </div>
                        </div>
                        <div className="flex items-start gap-2">
                          <Switch
                            isDisabled={
                              !!selectedNode?.nftError && !form.relayWhitelist
                            }
                            isSelected={form.relayWhitelist}
                            size="sm"
                            onValueChange={(v) => set("relayWhitelist", v)}
                          />
                          <div>
                            <p className="text-sm">
                              仅允许中转机访问（防火墙白名单）
                            </p>
                            <p className="text-xs text-default-500">
                              只放行已对接中转的入口服务器 IP
                              和本机，其他来源访问该端口一律丢弃；需要服务器安装
                              nftables
                            </p>
                            {selectedNode?.nftError ? (
                              <p className="text-xs text-danger mt-0.5">
                                该服务器无法使用：{selectedNode.nftError}
                                {form.relayWhitelist ? "。请关闭后再保存" : ""}
                              </p>
                            ) : null}
                          </div>
                        </div>
                        {form.relayWhitelist && (
                          <Input
                            description="中转机出口 IP 与服务器地址不同时，在此补充；支持 IP 和网段，逗号分隔"
                            label="额外放行"
                            placeholder="203.0.113.9, 10.0.0.0/8"
                            value={form.whitelistExtra}
                            variant="bordered"
                            onChange={(e) =>
                              set("whitelistExtra", e.target.value)
                            }
                          />
                        )}
                        <div className="space-y-1 pt-1">
                          <label
                            className="text-sm font-medium"
                            htmlFor="dialer-proxy-inbound"
                          >
                            链式代理前置节点 (dialer-proxy)
                          </label>
                          <select
                            aria-label="前置中转节点"
                            className="h-10 w-full rounded-lg border border-divider bg-background px-3 text-sm"
                            id="dialer-proxy-inbound"
                            value={form.dialerProxyInboundId || 0}
                            onChange={(e) =>
                              set(
                                "dialerProxyInboundId",
                                Number(e.target.value) || 0,
                              )
                            }
                          >
                            <option value={0}>
                              不指定 (直连 / 遵从订阅设置)
                            </option>
                            {inbounds
                              .filter((i) => i.id !== form.id)
                              .map((i) => (
                                <option key={i.id} value={i.id}>
                                  {i.name} ({i.nodeName || `节点 ${i.nodeId}`} ·{" "}
                                  {i.protocol})
                                </option>
                              ))}
                          </select>
                          <p className="text-xs text-default-500">
                            作为落地节点时，默认通过此节点进行链式中转（生成订阅时支持
                            Sub-Store 兼容及直绑输出）
                          </p>
                        </div>
                      </div>
                      <div className="space-y-2 border-t border-divider pt-3">
                        <p className="text-sm font-medium">
                          端口总限速（Mbps）
                        </p>
                        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                          <Input
                            description="入站总下载上限（服务器发出），留空或 0 为不限"
                            inputMode="numeric"
                            label="下载限速 (Mbps)"
                            placeholder="不限"
                            value={form.rateDownMbps}
                            variant="bordered"
                            onChange={(e) =>
                              set("rateDownMbps", e.target.value)
                            }
                          />
                          <Input
                            description="入站总上传上限（服务器接收），留空或 0 为不限"
                            inputMode="numeric"
                            label="上传限速 (Mbps)"
                            placeholder="不限"
                            value={form.rateUpMbps}
                            variant="bordered"
                            onChange={(e) => set("rateUpMbps", e.target.value)}
                          />
                        </div>
                        <p className="text-xs text-default-500">
                          通过 nftables
                          限制该入站端口的总带宽（包含中转进入的流量）；需要服务器安装
                          nftables 及 agent 3.6.4 以上。
                        </p>
                        {rateConfigured && selectedNode?.nftError && (
                          <p className="text-xs text-danger">
                            该服务器无法使用限速：{selectedNode.nftError}
                          </p>
                        )}
                        {rateConfigured && agentBelowRateMin && (
                          <p className="text-xs text-danger">
                            限速需要服务器 agent 3.6.4 或更新，当前为{" "}
                            {selectedNode?.version}，请先升级 agent
                          </p>
                        )}
                      </div>
                      <Input
                        label="备注"
                        value={form.remark}
                        variant="bordered"
                        onChange={(e) => set("remark", e.target.value)}
                      />
                      {form.protocol !== "tsubasa" && (
                        <Textarea
                          description="内核原生字段，深度合并到该入站配置中（例如 sniffing、sockopt）"
                          label="高级配置 (JSON)"
                          minRows={3}
                          placeholder='{"streamSettings":{"sockopt":{"tcpFastOpen":true}}}'
                          value={form.extra}
                          variant="bordered"
                          onChange={(e) => set("extra", e.target.value)}
                        />
                      )}
                    </div>
                  </div>
                )}
              </div>
            </ModalBody>
            <ModalFooter>
              <Button variant="light" onPress={onClose}>
                取消
              </Button>
              <Button color="primary" isLoading={saving} onPress={submit}>
                {isEdit ? "保存并下发" : "创建并下发"}
              </Button>
            </ModalFooter>
          </>
        )}
      </ModalContent>
    </Modal>
  );
}
