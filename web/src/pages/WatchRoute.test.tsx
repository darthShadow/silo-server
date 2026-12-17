import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render } from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";

import type { FileVersion, Profile, WatchDetail } from "@/api/types";
import { createAppIntl, setAppIntl, type Messages } from "@/i18n";
import {
  buildPrePlaySubtitleCandidates,
  resolveAutoSubtitleSelection,
} from "./ItemDetail/components/prePlaySelection";
import pseudo from "@/locales/en-XA.json";
import {
  WatchPlaybackControllerContext,
  type WatchPlaybackControllerValue,
} from "@/playback/watchPlaybackContext";

import WatchRoute from "./WatchRoute";
import {
  createWatchRouteRequest,
  buildWatchHref,
  buildWatchPageProps,
  buildWatchRouteRequest,
} from "./watchRouteHelpers";

const profile = {
  id: "profile-1",
  name: "Main",
  avatar: "avatar-1",
  has_pin: false,
  is_child: false,
  is_primary: true,
  max_content_rating: "pg-13",
  quality_preference: "auto",
  language: "en",
  subtitle_language: "fr",
  subtitle_mode: "off",
  show_forced_subtitles: false,
  auto_skip_intro: false,
  auto_skip_credits: false,
  library_restrictions_enabled: false,
  allowed_library_ids: null,
  max_playback_quality: "4k",
  created_at: "2026-03-23T00:00:00Z",
  updated_at: "2026-03-23T00:00:00Z",
} satisfies Profile;

function makeRequest(search = "") {
  return buildWatchRouteRequest("movie-1", new URLSearchParams(search));
}

function makeWatchDetail(overrides: Partial<WatchDetail> = {}): WatchDetail {
  return {
    content_id: "movie-1",
    type: "movie",
    title: "Spirited Away",
    overview: "Overview",
    versions: [],
    subtitles: [],
    intro: null,
    credits: null,
    ...overrides,
  };
}

describe("buildWatchRouteRequest", () => {
  it("parses file, library, and restart flags from the route search params", () => {
    expect(makeRequest("fileId=42&libraryId=7&restart=1")).toMatchObject({
      contentId: "movie-1",
      fileId: 42,
      libraryId: 7,
      restart: true,
    });
  });

  it("hands a search's line marks to the player without changing the request key", () => {
    const marks = { fileId: 42, contentId: "movie-1", query: "yes chef", times: [10, 90] };
    const plain = createWatchRouteRequest({ contentId: "movie-1", fileId: 42 });
    const marked = createWatchRouteRequest({ contentId: "movie-1", fileId: 42, lineMarks: marks });

    expect(marked.requestKey).toBe(plain.requestKey);
    expect(buildWatchPageProps({ request: marked, item: makeWatchDetail() }).lineMarks).toEqual(
      marks,
    );
  });

  it("includes room credentials in the request key", () => {
    const first = makeRequest("room_id=room-1&room_token=token-a");
    const second = makeRequest("room_id=room-1&room_token=token-b");

    expect(first.requestKey).not.toBe(second.requestKey);
  });

  it("builds a watch href that preserves the active playback query params", () => {
    expect(buildWatchHref(makeRequest("fileId=42&libraryId=7&restart=1"))).toBe(
      "/watch/movie-1?fileId=42&libraryId=7&restart=1",
    );
    expect(buildWatchHref(makeRequest())).toBe("/watch/movie-1");
  });

  it("keeps a shuffle in the watch href and the request key", () => {
    const shuffled = makeRequest("shuffle=shuffle-1");

    expect(shuffled.shuffleId).toBe("shuffle-1");
    expect(buildWatchHref(shuffled)).toBe("/watch/movie-1?shuffle=shuffle-1");
    expect(shuffled.requestKey).not.toBe(makeRequest().requestKey);
  });

  it("reads the start of a jump from t and keeps it in the href and the request key", () => {
    const jump = makeRequest("fileId=42&t=88.4");

    expect(jump.startSeconds).toBe(88.4);
    expect(buildWatchHref(jump)).toBe("/watch/movie-1?fileId=42&t=88.4");
    // A second jump in the same file must restart the request.
    expect(jump.requestKey).not.toBe(makeRequest("fileId=42&t=120").requestKey);
    expect(jump.requestKey).not.toBe(makeRequest("fileId=42").requestKey);
  });

  it("reads the line a jump was started for from line, and keeps it in the href and the request key", () => {
    const jump = makeRequest("fileId=42&t=88.4&line=90.4");

    expect(jump.lineSeconds).toBe(90.4);
    expect(buildWatchHref(jump)).toBe("/watch/movie-1?fileId=42&t=88.4&line=90.4");
    // The same start for another line is another request.
    expect(jump.requestKey).not.toBe(makeRequest("fileId=42&t=88.4&line=91").requestKey);
    expect(jump.requestKey).not.toBe(makeRequest("fileId=42&t=88.4").requestKey);
    // Plain jumps and plain plays name no line.
    expect(makeRequest("fileId=42&t=88.4").lineSeconds).toBeUndefined();
    expect(buildWatchHref(makeRequest("fileId=42&t=88.4"))).toBe("/watch/movie-1?fileId=42&t=88.4");
    for (const bad of ["-5", "soon", ""]) {
      expect(makeRequest(`t=88.4&line=${bad}`).lineSeconds).toBeUndefined();
    }
  });

  it("keeps a jump to the very start and ignores a start that is not a time", () => {
    expect(makeRequest("t=0").startSeconds).toBe(0);
    expect(buildWatchHref(makeRequest("t=0"))).toBe("/watch/movie-1?t=0");
    expect(makeRequest("t=-5").startSeconds).toBeUndefined();
    expect(makeRequest("t=soon").startSeconds).toBeUndefined();
    expect(makeRequest("t=").startSeconds).toBeUndefined();
  });
});

