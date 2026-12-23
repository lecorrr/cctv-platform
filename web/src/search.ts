import type { Camera, Detection, DetectionSearch } from "./client.ts";
import { field, fill, h, options, plate } from "./dom.ts";
import { during, type Page, player, stopPlaying } from "./page.ts";

const hours = { hour: 1, day: 24, week: 24 * 7, month: 24 * 30 };
// As long as the video of an alert, with the vehicle in the same place.
const secondsBefore = 10;
const playedSeconds = 30;

/** The search in everything that the cameras saw. Its reason also counts for the recordings that are played from it. */
export function searchView(page: Page, cameras: Camera[]): HTMLElement {
  const { t, time, client, user } = page;
  const withVideo = new Set(cameras.filter((c) => c.video).map((c) => c.id));
  const mayPlay = user.permissions.includes("recordings.play");

  const text = h("input", { autocomplete: "off", spellcheck: false, maxLength: 20 });
  const match = h("select", {}, ...options(["similar", "exact", "pattern"] as const, t.matches));
  const period = h("select", {}, ...options(["hour", "day", "week", "month"] as const, t.periods));
  const camera = h("select", {}, h("option", { value: "" }, t.allCameras), ...cameras.map((c) => h("option", { value: c.id }, c.name)));
  const reason = h("input", { required: true, minLength: 10, maxLength: 500 });
  const start = h("button", { class: "primary" }, t.search);
  const summary = h("p", { role: "status" });
  const rows = h("tbody");
  const heads = [t.time, t.camera, t.plate, t.vehicle, t.colour, ...(mayPlay ? [t.recording] : [])];
  const table = h("table", { hidden: true }, h("thead", {}, h("tr", {}, ...heads.map((name) => h("th", { scope: "col" }, name)))), rows);
  const more = h("button", { type: "button", hidden: true }, t.more);

  const row = (d: Detection) => {
    const play: HTMLButtonElement = h("button", { type: "button", onclick: () => void during(page, play, async () => {
      const from = new Date(Date.parse(d.seen_at) - secondsBefore * 1000).toISOString();
      const body = { from, seconds: playedSeconds, reason: reason.value };
      showRecording(page, `${t.recordingOf(d.camera.name, time(d.seen_at))}`,
        await client.call("post", "/v1/cameras/{id}/recordings/playback", { path: { id: d.camera.id }, body }));
    }) }, t.playRecording);
    return h("tr", {},
      h("td", {}, time(d.seen_at)), h("td", {}, d.camera.name),
      h("td", {}, d.plate ? plate(d.plate.text, match.value === "pattern" ? d.plate.text : normal(text.value) || d.plate.text) : t.notRead),
      h("td", {}, d.vehicle_class ? t.classes[d.vehicle_class] : ""), h("td", {}, d.colour ? t.colours[d.colour] : ""),
      mayPlay && h("td", {}, withVideo.has(d.camera.id) && play));
  };

  const run = async (query: DetectionSearch) => {
    const page = await client.call("post", "/v1/searches/detections", { body: query });
    rows.append(...page.items.map(row));
    const shown = rows.childElementCount;
    table.hidden = shown === 0;
    summary.textContent = shown === 0 ? t.nothingFound : t.found(shown, page.next_cursor !== undefined);
    more.hidden = page.next_cursor === undefined;
    more.onclick = () => void next({ ...query, cursor: page.next_cursor! });
  };
  const say = (message: string) => { summary.textContent = message; };
  const next = (query: DetectionSearch) => during(page, more, () => run(query), say);

  const form = h("form", { class: "search", onsubmit: (event) => {
    event.preventDefault();
    void during(page, start, async () => {
      fill(rows);
      table.hidden = more.hidden = true;
      say("");
      const now = new Date();
      const plateText = text.value.trim();
      await run({
        from: new Date(now.getTime() - hours[period.value as keyof typeof hours] * 3_600_000).toISOString(),
        to: now.toISOString(),
        reason: reason.value,
        ...(plateText && { plate: { text: plateText, match: match.value as "similar" | "exact" | "pattern" } }),
        ...(camera.value && { camera_ids: [camera.value] }),
      });
    }, say);
  } }, field(t.plate, text), field(t.match, match), field(t.period, period), field(t.camera, camera),
  field(t.searchReason, reason, t.reasonHint), start);
  const showHint = () => { text.placeholder = match.value === "pattern" ? "*77*" : "AA1234BB"; };
  match.onchange = showHint;
  showHint();
  return h("div", { class: "page" }, form, summary, table, more);
}

/** Without the spaces with which people write a plate. */
function normal(text: string): string {
  return text.toUpperCase().replace(/[^\p{L}\d]/gu, "");
}

function showRecording(page: Page, title: string, video: Blob): void {
  const dialog = h("dialog", { class: "recording" }, h("h2", {}, title), player(video, secondsBefore),
    h("form", { method: "dialog" }, h("button", {}, page.t.dismiss)));
  dialog.addEventListener("close", () => {
    stopPlaying(dialog);
    dialog.remove();
  });
  document.body.append(dialog);
  dialog.showModal();
}
