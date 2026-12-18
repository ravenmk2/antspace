import {
  createContext,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";

const REVEAL_MS = 520;
// Leave time for the browser to paint the final frame and the next label.
const SWITCH_MS = 50;

export type Activity = {
  id: string;
  label: string;
  hint?: string;
  active: boolean;
  dots?: boolean;
  urgent?: boolean;
};

export function reasoningActivity(id: string, active: boolean): Activity {
  return { id, label: active ? "思考中" : "思考过程", active, dots: active };
}

const Motion = createContext({ current: false });

/** Children see the previous commit's readiness. Never reveal a restored snapshot. */
export function ActivityMotion({
  live,
  children,
}: {
  live: boolean;
  children: ReactNode;
}) {
  const ready = useRef(false);
  useLayoutEffect(() => {
    ready.current = live;
  }, [live]);
  return <Motion.Provider value={ready}>{children}</Motion.Provider>;
}

export function ActivityLine({
  activity: latest,
  icon,
  hidden,
}: {
  activity: Activity;
  icon?: ReactNode;
  hidden: boolean;
}) {
  // Only the visible first pass is retained. Props always carry the newest
  // destination, so intervening calls never queue up behind the animation.
  const [revealing, setRevealing] = useState<{
    activity: Activity;
    icon: ReactNode;
  } | null>(null);
  const outgoing =
    revealing &&
    !hidden &&
    !latest.urgent &&
    (revealing.activity.id !== latest.id ||
      (revealing.activity.dots && !latest.dots))
      ? revealing
      : null;
  const activity = outgoing?.activity ?? latest;
  const { id, label, hint, active } = activity;
  const ready = useContext(Motion);
  const text = useRef<HTMLSpanElement>(null);
  const previous = useRef<Pick<Activity, "id" | "label" | "hint"> | null>(null);
  const entrance = useRef<Animation | null>(null);
  useLayoutEffect(() => {
    if (!outgoing) return;
    const animation = entrance.current;
    if (
      animation?.playState !== "running" ||
      document.hidden ||
      !ready.current
    ) {
      setRevealing(null);
      return;
    }
    const remaining = REVEAL_MS - Number(animation.currentTime ?? 0);
    if (remaining > SWITCH_MS) {
      animation.playbackRate = remaining / SWITCH_MS;
    }
  }, [outgoing, ready]);

  useLayoutEffect(() => {
    const before = previous.current;
    previous.current = { id, label, hint };
    const element = text.current;
    // A fast success stops the loop but lets the first pass finish. A new
    // status such as failed or waiting for approval must be readable at once.
    if (
      !element ||
      before?.id !== id ||
      before.label !== label ||
      (!active && before.hint !== hint)
    ) {
      if (entrance.current) {
        entrance.current.cancel();
        entrance.current = null;
        setRevealing(null);
      }
      if (element) delete element.dataset.revealing;
    }
    const append = before?.id === id && !before.hint && hint;
    if (entrance.current && !append && before?.hint !== hint) {
      // Preserve additions such as a search path if another tool takes over.
      setRevealing({ activity, icon });
    }
    if (
      !element ||
      !active ||
      !ready.current ||
      (before?.id === id && !append) ||
      element.closest("[hidden], [aria-hidden=true]") ||
      typeof element.animate !== "function" ||
      !window.matchMedia(
        "(prefers-reduced-motion: no-preference) and (forced-colors: none)",
      ).matches ||
      !CSS.supports("mask-image", "linear-gradient(black, transparent)")
    )
      return;

    // A late description starts where the name ended. If the name is still
    // appearing, continue from its current edge instead of revealing it twice.
    const width = element.getBoundingClientRect().width;
    if (!width) return;
    let from = 100;
    if (append) {
      const progress =
        entrance.current?.effect?.getComputedTiming().progress ?? 1;
      const prefix = element.firstElementChild!.getBoundingClientRect().width;
      // The centre of a 240%-wide mask travels from -20% to 120%.
      const edge = (1.4 * progress - 0.2) * Math.min(prefix / width, 1);
      from = (100 * (1.2 - Math.min(edge, prefix / width + 0.048))) / 1.4;
    }
    entrance.current?.cancel();
    const positions = [`${from}% 0`, "0% 0"];
    element.dataset.revealing = "true";
    const animation = element.animate(
      positions.map((position) => ({
        maskImage: "linear-gradient(90deg, black 48%, transparent 52%)",
        maskSize: "240% 100%",
        maskPosition: position,
        backgroundPosition: position,
      })),
      { duration: REVEAL_MS, easing: "linear" },
    );
    entrance.current = animation;
    setRevealing({ activity, icon });
    animation.onfinish = animation.oncancel = () => {
      if (entrance.current !== animation) return;
      delete element.dataset.revealing;
      entrance.current = null;
      setRevealing(null);
    };
  }, [id, label, active, hint, hidden, ready, activity, icon]);

  if (hidden) return icon;
  return (
    <>
      {outgoing ? outgoing.icon : icon}
      <span
        key={id}
        ref={text}
        className="agent-activity-text"
        data-sweeping={active}
        title={hint}
      >
        <span>{label}</span>
        {activity.dots && (
          <span className="agent-thinking-dots" aria-hidden="true">
            <span>.</span>
            <span>.</span>
            <span>.</span>
          </span>
        )}
        {hint && ` · ${hint}`}
      </span>
    </>
  );
}
