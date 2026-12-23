/** The server has answered, and the answer is no. */
export class Refused extends Error {
    status;
    constructor(status, detail) {
        super(detail);
        this.status = status;
    }
}
/** Nobody has answered. */
export class Unreachable extends Error {
}
/** Client signs in and asks. The token stays in this object, so a reload of the page signs out. */
export class Client {
    #token = "";
    /** Called when the server no longer knows the session: it has ended, or the user was disabled. */
    ended = () => { };
    async signIn(login, password) {
        const session = await this.call("post", "/v1/sessions", { body: { login, password } });
        this.#token = session.token;
        return session.user;
    }
    async signOut() {
        const leaving = this.call("delete", "/v1/sessions/current", {});
        this.#token = ""; // at once: when the answer comes, somebody else may have signed in
        await leaving;
    }
    async call(method, path, request, signal) {
        const { path: names, query, body } = request;
        const address = path.replace(/\{(\w+)\}/g, (_, name) => encodeURIComponent(names?.[name] ?? ""));
        const terms = new URLSearchParams();
        for (const [name, value] of Object.entries(query ?? {})) {
            if (value !== undefined)
                terms.set(name, String(value));
        }
        const headers = new Headers();
        if (body !== undefined)
            headers.set("Content-Type", "application/json");
        const response = await this.send(terms.size > 0 ? `${address}?${terms}` : address, {
            method: method.toUpperCase(), headers, body: body === undefined ? null : JSON.stringify(body), signal: signal ?? null,
        });
        const kind = response.headers.get("Content-Type") ?? "";
        const answer = response.status === 204 ? undefined
            : kind.startsWith("application/json") ? await response.json() : await response.blob();
        return answer;
    }
    async send(address, init) {
        const headers = new Headers(init.headers);
        if (this.#token)
            headers.set("Authorization", `Bearer ${this.#token}`);
        let response;
        try {
            response = await fetch(address, { ...init, headers, credentials: "omit", referrerPolicy: "no-referrer" });
        }
        catch (error) {
            if (init.signal?.aborted)
                throw error;
            throw new Unreachable("no answer", { cause: error });
        }
        if (response.ok)
            return response;
        const problem = await response.json().catch(() => ({}));
        if (response.status === 401 && this.#token) {
            this.#token = "";
            this.ended();
        }
        throw new Refused(response.status, problem.detail ?? problem.title ?? response.statusText);
    }
}
