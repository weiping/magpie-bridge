// Alma's hooks cannot change a model. Before a turn is sent this asks
// mbridge for its tier and leaves a hint; mbridge's proxy applies it.
import { randomUUID } from "node:crypto";

type Part = { type?: string; text?: string };
type Route = { tier: string; difficulty?: string; group: string; reason?: string };
type Thread = {
  route?: Route;
  turn?: { id: string; prompt: string };
  answer?: string;
  calls: number;
  failures: number;
};

const BASE = "http://127.0.0.1:3426";
const MAX_THREADS = 200;
const clamp = (s: string) => (s.length > 12000 ? s.slice(0, 6000) + "\n…\n" + s.slice(-6000) : s);

// The last text of a reply: what came before earlier tool steps is narration.
function lastText(parts: Part[] | undefined, fallback = ""): string {
  for (let i = (parts?.length ?? 0) - 1; i >= 0; i--) {
    const text = parts![i].type === "text" ? parts![i].text?.trim() : "";
    if (text) return text;
  }
  return fallback.trim();
}

export async function activate(context: any) {
  const { events, settings, chat, ui, logger } = context;
  const base = () => String(settings.get("mbridgeUrl", BASE) || BASE).replace(/\/+$/, "");
  const threads = new Map<string, Thread>();
  let model = "group/mbridge";
  let budget = 3500;
  let active = "";

  const bar = ui.createStatusBarItem({ id: "tier", alignment: "right", priority: 90 });
  const show = () => {
    const r = threads.get(active)?.route;
    if (!r) return bar.hide();
    bar.text = r.difficulty ? `${r.tier} · ${r.difficulty}` : r.tier;
    bar.tooltip = `mbridge: ${r.group}${r.reason ? ` (${r.reason})` : ""}`;
    bar.show();
  };

  const post = (path: string, body: object, ms = 1000) =>
    fetch(`${base()}/v1/bridge/${path}`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(ms),
    });
  const tell = (path: string, body: object) => void post(path, body).catch(() => {});

  const learn = async () => {
    try {
      const res = await fetch(`${base()}/v1/bridge/router`, { signal: AbortSignal.timeout(500) });
      const j = await res.json();
      if (j.router_group) model = `group/${j.router_group}`;
      if (typeof j.turn_budget_ms === "number") budget = Math.min(30000, Math.max(1500, j.turn_budget_ms));
    } catch {}
  };
  await learn();

  // Only threads history holds: the fallback for the first turn since start.
  const storedAnswer = async (id: string) => {
    const msgs: any[] = await chat.getMessages(id);
    let i = msgs.length - 1;
    while (i >= 0 && msgs[i].role === "user") i--;
    return msgs[i]?.role === "assistant" ? lastText(msgs[i].content?.parts) : "";
  };

  const onSend = async (input: any) => {
    const session: string = input.threadId;
    const prompt: string = input.content?.trim() ?? "";
    if (!session || !prompt) return;
    let t = threads.get(session);
    if (input.providerId !== (settings.get("providerId", "mbridge") || "mbridge") || input.model !== model) {
      if (t) {
        threads.delete(session);
        tell("feedback", { session, kind: "manual_model_switch", value: `${input.providerId}:${input.model}` });
        show();
      }
      return;
    }
    let previous = t?.answer ?? "";
    if (!t) {
      previous = await storedAnswer(session).catch(() => "");
      if (threads.size >= MAX_THREADS) threads.delete(threads.keys().next().value!);
    }
    const turn = { id: randomUUID(), prompt: clamp(prompt) };
    const body: Record<string, unknown> = {
      harness: "alma", session, turn_id: turn.id, prompt: turn.prompt, agent: "main", store_hint: true,
    };
    if (previous) body.previous_answer = clamp(previous);
    if (t?.calls) Object.assign(body, { tool_calls: t.calls, tool_failures: t.failures });
    t = { calls: 0, failures: 0 };
    threads.set(session, t);
    active ||= session;
    try {
      await learn();
      const res = await post("turn", body, budget);
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      t.route = await res.json();
      t.turn = turn;
    } catch (e) {
      // the proxy classifies the turn itself when no hint waits
      logger.warn(`mbridge gave no tier: ${e}`);
    }
    show();
  };

  const onReceive = (input: any) => {
    const t = threads.get(input.threadId);
    if (!t) return;
    t.answer = lastText(input.message?.parts, input.response?.content);
    if (t.turn && t.answer) {
      tell("review", {
        harness: "alma", session: input.threadId, turn_id: t.turn.id, prompt: t.turn.prompt,
        answer: clamp(t.answer), tool_calls: t.calls, tool_failures: t.failures,
      });
    }
    t.turn = undefined;
  };

  const count = (failed: boolean) => (input: any) => {
    const c = input.context;
    const t = String(c?.sessionId ?? "").startsWith("subagent:") ? undefined : threads.get(c?.threadId);
    if (t) {
      t.calls++;
      if (failed) t.failures++;
    }
  };

  const subs = [
    events.on("chat.message.willSend", onSend),
    events.on("chat.message.didReceive", onReceive),
    events.on("tool.didExecute", count(false)),
    events.on("tool.onError", count(true)),
    events.on("thread.activated", (input: any) => {
      active = input.threadId;
      show();
    }),
    settings.onDidChange(learn),
  ];
  return { dispose: () => [...subs, bar].forEach((s) => s.dispose()) };
}
