import { useLocation } from "react-router";

import { fetchWithSession } from "@/api/client";
import type { EpisodeWatchState } from "@/lib/episodeSpoilers";
import { useWatchPlaybackController } from "@/playback/watchPlaybackContext";
import type { LineMarks } from "@/player";

import { playKey, saveLabPlace } from "./labPlace";

// Shared by the lab-only dialogue parts (the Understory view, the title page's
// tools and the player's Story sheet). They read administrator-only routes, so
// any other viewer gets a 403 and sees nothing.

/** A lab route's failure: its status and the route's own message. */
export class LabHttpError extends Error {
  status: number;
  detail: string;

  constructor(status: number, detail: string) {
    super(`lab dialogue ${status}`);
    this.status = status;
    this.detail = detail;
  }
}

/** The status of a failed lab read, 0 when it never got an answer. */
export function labStatus(error: unknown): number {
  return error instanceof LabHttpError ? error.status : 0;
}

async function labRequest<T>(path: string, init: RequestInit): Promise<T> {
  const { res } = await fetchWithSession(path, init);
  if (!res.ok) {
    const body = (await res.json().catch(() => null)) as { error?: string } | null;
    throw new LabHttpError(res.status, body?.error ?? "");
  }
  return (await res.json()) as T;
}

export function labGet<T>(path: string, signal: AbortSignal): Promise<T> {
  return labRequest<T>(path, { method: "GET", signal });
}

/** A POST that carries the session's Authorization header, as the paid routes require. */
export function labPost<T>(path: string, body: unknown, signal: AbortSignal): Promise<T> {
  return labRequest<T>(path, {
    method: "POST",
    signal,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

/**
 * A lab route's picture as a data URL, or null when the route has none to give.
 * The session rides in a header an img tag cannot send, so the picture is read
 * here. A request that fails to reach the server still throws, as the other
 * reads do.
 */
export async function labImage(path: string, signal: AbortSignal): Promise<string | null> {
  const { res } = await fetchWithSession(path, { method: "GET", signal });
  if (!res.ok) return null;
  const blob = await res.blob();
  return new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result));
    reader.onerror = () => reject(reader.error);
    reader.readAsDataURL(blob);
  });
}

/** The profile's watch state of an episode, as the lab routes attach it. */
export type LabUserData = EpisodeWatchState;

/** A window of a title's dialogue found by meaning. */
export interface LabScene {
  file_id: number;
  content_id: string;
  season?: number;
  episode?: number;
  title?: string;
  /** The series or movie the scene belongs to. */
  title_name?: string;
  start_seconds: number;
  end_seconds: number;
  score: number;
  text: string;
  user_data?: LabUserData;
}

/** The cues of a scene, as the window route answers them. */
export interface LabSceneLines {
  cues: { start_seconds: number; end_seconds: number; text: string }[];
}

export interface LabDemoTitle {
  content_id: string;
  name: string;
  type: string;
  indexed: number;
}

export interface LabDemoTitles {
  indexed: number;
  titles: LabDemoTitle[];
}

/** The fewest and most characters a Describe query may hold. */
export const LAB_DESCRIBE_MIN = 3;
export const LAB_DESCRIBE_MAX = 300;

export interface LabPlayTarget {
  contentId: string;
  fileId: number;
}

/**
 * What Play from a Find a line result tells the player about its search: the
 * file, the title's content ID, the query and the lines of `fileId` the list had
 * loaded and shows (pass only the visible hits). The player reads every match of
 * the query in that episode itself, so these lines are what it shows until that
 * read answers. Nothing when the list has no line in that file.
 */
export function lineMarksFor(
  hits: readonly { content_id: string; file_id: string | number; start_seconds: number }[],
  fileId: number,
  query: string,
  language?: string,
): LineMarks | undefined {
  const inFile = hits.filter((hit) => Number(hit.file_id) === fileId);
  const first = inFile[0];
  if (!first) return undefined;
  const times = [...new Set(inFile.map((hit) => hit.start_seconds))].sort((a, b) => a - b);
  return { fileId, contentId: first.content_id, query, language, times };
}

/**
 * Returns a function that plays a file from `leadSeconds` before a line, pinned
 * to that file, and brings the viewer back to this page afterwards. `returnHref`
 * names another place to return to, as the player does with the watch URL.
 * `lineMarks` rides in the navigation state to the player's seek bar.
 */
export function useLabPlay(libraryId?: number, returnTo?: string) {
  const location = useLocation();
  const playback = useWatchPlaybackController();
  const returnHref = returnTo ?? `${location.pathname}${location.search}`;
  return (
    target: LabPlayTarget,
    lineSeconds: number,
    leadSeconds: number,
    lineMarks?: LineMarks,
  ) => {
    // Back from the player lands at this scroll, on this row.
    saveLabPlace({
      href: returnHref,
      y: window.scrollY,
      key: playKey(target.fileId, lineSeconds),
    });
    playback.startPlayback(
      {
        contentId: target.contentId,
        fileId: target.fileId,
        libraryId,
        versionPicked: true,
        startSeconds: Math.max(0, Math.round((lineSeconds - leadSeconds) * 1000) / 1000),
        lineSeconds,
        lineMarks,
        returnHref,
      },
      "viewer",
    );
  };
}
