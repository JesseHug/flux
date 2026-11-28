import React, {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { STARDEW_TRACKS, type SceneKey } from "../assets";
import { useStardewEnv } from "../env-context";

import {
  StardewMusicEngine,
  type ActiveEngine,
  type MusicSnapshot,
  type MusicStatus,
} from "./music-engine";

import { useThemeContext } from "@/themes/context";

interface StardewAudioContextValue {
  playing: boolean;
  status: MusicStatus;
  activeEngine: ActiveEngine;
  volume: number;
  trackTitle: string;
  sceneZh: string;
  togglePlay: () => void;
  setVolume: (v: number) => void;
}

const VOLUME_KEY = "flux:stardew:volume";

function readVolume(): number {
  try {
    const raw = localStorage.getItem(VOLUME_KEY);

    if (raw === null || raw.trim() === "") return 0.65;
    const n = Number(raw);

    if (Number.isFinite(n) && n >= 0 && n <= 1) return n;
  } catch {
    // ignore
  }

  return 0.65;
}

const StardewAudioContext = createContext<StardewAudioContextValue | null>(
  null,
);

export const StardewAudioProvider: React.FC<{ children: React.ReactNode }> = ({
  children,
}) => {
  const { effectiveMode, activeThemeId } = useThemeContext();
  const { effectiveSeason, audioEnginePref, customAssetBaseUrl } =
    useStardewEnv();
  const sceneKey: SceneKey = `${effectiveSeason}-${effectiveMode === "dark" ? "night" : "day"}`;

  const [snapshot, setSnapshot] = useState<MusicSnapshot>(() => ({
    enabled: false,
    status: "off",
    activeEngine: "ogg",
    scene: sceneKey,
    volume: readVolume(),
  }));

  const engineRef = useRef<StardewMusicEngine | null>(null);

  const getEngine = useCallback((): StardewMusicEngine => {
    if (!engineRef.current) {
      engineRef.current = new StardewMusicEngine({
        scene: sceneKey,
        volume: readVolume(),
        onState: setSnapshot,
      });
    }

    return engineRef.current;
  }, [sceneKey]);

  useEffect(() => {
    const engine = getEngine();

    engine.configure(audioEnginePref, customAssetBaseUrl);
    engine.setScene(sceneKey);

    return () => {
      engineRef.current?.dispose();
      engineRef.current = null;
    };
  }, []);

  useEffect(() => {
    getEngine().configure(audioEnginePref, customAssetBaseUrl);
  }, [getEngine, audioEnginePref, customAssetBaseUrl]);

  useEffect(() => {
    getEngine().setScene(sceneKey);
  }, [getEngine, sceneKey]);

  // Stop music automatically if the user switches away from the stardew theme.
  useEffect(() => {
    if (activeThemeId && activeThemeId !== "stardew" && snapshot.enabled) {
      engineRef.current?.disable();
    }
  }, [activeThemeId, snapshot.enabled]);

  // Retry unlock on the next trusted user gesture when AudioContext stays suspended/blocked.
  useEffect(() => {
    if (!snapshot.enabled || snapshot.status !== "blocked") return;

    const unlock = (event: Event) => {
      if (!event.isTrusted) return;
      engineRef.current?.enable();
    };

    document.addEventListener("pointerup", unlock, true);
    document.addEventListener("keydown", unlock, true);

    return () => {
      document.removeEventListener("pointerup", unlock, true);
      document.removeEventListener("keydown", unlock, true);
    };
  }, [snapshot.enabled, snapshot.status]);

  const togglePlay = useCallback(() => {
    const engine = getEngine();

    if (
      snapshot.enabled &&
      (snapshot.status === "playing" || snapshot.status === "loading")
    ) {
      engine.disable();
    } else {
      engine.enable();
    }
  }, [getEngine, snapshot.enabled, snapshot.status]);

  const setVolume = useCallback(
    (v: number) => {
      const clamped = Math.max(0, Math.min(1, v));

      try {
        localStorage.setItem(VOLUME_KEY, String(clamped));
      } catch {
        // ignore
      }
      getEngine().setVolume(clamped);
    },
    [getEngine],
  );

  const meta = STARDEW_TRACKS[sceneKey];

  const value = useMemo<StardewAudioContextValue>(
    () => ({
      playing:
        snapshot.enabled &&
        (snapshot.status === "playing" || snapshot.status === "loading"),
      status: snapshot.status,
      activeEngine: snapshot.activeEngine,
      volume: snapshot.volume,
      trackTitle: meta.title,
      sceneZh: meta.sceneZh,
      togglePlay,
      setVolume,
    }),
    [snapshot, meta, togglePlay, setVolume],
  );

  return (
    <StardewAudioContext.Provider value={value}>
      {children}
    </StardewAudioContext.Provider>
  );
};

export function useStardewAudio(): StardewAudioContextValue {
  const ctx = useContext(StardewAudioContext);

  if (!ctx) {
    throw new Error(
      "useStardewAudio must be used within <StardewAudioProvider>",
    );
  }

  return ctx;
}
