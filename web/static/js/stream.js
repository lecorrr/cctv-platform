import { Refused } from "./client.js";
/** Cuts the text of a stream of server-sent events into the events. A piece of it may end anywhere. */
export class EventCutter {
    #rest = "";
    push(text) {
        const blocks = (this.#rest + text).split("\n\n");
        this.#rest = blocks.pop() ?? "";
        return blocks.map(parse).filter((event) => event !== undefined);
    }
}
function parse(block) {
    const event = { id: "", name: "message", data: "" };
    const data = [];
    for (const line of block.split("\n")) {
        const colon = line.indexOf(":");
        if (colon <= 0)
            continue; // a comment, by which the server says that it is still there
        const value = line.slice(colon + 1).replace(/^ /, "");
        switch (line.slice(0, colon)) {
            case "id":
                event.id = value;
                break;
            case "event":
                event.name = value;
                break;
            case "data":
                data.push(value);
                break;
        }
    }
    if (data.length === 0)
        return undefined;
    event.data = data.join("\n");
    return event;
}
// The server says something every 15 seconds. A line that was cut without a word shows by the silence.
const silence = 40_000;
const longestWait = 10_000;
/** Follows the alerts until the signal comes, and connects again whenever the line breaks. */
export async function follow(client, listener, stop) {
    let last = "";
    let wait = 1000;
    while (!stop.aborted) {
        const attempt = new AbortController();
        const signal = AbortSignal.any([stop, attempt.signal]);
        let quiet = setTimeout(() => attempt.abort(), silence);
        try {
            const response = await client.send("/v1/alerts/stream", { signal, headers: last ? { "Last-Event-ID": last } : {} });
            listener.live();
            wait = 1000;
            const cutter = new EventCutter();
            const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
            for (let piece = await reader.read(); !piece.done; piece = await reader.read()) {
                clearTimeout(quiet);
                quiet = setTimeout(() => attempt.abort(), silence);
                for (const event of cutter.push(piece.value)) {
                    last = event.id || last;
                    if (event.name === "alert")
                        listener.alert(JSON.parse(event.data));
                }
            }
        }
        catch (error) {
            if (error instanceof Refused && error.status === 401)
                return;
        }
        finally {
            clearTimeout(quiet);
            attempt.abort();
        }
        if (stop.aborted)
            return;
        listener.lost();
        await new Promise((resolve) => setTimeout(resolve, wait));
        wait = Math.min(wait * 2, longestWait);
    }
}
