import { describe, expect, it } from "vitest";

import { lineMarksFor } from "./labDialogue";

describe("lineMarksFor", () => {
  const hits = [
    { content_id: "ep-7", file_id: "7", start_seconds: 90 },
    { content_id: "ep-8", file_id: "8", start_seconds: 15 },
    { content_id: "ep-7", file_id: "7", start_seconds: 10 },
    { content_id: "ep-7", file_id: "7", start_seconds: 90 },
  ];

  it("lists the times of one file once each, in order, with the episode and the search", () => {
    expect(lineMarksFor(hits, 7, "yes chef", "en")).toEqual({
      fileId: 7,
      contentId: "ep-7",
      query: "yes chef",
      language: "en",
      times: [10, 90],
    });
  });

  it("gives marks for a file with one line, since the player reads the rest of its matches", () => {
    expect(lineMarksFor(hits, 8, "yes chef")).toMatchObject({
      fileId: 8,
      contentId: "ep-8",
      times: [15],
    });
  });

  it("gives no marks for a file the list holds no line of", () => {
    expect(lineMarksFor(hits, 9, "yes chef")).toBeUndefined();
  });
});
