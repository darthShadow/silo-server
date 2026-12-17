import { describe, expect, it } from "vitest";

import { excerptTurns, foundSpans, plainLine, splitSpeaker } from "./labMarks";

describe("foundSpans", () => {
  it("lights the whole phrase, punctuation inside it included", () => {
    expect(foundSpans("Behind, yes, Chef! Move it.", "yes chef")).toEqual([
      { text: "Behind, ", found: false },
      { text: "yes, Chef", found: true },
      { text: "! Move it.", found: false },
    ]);
  });

  it("ignores case, accents and apostrophes the way the server does", () => {
    expect(foundSpans("Un CAFÉ, s'il vous plaît", "cafe")).toEqual([
      { text: "Un ", found: false },
      { text: "CAFÉ", found: true },
      { text: ", s'il vous plaît", found: false },
    ]);
    expect(foundSpans("I don’t know.", "dont")).toEqual([
      { text: "I ", found: false },
      { text: "don’t", found: true },
      { text: " know.", found: false },
    ]);
  });

  it("lights the words of a phrase that runs on into the next line", () => {
    expect(foundSpans("Table four, yes chef", "chef when you can")).toEqual([
      { text: "Table four, yes ", found: false },
      { text: "chef", found: true },
    ]);
  });

  it("returns one plain span when the line holds none of the words", () => {
    const plain = [{ text: "Nothing here", found: false }];
    expect(foundSpans("Nothing here", "yes chef")).toEqual(plain);
    expect(foundSpans("Nothing here", "")).toEqual(plain);
  });
});

describe("splitSpeaker", () => {
  it("lifts a leading speaker tag off the line", () => {
    expect(splitSpeaker("NARRATOR: Previously on Harbor Lights")).toEqual({
      speaker: "NARRATOR",
      text: "Previously on Harbor Lights",
    });
  });

  it("leaves a line without a tag, or with a lower-case lead-in, whole", () => {
    expect(splitSpeaker("Yes, chef")).toEqual({ text: "Yes, chef" });
    expect(splitSpeaker("Note: the oven is hot")).toEqual({ text: "Note: the oven is hot" });
  });
});

describe("plainLine", () => {
  it("joins the turns of a subtitle line without their dialogue dashes or speaker tags", () => {
    expect(plainLine("- Hello.\n- CHEF: Who's there?")).toBe("Hello. Who's there?");
  });
});

describe("excerptTurns", () => {
  it("gives each dashed turn of a joined excerpt its own string", () => {
    expect(excerptTurns("- Table four. - Yes, chef.")).toEqual(["Table four.", "Yes, chef."]);
  });

  it("drops a first stretch that continues a sentence from before the window, and splits tags", () => {
    expect(excerptTurns("chef when you can. Table four is up. HOWIE: Go.")).toEqual([
      "Table four is up.",
      "Go.",
    ]);
  });
});