describe("WatchRoute", () => {
  afterEach(cleanup);

  it("hands the player the same request a jump started, start and line included", () => {
    const syncRouteRequest = vi.fn();
    const controller = {
      syncRouteRequest,
      handleRouteExit: vi.fn(),
    } as unknown as WatchPlaybackControllerValue;

    render(
      <WatchPlaybackControllerContext.Provider value={controller}>
        <MemoryRouter initialEntries={["/watch/movie-1?fileId=42&t=88.4&line=90.4"]}>
          <Routes>
            <Route path="/watch/:id" element={<WatchRoute />} />
          </Routes>
        </MemoryRouter>
      </WatchPlaybackControllerContext.Provider>,
    );

    const started = createWatchRouteRequest({
      contentId: "movie-1",
      fileId: 42,
      startSeconds: 88.4,
      lineSeconds: 90.4,
    });
    expect(syncRouteRequest).toHaveBeenCalledTimes(1);
    expect(syncRouteRequest.mock.calls[0]?.[0]).toMatchObject({
      startSeconds: 88.4,
      lineSeconds: 90.4,
    });
    expect(syncRouteRequest.mock.calls[0]?.[0].requestKey).toBe(started.requestKey);
  });
});

describe("buildWatchPageProps", () => {
  it("prefers effective subtitle defaults from watch detail over raw profile values", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        effective_subtitle_language: "en",
        effective_subtitle_mode: "always",
        effective_show_forced_subtitles: true,
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      preferredSubtitleLanguage: "en",
      subtitleMode: "always",
      showForcedSubtitles: true,
    });
  });

  it("falls back to the current profile subtitle defaults when watch detail has no override", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        versions: [
          {
            file_id: 7,
            resolution: "1080p",
            codec_video: "h264",
            codec_audio: "aac",
            hdr: false,
            container: "mkv",
            file_size: 1,
            duration: 120,
            bitrate: 8000,
            effective_audio_language: "ja",
          },
        ],
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      preferredSubtitleLanguage: "fr",
      subtitleMode: "off",
      showForcedSubtitles: false,
      introSkipMode: "ask",
    });
    expect(props.versions[0]?.effective_audio_language).toBe("ja");
  });

  it("maps the legacy profile auto-skip preference onto the intro mode fallback", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail(),
      currentProfile: { ...profile, auto_skip_intro: true },
    });

    expect(props.introSkipMode).toBe("always");
  });

  it("passes an explicit empty subtitle override through to the player", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        effective_subtitle_language: "",
        effective_subtitle_mode: "auto",
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      preferredSubtitleLanguage: "",
      subtitleMode: "auto",
      showForcedSubtitles: false,
    });
  });

  it("falls back to effective version hints when there is no item-specific resume", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        effective_version_resolution: "1080p",
        effective_version_hdr: false,
        effective_version_codec_video: "h264",
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      resumeHints: {
        lastResolution: "1080p",
        lastHDR: false,
        lastCodecVideo: "h264",
      },
    });
  });

  it("prefers item-specific resume hints over effective series version hints", () => {
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        effective_version_resolution: "1080p",
        effective_version_hdr: false,
        effective_version_codec_video: "h264",
        user_data: {
          played: false,
          is_in_progress: true,
          position_seconds: 120,
          duration_seconds: 3600,
          last_file_id: 77,
          last_resolution: "2160p",
          last_hdr: true,
          last_codec_video: "hevc",
        },
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      resumeHints: {
        lastFileId: 77,
        lastResolution: "2160p",
        lastHDR: true,
        lastCodecVideo: "hevc",
      },
    });
  });

  it("forces a session-scoped restart when restart=1 is present", () => {
    const props = buildWatchPageProps({
      request: makeRequest("restart=1"),
      item: makeWatchDetail({
        user_data: {
          played: false,
          is_in_progress: true,
          position_seconds: 480,
          duration_seconds: 3600,
        },
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      initialPosition: 0,
      forceInitialPosition: true,
    });
  });

  it("hands the player the line a jump was started for, and no line for any other start", () => {
    const item = makeWatchDetail();
    const jump = buildWatchPageProps({
      request: makeRequest("fileId=42&t=88.4&line=90.4"),
      item,
      currentProfile: profile,
    });
    const plain = buildWatchPageProps({
      request: makeRequest("fileId=42&t=88.4"),
      item,
      currentProfile: profile,
    });

    expect(jump).toMatchObject({ initialPosition: 88.4, lineSeconds: 90.4 });
    expect(plain.lineSeconds).toBeUndefined();
  });

  it.each([88.4, 0])(
    "starts a jump to %s seconds there even when the title has a saved resume point",
    (startSeconds) => {
      const props = buildWatchPageProps({
        request: makeRequest(`fileId=42&t=${startSeconds}`),
        item: makeWatchDetail({
          user_data: {
            played: false,
            is_in_progress: true,
            position_seconds: 480,
            duration_seconds: 3600,
          },
        }),
        currentProfile: profile,
      });

      expect(props).toMatchObject({
        initialPosition: startSeconds,
        forceInitialPosition: true,
      });
    },
  );

  it("overrides watch subtitle defaults when a pre-play subtitle choice is present", () => {
    const props = buildWatchPageProps({
      request: createWatchRouteRequest({
        contentId: "movie-1",
        prePlaySubtitleMode: "explicit",
        prePlaySubtitleSelection: {
          source: "downloaded",
          language: "en",
          codec: "srt",
          label: "English SDH",
          hearing_impaired: true,
        },
      }),
      item: makeWatchDetail({
        effective_subtitle_language: "fr",
        effective_subtitle_mode: "off",
      }),
      currentProfile: profile,
    });

    expect(props).toMatchObject({
      preferredSubtitleLanguage: "en",
      subtitleMode: "always",
      preferredSubtitleTrackSignature: {
        source: "downloaded",
        language: "en",
        codec: "srt",
        label: "English SDH",
        hearing_impaired: true,
      },
    });
  });

  it.each([
    ["dvd_subtitle", { 42: 0 }],
    // Embedded PGS arrives as a sidecar the player draws, so a refused start
    // is not the subtitle's doing.
    ["pgs", {}],
  ] as const)(
    "passes a selected %s subtitle ordinal into the initial playback request",
    (codec, bitmapIndexes) => {
      const props = buildWatchPageProps({
        request: createWatchRouteRequest({
          contentId: "movie-1",
          fileId: 42,
          prePlaySubtitleMode: "explicit",
          prePlaySubtitleSelection: {
            source: "embedded",
            language: "en",
            codec,
            label: "English PGS",
            track_index: 4,
          },
        }),
        item: makeWatchDetail({
          versions: [
            {
              file_id: 42,
              resolution: "2160p",
              codec_video: "hevc",
              codec_audio: "truehd",
              hdr: true,
              container: "mkv",
              file_size: 1,
              duration: 120,
              bitrate: 25_000,
              effective_audio_track_index: 0,
              effective_audio_language: "en",
              subtitle_tracks: [
                {
                  index: 4,
                  language: "en",
                  codec,
                  title: "English PGS",
                },
              ],
            },
          ],
          subtitles: [
            {
              source: "embedded",
              language: "en",
              codec,
              forced: false,
              title: "English PGS",
            },
          ],
        }),
        currentProfile: profile,
      });

      // Bitmap burn-in rides the normal start request, while its separate marker
      // enables the subtitle-free fallback if that start is refused.
      expect(props.initialSubtitleTrackIndexByFileId).toEqual({ 42: 0 });
      expect(props.initialBitmapSubtitleTrackIndexByFileId).toEqual(bitmapIndexes);
    },
  );
});

