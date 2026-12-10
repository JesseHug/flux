import type { SaoMicroVisualMode } from "../env-context";

export type SaoMetricVisualKind = "nodes" | "inbounds" | "relays" | "subs";

const EQ_BARS = [
  { x: 13, maxH: 42, weight: 0.72, staticH: 20 },
  { x: 29, maxH: 58, weight: 0.94, staticH: 36 },
  { x: 45, maxH: 66, weight: 1.0, staticH: 44 },
  { x: 61, maxH: 54, weight: 0.86, staticH: 32 },
  { x: 77, maxH: 38, weight: 0.65, staticH: 18 },
] as const;

const SUB_COLUMNS = [
  { x: 10, maxH: 28, weight: 0.48 },
  { x: 23, maxH: 42, weight: 0.65 },
  { x: 36, maxH: 34, weight: 0.58 },
  { x: 49, maxH: 56, weight: 0.82 },
  { x: 62, maxH: 48, weight: 0.74 },
  { x: 75, maxH: 66, weight: 1.0 },
] as const;

/**
 * High-resolution 100x100 SVG micro-visuals ported from CFSM-SAO StatMicroVisual,
 * adapted strictly to FLUX operational metrics (zero probe latency/cost charts).
 */
export function SaoStatMicroVisual({
  kind,
  ratio = 1,
  mode = "dynamic",
  color = "var(--sao-accent)",
}: {
  kind: SaoMetricVisualKind;
  ratio?: number;
  mode?: SaoMicroVisualMode;
  color?: string;
}) {
  const clamped = Math.max(0, Math.min(1, Number.isFinite(ratio) ? ratio : 0));
  const isStatic = mode === "static";

  if (kind === "nodes") {
    const pct = Math.round((isStatic ? 0.84 : clamped) * 100);
    const radius = 40;
    const circumference = 2 * Math.PI * radius;
    const totalArc = circumference * (270 / 360);
    const dashOffset = totalArc * (1 - pct / 100);

    return (
      <div
        className="relative h-9 w-9 shrink-0 sm:h-12 sm:w-12"
        style={{ color }}
      >
        <svg aria-hidden="true" className="h-full w-full" viewBox="0 0 100 100">
          <circle
            cx="50"
            cy="50"
            fill="none"
            r={radius}
            stroke="currentColor"
            strokeDasharray={`${totalArc} ${circumference}`}
            strokeLinecap="round"
            strokeWidth="10"
            style={{ opacity: 0.18 }}
            transform="rotate(135 50 50)"
          />
          <circle
            cx="50"
            cy="50"
            fill="none"
            r={radius}
            stroke={pct > 0 && pct < 50 ? "var(--danger)" : "currentColor"}
            strokeDasharray={`${totalArc} ${circumference}`}
            strokeDashoffset={dashOffset}
            strokeLinecap="round"
            strokeWidth="10"
            transform="rotate(135 50 50)"
          />
        </svg>
        <div className="pointer-events-none absolute inset-0 flex items-center justify-center text-[9px] font-bold tabular-nums text-[var(--sao-text-primary)] sm:text-[11px]">
          {Math.round(clamped * 100)}%
        </div>
      </div>
    );
  }

  if (kind === "inbounds") {
    const factor = isStatic ? 0.72 : Math.max(0.2, clamped);

    return (
      <svg
        aria-hidden="true"
        className="h-9 w-9 shrink-0 sm:h-12 sm:w-12"
        style={{ color }}
        viewBox="0 0 100 100"
      >
        {EQ_BARS.map((bar) => {
          const h = isStatic
            ? bar.staticH
            : Math.max(8, Math.round(bar.maxH * factor * bar.weight));

          return (
            <g key={bar.x}>
              <rect
                fill="currentColor"
                height={bar.maxH}
                rx="5"
                style={{ opacity: 0.16 }}
                width="10"
                x={bar.x}
                y={84 - bar.maxH}
              />
              <rect
                fill="currentColor"
                height={h}
                rx="5"
                width="10"
                x={bar.x}
                y={84 - h}
              />
            </g>
          );
        })}
      </svg>
    );
  }

  if (kind === "relays") {
    const amplitude = isStatic ? 0.75 : Math.max(0.25, clamped);
    const yMid = 64 - amplitude * 24;
    const yPeak = 68 - amplitude * 38;

    return (
      <svg
        aria-hidden="true"
        className="h-9 w-9 shrink-0 sm:h-12 sm:w-12"
        style={{ color }}
        viewBox="0 0 100 100"
      >
        <path
          d={`M 8 72 Q 30 ${yMid}, 52 54 T 92 ${yPeak}`}
          fill="none"
          stroke="currentColor"
          strokeLinecap="round"
          strokeWidth="6"
          style={{ opacity: 0.24 }}
        />
        <path
          d={`M 8 64 Q 32 ${yPeak}, 54 50 T 92 ${yMid}`}
          fill="none"
          stroke="currentColor"
          strokeLinecap="round"
          strokeWidth="7"
        />
        <circle cx="90" cy={yMid} fill="currentColor" r="6" />
      </svg>
    );
  }

  const subFactor = isStatic ? 0.78 : Math.max(0.24, clamped);

  return (
    <svg
      aria-hidden="true"
      className="h-9 w-9 shrink-0 sm:h-12 sm:w-12"
      style={{ color }}
      viewBox="0 0 100 100"
    >
      {SUB_COLUMNS.map((col) => {
        const h = Math.max(8, Math.round(col.maxH * subFactor * col.weight));

        return (
          <g key={col.x}>
            <rect
              fill="currentColor"
              height={col.maxH}
              rx="4"
              style={{ opacity: 0.15 }}
              width="8"
              x={col.x}
              y={84 - col.maxH}
            />
            <rect
              fill="currentColor"
              height={h}
              rx="4"
              width="8"
              x={col.x}
              y={84 - h}
            />
          </g>
        );
      })}
    </svg>
  );
}
