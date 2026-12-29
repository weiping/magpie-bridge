// bun test main.test.ts — the plugin against a fake mbridge.
import { afterAll, expect, test } from "bun:test";
import { activate } from "./main.ts";

const seen: { path: string; body: any }[] = [];
let fail = false;
const mbridge = Bun.serve({
  port: 0,
  async fetch(req) {
    const path = new URL(req.url).pathname.split("/").pop()!;
    if (path === "router") return Response.json({ router_group: "mbridge", turn_budget_ms: 2000 });
    seen.push({ path, body: await req.json() });
    if (fail) return new Response("no", { status: 500 });
    return Response.json({ tier: "balanced", difficulty: "high", group: "group/mb-balanced-difficulty-high" });
  },
});
afterAll(() => mbridge.stop(true));

test("routes only turns on the mbridge provider and carries the last turn over", async () => {
  const hooks: Record<string, (i: any) => any> = {};
  const on = (name: string, fn: any) => ((hooks[name] = fn), { dispose() {} });
  const bar: any = { show() { bar.shown = true; }, hide() { bar.shown = false; }, dispose() {} };
  const text = (t: string) => ({ type: "text", text: t });
  const plugin = await activate({
    events: { on },
    settings: { get: (k: string, d: string) => (k === "mbridgeUrl" ? `http://127.0.0.1:${mbridge.port}` : d), onDidChange: () => ({ dispose() {} }) },
    chat: { getMessages: async () => [{ role: "assistant", content: { parts: [text("shall I?")] } }, { role: "user", content: {} }] },
    ui: { createStatusBarItem: () => bar },
    logger: { warn() {} },
  });
  const send = (content: string, providerId = "mbridge", model = "group/mbridge") =>
    hooks["chat.message.willSend"]({ threadId: "th1", content, providerId, model });

  await send("hello", "magpie");
  expect(seen).toHaveLength(0);

  await send("do it");
  expect(seen[0].body).toMatchObject({ harness: "alma", session: "th1", prompt: "do it", store_hint: true, previous_answer: "shall I?" });
  expect(bar.text).toBe("balanced · high");

  const context = { threadId: "th1" };
  hooks["tool.didExecute"]({ context });
  hooks["tool.onError"]({ context });
  hooks["tool.onError"]({ context: { ...context, sessionId: "subagent:1" } });
  hooks["chat.message.didReceive"]({ threadId: "th1", message: { parts: [text("looking"), { type: "tool-Bash" }, text("done")] } });
  await send("next");
  expect(seen.find((s) => s.path === "review")?.body).toMatchObject({ turn_id: seen[0].body.turn_id, answer: "done" });
  expect(seen.at(-1)!.body).toMatchObject({ previous_answer: "done", tool_calls: 2, tool_failures: 1 });

  fail = true;
  await send("again");
  expect(bar.shown).toBe(false);

  await send("bye", "magpie", "group/mb-perf");
  await Bun.sleep(50);
  expect(seen.at(-1)!.body).toMatchObject({ kind: "manual_model_switch", value: "magpie:group/mb-perf" });
  plugin.dispose();
});
