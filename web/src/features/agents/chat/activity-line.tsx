import {
  createContext,
  useContext,
  useLayoutEffect,
  useRef,
  type ReactNode,
} from "react";

export type Activity = {
  id: string;
  label: string;
  hint?: string;
  active: boolean;
  dots?: boolean;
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
  activity,
  hidden,
}: {
  activity: Activity;
  hidden: boolean;
}) {
  const { id, label, hint, active } = activity;
  const ready = useContext(Motion);
  const text = useRef<HTMLSpanElement>(null);
  const previous = useRef<Pick<Activity, "id" | "label" | "hint"> | null>(null);
  const entrance = useRef<Animation | null>(null);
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
      entrance.current?.cancel();
      entrance.current = null;
      if (element) delete element.dataset.revealing;
    }
    const append = before?.id === id && !before.hint && hint;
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
      { duration: 520, easing: "linear" },
    );
    entrance.current = animation;
    animation.onfinish = () => {
      if (entrance.current !== animation) return;
      delete element.dataset.revealing;
      entrance.current = null;
    };
  }, [id, label, active, hint, hidden, ready]);

  if (hidden) return null;
  return (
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
  );
}
