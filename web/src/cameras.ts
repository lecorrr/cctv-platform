import type { Camera } from "./client.ts";
import { fill, h } from "./dom.ts";
import type { Page } from "./page.ts";

/** Which cameras there are, and whether they are recorded. */
export function camerasView(page: Page): { element: HTMLElement; show(cameras: Camera[]): void } {
  const { t, time } = page;
  const rows = h("tbody");
  const recorded = (video: Camera["video"]) => {
    if (!video) return h("span", { class: "quiet" }, t.noVideo);
    const says = { recording: t.recordedSince, offline: t.offlineSince, unknown: t.unknownSince }[video.state];
    return h("span", { data: { state: video.state } }, says(time(video.since)));
  };
  return {
    element: h("div", { class: "page" }, h("table", {},
      h("thead", {}, h("tr", {}, ...[t.camera, t.group, t.video].map((name) => h("th", { scope: "col" }, name)))), rows)),
    show: (cameras) => fill(rows, ...cameras.map((c) => h("tr", {}, h("td", {}, c.name), h("td", {}, c.group), h("td", {}, recorded(c.video))))),
  };
}
