import { Moon, Palette, Sun } from "lucide-react";

import { SAO_PALETTES, useSaoEnv } from "../env-context";

import { useThemeContext } from "@/themes/context";

/** Sidebar footer widget for switching SAO palette & appearance mode. */
export function SaoSidebarControls({ collapsed }: { collapsed: boolean }) {
  const { effectiveMode, setMode } = useThemeContext();
  const { palette, setPalette } = useSaoEnv();
  const isDark = effectiveMode === "dark";
  const current = SAO_PALETTES.find((p) => p.id === palette) ?? SAO_PALETTES[0];

  if (collapsed) {
    return (
      <div className="flex flex-col items-center gap-1 pb-1">
        <button
          aria-label={`切换 SAO 配色（当前：${current.name}）`}
          className="flex h-8 w-full items-center justify-center rounded-md text-default-500 hover:bg-default-100 hover:text-foreground"
          title={`配色：${current.name}`}
          type="button"
          onClick={() => {
            const idx = SAO_PALETTES.findIndex((p) => p.id === palette);
            const next = SAO_PALETTES[(idx + 1) % SAO_PALETTES.length];

            setPalette(next.id);
          }}
        >
          <span
            className="h-3.5 w-3.5 rounded-full border border-black/20 dark:border-white/25"
            style={{
              backgroundColor: isDark
                ? current.darkAccent
                : current.lightAccent,
            }}
          />
        </button>
        <button
          aria-label={isDark ? "切换浅色模式" : "切换深色模式"}
          className="flex h-8 w-full items-center justify-center rounded-md text-default-500 hover:bg-default-100 hover:text-foreground"
          title={isDark ? "切换浅色模式" : "切换深色模式"}
          type="button"
          onClick={() => setMode(isDark ? "light" : "dark")}
        >
          {isDark ? <Moon className="h-4 w-4" /> : <Sun className="h-4 w-4" />}
        </button>
      </div>
    );
  }

  return (
    <div className="sao-inset mb-2 space-y-2 p-2.5 text-xs">
      <div className="flex items-center justify-between gap-2">
        <div className="min-w-0">
          <div className="flex items-center gap-1.5 font-semibold text-foreground">
            <Palette className="h-3.5 w-3.5 shrink-0 text-[var(--sao-accent-text)]" />
            <span className="truncate">SAO · {current.name}</span>
          </div>
          <div className="truncate text-[11px] text-default-400">
            {isDark ? "碳黑深色" : "护眼浅灰"}
          </div>
        </div>
        <button
          aria-label={isDark ? "切换浅色模式" : "切换深色模式"}
          className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-divider bg-background text-foreground hover:bg-default-100"
          title={isDark ? "切换浅色模式" : "切换深色模式"}
          type="button"
          onClick={() => setMode(isDark ? "light" : "dark")}
        >
          {isDark ? (
            <Moon className="h-3.5 w-3.5" />
          ) : (
            <Sun className="h-3.5 w-3.5" />
          )}
        </button>
      </div>

      <div className="grid grid-cols-2 gap-1.5">
        {SAO_PALETTES.map((item) => {
          const active = item.id === palette;
          const color = isDark ? item.darkAccent : item.lightAccent;

          return (
            <button
              key={item.id}
              aria-label={`切换配色为${item.name}`}
              aria-pressed={active}
              className={`flex h-7 items-center justify-center gap-1.5 rounded-md border px-1.5 text-[11px] font-medium transition-colors ${
                active
                  ? "border-[var(--sao-accent)] bg-[var(--sao-accent-surface)] text-foreground"
                  : "border-transparent text-default-500 hover:bg-default-100 hover:text-foreground"
              }`}
              title={item.name}
              type="button"
              onClick={() => setPalette(item.id)}
            >
              <span
                className="h-2.5 w-2.5 shrink-0 rounded-full"
                style={{ backgroundColor: color }}
              />
              <span className="truncate">{item.name}</span>
            </button>
          );
        })}
      </div>
    </div>
  );
}

/** Compact SAO palette cycler and day/night toggle for H5 mobile topbar. */
export function SaoMobileControls() {
  const { effectiveMode, setMode } = useThemeContext();
  const { palette, setPalette } = useSaoEnv();
  const isDark = effectiveMode === "dark";
  const current = SAO_PALETTES.find((p) => p.id === palette) ?? SAO_PALETTES[0];

  const cyclePalette = () => {
    const idx = SAO_PALETTES.findIndex((p) => p.id === palette);

    setPalette(SAO_PALETTES[(idx + 1) % SAO_PALETTES.length].id);
  };

  return (
    <div className="flex items-center gap-1.5">
      <button
        aria-label={`切换 SAO 配色（当前：${current.name}）`}
        className="flex h-8 items-center gap-1.5 rounded-full border border-divider bg-content1 px-2.5 text-xs font-semibold text-foreground"
        type="button"
        onClick={cyclePalette}
      >
        <span
          className="h-2.5 w-2.5 rounded-full"
          style={{
            backgroundColor: isDark ? current.darkAccent : current.lightAccent,
          }}
        />
        <span>{current.name}</span>
      </button>
      <button
        aria-label={isDark ? "切换浅色模式" : "切换深色模式"}
        className="flex h-8 w-8 items-center justify-center rounded-full border border-divider bg-content1 text-foreground"
        type="button"
        onClick={() => setMode(isDark ? "light" : "dark")}
      >
        {isDark ? <Moon className="h-4 w-4" /> : <Sun className="h-4 w-4" />}
      </button>
    </div>
  );
}
