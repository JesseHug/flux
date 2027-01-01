import { Input } from "@/shadcn-bridge/heroui/input";
import { Select, SelectItem } from "@/shadcn-bridge/heroui/select";

export function OutboundIPSelect({
  value,
  kernelType,
  bindIp,
  onBindIpChange,
  addresses = [],
  onChange,
}: {
  value: "auto" | "ipv4_only" | "ipv6_only" | "prefer_ipv4" | "prefer_ipv6";
  kernelType: string;
  bindIp: string;
  onBindIpChange: (value: string) => void;
  addresses?: string[];
  onChange: (
    value: "auto" | "ipv4_only" | "ipv6_only" | "prefer_ipv4" | "prefer_ipv6",
  ) => void;
}) {
  const supported =
    kernelType === "xray" || kernelType === "singbox" || kernelType === "mieru";

  const options = [
    ...new Set(
      addresses
        .map((ip) => ip.trim().replace(/^\[|\]$/g, ""))
        .filter((ip) => ip && (ip.includes(":") || /^\d+(\.\d+){3}$/.test(ip))),
    ),
  ];
  const conflict =
    Boolean(bindIp.trim()) &&
    value !== "auto" &&
    value !== (bindIp.includes(":") ? "ipv6_only" : "ipv4_only");

  return (
    <>
      <Select
        description={
          supported
            ? kernelType === "mieru"
              ? "通过 Mieru 内置 DNS 双栈策略控制解析与出站 IP 类型（仅 IPv4 / 仅 IPv6 / 优先 IPv4 / 优先 IPv6）"
              : value.startsWith("prefer_")
                ? "优先尝试所选 IP；域名无对应记录或 TCP 连接失败时回退到另一类型（约 250ms 启动备用尝试）。UDP 优先选择解析地址，远端静默不回包时无法可靠自动切换。链式代理的最终出口由目标服务器决定。"
                : "入站地址不变；仅 IPv4 / IPv6 时只解析和连接所选 IP 类型，并拒绝另一类型的目标。仅 IPv6 需要服务器具备 IPv6 连通性。链式代理的最终出口由目标服务器决定。"
            : "此策略需要 Xray、sing-box 或 Mieru 内核"
        }
        isDisabled={!supported}
        label="出站 IP 策略"
        selectedKeys={[value]}
        variant="bordered"
        onSelectionChange={(keys) =>
          onChange(
            keys.has("prefer_ipv4")
              ? "prefer_ipv4"
              : keys.has("prefer_ipv6")
                ? "prefer_ipv6"
                : keys.has("ipv6_only")
                  ? "ipv6_only"
                  : keys.has("ipv4_only")
                    ? "ipv4_only"
                    : "auto",
          )
        }
      >
        <SelectItem key="auto">自动（IPv4 / IPv6）</SelectItem>
        <SelectItem key="ipv4_only">仅 IPv4 出站</SelectItem>
        <SelectItem key="ipv6_only">仅 IPv6 出站</SelectItem>
        <SelectItem key="prefer_ipv4">优先 IPv4（失败回退 IPv6）</SelectItem>
        <SelectItem key="prefer_ipv6">优先 IPv6（失败回退 IPv4）</SelectItem>
      </Select>
      {(kernelType === "xray" || kernelType === "singbox") && (
        <div className="space-y-2">
          <Input
            description="仅用于此节点的直连流量。请填写服务器网卡已有的 IP，链式代理的下一跳不受影响。"
            errorMessage={
              conflict ? "请选择自动或与出口 IP 匹配的单栈策略" : undefined
            }
            isInvalid={conflict}
            label="直连出口 IP"
            placeholder="留空使用系统默认出口"
            value={bindIp}
            variant="bordered"
            onChange={(e) => onBindIpChange(e.target.value)}
          />
          {options.length > 0 && (
            <div className="flex flex-wrap gap-1.5">
              {options.map((ip) => (
                <button
                  key={ip}
                  aria-pressed={bindIp === ip}
                  className="max-w-full break-all rounded-md bg-default-100 px-2 py-1 font-mono text-xs hover:bg-default-200 aria-pressed:bg-primary-100 aria-pressed:text-primary"
                  type="button"
                  onClick={() => onBindIpChange(bindIp === ip ? "" : ip)}
                >
                  {ip}
                </button>
              ))}
            </div>
          )}
        </div>
      )}
    </>
  );
}
