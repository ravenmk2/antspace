import { useId, type ReactNode } from "react";
import { ActivityLine, type Activity } from "./activity-line";
import { DisclosureScope, useDisclosureState } from "./disclosure-state";
import {
  DisclosureChevron,
  DisclosureContent,
  useDisclosureMotion,
} from "./disclosure-motion";

/** Keep content mounted so streamed replies and nested controls retain identity. */
export function ChatDisclosure({
  open: defaultOpen,
  onToggle,
  label,
  icon,
  detail,
  activity,
  trailing,
  children,
  active = false,
  locked = false,
  headingHidden = false,
  automatic = false,
}: {
  open: boolean;
  onToggle?: () => void;
  label: string;
  icon?: ReactNode;
  detail?: ReactNode;
  activity?: Activity;
  trailing?: ReactNode;
  children: ReactNode;
  active?: boolean;
  locked?: boolean;
  headingHidden?: boolean;
  automatic?: boolean;
}) {
  const id = useId();
  const intent = useDisclosureState();
  const open = automatic ? intent.expanded(id, defaultOpen) : defaultOpen;
  const motion = useDisclosureMotion();
  const showActivity = activity && !(automatic && open);
  return (
    <div className="agent-disclosure" data-active={active}>
      {!headingHidden && (
        <div className="agent-disclosure-heading">
          <button
            type="button"
            className="agent-disclosure-trigger"
            aria-expanded={open}
            aria-controls={id}
            disabled={locked}
            onClick={(event) =>
              motion.toggle(event, () => {
                intent.change(id, !open);
                onToggle?.();
              })
            }
          >
            {activity ? (
              <ActivityLine
                activity={activity}
                icon={icon}
                hidden={!showActivity}
              />
            ) : (
              icon
            )}
            {!showActivity && <span>{label}</span>}
            {!showActivity && detail && (
              <span className="agent-disclosure-preview">{detail}</span>
            )}
            <span className="agent-disclosure-spacer" />
            {trailing && <span className="agent-disclosure-trailing-space" />}
            <DisclosureChevron open={open} revision={motion.revision} />
          </button>
          {trailing && (
            <div className="agent-disclosure-trailing">{trailing}</div>
          )}
        </div>
      )}
      <div id={id} inert={!open} aria-hidden={!open}>
        <DisclosureContent open={open} revision={motion.revision}>
          <DisclosureScope id={id}>{children}</DisclosureScope>
        </DisclosureContent>
      </div>
    </div>
  );
}
