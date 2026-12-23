import { AlertsView } from "./alerts.js";
import { camerasView } from "./cameras.js";
import { Client, Refused } from "./client.js";
import { field, fill, h } from "./dom.js";
import { explain } from "./page.js";
import { searchView } from "./search.js";
import { follow } from "./stream.js";
import { chooseLanguage, clock, currentLanguage, textsIn } from "./texts.js";
import { watchlistView } from "./watchlist.js";
const language = currentLanguage();
const t = textsIn(language);
const time = clock(language);
const client = new Client();
document.documentElement.lang = language;
document.title = t.title;
const languageButton = () => h("button", { type: "button", lang: language === "uk" ? "en" : "uk", onclick: () => {
        chooseLanguage(language === "uk" ? "en" : "uk");
        location.reload();
    } }, t.otherLanguage);
function showSignIn(message = "") {
    const login = h("input", { name: "login", autocomplete: "username", required: true, autocapitalize: "off", spellcheck: false });
    const password = h("input", { name: "password", type: "password", autocomplete: "current-password", required: true });
    const button = h("button", { class: "primary" }, t.signIn);
    const answer = h("p", { role: "alert" }, message);
    const form = h("form", { class: "sign-in", onsubmit: async (event) => {
            event.preventDefault();
            button.disabled = true;
            try {
                await showPlatform(await client.signIn(login.value, password.value));
            }
            catch (error) {
                answer.textContent = error instanceof Refused && error.status === 401 ? t.wrongPassword : explain(t, error);
                button.disabled = false;
                password.select();
            }
        } }, h("h1", {}, t.title), field(t.login, login), field(t.password, password), answer, button, languageButton());
    fill(document.body, form);
    login.focus();
}
async function showPlatform(user) {
    const left = new AbortController();
    const said = h("p", { class: "said", role: "status" });
    let quiet = 0;
    const page = { client, user, t, time, tell: (message) => {
            said.textContent = message;
            clearTimeout(quiet);
            quiet = window.setTimeout(() => { said.textContent = ""; }, 8000);
        } };
    const may = (permission) => user.permissions.includes(permission);
    const leave = (message) => {
        left.abort();
        client.ended = () => { };
        showSignIn(message);
    };
    client.ended = () => leave(t.sessionEnded);
    const sections = [];
    const line = h("span", { class: "line", role: "status" });
    if (may("alerts.read")) {
        const alerts = new AlertsView(page);
        sections.push({ name: "alerts", element: alerts.element });
        fill(line, t.connecting);
        void follow(client, {
            alert: (alert) => alerts.update(alert),
            live: () => {
                line.dataset["state"] = "live";
                fill(line, t.live);
                alerts.load().catch((error) => page.tell(explain(t, error)));
            },
            lost: () => {
                if (line.dataset["state"] === "lost")
                    return;
                line.dataset["state"] = "lost";
                fill(line, t.lost(time(new Date().toISOString())));
            },
        }, left.signal);
    }
    if (may("cameras.read")) {
        const list = async () => (await client.call("get", "/v1/cameras", {})).items;
        if (may("searches.run"))
            sections.push({ name: "search", element: searchView(page, await list()) });
        if (may("watchlist.read")) {
            const watchlist = watchlistView(page);
            sections.push({ name: "watchlist", element: watchlist.element, open: () => watchlist.load() });
        }
        const cameras = camerasView(page);
        sections.push({ name: "cameras", element: cameras.element, open: async () => cameras.show(await list()) });
    }
    const tabs = h("nav", {}, ...sections.map((section) => h("button", { type: "button", onclick: () => open(section) }, t.tabs[section.name])));
    const open = (section) => {
        sections.forEach((other, i) => {
            other.element.hidden = other !== section;
            if (other !== section)
                other.element.querySelectorAll("video").forEach((video) => video.pause());
            const tab = tabs.children[i];
            if (other === section)
                tab.setAttribute("aria-current", "page");
            else
                tab.removeAttribute("aria-current");
        });
        section.open?.().catch((error) => page.tell(explain(t, error)));
    };
    const signOut = h("button", { type: "button", onclick: () => {
            // Whatever the server says, nobody stays at the screen.
            client.signOut().catch(() => { });
            leave();
        } }, t.signOut);
    fill(document.body, h("header", { class: "top" }, tabs, line, h("span", { class: "who" }, user.login, h("small", {}, t.roles[user.role])), languageButton(), signOut), h("main", {}, ...sections.map((section) => section.element), sections.length === 0 && h("p", { class: "empty" }, t.nothingHere)), said);
    if (sections[0])
        open(sections[0]);
}
showSignIn();
