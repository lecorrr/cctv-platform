import { type Client, Refused, Unreachable, type User } from "./client.ts";
import { h } from "./dom.ts";
import type { Texts } from "./texts.ts";

/** What every part of the page works with. */
export interface Page {
  client: Client;
  user: User;
  t: Texts;
  time: (moment: string) => string;
  /** Says it for some seconds at the edge of the page. */
  tell(message: string): void;
}

export function explain(t: Texts, error: unknown): string {
  if (error instanceof Unreachable) return t.unreachable;
  if (error instanceof Refused) return t.refused(error.message);
  throw error;
}

/** Runs what a button is for. Meanwhile it cannot be pressed again, and the user is told of a refusal. */
export async function during(page: Page, button: HTMLButtonElement, work: () => Promise<void>, tell = page.tell): Promise<void> {
  button.disabled = true;
  try {
    await work();
  } catch (error) {
    tell(explain(page.t, error));
  } finally {
    button.disabled = false;
  }
}

/**
 * A player for a video that came with the session's token, which an address in a video element could not carry. It begins
 * two seconds before the moment that matters, and the rest is to the left of it. When the camera dropped out before that
 * moment it plays all there is: a player that is sent behind the end stands still.
 */
export function player(video: Blob, secondsBefore: number): HTMLVideoElement {
  const address = URL.createObjectURL(video);
  const element = h("video", { src: address, controls: true, autoplay: true, muted: true, loop: true, playsInline: true });
  element.addEventListener("loadedmetadata", () => {
    const start = secondsBefore - 2;
    if (start > 0 && start < element.duration - 1) element.currentTime = start;
  }, { once: true });
  element.addEventListener("emptied", () => URL.revokeObjectURL(address));
  return element;
}

export function stopPlaying(within: HTMLElement): void {
  for (const video of within.querySelectorAll("video")) {
    video.removeAttribute("src");
    video.load(); // lets the browser forget the video
  }
}
