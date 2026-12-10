import type { NodeApiItem } from "@/api/types";

import { Activity, Cpu, Link2, Rss, Sparkles } from "lucide-react";

import { useSaoEnv } from "../env-context";

import { SaoClusterCard } from "./sao-cluster-card";
import {
  SaoStatMicroVisual,
  type SaoMetricVisualKind,
} from "./sao-stat-micro-visual";

function greetingByHour(): string {
  const h = new Date().getHours();

  if (h >= 5 && h < 11) return "早上好";
  if (h >= 11 && h < 14) return "中午好";
  if (h >= 14 && h < 19) return "下午好";
  if (h >= 19 && h < 23) return "晚上好";

  return "夜深了";
}

interface OverviewStatTileProps {
  icon: React.ReactNode;
  label: string;
  value: number;
  total?: number;
  foot: string;
  footTone?: "danger" | "warning" | "success";
  visual: SaoMetricVisualKind;
  ratio: number;
  colorVar: string;
  onPress: () => void;
}

function OverviewStatTile({
  icon,
  label,
  value,
  total,
  foot,
  footTone,
  visual,
  ratio,
  colorVar,
  onPress,
}: OverviewStatTileProps) {
  const { microVisualMode } = useSaoEnv();

  return (
    <button
      className="sao-stat-card flex items-center justify-between gap-2 px-3 py-2.5 text-left sm:gap-3 sm:px-4 sm:py-3.5"
      style={{ ["--tile-color" as string]: colorVar }}
      type="button"
      onClick={onPress}
    >
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5 text-xs font-medium text-[var(--sao-text-secondary)]">
          <span className="sao-icon-hud">{icon}</span>
          <span className="truncate">{label}</span>
        </div>
        <div className="mt-1.5 flex items-baseline gap-1 tabular-nums">
          <span className="text-2xl font-bold tracking-tight text-[var(--sao-text-primary)]">
            {value}
          </span>
          {total !== undefined && (
            <span className="text-xs font-medium text-[var(--sao-text-tertiary)]">
              / {total}
            </span>
          )}
        </div>
        <div
          className={`mt-1 truncate text-[11px] font-medium ${
            footTone === "danger"
              ? "text-danger"
              : footTone === "warning"
                ? "text-warning-600"
                : "text-[var(--sao-text-tertiary)]"
          }`}
        >
          {foot}
        </div>
      </div>

      <SaoStatMicroVisual
        color={colorVar}
        kind={visual}
        mode={microVisualMode}
        ratio={ratio}
      />
    </button>
  );
}

/**
 * Recessed two-column SAO Overview Deck ported from CFSM-SAO:
 * - Left: Greeting + 2x2 operational stat cards with SVG micro-visuals
 * - Right: 3D-flippable Cluster Status Card (Matrix / Trend)
 */
