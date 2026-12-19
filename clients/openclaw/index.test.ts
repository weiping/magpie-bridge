// bun test index.test.ts — the plugin's routing against a fake gateway.
import { beforeEach, describe, expect, it, mock } from "bun:test";

// the host's SDK, replaced by the identity: the entry is the object we hand it
mock.module("openclaw/plugin-sdk/plugin-entry", () => ({
  definePluginEntry: (entry: unknown) => entry,
}));

const entry = (await import("./index.js")).default as unknown as {
  register(api: any): void;
};

type Handler = (event: any, ctx: any) => unknown;

function harness() {
  const hooks = new Map<string, Handler>();
  entry.register({
    pluginConfig: {},
    on: (name: string, fn: Handler) => hooks.set(name, fn),
  });
  return (name: string, event: any = {}, ctx: any = {}) => hooks.get(name)!(event, ctx);
}

const bodies: Record<string, unknown>[] = [];

function fakeGateway() {
  bodies.length = 0;
  globalThis.fetch = (async (url: any, init?: RequestInit) => {
    const u = String(url);
    if (u.endsWith("/v1/bridge/router")) {
      return new Response(JSON.stringify({ turn_budget_ms: 3000 }), { status: 200 });
    }
    if (u.endsWith("/v1/bridge/turn")) {
      bodies.push(JSON.parse(String(init?.body)));
      return new Response(JSON.stringify({ tier: "fast", group: "group/mb-fast" }), { status: 200 });
    }
    return new Response("{}", { status: 200 });
  }) as typeof fetch;
}

const routed = {
  sessionId: "s-1",
  runId: "run-1",
  modelProviderId: "magpie",
  modelId: "group/mbridge",
  workspaceDir: "/w",
};

describe("mbridge-openclaw", () => {
  beforeEach(fakeGateway);

  it("asks /turn as agent main with the run's id and rewrites the model", async () => {
    const fire = harness();
    const out = await fire("before_model_resolve", { prompt: "看看这个目录" }, routed);
    expect(out).toEqual({ providerOverride: "magpie", modelOverride: "group/mb-fast" });
    expect(bodies[0]).toMatchObject({ harness: "openclaw", agent: "main", turn_id: "run-1", session: "s-1" });
  });

  it("reports the turn's failed tool calls with the next /turn", async () => {
    const fire = harness();
    await fire("before_model_resolve", { prompt: "one" }, routed);
    const toolCtx = { sessionId: "s-1" };
    fire("after_tool_call", {}, toolCtx);
    fire("after_tool_call", { error: "exit 1" }, toolCtx);
    await fire("before_model_resolve", { prompt: "two" }, { ...routed, runId: "run-2", modelId: "group/mb-fast" });
    expect(bodies[1]).toMatchObject({ turn_id: "run-2", tool_calls: 2, tool_failures: 1 });
  });

  it("stays silent on a turn whose model is not the routing group", async () => {
    const fire = harness();
    const out = await fire("before_model_resolve", { prompt: "one" }, { ...routed, modelId: "group/mb-native" });
    expect(out).toBeUndefined();
    expect(bodies).toHaveLength(0);
  });
});
