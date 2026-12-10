import React, {
  createContext,
  useContext,
  useEffect,
  useMemo,
  useState,
} from "react";

import { useThemeContext } from "@/themes/context";

export type SaoPalette = "aurora" | "default";
export type SaoClusterView = "matrix" | "trend";
export type SaoMicroVisualMode = "dynamic" | "static";
export type SaoNodeViewMode = "card" | "list";

export interface SaoPaletteMeta {
  id: SaoPalette;
  name: string;
  desc: string;
  lightAccent: string;
  darkAccent: string;
  swatches: readonly [string, string, string];
}

export const SAO_PALETTES: readonly SaoPaletteMeta[] = [
  {
    id: "aurora",
    name: "云雾抹茶",
    desc: "统一抹茶流光、单色系微图与柔和抹茶方格矩阵",
    lightAccent: "#58a021",
    darkAccent: "#82dd2d",
    swatches: ["#82dd2d", "#4ade80", "#58a021"],
  },
  {
    id: "default",
    name: "经典标准",
    desc: "极光幻彩昵称、蓝绿琥珀分色指标与经典热力矩阵",
    lightAccent: "#3b82f6",
    darkAccent: "#38bdf8",
    swatches: ["#10b981", "#3b82f6", "#f59e0b"],
  },
] as const;

interface SaoEnvContextValue {
  palette: SaoPalette;
  clusterView: SaoClusterView;
  microVisualMode: SaoMicroVisualMode;
  nodeViewMode: SaoNodeViewMode;
  greetingName: string;
  setPalette: (p: SaoPalette) => void;
  setClusterView: (v: SaoClusterView) => void;
  setMicroVisualMode: (m: SaoMicroVisualMode) => void;
  setNodeViewMode: (m: SaoNodeViewMode) => void;
  setGreetingName: (name: string) => void;
}

const KEYS = {
  palette: "flux:sao:palette",
  clusterView: "flux:sao:cluster-view",
  microVisual: "flux:sao:micro-visual",
  nodeView: "flux:sao:node-view",
  greetingName: "flux:sao:greeting-name",
} as const;

function readStr(key: string, fallback: string): string {
  try {
    return localStorage.getItem(key) ?? fallback;
  } catch {
    return fallback;
  }
}

function writeStr(key: string, value: string): void {
  try {
    localStorage.setItem(key, value);
  } catch {
    // ignore storage quota errors
  }
}

function normalizePalette(v: string): SaoPalette {
  return v === "default" ? "default" : "aurora";
}

const SaoEnvContext = createContext<SaoEnvContextValue | null>(null);

export const SaoEnvProvider: React.FC<{ children: React.ReactNode }> = ({
  children,
}) => {
  const { activeThemeId } = useThemeContext();
  const [palette, setPaletteState] = useState<SaoPalette>(() => {
    const raw = readStr(KEYS.palette, "aurora");
    const normalized = normalizePalette(raw);

    if (raw !== normalized) {
      writeStr(KEYS.palette, normalized);
    }

    return normalized;
  });

  const [clusterView, setClusterViewState] = useState<SaoClusterView>(() =>
    readStr(KEYS.clusterView, "matrix") === "trend" ? "trend" : "matrix",
  );

  const [microVisualMode, setMicroVisualState] = useState<SaoMicroVisualMode>(
    () =>
      readStr(KEYS.microVisual, "dynamic") === "static" ? "static" : "dynamic",
  );

  const [nodeViewMode, setNodeViewState] = useState<SaoNodeViewMode>(() =>
    readStr(KEYS.nodeView, "card") === "list" ? "list" : "card",
  );

  const [greetingName, setGreetingNameState] = useState<string>(() =>
    readStr(KEYS.greetingName, "FLUX Admin"),
  );

  useEffect(() => {
    if (typeof document === "undefined") return;
    if (activeThemeId === "sao") {
      document.documentElement.setAttribute("data-sao-palette", palette);
    } else if (document.documentElement.hasAttribute("data-sao-palette")) {
      document.documentElement.removeAttribute("data-sao-palette");
    }
  }, [activeThemeId, palette]);

  const value = useMemo<SaoEnvContextValue>(
    () => ({
      palette,
      clusterView,
      microVisualMode,
      nodeViewMode,
      greetingName,
      setPalette: (p) => {
        setPaletteState(p);
        writeStr(KEYS.palette, p);
      },
      setClusterView: (v) => {
        setClusterViewState(v);
        writeStr(KEYS.clusterView, v);
      },
      setMicroVisualMode: (m) => {
        setMicroVisualState(m);
        writeStr(KEYS.microVisual, m);
      },
      setNodeViewMode: (m) => {
        setNodeViewState(m);
        writeStr(KEYS.nodeView, m);
      },
      setGreetingName: (name) => {
        setGreetingNameState(name);
        writeStr(KEYS.greetingName, name);
      },
    }),
    [palette, clusterView, microVisualMode, nodeViewMode, greetingName],
  );

  return (
    <SaoEnvContext.Provider value={value}>{children}</SaoEnvContext.Provider>
  );
};

export function useSaoEnv(): SaoEnvContextValue {
  const ctx = useContext(SaoEnvContext);

  if (!ctx) {
    throw new Error("useSaoEnv must be used within <SaoEnvProvider>");
  }

  return ctx;
}
