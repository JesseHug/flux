import type { Node } from "@/pages/node/types";

import { memo } from "react";
import {
  ArrowDown,
  ArrowUp,
  Cpu,
  GripVertical,
  HardDrive,
  MemoryStick,
} from "lucide-react";

import { SaoMetricBar } from "./sao-metric-bar";

import { TrafficGuardBadge, type NodeRowActions } from "@/pages/node/node-row";
import { Checkbox } from "@/shadcn-bridge/heroui/checkbox";
import { getConnectionStatusMeta } from "@/pages/node/display";
import { formatUptime } from "@/pages/node/format";
import { SortableItem } from "@/pages/node/helpers";

function formatBytesCompact(v: number): string {
  const units = ["B", "KB", "MB", "GB", "TB", "PB"];
  let value = Math.max(0, v);
  let idx = 0;

  while (value >= 1024 && idx < units.length - 1) {
    value /= 1024;
    idx++;
  }

  return `${value >= 100 || idx === 0 ? Math.round(value) : value.toFixed(1)} ${units[idx]}`;
}

function hasIpv4(node: Node): boolean {
  if (node.serverIpV4?.trim()) return true;
  const legacy = node.serverIp?.trim() || "";

  return Boolean(legacy && !legacy.includes(":"));
}

function hasIpv6(node: Node): boolean {
  if (node.serverIpV6?.trim()) return true;
  const legacy = node.serverIp?.trim() || "";

  return Boolean(legacy && legacy.includes(":"));
}

/**
 * SAO double-deck frosted server card ported from CFSM-SAO NodeCard (layered):
 * - Upper frosted glass deck: name, V4/V6 stack badges, mode badge, and 3x 18-segment LED metric bars
 * - Lower recessed telemetry deck: real-time TX/RX rate & monthly total traffic
 * (Strict exclusion of latency/ping charts and server expiry/cost metadata.)
 */
