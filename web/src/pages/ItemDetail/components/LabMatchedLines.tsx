import { cn } from "@/lib/utils";

import { foundSpans, plainLine, splitSpeaker, stripDashes } from "./labMarks";
import { LAB_CONTEXT, LAB_FOUND_LINE, LAB_FOUND_WORD, LAB_SPEAKER } from "./labType";
import type { DialogueHit } from "./useDialogueSearch";

// The lines of one Find a line hit, as every result row shows them: the matched
// line large, its speaker as a small label above it, the words the query found
// lit up and underlined, and the lines around it in the context size.

/**
 * The words a Find a line query found, lit up. On a new answer each light-up
 * sweeps from dim to bright, line after line; a later row, or reduced motion,
 * shows them lit at once.
 */
export function FoundWords({
  text,
  query,
  order,
  animate,
}: {
  text: string;
  query: string;
  order: number;
  animate: boolean;
}) {
  return (
    <>
      {foundSpans(text, query).map((span, index) =>
        span.found ? (
          <mark
            key={index}
            className={cn(
              LAB_FOUND_WORD,
              "bg-transparent",
              // The words read from the first frame (75% of full) and settle to full
              // in 300 ms, at most half a second after the row arrives.
              animate &&
                "motion-safe:animate-[lab-light_300ms_cubic-bezier(0,0,0.2,1)_both] motion-safe:bg-[linear-gradient(90deg,var(--foreground)_50%,color-mix(in_srgb,var(--foreground)_75%,transparent)_50%)] motion-safe:bg-[length:200%_100%] motion-safe:bg-clip-text motion-safe:bg-[position:100%_0] motion-safe:text-transparent",
            )}
            style={animate ? { animationDelay: `${order * 60 + 120}ms` } : undefined}
          >
            {span.text}
          </mark>
        ) : (
          span.text
        ),
      )}
    </>
  );
}

export function MatchedLines({
  lines,
  query,
  order = 0,
  animate = false,
}: {
  lines: DialogueHit["lines"];
  query: string;
  /** The row's place among the first rows, which sets when its words light up. */
  order?: number;
  /** The row arrives with a new answer: its words light up. */
  animate?: boolean;
}) {
  return (
    <div className="space-y-1">
      {lines.map((line, index) => {
        const key = `${line.start_seconds}:${index}`;
        if (!line.matched) {
          return (
            <p key={key} dir="auto" className={LAB_CONTEXT}>
              {plainLine(line.text)}
            </p>
          );
        }
        const { speaker, text } = splitSpeaker(stripDashes(line.text));
        return (
          <p key={key} dir="auto" className={LAB_FOUND_LINE}>
            {speaker && <span className={LAB_SPEAKER}>{speaker}</span>}
            <FoundWords text={text} query={query} order={order} animate={animate} />
          </p>
        );
      })}
    </div>
  );
}
