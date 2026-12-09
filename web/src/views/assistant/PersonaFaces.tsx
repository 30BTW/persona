// Package faces without the current-look store: lazy upload/picker chunks use these explicit-persona views without
// importing Persona.ts's module-lifetime hub subscriptions (and its store import cycle).
import { useEffect, useRef, useState, type ReactNode } from "react";
import { avatarFile, dotFile, personaFileURL, type PersonaInfo, type PersonaState } from "../../lib/persona";
import { signURL } from "../../lib/url-sign";
import { cx } from "../../ui/atoms";
import { SignedImg } from "../../ui/SignedImg";
import { MochiFace } from "./MochiFace";
import { useReducedMotion } from "./face-motion";

/** Whether the page is dark now (the theme's class on <html>), for the dark avatar. */
function useDarkPage(): boolean {
  const read = () => typeof document !== "undefined" && document.documentElement.classList.contains("dark");
  const [dark, setDark] = useState(read);
  useEffect(() => {
    if (typeof MutationObserver === "undefined") return;
    const o = new MutationObserver(() => setDark(read()));
    o.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] });
    return () => o.disconnect();
  }, []);
  return dark;
}

interface FaceProps {
  size: number;
  persona: PersonaInfo | null;
  fallback?: ReactNode;
  className?: string;
  /** False for a card with no package: its own fallback, not the current built-in look. */
  current?: boolean;
}

export function PackagePersonaAvatar({ size, persona, fallback, className, current = false }: FaceProps) {
  const dark = useDarkPage();
  const [broken, setBroken] = useState(false);
  const file = persona ? avatarFile(persona.manifest, size * Math.max(2, Math.ceil(typeof devicePixelRatio === "number" ? devicePixelRatio : 2)), dark) : undefined;
  useEffect(() => setBroken(false), [persona?.id, persona?.rev]);
  if (!persona || !file || broken) return current ? <MochiFace size={size} className={className} /> : <>{fallback}</>;
  return (
    <SignedImg
      src={personaFileURL(persona, file)}
      alt=""
      aria-hidden
      draggable={false}
      onError={() => setBroken(true)}
      width={size}
      height={size}
      className={cx("shrink-0 rounded-full object-cover", className)}
      style={{ width: size, height: size }}
    />
  );
}

export function PackagePersonaDot({ size, state, persona, fallback, className, current = false }: FaceProps & { state: PersonaState }) {
  const still = useReducedMotion();
  const [broken, setBroken] = useState(false);
  const file = persona ? dotFile(persona.manifest, state) : undefined;
  const url = persona && file ? personaFileURL(persona, file) : "";
  useEffect(() => setBroken(false), [url]);
  if (!persona || !file || broken) return current ? <MochiFace size={size} state={state} className={className} /> : <>{fallback}</>;
  if (still) return <StillFrame url={url} size={size} className={className} onError={() => setBroken(true)} />;
  return (
    <SignedImg
      src={url}
      alt=""
      aria-hidden
      draggable={false}
      onError={() => setBroken(true)}
      width={size}
      height={size}
      className={cx("shrink-0 object-contain", className)}
      style={{ width: size, height: size }}
    />
  );
}

function StillFrame({ url, size, className, onError }: { url: string; size: number; className?: string; onError: () => void }) {
  const ref = useRef<HTMLCanvasElement>(null);
  useEffect(() => {
    const ac = new AbortController();
    let live = true;
    void signURL(url, { signal: ac.signal })
      .then((signed) => {
        if (!live) return;
        if (!signed) {
          onError();
          return;
        }
        const img = new Image();
        img.onload = () => {
          const c = ref.current;
          if (!live || !c) return;
          const k = Math.max(1, Math.ceil(typeof devicePixelRatio === "number" ? devicePixelRatio : 1));
          c.width = size * k;
          c.height = size * k;
          const g = c.getContext("2d");
          g?.clearRect(0, 0, c.width, c.height);
          g?.drawImage(img, 0, 0, c.width, c.height);
        };
        img.onerror = () => live && onError();
        img.src = signed;
      })
      .catch(() => {
        if (live) onError();
      });
    return () => {
      live = false;
      ac.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [url, size]);
  return <canvas ref={ref} aria-hidden className={cx("shrink-0", className)} style={{ width: size, height: size }} />;
}
