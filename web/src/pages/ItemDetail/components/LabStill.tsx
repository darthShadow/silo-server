import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { cn } from "@/lib/utils";

import { useCuePicked, useCuePickedByPointer } from "./CueList";
import { labImage } from "./labDialogue";

// The still frame of a result the viewer picked: one picture of the moment,
// below its line. It asks for the frame only after the row has stayed picked for
// a moment, so tabbing through a list asks for none. When the frame arrives its
// slot glides open (240 ms) and the rows below slide down; when the viewer picks
// another row the slot glides shut. It shows nothing while the frame is on its
// way and nothing when none comes back, never holds up Play, and with reduced
// motion the picture appears and goes without the glide.

/** How long a row picked by the keyboard stays picked before its frame is asked for. */
const ASK_AFTER_MS = 250;

interface StillProps {
  fileId: number;
  /** The moment of the line; the route rounds it to the second. */
  seconds: number;
  className?: string;
}

/** The frame of the row this sits in: open while the viewer has that row picked. */
export function LabStill({ fileId, seconds, className }: StillProps) {
  const picked = useCuePicked();
  // A press asks for the frame at once: the viewer meant this row. Keyboard focus
  // waits, so tabbing through a list asks for none.
  const delay = useCuePickedByPointer() ? 0 : ASK_AFTER_MS;
  // Once asked, the frame stays in the cache, so a row that glides shut keeps its
  // picture for the glide and opens again at once when it is picked again.
  const [asked, setAsked] = useState(false);
  useEffect(() => {
    if (!picked || asked) return;
    const timer = window.setTimeout(() => setAsked(true), delay);
    return () => window.clearTimeout(timer);
  }, [picked, asked, delay]);
  const at = Math.round(seconds);
  const frame = useQuery({
    queryKey: ["lab-dialogue", "still", fileId, at],
    queryFn: ({ signal }) => labImage(`/api/v2/lab/dialogue/${fileId}/still?at=${at}`, signal),
    enabled: asked,
    retry: false,
    staleTime: Infinity,
    refetchOnWindowFocus: false,
  });
  if (!frame.data) return null;
  return (
    <div
      aria-hidden={!picked}
      inert={!picked}
      data-open={picked ? "" : undefined}
      className={cn(
        "col-span-full grid transition-[grid-template-rows,opacity] duration-[240ms] ease-[cubic-bezier(0.22,1,0.36,1)] motion-safe:animate-[lab-glide-open_240ms_cubic-bezier(0.22,1,0.36,1)_backwards] motion-reduce:transition-none",
        picked ? "grid-rows-[1fr] opacity-100" : "grid-rows-[0fr] opacity-0",
        className,
      )}
    >
      <div className="min-h-0 overflow-hidden">
        <img
          src={frame.data}
          alt=""
          className="mt-2 aspect-video w-full max-w-80 rounded-lg object-cover"
        />
      </div>
    </div>
  );
}