export function SaoOverviewHero({
  nodes,
  onlineCount,
  enabledInboundsCount,
  runningInboundsCount,
  totalInboundsCount,
  relaysCount,
  relaysUpCount,
  subsCount,
  activeSubsCount,
  sharesCount,
  issuesCount,
  upBytes,
  downBytes,
  topInbounds,
  onNavigate,
}: {
  nodes: NodeApiItem[];
  onlineCount: number;
  enabledInboundsCount: number;
  runningInboundsCount: number;
  totalInboundsCount: number;
  relaysCount: number;
  relaysUpCount: number;
  subsCount: number;
  activeSubsCount: number;
  sharesCount: number;
  issuesCount: number;
  upBytes: number;
  downBytes: number;
  topInbounds: Array<{ id: number; name: string; total: number }>;
  onNavigate: (path: string) => void;
}) {
  const { greetingName } = useSaoEnv();
  const displayName = greetingName.trim() || "FLUX Admin";
  const greeting = greetingByHour();

  return (
    <section
      aria-label="SAO 监控总览"
      className="sao-chassis grid grid-cols-1 gap-5 p-4 sm:p-6 xl:grid-cols-[minmax(0,1.42fr)_minmax(0,1fr)] xl:gap-6"
    >
      {/* Left: Greeting + 2x2 Operational Cards */}
      <div className="flex min-w-0 flex-col justify-between gap-5">
        <div>
          <span className="sao-pill-badge">
            <Sparkles className="h-3.5 w-3.5" />
            <span>监控总览</span>
          </span>
          <h1 className="mt-3 text-2xl font-extrabold tracking-tight text-[var(--sao-text-primary)] sm:text-3xl">
            {greeting}，
            <span className="sao-greeting-accent">{displayName}</span>
          </h1>
          <p className="mt-1.5 text-sm text-[var(--sao-text-secondary)]">
            {issuesCount === 0
              ? "全站服务器与节点运行正常，实时状态每 30 秒自动同步。"
              : `当前检测到 ${issuesCount} 项状态异常，请及时在下方列表排查处理。`}
          </p>
        </div>

        <div className="grid grid-cols-2 gap-2.5 sm:gap-3">
          <OverviewStatTile
            colorVar="var(--sao-metric-nodes)"
            foot={
              nodes.length === 0
                ? "还没有服务器"
                : onlineCount === nodes.length
                  ? "全部在线"
                  : `${nodes.length - onlineCount} 个离线`
            }
            footTone={
              nodes.length > onlineCount
                ? "danger"
                : nodes.length
                  ? "success"
                  : undefined
            }
            icon={<Cpu className="h-3.5 w-3.5" />}
            label="服务器在线"
            ratio={nodes.length > 0 ? onlineCount / nodes.length : 0}
            total={nodes.length}
            value={onlineCount}
            visual="nodes"
            onPress={() => onNavigate("/node")}
          />

          <OverviewStatTile
            colorVar="var(--sao-metric-inbounds)"
            foot={
              enabledInboundsCount === 0
                ? totalInboundsCount === 0
                  ? "还没有节点"
                  : "全部停用"
                : runningInboundsCount === enabledInboundsCount
                  ? "全部正常"
                  : `${enabledInboundsCount - runningInboundsCount} 个异常`
            }
            footTone={
              runningInboundsCount < enabledInboundsCount
                ? "warning"
                : enabledInboundsCount
                  ? "success"
                  : undefined
            }
            icon={<Activity className="h-3.5 w-3.5" />}
            label="节点运行"
            ratio={
              enabledInboundsCount > 0
                ? runningInboundsCount / enabledInboundsCount
                : 0
            }
            total={enabledInboundsCount}
            value={runningInboundsCount}
            visual="inbounds"
            onPress={() => onNavigate("/inbound")}
          />

          <OverviewStatTile
            colorVar="var(--sao-metric-relays)"
            foot={
              relaysCount === 0
                ? "还没有中转"
                : relaysUpCount === relaysCount
                  ? "全部正常"
                  : `${relaysCount - relaysUpCount} 条未启用`
            }
            footTone={
              relaysCount > relaysUpCount
                ? "warning"
                : relaysCount
                  ? "success"
                  : undefined
            }
            icon={<Link2 className="h-3.5 w-3.5" />}
            label="中转线路"
            ratio={relaysCount > 0 ? relaysUpCount / relaysCount : 0}
            total={relaysCount || undefined}
            value={relaysUpCount}
            visual="relays"
            onPress={() => onNavigate("/relay")}
          />

          <OverviewStatTile
            colorVar="var(--sao-metric-subs)"
            foot={
              subsCount === 0
                ? "还没有订阅"
                : sharesCount > 0
                  ? `含分享订阅 ${sharesCount} 个`
                  : activeSubsCount === subsCount
                    ? "全部有效"
                    : `${subsCount - activeSubsCount} 个失效`
            }
            footTone={
              activeSubsCount < subsCount
                ? "warning"
                : subsCount
                  ? "success"
                  : undefined
            }
            icon={<Rss className="h-3.5 w-3.5" />}
            label="有效订阅"
            ratio={subsCount > 0 ? activeSubsCount / subsCount : 0}
            total={subsCount}
            value={activeSubsCount}
            visual="subs"
            onPress={() => onNavigate("/subscription")}
          />
        </div>
      </div>

      {/* Right: 3D Flippable Cluster Status Matrix / Trend */}
      <SaoClusterCard
        downBytes={downBytes}
        issuesCount={issuesCount}
        nodes={nodes}
        topInbounds={topInbounds}
        upBytes={upBytes}
        onNavigateNodes={() => onNavigate("/node")}
      />
    </section>
  );
}
