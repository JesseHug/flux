import type { ReactNode } from "react";

const SEGMENTS = 18;
const SEGMENT_KEYS = Array.from({ length: SEGMENTS }, (_, idx) => idx);

function resolveToneColor(pct: number, baseColor: string): string {
  if (pct >= 85) return "var(--danger)";
  if (pct >= 65) return "var(--warning)";

  return baseColor;
}

/**
 * 18-segment LED pill bar ported from CFSM-SAO MetricBar.
 * Displays icon, metric label, right-aligned numeric readout, and segmented gauge.
 */
export function SaoMetricBar({
  icon,
  label,
  value,
  barColor = "var(--sao-accent)",
}: {
  icon: ReactNode;
  label: string;
  value?: number | null;
  barColor?: string;
}) {
  const hasVal =
    value !== undefined && value !== null && Number.isFinite(value);
  const pct = hasVal ? Math.max(0, Math.min(100, value)) : 0;
  const activeSegments = (pct / 100) * SEGMENTS;
  const fillPaint = resolveToneColor(pct, barColor);

  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <div className="flex items-center justify-between gap-2 text-xs">
        <span className="inline-flex min-w-0 items-center gap-1.5 text-[var(--sao-text-secondary)]">
          <span className="shrink-0 opacity-85">{icon}</span>
          <span className="truncate font-medium">{label}</span>
        </span>
        <span className="shrink-0 font-bold tabular-nums text-[var(--sao-text-primary)]">
          {hasVal ? `${Math.round(pct)}%` : "—"}
        </span>
      </div>
      <div
        aria-label={`${label} ${hasVal ? `${Math.round(pct)}%` : "无数据"}`}
        aria-valuemax={100}
        aria-valuemin={0}
        aria-valuenow={hasVal ? Math.round(pct) : undefined}
        className="grid gap-[2px]"
        role="progressbar"
        style={{ gridTemplateColumns: "repeat(18, minmax(0, 1fr))" }}
      >
        {SEGMENT_KEYS.map((index) => {
          const fill = Math.max(0, Math.min(1, activeSegments - index));
          const lit = hasVal && fill > 0;

          return (
            <span
              key={index}
              className="h-2 rounded-[2px] transition-opacity duration-200"
              style={{
                backgroundColor: lit ? fillPaint : "var(--sao-progress-track)",
                opacity: lit ? 0.45 + fill * 0.55 : 0.65,
              }}
            />
          );
        })}
      </div>
    </div>
  );
}
