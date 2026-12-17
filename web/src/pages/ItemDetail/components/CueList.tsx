/* eslint-disable formatjs/no-literal-string-in-jsx -- lab branch only: plain English, never shipped */
import { Play } from "lucide-react";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";

import { formatClock } from "@/lib/markers";
import { cn } from "@/lib/utils";
import "../../labMotion.css";

// The lab's one list of timed lines, in the form of the original Cue Light: a
// thin rail down the left edge, a small station dot at every line, and one
// bright light that glides to the line the pointer or the keyboard focus is on.
// Without `glide` it is a plain list. The light only follows hover and focus: it
// fetches nothing and never starts playback. Reduced motion keeps the rail, the
// dots and the light, and the light moves at once instead of gliding; the row
// under the pointer still fills its Play pill. `dim` is the quieter form of the
// player's Previously on: a fainter rail, smaller dots and a light with no glow.
// It runs on the Understory view's results (Find a line and Describe), the title
// page's Find a line and Describe, More like this and Recap. Just said and Ask
// sources stay plain.
//
// A row's dot sits on the middle of the row's `data-cue-anchor` element (its
// meta line), measured when the row lays out, so no caller states a position.

interface CueMode {
  glide: boolean;
  dim: boolean;
  /** The ID of the row the viewer picked with a click, a tap or the keyboard focus. */
  picked: string | null;
  /** The pick was a pointer press, which needs no wait before its still is asked for. */
  viaPointer: boolean;
  /** Asks the list to place its light again: a row's dot has moved. */
  remeasure: () => void;
}

const CueContext = createContext<CueMode>({
  glide: false,
  dim: false,
  picked: null,
  viaPointer: false,
  remeasure: () => {},
});
/** The ID of the CueRow around the reader; "" outside one. */
const RowContext = createContext("");

/**
 * Whether the viewer picked this row: one row of a list at a time, by a click, a
 * tap or the keyboard focus, never by hovering. A row shows a still frame only
 * while it is picked.
 */
export function useCuePicked(): boolean {
  const { picked } = useContext(CueContext);
  const id = useContext(RowContext);
  return id !== "" && picked === id;
}

/** Whether the row's pick came from a pointer press rather than the keyboard focus. */
export function useCuePickedByPointer(): boolean {
  return useContext(CueContext).viaPointer;
}

interface LightGroupValue {
  /** The list whose light the viewer last moved; null until one has been. */
  owner: string | null;
  claim: (id: string) => void;
}

const LightGroupContext = createContext<LightGroupValue | null>(null);

/**
 * Lists inside it share one light: the list the viewer last pointed at or
 * focused holds it, and until then the list with `restLight` does. Without a
 * group every list keeps its own.
 */
export function CueLightGroup({ children }: { children: ReactNode }) {
  const [owner, setOwner] = useState<string | null>(null);
  const value = useMemo(() => ({ owner, claim: setOwner }), [owner]);
  return <LightGroupContext.Provider value={value}>{children}</LightGroupContext.Provider>;
}

/** How far below a row's top its dot sits until the row has measured its anchor. */
const DEFAULT_DOT_TOP = "1rem";

/**
 * Whether a click or focus on `target` picks its row. A row's own controls (Show
 * lines, Similar scenes, Show line) do not; the Play pill does, which is how the
 * keyboard picks a row, and so does the rest of the row.
 */
function picksRow(target: Element): boolean {
  const control = target.closest("button, a, input, select, textarea");
  return control === null || control.hasAttribute("data-cue-pick");
}

/**
 * A list of rows. A row's lit part is the nearest `[data-cue]` around the
 * pointer or the focus: the whole row (`CueRow`), or one part of it. The light
 * stays on the last line it reached. Lists nest: a row of a nested list is lit
 * by the nested list's own light.
 */
