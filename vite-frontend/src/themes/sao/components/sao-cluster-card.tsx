import type { NodeApiItem } from "@/api/types";

import { useEffect, useState } from "react";
import { Repeat2 } from "lucide-react";

import { useSaoEnv } from "../env-context";

import { SaoRadarIcon } from "./sao-radar-icon";

import { formatTraffic } from "@/utils/traffic";

const MATRIX_SLOTS = 100;
const SLOT_INDICES = Array.from({ length: MATRIX_SLOTS }, (_, i) => i);

/** Decorative ambient energy tier for unfilled rack slots (matrix visual fullness only). */
function idleSlotTier(index: number): 0 | 1 | 2 {
  const hash = (index * 37 + 13) % 19;

  if (hash < 2) return 2;
  if (hash < 5) return 1;

  return 0;
}

/**
 * 3D-flippable dual-mode Cluster Status Card ported from CFSM-SAO:
 * - Front: 20x5 SAO Rack Matrix (online nodes lit, idle rack slots below)
 * - Back: Segmented online health strip + Up/Down traffic totals & top inbounds
 */
export function SaoClusterCard({
  nodes,
  upBytes,
  downBytes,
  topInbounds,
  issuesCount,
  onNavigateNodes,
}: {
  nodes: NodeApiItem[];
  upBytes: number;
  downBytes: number;
  topInbounds: Array<{ id: number; name: string; total: number }>;
  issuesCount: number;
  onNavigateNodes: () => void;
}) {
  const { clusterView, microVisualMode } = useSaoEnv();
  const [flipped, setFlipped] = useState(() => clusterView === "trend");
  const [hoveredNodeId, setHoveredNodeId] = useState<number | null>(null);

  useEffect(() => {
    setFlipped(clusterView === "trend");
  }, [clusterView]);

  const total = nodes.length;
  const online = nodes.filter((n) => n.status === 1).length;
  const offline = Math.max(0, total - online);
  const onlinePct = total > 0 ? Math.round((online / total) * 100) : 0;

  const hoveredNode =
    hoveredNodeId !== null
      ? (nodes.find((n) => n.id === hoveredNodeId) ?? null)
      : null;

  const topMax = topInbounds[0]?.total || 1;
  const showAmbientIdle = microVisualMode === "dynamic";

  const toggleFlip = () => setFlipped((prev) => !prev);

  const headerRight = (modeLabel: string, hidden: boolean) => (
    <div className="flex shrink-0 items-center gap-2">
      <span
        className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-semibold ${
          issuesCount === 0
            ? "border-success/35 bg-success/12 text-success"
            : "border-danger/35 bg-danger/10 text-danger"
        }`}
      >
        <span
          className={`h-1.5 w-1.5 rounded-full ${
            issuesCount === 0 ? "bg-success" : "bg-danger"
          }`}
        />
        {issuesCount === 0 ? "状态健康" : `${issuesCount} 项异常`}
      </span>
      <button
        aria-label={`切换集群视图（当前：${modeLabel}）`}
        className="sao-mode-pill inline-flex h-7 items-center gap-1 rounded-full px-2.5 text-[11px] font-semibold transition-opacity hover:opacity-90"
        tabIndex={hidden ? -1 : 0}
        title="点击 3D 翻转切换「方格矩阵 / 趋势大盘」"
        type="button"
        onClick={(e) => {
          e.stopPropagation();
          toggleFlip();
        }}
      >
        <Repeat2 className="h-3 w-3" />
        <span>{modeLabel}</span>
      </button>
    </div>
  );

  return (
    <div className="sao-cluster-flip-scene h-full">
      <div
        className={`sao-cluster-flip-inner h-full ${flipped ? "is-flipped" : ""}`}
      >
        {/* Front Face: SAO 方格矩阵 */}
        <div
          aria-hidden={flipped}
          aria-label="集群状态方格矩阵，点击可翻转切换至趋势大盘"
          className={`sao-cluster-face sao-stat-card flex cursor-pointer flex-col justify-between gap-4 p-4 sm:p-5 ${
            flipped ? "pointer-events-none" : ""
          }`}
          role="button"
          tabIndex={flipped ? -1 : 0}
          onClick={toggleFlip}
          onKeyDown={(e) => {
            if (e.target !== e.currentTarget) return;
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              toggleFlip();
            }
          }}
        >
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div className="min-w-0">
              <div className="flex items-center gap-2 text-sm font-bold text-[var(--sao-text-primary)]">
                <SaoRadarIcon className="h-4 w-4 shrink-0 text-[var(--sao-accent)]" />
                <span>集群状态</span>
              </div>
              <p className="mt-0.5 text-xs text-[var(--sao-text-tertiary)]">
                全节点机架全景 · 点击空白处翻转视图
              </p>
            </div>
            {headerRight("方格矩阵", flipped)}
          </div>

          <div className="flex items-baseline justify-between gap-3">
            <div className="flex items-baseline gap-2">
              <span className="text-3xl font-extrabold tabular-nums tracking-tight text-[var(--sao-text-primary)]">
                {onlinePct}%
              </span>
              <span className="text-xs font-medium text-[var(--sao-text-secondary)]">
                在线率
              </span>
            </div>
            <div className="text-right text-xs tabular-nums">
              <span className="text-[var(--sao-text-tertiary)]">
                离线服务器{" "}
              </span>
              <span
                className={`font-bold ${
                  offline > 0 ? "text-danger" : "text-[var(--sao-text-primary)]"
                }`}
              >
                {offline} 台
              </span>
            </div>
          </div>

          {/* 20x5 Rack Matrix */}
          <div className="sao-matrix-grid">
            {SLOT_INDICES.map((slot) => {
              const node = slot < nodes.length ? nodes[slot] : null;
              const colDelay = `${(slot % 20) * 18}ms`;

              if (node) {
                const up = node.status === 1;
                const ip = String(node.serverIpV4 || node.serverIp || "");
                const nodeColor = !up
                  ? "var(--danger)"
                  : slot % 3 === 0
                    ? "var(--sao-matrix-high)"
                    : "var(--sao-matrix-active)";

                return (
                  <button
                    key={node.id}
                    aria-label={`${node.name}（${up ? "在线" : "离线"}）`}
                    className="sao-matrix-cell is-boot-scan cursor-pointer"
                    style={{
                      backgroundColor: nodeColor,
                      opacity: up ? 1 : 0.78,
                      animationDelay: colDelay,
                    }}
                    tabIndex={flipped ? -1 : 0}
                    title={`${node.name}${ip ? ` (${ip})` : ""} · ${up ? "在线" : "离线"}`}
                    type="button"
                    onBlur={() =>
                      setHoveredNodeId((prev) =>
                        prev === node.id ? null : prev,
                      )
                    }
                    onClick={(e) => {
                      e.stopPropagation();
                      onNavigateNodes();
                    }}
                    onFocus={() => setHoveredNodeId(node.id)}
                    onMouseEnter={() => setHoveredNodeId(node.id)}
                    onMouseLeave={() =>
                      setHoveredNodeId((prev) =>
                        prev === node.id ? null : prev,
                      )
                    }
                  />
                );
              }

              const tier = showAmbientIdle ? idleSlotTier(slot) : 0;
              const bg =
                tier === 2
                  ? "var(--sao-matrix-high)"
                  : tier === 1
                    ? "var(--sao-matrix-idle)"
                    : "var(--sao-matrix-empty)";

              return (
                <span
                  key={`slot-${slot}`}
                  aria-hidden="true"
                  className="sao-matrix-cell"
                  style={{
                    backgroundColor: bg,
                    opacity: tier > 0 ? 0.24 : 1,
                  }}
                />
              );
            })}
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--sao-border)] pt-2.5 text-[11px] tabular-nums text-[var(--sao-text-tertiary)]">
            <div className="flex items-center gap-2 truncate">
              {hoveredNode ? (
                <span className="font-semibold text-[var(--sao-text-primary)]">
                  {hoveredNode.name} ·{" "}
                  {hoveredNode.status === 1 ? "在线" : "离线"}
                </span>
              ) : (
                <>
                  <span>在线 {online} 台</span>
                  <span className="inline-flex items-center gap-1">
                    <span
                      className="inline-block h-2 w-2 rounded-[2px]"
                      style={{ backgroundColor: "var(--sao-matrix-empty)" }}
                    />
                    空槽
                  </span>
                  <span className="inline-flex items-center gap-1">
                    <span
                      className="inline-block h-2 w-2 rounded-[2px]"
                      style={{ backgroundColor: "var(--sao-matrix-active)" }}
                    />
                    在线
                  </span>
                </>
              )}
            </div>
            <span>总计 {total} 台 · 机架 100 槽</span>
          </div>
        </div>

        {/* Back Face: SAO 趋势大盘 */}
        <div
          aria-hidden={!flipped}
          aria-label="集群状态趋势大盘，点击可翻转回方格矩阵"
          className={`sao-cluster-face sao-cluster-face-back sao-stat-card flex cursor-pointer flex-col justify-between gap-4 p-4 sm:p-5 ${
            !flipped ? "pointer-events-none" : ""
          }`}
          role="button"
          tabIndex={flipped ? 0 : -1}
          onClick={toggleFlip}
          onKeyDown={(e) => {
            if (e.target !== e.currentTarget) return;
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              toggleFlip();
            }
          }}
        >
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div className="min-w-0">
              <div className="flex items-center gap-2 text-sm font-bold text-[var(--sao-text-primary)]">
                <SaoRadarIcon className="h-4 w-4 shrink-0 text-[var(--sao-accent)]" />
                <span>集群状态</span>
              </div>
              <p className="mt-0.5 text-xs text-[var(--sao-text-tertiary)]">
                服务器在线分段与全站累计吞吐
              </p>
            </div>
            {headerRight("趋势大盘", !flipped)}
          </div>

          <div className="space-y-2.5">
            <div className="flex items-baseline justify-between gap-3">
              <div className="flex items-baseline gap-2">
                <span className="text-3xl font-extrabold tabular-nums tracking-tight text-[var(--sao-text-primary)]">
                  {onlinePct}%
                </span>
                <span className="text-xs font-medium text-[var(--sao-text-secondary)]">
                  在线率
                </span>
              </div>
              <span className="text-xs tabular-nums text-[var(--sao-text-tertiary)]">
                {online} / {total} 台在线
              </span>
            </div>

            {/* Segmented health bar */}
            <div className="flex h-2.5 w-full gap-1 overflow-hidden">
              {nodes.length === 0 ? (
                <div className="h-full w-full rounded-full bg-[var(--sao-progress-track)]" />
              ) : (
                nodes.map((node) => {
                  const up = node.status === 1;

                  return (
                    <span
                      key={node.id}
                      className="h-full min-w-[6px] flex-1 rounded-full transition-opacity"
                      style={{
                        backgroundColor: up
                          ? "var(--sao-matrix-active)"
                          : "var(--danger)",
                        opacity: up ? 0.95 : 0.78,
                      }}
                      title={`${node.name} · ${up ? "在线" : "离线"}`}
                    />
                  );
                })
              )}
            </div>
          </div>

          <div className="grid grid-cols-2 gap-2.5">
            <div className="sao-inset p-3">
              <div className="flex items-center justify-between text-[11px] text-[var(--sao-text-tertiary)]">
                <span>↑ 上行总计</span>
                <span
                  className="font-semibold"
                  style={{ color: "var(--sao-tx)" }}
                >
                  TX
                </span>
              </div>
              <div className="mt-1 text-base font-bold tabular-nums text-[var(--sao-text-primary)]">
                {formatTraffic(upBytes)}
              </div>
            </div>
            <div className="sao-inset p-3">
              <div className="flex items-center justify-between text-[11px] text-[var(--sao-text-tertiary)]">
                <span>↓ 下行总计</span>
                <span
                  className="font-semibold"
                  style={{ color: "var(--sao-rx)" }}
                >
                  RX
                </span>
              </div>
              <div className="mt-1 text-base font-bold tabular-nums text-[var(--sao-text-primary)]">
                {formatTraffic(downBytes)}
              </div>
            </div>
          </div>

          {topInbounds.length > 0 ? (
            <div className="space-y-1.5 border-t border-[var(--sao-border)] pt-2.5 text-xs">
              {topInbounds.slice(0, 3).map((item) => (
                <div key={item.id} className="flex items-center gap-2">
                  <span className="w-24 truncate text-[var(--sao-text-secondary)]">
                    {item.name}
                  </span>
                  <div className="h-1.5 flex-1 overflow-hidden rounded-full bg-[var(--sao-progress-track)]">
                    <div
                      className="h-full rounded-full"
                      style={{
                        backgroundColor: "var(--sao-tx)",
                        width: `${Math.max(6, (item.total / topMax) * 100)}%`,
                      }}
                    />
                  </div>
                  <span className="shrink-0 tabular-nums text-[11px] text-[var(--sao-text-tertiary)]">
                    {formatTraffic(item.total)}
                  </span>
                </div>
              ))}
            </div>
          ) : (
            <div className="border-t border-[var(--sao-border)] pt-2.5 text-xs text-[var(--sao-text-tertiary)]">
              暂无节点流量数据
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
