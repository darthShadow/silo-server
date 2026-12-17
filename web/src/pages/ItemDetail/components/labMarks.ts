// Finding what a Find a line query matched inside a line, so the Understory
// view can light those words up. The server matches the whole phrase, set
// against the cue with case, accents and punctuation set aside
// (internal/dialogue/normalize.go); this reads the same way, one word at a time.

/** A word: letters and digits, with apostrophes inside it. */
const WORD = /[\p{L}\p{N}]+(?:['’ʼ][\p{L}\p{N}]+)*/gu;
const APOSTROPHES = /['’ʼ]/g;
const MARKS = /\p{M}/gu;

export interface LineSpan {
  text: string;
  /** The span holds words the query found. */
  found: boolean;
}

interface Word {
  start: number;
  end: number;
  key: string;
}

function fold(word: string): string {
  return word.normalize("NFKD").replace(MARKS, "").replace(APOSTROPHES, "").toLowerCase();
}

function wordsOf(text: string): Word[] {
  return [...text.matchAll(WORD)].map((match) => {
    const start = match.index ?? 0;
    return { start, end: start + match[0].length, key: fold(match[0]) };
  });
}

function spansOf(text: string, ranges: [number, number][]): LineSpan[] {
  const spans: LineSpan[] = [];
  let at = 0;
  for (const [start, end] of ranges) {
    if (start > at) spans.push({ text: text.slice(at, start), found: false });
    spans.push({ text: text.slice(start, end), found: true });
    at = end;
  }
  if (at < text.length) spans.push({ text: text.slice(at), found: false });
  return spans;
}

/** A subtitle's leading "SPEAKER:" tag: capitals, up to 24 characters, then a colon. */
const SPEAKER = /^(\p{Lu}[\p{Lu}\p{N} .'’-]{1,23}):\s+(\S.*)$/su;

/**
 * Lifts a leading "NARRATOR:" or "EVERYONE:" tag off a line, so the view can
 * show the speaker as a label above the words. A line without one comes back whole.
 */
export function splitSpeaker(text: string): { speaker?: string; text: string } {
  const match = SPEAKER.exec(text);
  const speaker = match?.[1];
  const rest = match?.[2];
  return speaker && rest ? { speaker, text: rest } : { text };
}

/** A dialogue dash that opens a turn of a subtitle line: "- Hello." */
const TURN_DASH = /^\s*[-–—]+\s*/u;

/**
 * The turns of a subtitle line as a reader says them: one string per turn, with
 * the dialogue dash and the "NAME:" tag lifted off each. A line with one turn
 * comes back as one string.
 */
export function plainTurns(text: string): string[] {
  const turns = text
    .split(/\r?\n/u)
    .map((turn) => splitSpeaker(turn.replace(TURN_DASH, "").trim()).text.trim())
    .filter((turn) => turn.length > 0);
  return turns.length > 0 ? turns : [text.trim()];
}

/** Where a joined excerpt changes turn: a dialogue dash, or a "NAME:" tag after a space. */
const TURN_BREAK = /\s+[-–—]+\s+|\s+(?=\p{Lu}[\p{Lu}\p{N} .'’-]{1,23}:\s)/u;
/** The end of a sentence, and the start of the next. */
const SENTENCE_END = /[.!?…]["'”’)]*\s+(?=\P{Ll})/u;

/**
 * The turns of a scene's excerpt, which the server joins with single spaces: it
 * starts at a line boundary (a first stretch that continues a sentence from the
 * cue before the window is dropped) and gives each turn its own string, with its
 * dialogue dash and "NAME:" tag lifted off.
 */
export function excerptTurns(text: string): string[] {
  let body = text.trim().replace(TURN_DASH, "");
  const first = body.charAt(0);
  // A lowercase start continues a sentence that began before the window.
  if (first !== "" && first === first.toLowerCase() && first !== first.toUpperCase()) {
    const cut = SENTENCE_END.exec(body);
    if (cut) body = body.slice(cut.index + cut[0].length);
  }
  const turns = body
    .split(TURN_BREAK)
    .map((turn) => splitSpeaker(turn.trim()).text.trim())
    .filter((turn) => turn.length > 0);
  return turns.length > 0 ? turns : [text.trim()];
}

/**
 * A subtitle line with its dialogue dashes lifted off and its turns joined by a
 * space; a "NAME:" tag stays, for `splitSpeaker` to lift.
 */
export function stripDashes(text: string): string {
  return text
    .split(/\r?\n/u)
    .map((turn) => turn.replace(TURN_DASH, "").trim())
    .filter((turn) => turn.length > 0)
    .join(" ");
}

/** A subtitle line on one line of text, its turns joined and tidied by `plainTurns`. */
export function plainLine(text: string): string {
  return plainTurns(text).join(" ");
}

/**
 * Splits `text` into the stretches the query found and the rest. The whole
 * phrase is looked for first. A phrase that starts in the line before or ends
 * in the line after (the server matches across cues) is not in this line whole,
 * so the words of it that this line holds are lit instead. A line with none of
 * them comes back as one plain span.
 */
export function foundSpans(text: string, query: string): LineSpan[] {
  const wanted = wordsOf(query).map((word) => word.key);
  const words = wordsOf(text);
  if (wanted.length === 0 || words.length === 0) return [{ text, found: false }];

  for (let i = 0; i + wanted.length <= words.length; i++) {
    if (wanted.every((key, offset) => words[i + offset]?.key === key)) {
      const first = words[i];
      const last = words[i + wanted.length - 1];
      if (first && last) return spansOf(text, [[first.start, last.end]]);
    }
  }

  const ranges: [number, number][] = [];
  let open: [number, number] | null = null;
  for (const word of words) {
    if (!wanted.includes(word.key)) {
      open = null;
      continue;
    }
    if (open) {
      open[1] = word.end;
    } else {
      open = [word.start, word.end];
      ranges.push(open);
    }
  }
  return ranges.length === 0 ? [{ text, found: false }] : spansOf(text, ranges);
}