export function CueList({
  children,
  glide = false,
  dim = false,
  arrive = false,
  restLight = true,
  label,
  className,
}: {
  children: ReactNode;
  /** Turns the rail, the dots and the gliding light on. */
  glide?: boolean;
  /** The quieter form: fainter rail, smaller dots, no glow. */
  dim?: boolean;
  /**
   * Draws the rail down and brings the dots in when the list first shows. For
   * an answer the viewer asked for (Describe after Search, More like this on
   * open), never for a list that re-queries as the viewer types.
   */
  arrive?: boolean;
  /**
   * The light shows on the first dot before the viewer points at anything. In a
   * `CueLightGroup` only one list rests its light.
   */
  restLight?: boolean;
  /** The list's accessible name. */
  label?: string;
  className?: string;
}) {
  const box = useRef<HTMLDivElement>(null);
  const id = useId();
  const group = useContext(LightGroupContext);
  // The row the light last reached. The light's place is measured from it, not
  // kept as a number, because a panel opening above or inside a row moves the
  // dots under a stored number.
  const row = useRef<Element | null>(null);
  // The light's centre, in px below the top of the list; null before the first measure.
  const [at, setAt] = useState<number | null>(null);

  const measure = useCallback(() => {
    const frame = box.current;
    if (row.current && !row.current.isConnected) row.current = null;
    const dot =
      row.current?.closest("li")?.querySelector("[data-cue-dot]") ??
      frame?.querySelector("[data-cue-dot]");
    if (!frame || !dot) {
      setAt(null);
      return;
    }
    const rect = dot.getBoundingClientRect();
    setAt(rect.top + rect.height / 2 - frame.getBoundingClientRect().top);
  }, []);

  // The list changes height when a row opens a panel or rows load: the light
  // follows its row.
  useEffect(() => {
    const frame = box.current;
    if (!glide || !frame || typeof ResizeObserver === "undefined") return;
    const watch = new ResizeObserver(measure);
    watch.observe(frame);
    return () => watch.disconnect();
  }, [glide, measure]);

  const aim = (target: EventTarget) => {
    const frame = box.current;
    if (!glide || !frame || !(target instanceof Element)) return;
    const next = target.closest("[data-cue]");
    // A row of a list nested inside this one belongs to that list's own light.
    if (!next || next.closest("[data-cue-list]") !== frame) return;
    row.current = next;
    group?.claim(id);
    measure();
  };

  // The row the viewer picked: a click, a tap or the focus inside it. Pressing
  // the picked row again puts it down, so its still closes.
  const [picked, setPicked] = useState<{ id: string; viaPointer: boolean } | null>(null);
  // The row under a pointer press that is still down, and whether it was already picked.
  const press = useRef<{ id: string; wasPicked: boolean } | null>(null);
  const rowOf = (target: EventTarget) => {
    if (!(target instanceof Element) || !picksRow(target)) return null;
    const next = target.closest("li[data-cue-id]");
    return next && next.closest("[data-cue-list]") === box.current
      ? next.getAttribute("data-cue-id")
      : null;
  };
  const pressed = (target: EventTarget) => {
    const next = rowOf(target);
    press.current = next === null ? null : { id: next, wasPicked: picked?.id === next };
  };
  const pick = (target: EventTarget, byClick: boolean) => {
    const next = rowOf(target);
    if (next === null) return;
    const held = press.current;
    if (byClick) press.current = null;
    // The focus a pointer press moves is the click's to decide.
    if (!byClick && held !== null) return;
    if (byClick && held?.id === next && held.wasPicked) {
      setPicked(null);
      return;
    }
    setPicked({ id: next, viaPointer: held !== null });
  };

  const lit = group === null || (group.owner === null ? restLight : group.owner === id);
  const mode = useMemo(
    () => ({
      glide,
      dim,
      picked: picked?.id ?? null,
      viaPointer: picked?.viaPointer ?? false,
      remeasure: measure,
    }),
    [glide, dim, picked, measure],
  );
  return (
    <CueContext.Provider value={mode}>
      <div
        ref={box}
        data-cue-list=""
        data-arrive={arrive ? "" : undefined}
        className={cn("group/list relative", className)}
        style={
          glide
            ? ({
                "--cue-rail": "0.25rem",
                "--cue-dot-size": dim ? "0.375rem" : "0.5rem",
                "--cue-light": dim ? "0.4375rem" : "0.5625rem",
              } as CSSProperties)
            : undefined
        }
        onPointerOver={(event) => aim(event.target)}
        onPointerDownCapture={(event) => pressed(event.target)}
        onClick={(event) => pick(event.target, true)}
        // A row's rise moves its dot, so the light measures again when it ends.
        onAnimationEnd={measure}
        onFocus={(event) => {
          aim(event.target);
          pick(event.target, false);
        }}
      >
        {glide && at !== null && (
          <span
            aria-hidden
            className={cn(
              "pointer-events-none absolute top-0 z-[1] size-[var(--cue-light)] rounded-full transition-[transform,opacity] duration-[250ms] ease-[cubic-bezier(0.2,0.8,0.3,1)] motion-reduce:transition-none",
              lit ? "opacity-100" : "opacity-0",
              dim
                ? "bg-white/90"
                : "bg-foreground shadow-[0_0_0_0.3125rem_rgb(255_255_255/0.08),0_0_1.125rem_rgb(255_255_255/0.5)]",
            )}
            style={{
              insetInlineStart: "calc(var(--cue-rail) + 0.5px - var(--cue-light) / 2)",
              transform: `translateY(calc(${at}px - var(--cue-light) / 2))`,
            }}
          />
        )}
        <ul role="list" aria-label={label}>
          {children}
        </ul>
      </div>
    </CueContext.Provider>
  );
}