describe("initial subtitle track", () => {
  afterEach(() => setAppIntl(createAppIntl("en", {})));

  it("matches a saved track signature by its stored label in any interface language", () => {
    // A translated interface: the pseudo-locale changes every message.
    setAppIntl(createAppIntl("en-XA", pseudo as unknown as Messages));
    const untitled = { codec: "subrip", external: false };
    const version = {
      file_id: 7,
      resolution: "1080p",
      codec_video: "h264",
      codec_audio: "aac",
      hdr: false,
      container: "mkv",
      file_size: 1,
      duration: 1,
      bitrate: 1,
      subtitle_tracks: [untitled, untitled],
    } satisfies FileVersion;
    const props = buildWatchPageProps({
      request: makeRequest(),
      item: makeWatchDetail({
        versions: [version],
        effective_subtitle_mode: "always",
        effective_subtitle_language: "",
        // Item pages and other clients store this label in English.
        effective_subtitle_track_signature: {
          source: "embedded",
          language: "unknown",
          codec: "subrip",
          label: "Subtitle 2",
        },
      }),
      currentProfile: profile,
    });

    const restored = resolveAutoSubtitleSelection({
      candidates: buildPrePlaySubtitleCandidates(version.subtitle_tracks, []).all,
      preferredSubtitleTrackSignature: props.preferredSubtitleTrackSignature,
      subtitleMode: props.subtitleMode,
    });
    expect(restored?.index).toBe(1);
    expect(props.initialSubtitleTrackIndexByFileId).toEqual({ 7: 1 });
  });

  // The picked track's index belongs to the file the item page described; on
  // another file with the same tracks the first match plays.
  it("starts on the picked one of two tracks with nothing to tell them apart", () => {
    const untitled = { codec: "subrip", external: false };
    const version = {
      file_id: 7,
      resolution: "1080p",
      codec_video: "h264",
      codec_audio: "aac",
      hdr: false,
      container: "mkv",
      file_size: 1,
      duration: 1,
      bitrate: 1,
      subtitle_tracks: [
        { ...untitled, index: 2 },
        { ...untitled, index: 3 },
      ],
    } satisfies FileVersion;
    const otherVersion = { ...version, file_id: 8 };
    const taggedVersion = {
      ...version,
      file_id: 9,
      subtitle_tracks: [{ ...untitled, index: 2, language: "fr" }],
    };
    const props = buildWatchPageProps({
      request: createWatchRouteRequest({
        contentId: "movie-1",
        fileId: 7,
        prePlaySubtitleMode: "explicit",
        prePlaySubtitleSelection: {
          source: "embedded",
          language: "unknown",
          codec: "subrip",
          label: "",
          track_index: 3,
        },
      }),
      item: makeWatchDetail({ versions: [version, otherVersion, taggedVersion] }),
      currentProfile: profile,
    });

    // A pick with no language leaves the profile language available for
    // subtitle search and versions without the selected track.
    expect(props.preferredSubtitleLanguage).toBe("fr");
    expect(props.initialSubtitleTrackIndexByFileId).toEqual({ 7: 1, 8: 0, 9: 0 });
  });

  it.each([
    { first: { default: false }, second: { default: true }, expected: 0 },
    { first: { title: "Commentary" }, second: {}, expected: 1 },
    { first: { title: "English" }, second: { title: "French" }, expected: 0 },
  ])(
    "restores a blank subtitle signature consistently with $first and $second",
    ({ first, second, expected }) => {
      const subtitle_tracks = [
        { index: 2, codec: "subrip", external: false, ...first },
        { index: 3, codec: "subrip", external: false, ...second },
      ];
      const signature = { source: "embedded", language: "", codec: "subrip", label: "" } as const;
      const picked = resolveAutoSubtitleSelection({
        candidates: buildPrePlaySubtitleCandidates(subtitle_tracks, []).all,
        preferredSubtitleTrackSignature: signature,
        subtitleMode: "always",
      });
      const props = buildWatchPageProps({
        request: makeRequest(),
        item: makeWatchDetail({
          versions: [
            {
              file_id: 7,
              resolution: "1080p",
              codec_video: "h264",
              codec_audio: "aac",
              hdr: false,
              container: "mkv",
              file_size: 1,
              duration: 1,
              bitrate: 1,
              subtitle_tracks,
            },
          ],
          effective_subtitle_mode: "always",
          effective_subtitle_language: "",
          effective_subtitle_track_signature: signature,
        }),
        currentProfile: profile,
      });
      expect([picked?.index, props.initialSubtitleTrackIndexByFileId?.[7]]).toEqual([
        subtitle_tracks[expected]?.index,
        expected,
      ]);
    },
  );
});
