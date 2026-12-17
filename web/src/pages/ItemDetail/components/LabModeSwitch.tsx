/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */

// The lab's segmented control: "Search by" Find a line, Describe and (on a
// title page) Two lines. A thumb slides under the chosen mode; reduced motion
// moves it at once. The gap between the thumb and the control's edge is one
// variable, read by the padding, the thumb and its position.

import type { CSSProperties } from "react";

import { cn } from "@/lib/utils";

export interface LabMode<T extends string> {
  value: T;
  label: string;
}

export function LabModeSwitch<T extends string>({
  modes,
  value,
  onChange,
  className,
}: {
  modes: LabMode<T>[];
  value: T;
  onChange: (value: T) => void;
  className?: string;
}) {
  const index = Math.max(
    0,
    modes.findIndex((mode) => mode.value === value),
  );
  return (
    <div
      role="group"
      aria-label="Search by"
      className={cn(
        "bg-card relative inline-grid auto-cols-fr grid-flow-col rounded-xl p-[var(--seg-inset)]",
        className,
      )}
      style={{ "--seg-inset": "0.1875rem" } as CSSProperties}
    >
      <span
        aria-hidden
        className="bg-secondary absolute inset-y-[var(--seg-inset)] rounded-lg transition-[inset-inline-start] duration-[250ms] ease-[cubic-bezier(0.22,1,0.36,1)] motion-reduce:transition-none"
        style={{
          width: `calc((100% - 2 * var(--seg-inset)) / ${modes.length})`,
          insetInlineStart: `calc(var(--seg-inset) + ${index} * (100% - 2 * var(--seg-inset)) / ${modes.length})`,
        }}
      />
      {modes.map((mode) => (
        <button
          key={mode.value}
          type="button"
          aria-pressed={mode.value === value}
          onClick={() => onChange(mode.value)}
          className="text-muted-foreground focus-visible:ring-ring aria-pressed:text-foreground relative z-10 min-h-8 rounded-lg px-4 text-sm font-semibold whitespace-nowrap transition-colors outline-none focus-visible:ring-2 pointer-coarse:min-h-11"
        >
          {mode.label}
        </button>
      ))}
    </div>
  );
}
