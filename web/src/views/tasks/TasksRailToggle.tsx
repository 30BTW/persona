// Unified desktop left-rail collapse/expand icon button shared across Core Tasks (List & Detail)
// and Task Workspace canvas headers (#24130, Refs #19908).
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import "./tasks-core.css";

export interface TasksRailToggleProps {
  collapsed: boolean;
  onToggle: () => void;
  testId?: string;
  className?: string;
}

export function TasksRailToggle({
  collapsed,
  onToggle,
  testId = "tasks-toggle-rail",
  className,
}: TasksRailToggleProps) {
  const label = t(collapsed ? "tasks-core.expand_sidebar" : "tasks-core.collapse_sidebar");
  return (
    <button
      type="button"
      data-testid={testId}
      aria-label={label}
      title={label}
      aria-pressed={collapsed}
      onClick={onToggle}
      className={cx("tasks-rail-toggle-btn touch-hit", className)}
    >
      <Icon name="sidebar" size={15} />
    </button>
  );
}
