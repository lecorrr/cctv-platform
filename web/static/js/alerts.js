import { field, fill, h, options, plate } from "./dom.js";
import { during, explain, player, stopPlaying } from "./page.js";
const groups = ["new", "acknowledged", "closed"];
const pageSize = 200;
// Without a limit the page would grow for as long as a shift lasts.
const closedKept = 50;
/** The list of alerts, which stays up to date by itself, and beside it the one that was chosen. */
export class AlertsView {
    element;
    #page;
    #alerts = new Map();
    #rows = new Map();
    #lists = new Map();
    #more = new Set();
    #details = h("section", { class: "details" });
    #chosen;
    constructor(page) {
        this.#page = page;
        const list = h("div", { class: "list" });
        for (const status of groups) {
            const count = h("span", { class: "count" });
            const rows = h("div", { class: "rows" });
            this.#lists.set(status, { list: rows, count });
            list.append(h("section", { data: { status } }, h("h2", {}, page.t.groups[status], " ", count), rows));
        }
        this.element = h("div", { class: "alerts" }, list, this.#details);
        this.#showLists();
        this.#showDetails();
    }
    /** Asks for the newest alerts, after the start and whenever the line was broken. */
    async load() {
        // One question for each state, so that what nobody has handled is not hidden behind newer alerts that are closed.
        await Promise.all(groups.map(async (status) => {
            const query = { status, limit: status === "closed" ? closedKept : pageSize };
            const { items, next_cursor } = await this.#page.client.call("get", "/v1/alerts", { query });
            for (const alert of items)
                this.#take(alert);
            if (next_cursor === undefined)
                this.#more.delete(status);
            else
                this.#more.add(status);
        }));
        this.#showLists();
    }
    /** An alert has arrived or has changed. */
    update(alert) {
        const known = this.#alerts.has(alert.id);
        if (!this.#take(alert))
            return;
        this.#showLists();
        if (!known)
            this.#rows.get(alert.id)?.classList.add("arrived");
    }
    #take(alert) {
        const before = this.#alerts.get(alert.id);
        // The list and the stream overtake each other, and the version says which one is newer.
        if (before && before.version >= alert.version)
            return false;
        this.#alerts.set(alert.id, alert);
        this.#rows.set(alert.id, this.#row(alert, this.#rows.get(alert.id)));
        if (alert.id === this.#chosen)
            this.#showDetails(before);
        return true;
    }
    #row(alert, row = h("button", { type: "button", class: "row", onclick: () => this.#choose(alert.id) })) {
        const { t, time } = this.#page;
        row.dataset["priority"] = alert.priority;
        fill(row, plate(alert.plate_watched), h("span", { class: "where" }, alert.camera.name, h("small", {}, time(alert.last_seen_at))), h("span", { class: "extra" }, alert.priority === "high" && h("strong", {}, t.high), alert.sightings > 1 && h("small", {}, t.sightings(alert.sightings))));
        return row;
    }
    #showLists() {
        const newestFirst = [...this.#alerts.values()].sort((a, b) => Date.parse(b.last_seen_at) - Date.parse(a.last_seen_at));
        const focused = document.activeElement;
        for (const status of groups) {
            const { list, count } = this.#lists.get(status);
            const alerts = newestFirst.filter((a) => a.status === status);
            if (status === "new")
                alerts.sort((a, b) => Number(b.priority === "high") - Number(a.priority === "high"));
            if (status === "closed") {
                for (const old of alerts.splice(closedKept)) {
                    this.#alerts.delete(old.id);
                    this.#rows.delete(old.id);
                }
            }
            count.textContent = alerts.length > 0 ? `${alerts.length}${this.#more.has(status) ? "+" : ""}` : "";
            const rows = alerts.map((a) => this.#rows.get(a.id));
            if (rows.length === list.childElementCount && rows.every((row, i) => row === list.children[i]))
                continue;
            list.replaceChildren(...rows);
            if (status === "new" && rows.length === 0)
                list.append(h("p", { class: "empty" }, this.#page.t.noNewAlerts));
        }
        if (focused instanceof HTMLElement && focused.isConnected)
            focused.focus({ preventScroll: true });
    }
    #choose(id) {
        if (this.#chosen)
            this.#rows.get(this.#chosen)?.removeAttribute("aria-current");
        this.#chosen = id;
        if (id) {
            const row = this.#rows.get(id);
            row?.setAttribute("aria-current", "true");
            row?.classList.remove("arrived");
        }
        this.element.classList.toggle("open", id !== undefined);
        this.#showDetails();
    }
    /** Shows the chosen alert. While its video plays and only something else has changed, the video goes on. */
    #showDetails(before) {
        const { t, time, client, user } = this.#page;
        const alert = this.#chosen === undefined ? undefined : this.#alerts.get(this.#chosen);
        if (!alert) {
            stopPlaying(this.#details);
            this.#details.replaceChildren(h("p", { class: "empty" }, t.chooseAlert));
            return;
        }
        const video = before && before.video?.state === alert.video?.state ? this.#details.querySelector(".video") : null;
        if (!video)
            stopPlaying(this.#details);
        const fact = (name, ...value) => h("div", {}, h("dt", {}, name), h("dd", {}, ...value));
        fill(this.#details, h("button", { type: "button", class: "back", onclick: () => this.#choose(undefined) }, t.backToList), h("header", {}, plate(alert.plate_watched), alert.priority === "high" && h("strong", {}, t.high)), alert.match === "lookalike" &&
            h("div", { class: "misread" }, h("span", {}, t.readAs), plate(alert.plate_read, alert.plate_watched), h("p", {}, t.lookalike)), video ?? this.#video(alert), h("dl", {}, fact(t.camera, alert.camera.name), fact(t.firstSeen, time(alert.first_seen_at)), ...(alert.sightings > 1 ? [fact(t.lastSeen, time(alert.last_seen_at)), fact(t.seen, t.sightings(alert.sightings))] : []), fact(t.reason, alert.reason)), this.#handling(alert, t, time, user.permissions.includes("alerts.handle"), client));
    }
    #video(alert) {
        const { t, client } = this.#page;
        const frame = h("div", { class: "video" });
        switch (alert.video?.state) {
            case undefined:
                frame.append(h("p", {}, t.noVideo));
                break;
            case "pending":
                frame.append(h("p", {}, t.videoPending));
                break;
            case "missing":
                frame.append(h("p", {}, t.videoMissing));
                break;
            case "stored": {
                const show = async () => {
                    frame.replaceChildren(h("p", {}, t.loading));
                    try {
                        const video = await client.call("get", "/v1/alerts/{id}/video", { path: { id: alert.id } });
                        const before = (Date.parse(alert.first_seen_at) - Date.parse(alert.video?.starts_at ?? alert.first_seen_at)) / 1000;
                        if (frame.isConnected)
                            frame.replaceChildren(player(video, before));
                    }
                    catch (error) {
                        frame.replaceChildren(h("p", {}, explain(t, error)));
                    }
                };
                frame.append(h("button", { type: "button", class: "primary", onclick: () => void show() }, t.playVideo), h("p", {}, t.videoIsLogged));
            }
        }
        return frame;
    }
    #handling(alert, t, time, allowed, client) {
        const path = { id: alert.id };
        const taken = alert.acknowledged_by !== undefined && h("p", {}, t.takenBy(alert.acknowledged_by, time(alert.acknowledged_at ?? alert.last_seen_at)));
        if (alert.status === "closed") {
            return h("div", { class: "handling" }, taken, h("p", {}, t.closedBy(alert.closed_by ?? "", time(alert.closed_at ?? alert.last_seen_at)), alert.outcome && `. ${t.outcomes[alert.outcome]}.`), alert.note !== undefined && h("p", {}, alert.note));
        }
        if (!allowed)
            return h("div", { class: "handling" }, taken);
        if (alert.status === "new") {
            const take = h("button", { type: "button", class: "primary", onclick: () => void during(this.#page, take, async () => {
                    this.update(await client.call("post", "/v1/alerts/{id}/acknowledge", { path }));
                }) }, t.take);
            return h("div", { class: "handling" }, take);
        }
        const outcome = h("select", {}, ...options(["confirmed", "false_match", "no_action"], t.outcomes));
        const note = h("textarea", { rows: 2, maxLength: 1000 });
        const close = h("button", { class: "primary" }, t.close);
        const form = h("form", { class: "handling", onsubmit: (event) => {
                event.preventDefault();
                void during(this.#page, close, async () => {
                    const text = note.value.trim();
                    const body = { outcome: outcome.value, ...(text && { note: text }) };
                    this.update(await client.call("post", "/v1/alerts/{id}/close", { path, body }));
                });
            } }, taken, field(t.outcomeQuestion, outcome), field(t.note, note), close);
        return form;
    }
}