export const SaoNodeCard = memo(function SaoNodeCard({
  node,
  progress,
  month,
  selected,
  selectMode,
  isDisplayFiltered,
  actions,
}: {
  node: Node;
  progress?: { stage: string; percent: number; message: string };
  month?: [number, number];
  selected: boolean;
  selectMode: boolean;
  isDisplayFiltered: boolean;
  actions: NodeRowActions;
}) {
  const isRemote = node.isRemote === 1;
  const online = node.connectionStatus === "online";
  const upgrading = Boolean(progress && progress.percent < 100);
  const info = online ? node.systemInfo : null;

  const v4 = hasIpv4(node);
  const v6 = hasIpv6(node);
  const address =
    node.serverIpV4?.trim() || node.serverIpV6?.trim() || node.serverIp.trim();

  const upSpeed = info ? (info.netOutSpeed ?? info.uploadSpeed) : undefined;
  const downSpeed = info ? (info.netInSpeed ?? info.downloadSpeed) : undefined;
  const monthTotal = month ? formatBytesCompact(month[0] + month[1]) : "—";
  const monthSplit = month
    ? `↑ ${formatBytesCompact(month[1])} · ↓ ${formatBytesCompact(month[0])}`
    : "按本地时区统计";

  return (
    <SortableItem id={node.id}>
      {(listeners) => (
        <div
          aria-pressed={selectMode ? selected : undefined}
          className={`sao-layered-card cursor-pointer ${
            !online ? "is-offline" : ""
          } ${selected ? "ring-2 ring-[var(--sao-accent)]" : ""}`}
          role="button"
          tabIndex={0}
          onClick={() =>
            selectMode
              ? actions.toggleSelect(node.id)
              : actions.setSheetNodeId(node.id)
          }
          onKeyDown={(e) => {
            if (e.target !== e.currentTarget) return;
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              if (selectMode) actions.toggleSelect(node.id);
              else actions.setSheetNodeId(node.id);
            }
          }}
        >
          {/* Upper Frosted Glass Card */}
          <div className="sao-layered-top space-y-3">
            <div className="flex items-start justify-between gap-2">
              <div className="flex min-w-0 items-center gap-2.5">
                {selectMode && (
                  <div role="presentation" onClick={(e) => e.stopPropagation()}>
                    <Checkbox
                      isSelected={selected}
                      onValueChange={() => actions.toggleSelect(node.id)}
                    />
                  </div>
                )}
                <span
                  className={`h-2.5 w-2.5 shrink-0 rounded-full ${
                    upgrading
                      ? "bg-warning"
                      : online
                        ? "bg-[var(--sao-accent)]"
                        : "bg-danger"
                  }`}
                  title={getConnectionStatusMeta(node.connectionStatus).text}
                />
                <div className="min-w-0">
                  <div className="flex items-center gap-1.5 min-w-0">
                    <h3 className="truncate text-[15px] font-bold tracking-tight text-[var(--sao-text-primary)]">
                      {node.name}
                    </h3>
                    <TrafficGuardBadge node={node} />
                  </div>
                  <p className="truncate text-[11px] tabular-nums text-[var(--sao-text-tertiary)]">
                    {[
                      address,
                      upgrading
                        ? `升级中 ${progress?.percent}%`
                        : isRemote
                          ? node.syncError
                            ? "同步失败"
                            : "远程同步"
                          : node.version || "未连接过",
                      online && info
                        ? `已运行 ${formatUptime(info.uptime)}`
                        : "",
                    ]
                      .filter(Boolean)
                      .join(" · ")}
                  </p>
                </div>
              </div>

              {!isDisplayFiltered && !selectMode && (
                <span
                  className="cursor-grab touch-none p-1 text-[var(--sao-text-tertiary)] transition-colors hover:text-[var(--sao-text-primary)] active:cursor-grabbing"
                  role="presentation"
                  title="拖动排序"
                  onClick={(e) => e.stopPropagation()}
                  {...listeners}
                >
                  <GripVertical className="h-4 w-4" />
                </span>
              )}
            </div>

            {/* Dual-stack V4 / V6 + Mode Pills */}
            <div className="flex flex-wrap items-center gap-1.5">
              {v4 && (
                <span className="sao-ip-badge border border-success/25 bg-success/12 text-success">
                  V4
                </span>
              )}
              {v6 && (
                <span className="sao-ip-badge border border-primary/25 bg-primary/12 text-primary">
                  V6
                </span>
              )}
              {isRemote ? (
                <span className="sao-ip-badge border border-[var(--sao-border-strong)] bg-[var(--sao-inset-bg)] text-[var(--sao-text-secondary)]">
                  远程节点
                </span>
              ) : (
                <span className="sao-ip-badge border border-[var(--sao-border)] bg-[var(--sao-inset-bg)] text-[var(--sao-text-secondary)]">
                  {node.forwardMode === "lite"
                    ? "Lite 轻量"
                    : node.forwardMode === "nftables"
                      ? "nftables"
                      : "Agent"}
                </span>
              )}
            </div>

            {/* 18-Segment LED Metric Bars */}
            {!isRemote ? (
              info ? (
                <div className="space-y-2.5 pt-0.5">
                  <div className="grid grid-cols-2 gap-3">
                    <SaoMetricBar
                      barColor="var(--sao-bar-cpu)"
                      icon={<Cpu className="h-3.5 w-3.5" />}
                      label="CPU"
                      value={info.cpuUsage}
                    />
                    <SaoMetricBar
                      barColor="var(--sao-bar-mem)"
                      icon={<MemoryStick className="h-3.5 w-3.5" />}
                      label="内存"
                      value={info.memoryUsage}
                    />
                  </div>
                  <SaoMetricBar
                    barColor="var(--sao-bar-disk)"
                    icon={<HardDrive className="h-3.5 w-3.5" />}
                    label="磁盘"
                    value={info.diskUsage}
                  />
                </div>
              ) : (
                <div className="sao-inset py-3 text-center text-xs text-[var(--sao-text-tertiary)]">
                  {online
                    ? "等待采集实时资源占用…"
                    : "服务器离线 · 暂无硬件占用数据"}
                </div>
              )
            ) : (
              <div className="sao-inset py-2.5 text-center text-xs text-[var(--sao-text-tertiary)]">
                外部远程节点 · 点击查看绑定状态
              </div>
            )}
          </div>

          {/* Lower Recessed Dual-Tile Deck */}
          <div className="sao-layered-bottom">
            <div className="sao-layered-tile flex flex-col justify-between gap-1">
              <span className="text-[10.5px] font-medium text-[var(--sao-text-tertiary)]">
                实时速率
              </span>
              <div className="flex flex-wrap items-center gap-x-2 text-xs font-bold tabular-nums text-[var(--sao-text-primary)]">
                <span className="inline-flex items-center gap-0.5">
                  <ArrowUp
                    className="h-3 w-3"
                    style={{ color: "var(--sao-tx)" }}
                  />
                  {upSpeed !== undefined
                    ? `${formatBytesCompact(upSpeed)}/s`
                    : "—"}
                </span>
                <span className="inline-flex items-center gap-0.5">
                  <ArrowDown
                    className="h-3 w-3"
                    style={{ color: "var(--sao-rx)" }}
                  />
                  {downSpeed !== undefined
                    ? `${formatBytesCompact(downSpeed)}/s`
                    : "—"}
                </span>
              </div>
            </div>

            <div
              className="sao-layered-tile flex flex-col justify-between gap-1"
              title={monthSplit}
            >
              <span className="text-[10.5px] font-medium text-[var(--sao-text-tertiary)]">
                本月总流量
              </span>
              <div className="flex items-baseline justify-between gap-2 tabular-nums">
                <span className="text-xs font-bold text-[var(--sao-text-primary)]">
                  {monthTotal}
                </span>
                {month && (
                  <span className="truncate text-[10px] text-[var(--sao-text-tertiary)]">
                    ↑{formatBytesCompact(month[1])}
                  </span>
                )}
              </div>
            </div>
          </div>
        </div>
      )}
    </SortableItem>
  );
});
