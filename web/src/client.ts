import type { components, paths } from "./operator.d.ts";

type Schemas = components["schemas"];
export type Alert = Schemas["Alert"];
export type Camera = Schemas["Camera"];
export type Detection = Schemas["Detection"];
export type DetectionSearch = Schemas["DetectionSearch"];
export type RecordedSpan = Schemas["RecordedSpan"];
export type User = Schemas["User"];
export type WatchEntry = Schemas["WatchEntry"];

// What the contract says about an operation, taken apart so that a wrong address, a missing parameter or a misspelt
// field does not compile.
type Method = "get" | "post" | "delete";
type Operation<P extends keyof paths, M extends Method> = NonNullable<paths[P][M]>;
type Json<T> = T extends { content: { "application/json": infer Body } } ? Body : undefined;
type Good = 200 | 201 | 204;
type Answer<O> = O extends { responses: infer R }
  ? { [Status in keyof R & Good]: R[Status] extends { content: { "video/mp4": unknown } } ? Blob : Json<R[Status]> }[keyof R & Good]
  : never;
type Request<O> = (O extends { parameters: { path: infer Path } } ? { path: Path } : unknown) &
  (O extends { parameters: { query?: infer Query } } ? { query?: Query } : unknown) &
  (O extends { requestBody: { content: { "application/json": infer Body } } } ? { body: Body } : unknown);

/** The server has answered, and the answer is no. */
export class Refused extends Error {
  readonly status: number;
  constructor(status: number, detail: string) {
    super(detail);
    this.status = status;
  }
}

/** Nobody has answered. */
export class Unreachable extends Error {}

/** Client signs in and asks. The token stays in this object, so a reload of the page signs out. */
export class Client {
  #token = "";
  /** Called when the server no longer knows the session: it has ended, or the user was disabled. */
  ended: () => void = () => {};

  async signIn(login: string, password: string): Promise<User> {
    const session = await this.call("post", "/v1/sessions", { body: { login, password } });
    this.#token = session.token;
    return session.user;
  }

  async signOut(): Promise<void> {
    const leaving = this.call("delete", "/v1/sessions/current", {});
    this.#token = ""; // at once: when the answer comes, somebody else may have signed in
    await leaving;
  }

  async call<P extends keyof paths, M extends Method>(
    method: M, path: P, request: Request<Operation<P, M>>, signal?: AbortSignal,
  ): Promise<Answer<Operation<P, M>>> {
    const { path: names, query, body } = request as {
      path?: Record<string, string>; query?: Record<string, string | number | undefined>; body?: unknown;
    };
    const address = path.replace(/\{(\w+)\}/g, (_, name: string) => encodeURIComponent(names?.[name] ?? ""));
    const terms = new URLSearchParams();
    for (const [name, value] of Object.entries(query ?? {})) {
      if (value !== undefined) terms.set(name, String(value));
    }
    const headers = new Headers();
    if (body !== undefined) headers.set("Content-Type", "application/json");
    const response = await this.send(terms.size > 0 ? `${address}?${terms}` : address, {
      method: method.toUpperCase(), headers, body: body === undefined ? null : JSON.stringify(body), signal: signal ?? null,
    });
    const kind = response.headers.get("Content-Type") ?? "";
    const answer: unknown = response.status === 204 ? undefined
      : kind.startsWith("application/json") ? await response.json() : await response.blob();
    return answer as Answer<Operation<P, M>>;
  }

  async send(address: string, init: RequestInit): Promise<Response> {
    const headers = new Headers(init.headers);
    if (this.#token) headers.set("Authorization", `Bearer ${this.#token}`);
    let response: Response;
    try {
      response = await fetch(address, { ...init, headers, credentials: "omit", referrerPolicy: "no-referrer" });
    } catch (error) {
      if (init.signal?.aborted) throw error;
      throw new Unreachable("no answer", { cause: error });
    }
    if (response.ok) return response;
    const problem = await response.json().catch(() => ({})) as Partial<Schemas["Problem"]>;
    if (response.status === 401 && this.#token) {
      this.#token = "";
      this.ended();
    }
    throw new Refused(response.status, problem.detail ?? problem.title ?? response.statusText);
  }
}
