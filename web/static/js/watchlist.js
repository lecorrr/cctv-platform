import { field, fill, h, plate } from "./dom.js";
import { during } from "./page.js";
/** The plates that are watched. Whoever may edit them can add and remove some. */
export function watchlistView(page) {
    const { t, time, client, user } = page;
    const mayEdit = user.permissions.includes("watchlist.edit");
    const rows = h("tbody");
    const empty = h("p", { class: "empty" }, t.noPlates);
    const heads = [t.plate, t.reason, "", t.addedBy, t.time, ...(mayEdit ? [""] : [])];
    const table = h("table", {}, h("thead", {}, h("tr", {}, ...heads.map((name) => h("th", { scope: "col" }, name)))), rows);
    const row = (entry) => {
        const remove = h("button", { type: "button", onclick: () => {
                if (!confirm(t.removeQuestion(entry.plate)))
                    return;
                void during(page, remove, async () => {
                    await client.call("delete", "/v1/watch-entries/{id}", { path: { id: entry.id } });
                    await load();
                });
            } }, t.remove);
        // What the centre has sent is removed at the centre.
        const own = entry.scope !== "centre";
        return h("tr", {}, h("td", {}, plate(entry.plate)), h("td", {}, entry.reason), h("td", {}, entry.priority === "high" && h("strong", {}, t.high)), h("td", {}, own ? entry.created_by : t.centre), h("td", {}, time(entry.created_at)), mayEdit && h("td", {}, own && remove));
    };
    const load = async () => {
        const { items } = await client.call("get", "/v1/watch-entries", { query: { limit: 200 } });
        fill(rows, ...items.filter((entry) => entry.active).map(row));
        table.hidden = rows.childElementCount === 0;
        empty.hidden = !table.hidden;
    };
    const text = h("input", { required: true, minLength: 2, maxLength: 20, autocomplete: "off", spellcheck: false, placeholder: "AA1234BB" });
    const reason = h("input", { required: true, minLength: 10, maxLength: 500 });
    const high = h("input", { type: "checkbox" });
    const add = h("button", { class: "primary" }, t.addPlate);
    const form = h("form", { class: "search", onsubmit: (event) => {
            event.preventDefault();
            void during(page, add, async () => {
                const entry = await client.call("post", "/v1/watch-entries", {
                    body: { plate: text.value, reason: reason.value, priority: high.checked ? "high" : "normal" },
                });
                form.reset();
                page.tell(t.added(entry.plate));
                await load();
            });
        } }, field(t.plate, text), field(t.reason, reason), h("label", { class: "check" }, high, t.high), add);
    return { element: h("div", { class: "page" }, mayEdit && form, table, empty), load };
}