/**
 * A row of a CueList. The whole row is lit, unless `wholeRow` is false and the
 * row marks its own lit part with `data-cue` (and `group/row`, which fills its
 * Play pill). In a gliding list the row draws its stretch of the rail and its dot.
 */
export function CueRow({
  children,
  wholeRow = true,
  className,
  style,
}: {
  children: ReactNode;
  wholeRow?: boolean;
  className?: string;
  style?: CSSProperties;
}) {
  const { glide, dim, picked: pickedId, remeasure } = useContext(CueContext);
  const id = useId();
  const li = useRef<HTMLLIElement>(null);
  // Where the row's anchor sits below the row's top, in px; null until measured.
  const [dotY, setDotY] = useState<number | null>(null);

  useEffect(() => {
    const item = li.current;
    if (!glide || !item || typeof ResizeObserver === "undefined") return;
    const read = () => {
      const anchor = item.querySelector("[data-cue-anchor]");
      if (!anchor) {
        setDotY(null);
        return;
      }
      const box = anchor.getBoundingClientRect();
      setDotY(box.top + box.height / 2 - item.getBoundingClientRect().top);
    };
    const watch = new ResizeObserver(read);
    watch.observe(item);
    return () => watch.disconnect();
  }, [glide]);

  // The light follows the dot to its measured place.
  useLayoutEffect(() => {
    remeasure();
  }, [dotY, remeasure]);

  return (
    <li
      ref={li}
      data-cue-id={id}
      data-cue={wholeRow ? "" : undefined}
      data-picked={pickedId === id ? "" : undefined}
      style={
        {
          ...style,
          "--cue-dot": dotY === null ? DEFAULT_DOT_TOP : `${dotY}px`,
        } as CSSProperties
      }
      className={cn(
        "relative",
        wholeRow && "group/row",
        !dim && "border-t border-white/[0.07] first:border-t-0",
        glide && (dim ? "ps-5" : "ps-6 sm:ps-7"),
        className,
      )}
    >
      {glide && (
        <>
          <span
            aria-hidden
            className={cn(
              "pointer-events-none absolute inset-y-0 start-[var(--cue-rail)] w-px origin-top motion-safe:group-data-[arrive]/list:animate-[lab-draw_240ms_ease-out] [li:first-child>&]:top-[var(--cue-dot)] [li:last-child>&]:bottom-auto [li:last-child>&]:h-[var(--cue-dot)] [li:only-child>&]:hidden",
              dim ? "bg-white/[0.16]" : "bg-foreground/20",
            )}
          />
          <span
            aria-hidden
            data-cue-dot=""
            style={{
              insetInlineStart: "calc(var(--cue-rail) + 0.5px - var(--cue-dot-size) / 2)",
            }}
            className={cn(
              "pointer-events-none absolute top-[var(--cue-dot)] size-[var(--cue-dot-size)] -translate-y-1/2 rounded-full border motion-safe:group-data-[arrive]/list:animate-[lab-fade_240ms_ease-out_120ms_both]",
              dim ? "border-white/45 bg-[#26262e]" : "border-foreground/40 bg-secondary",
            )}
          />
        </>
      )}
      <RowContext.Provider value={id}>{children}</RowContext.Provider>
    </li>
  );
}

/** The timecode of a line as the button that plays it. */
export function PlayPill({
  seconds,
  onClick,
  describedBy,
  className,
}: {
  seconds: number;
  onClick: () => void;
  describedBy?: string;
  className?: string;
}) {
  return (
    <button
      type="button"
      data-cue-pick=""
      onClick={onClick}
      aria-describedby={describedBy}
      className={cn(
        "border-input group-focus-within/row:bg-foreground group-focus-within/row:text-background group-hover/row:bg-foreground group-hover/row:text-background hover:bg-foreground hover:text-background focus-visible:ring-ring inline-flex min-h-8 shrink-0 items-center gap-1.5 rounded-full border ps-2.5 pe-3 text-xs font-semibold tabular-nums transition-colors outline-none focus-visible:ring-2 pointer-coarse:min-h-11",
        className,
      )}
    >
      <Play aria-hidden className="size-3 fill-current" />
      <span className="sr-only">Play </span>
      <span dir="ltr">{formatClock(seconds)}</span>
    </button>
  );
}
