import assert from "node:assert/strict";
import { type TestContext, test } from "node:test";
import { Client } from "../src/client.ts";
import { EventCutter, follow, type Listener } from "../src/stream.ts";

const text = ": connected\n\nid: 7\nevent: alert\ndata: {\"plate_read\":\"АА\"}\n\n: still here\n\nid: 8\nevent: site-alert\ndata: {}\n\n";
const events = [
  { id: "7", name: "alert", data: "{\"plate_read\":\"АА\"}" },
  { id: "8", name: "site-alert", data: "{}" },
];

test("events are found wherever the stream was cut into pieces", () => {
  for (let size = 1; size <= text.length; size++) {
    const cutter = new EventCutter();
    const found = [];
    for (let at = 0; at < text.length; at += size) found.push(...cutter.push(text.slice(at, at + size)));
    assert.deepEqual(found, events, `in pieces of ${size}`);
  }
});

test("an event that has not ended is not one yet", () => {
  assert.deepEqual(new EventCutter().push("id: 9\nevent: alert\ndata: {}\n"), []);
});

/** Answers each request with the next of these, and remembers what was asked. */
function serve(t: TestContext, ...answers: ((request: Request) => Response)[]): Request[] {
  const asked: Request[] = [];
  t.mock.method(globalThis, "fetch", async (address: string, init: RequestInit) => {
    const request = new Request(new URL(address, "http://site.test"), init);
    asked.push(request);
    const answer = answers.shift();
    if (!answer) throw new TypeError("fetch failed");
    return answer(request);
  });
  return asked;
}

const stream = (body: string) => () => new Response(body, { headers: { "Content-Type": "text/event-stream" } });

test("after the line broke, the stream goes on behind the last event", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const asked = serve(t, stream("id: 41\nevent: alert\ndata: {\"id\":\"a\"}\n\n"), () => { throw new TypeError("fetch failed"); }, stream("id: 42\nevent: alert\ndata: {\"id\":\"b\"}\n\n"));
  const seen: string[] = [];
  const stop = new AbortController();
  const listener: Listener = {
    alert: (alert) => {
      seen.push(alert.id);
      if (alert.id === "b") stop.abort();
    },
    live: () => seen.push("live"),
    lost: () => {
      seen.push("lost");
      queueMicrotask(() => setImmediate(() => t.mock.timers.tick(10_000)));
    },
  };
  await follow(new Client(), listener, stop.signal);
  assert.deepEqual(seen, ["live", "a", "lost", "lost", "live", "b"]);
  assert.deepEqual(asked.map((r) => r.headers.get("Last-Event-ID")), [null, "41", "41"]);
});

test("a line that has gone silent is given up", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const silent = (request: Request) => new Response(new ReadableStream({
    start: (body) => request.signal.addEventListener("abort", () => body.error(request.signal.reason)),
  }));
  serve(t, silent);
  const stop = new AbortController();
  const seen: string[] = [];
  await follow(new Client(), {
    alert: () => assert.fail(),
    live: () => {
      seen.push("live");
      setImmediate(() => t.mock.timers.tick(40_000));
    },
    lost: () => {
      seen.push("lost");
      stop.abort();
      setImmediate(() => t.mock.timers.tick(1000));
    },
  }, stop.signal);
  assert.deepEqual(seen, ["live", "lost"]);
});

test("a session that has ended ends the stream too", async (t) => {
  serve(t,
    () => Response.json({ token: "secret", expires_at: "", user: {} }, { status: 201 }),
    () => Response.json({ title: "Unauthorized", status: 401 }, { status: 401 }));
  const client = new Client();
  let ended = 0;
  client.ended = () => ended++;
  await client.signIn("olena", "a password");
  const never = () => assert.fail();
  await follow(client, { alert: never, live: never, lost: never }, new AbortController().signal);
  assert.equal(ended, 1);
});

test("a token goes into the header and never into the address", async (t) => {
  const asked = serve(t,
    () => Response.json({ token: "secret", expires_at: "", user: {} }, { status: 201 }),
    () => Response.json({ items: [] }));
  const client = new Client();
  await client.signIn("olena", "a password");
  await client.call("get", "/v1/alerts", { query: { limit: 5, status: "new" } });
  assert.equal(asked[1]!.url, "http://site.test/v1/alerts?limit=5&status=new");
  assert.equal(asked[1]!.headers.get("Authorization"), "Bearer secret");
});
