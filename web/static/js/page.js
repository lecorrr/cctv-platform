import { Refused, Unreachable } from "./client.js";
import { h } from "./dom.js";
export function explain(t, error) {
    if (error instanceof Unreachable)
        return t.unreachable;
    if (error instanceof Refused)
        return t.refused(error.message);
    throw error;
}
/** Runs what a button is for. Meanwhile it cannot be pressed again, and the user is told of a refusal. */
export async function during(page, button, work, tell = page.tell) {
    button.disabled = true;
    try {
        await work();
    }
    catch (error) {
        tell(explain(page.t, error));
    }
    finally {
        button.disabled = false;
    }
}
/**
 * A player for a video that came with the session's token, which an address in a video element could not carry. It begins
 * two seconds before the moment that matters, and the rest is to the left of it.
 */
export function player(video, secondsBefore) {
    const address = URL.createObjectURL(video);
    const element = h("video", { src: address, controls: true, autoplay: true, muted: true, loop: true, playsInline: true });
    element.addEventListener("loadedmetadata", () => { element.currentTime = Math.max(0, secondsBefore - 2); }, { once: true });
    element.addEventListener("emptied", () => URL.revokeObjectURL(address));
    return element;
}
export function stopPlaying(within) {
    for (const video of within.querySelectorAll("video")) {
        video.removeAttribute("src");
        video.load(); // lets the browser forget the video
    }
}
