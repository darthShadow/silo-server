import { describe, expect, it } from "vitest";

import { queryIsLongEnough } from "./useDialogueSearch";

// The floor is the server's (docs/architecture/dialogue-search.md): 3 letters
// or digits, or 2 Han, Hiragana or Katakana runes, where the prolonged sound
// mark and the voicing marks count as kana. A query the server accepts must
// never be held back here.
describe("queryIsLongEnough", () => {
  it.each([
    ["three letters", "abc"],
    ["two Han characters", "漢字"],
    ["two kana", "あい"],
    ["a kana word ending in the prolonged sound mark", "カー"],
    ["a kana and a voicing mark that stays apart", "あ\u3099"],
    ["a kana and a semi-voicing mark that stays apart", "あ\u309a"],
  ])("sends %s", (_what, query) => {
    expect(queryIsLongEnough(query)).toBe(true);
  });

  it.each([
    ["two letters", "ab"],
    ["one kana", "あ"],
    ["the prolonged sound mark alone", "ー"],
    ["punctuation", "!?!"],
  ])("holds back %s", (_what, query) => {
    expect(queryIsLongEnough(query)).toBe(false);
  });
});
