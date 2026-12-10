import type { ThemePackage } from "../types";

import saoCss from "./sao.css?raw";

function setThemeAttribute(active: boolean) {
  if (typeof document === "undefined") return;
  if (active) {
    document.documentElement.setAttribute("data-flux-theme", "sao");
    document.body?.setAttribute("data-flux-theme", "sao");
    try {
      const savedPalette = localStorage.getItem("flux:sao:palette");

      document.documentElement.setAttribute(
        "data-sao-palette",
        savedPalette === "default" ? "default" : "aurora",
      );
    } catch {
      document.documentElement.setAttribute("data-sao-palette", "aurora");
    }
  } else {
    if (document.documentElement.getAttribute("data-flux-theme") === "sao") {
      document.documentElement.removeAttribute("data-flux-theme");
      document.documentElement.removeAttribute("data-sao-palette");
    }
    if (document.body?.getAttribute("data-flux-theme") === "sao") {
      document.body.removeAttribute("data-flux-theme");
    }
  }
}

const saoTheme: ThemePackage = {
  id: "sao",
  name: "SAO 视界",
  author: "FLUX × CFSM-SAO",
  version: "2.5.0",
  description:
    "双层内凹磨砂基座、18段LED颗粒条、3D翻转集群矩阵与云雾抹茶/经典标准双风格",

  tokens: {
    light: {
      "--background": "#f4f5f7",
      "--foreground": "#18181b",
      "--border": "rgba(24, 24, 27, 0.1)",
      "--input": "rgba(24, 24, 27, 0.14)",
      "--ring": "rgba(88, 160, 33, 0.42)",
      "--content1": "#ffffff",
      "--divider": "rgba(24, 24, 27, 0.08)",

      "--default-50": "#f4f5f7",
      "--default-100": "#eaecf0",
      "--default-200": "#e4e4e7",
      "--default-300": "#d4d4d8",
      "--default-400": "#71717a",
      "--default-500": "#52525b",
      "--default-600": "#3f3f46",
      "--default-700": "#27272a",
      "--default-800": "#18181b",
      "--default-900": "#09090b",

      "--primary": "#58a021",
      "--primary-foreground": "#ffffff",
      "--primary-50": "#f2fbe9",
      "--primary-100": "#e2f5cf",
      "--primary-200": "#c4eaa2",
      "--primary-300": "#9bd869",
      "--primary-400": "#73bd3b",
      "--primary-500": "#58a021",
      "--primary-600": "#488819",
      "--primary-700": "#386b15",
      "--primary-800": "#2d5415",
      "--primary-900": "#254414",

      "--secondary": "#059669",
      "--secondary-foreground": "#ffffff",
      "--success": "#2f9e65",
      "--warning": "#e9a23b",
      "--danger": "#dc2626",

      "--radius": "0.875rem",
      "--radius-sm": "0.625rem",
      "--radius-lg": "1.25rem",
    },

    dark: {
      "--background": "#09090b",
      "--foreground": "#f4f4f5",
      "--border": "rgba(255, 255, 255, 0.1)",
      "--input": "rgba(255, 255, 255, 0.16)",
      "--ring": "rgba(130, 221, 45, 0.45)",
      "--content1": "#1c1c1f",
      "--divider": "rgba(255, 255, 255, 0.08)",

      "--default-50": "#121214",
      "--default-100": "#1c1c1f",
      "--default-200": "#27272a",
      "--default-300": "#3f3f46",
      "--default-400": "#71717a",
      "--default-500": "#a1a1aa",
      "--default-600": "#d4d4d8",
      "--default-700": "#e4e4e7",
      "--default-800": "#f4f4f5",
      "--default-900": "#fafafa",

      "--primary": "#82dd2d",
      "--primary-foreground": "#121214",
      "--primary-50": "#17270d",
      "--primary-100": "#233c12",
      "--primary-200": "#375d1b",
      "--primary-300": "#528a25",
      "--primary-400": "#69b329",
      "--primary-500": "#82dd2d",
      "--primary-600": "#9bf043",
      "--primary-700": "#b8f775",
      "--primary-800": "#d6fca9",
      "--primary-900": "#edffd4",

      "--secondary": "#10b981",
      "--secondary-foreground": "#09090b",
      "--success": "#10b981",
      "--warning": "#f59e0b",
      "--danger": "#ef4444",

      "--radius": "0.875rem",
      "--radius-sm": "0.625rem",
      "--radius-lg": "1.25rem",
    },
  },

  css: saoCss,

  onActivate: () => {
    setThemeAttribute(true);
  },
  onDeactivate: () => {
    setThemeAttribute(false);
  },
};

export default saoTheme;
