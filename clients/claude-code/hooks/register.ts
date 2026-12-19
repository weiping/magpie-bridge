import { atom, read, update, type Register } from 'claude-code'

/**
 * magpie-bridge: routes each Claude Code turn across mbridge's tiers
 * (fast / balanced / performance) by asking the mbridge gateway at
 * the first main turn.step and rewriting the model there, and only on a turn
 * whose model is group/mbridge (SP13). Fail-safe throughout:
 * the worst outcome of any failure is a request left as group/mbridge,
 * which the gateway's own fallback mode routes.
 *
 * State lives in $.state (atoms), not module variables, so it survives
 * hot reloads during development. /clear, /resume and /branch reset
 * $.state to defaults; classic.SessionStart refires after each and
 * re-marks derived sessions, and every other value here is safe to
 * rebuild as the session goes on.
 */

type Tier = 'fast' | 'balanced' | 'performance'
type Turn = { turnId: string; tier: Tier; group: string }

const stTurn = atom({ plugin: 'magpie-bridge', key: 'turn' }, null as Turn | null)
const stMainTier = atom({ plugin: 'magpie-bridge', key: 'mainTier' }, null as Tier | null)
const stAgentTier = atom({ plugin: 'magpie-bridge', key: 'agentTier' }, {} as Record<string, Tier>)
const stToolStats = atom({ plugin: 'magpie-bridge', key: 'toolStats' }, { calls: 0, failures: 0 })
const stDerived = atom({ plugin: 'magpie-bridge', key: 'derived' }, { is: false, checked: false })
const stPlanMode = atom({ plugin: 'magpie-bridge', key: 'planMode' }, false)
const stCwd = atom({ plugin: 'magpie-bridge', key: 'cwd' }, null as string | null)
const stStored = atom({ plugin: 'magpie-bridge', key: 'stored' }, false)
// SP7 §3.5: this turn's user words, kept for the end-of-turn review
const stPrompt = atom({ plugin: 'magpie-bridge', key: 'prompt' }, null as string | null)
const stTurnBudget = atom({ plugin: 'magpie-bridge', key: 'turnBudget' }, null as number | null)
const stLastAnswer = atom({ plugin: 'magpie-bridge', key: 'lastAnswer' }, null as string | null)
// SP13: whether the main session's current turn is on group/mbridge; null
// until a main turn.step has said, so a spawn before any turn passes through
const stMode = atom({ plugin: 'magpie-bridge', key: 'mode' }, null as 'on' | 'off' | null)
// SP13: turn.start leaves the turn's words and id here; the first main
// turn.step, which knows the model, answers for them
const stPending = atom({ plugin: 'magpie-bridge', key: 'pending' }, null as { turnId: string; text: string } | null)
// the most recent user-initiated turn's id, set by every turn.start (even an
// empty-text continuation). A turn.step whose id is not this one is an
// internal request (compaction, title) that never went through turn.start.
const stUserTurnId = atom({ plugin: 'magpie-bridge', key: 'userTurnId' }, null as string | null)

// §5.8: the same hash on both the storing side and the looking-up side
function fnv1a(s: string): string {
  let h = 0x811c9dc5
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i)
    h = Math.imul(h, 0x01000193)
  }
  return (h >>> 0).toString(16)
}

/**
 * Checks whether ANTHROPIC_BASE_URL is configured to point to a magpie gateway.
 * When not set, empty, or pointing to official Anthropic (native configuration),
 * requests must not forward to mbridge and default model must not be set to
 * mbridge model groups.
 */
export async function isMagpieGateway($: any): Promise<boolean> {
  let url: string | undefined
  try {
    const v = await $.env.get('ANTHROPIC_BASE_URL')
    if (typeof v === 'string') url = v
  } catch {
    url = undefined
  }
  if (!url || url.trim() === '') return false
  try {
    const raw = url.trim()
    const parsed = new URL(raw.includes('://') ? raw : `http://${raw}`)
    const host = parsed.hostname.toLowerCase()
    return host !== 'api.anthropic.com' && !host.endsWith('.anthropic.com')
  } catch {
    return false
  }
}

type SessionMessageLite = { role: 'user' | 'assistant'; text: string }

async function firstUserHash($: any): Promise<string | null> {
  try {
    const messages = (await $.session.messages()) as SessionMessageLite[]
    for (const m of messages) {
      if (m.role === 'user' && m.text !== '') return fnv1a(m.text)
    }
  } catch {
    // messages unavailable: nothing to hash
  }
  return null
}

/** The parent session id for a derived session, from $.store (§5.8). */
async function parentFromStore($: any, hash: string, own: string): Promise<string | undefined> {
  try {
    const hit = (await $.store.get('qq:first:' + hash)) as { session?: string } | undefined
    if (hit !== undefined && typeof hit.session === 'string' && hit.session !== own) return hit.session
  } catch {
    // store unavailable: treated as a fresh session
  }
  return undefined
}

const ROUTING_GROUP = 'group/mbridge'
const TURN_BUDGET_MS = 1500 // without word from mbridge (SP10)
const PROBE_MS = 500 // how long the /router probe may take

// SP10: mbridge's turn_budget_ms, held to [1500, 8000] (hooks stop at 10 s)
const clampBudget = (ms: unknown): number | null =>
  typeof ms === 'number' && Number.isFinite(ms) ? Math.min(8000, Math.max(1500, Math.round(ms))) : null

// What the UI says when a turn got no decision. mbridge being up but slow
// is not mbridge being down, and the two must not read the same.
const MBRIDGE_STATUS = {
  timeout: 'mbridge: 分类超时',
  unreachable: 'mbridge: 未运行',
  error: 'mbridge: 报错',
} as const

// §5.5 step 3 / R1: subagent types with a fixed tier (matches the Go
// side's fixed_agents).
const FIXED_AGENT: Record<string, Tier> = {
  Explore: 'fast',
  'statusline-setup': 'fast',
  'claude-code-guide': 'fast',
  explorer: 'fast',
  Plan: 'performance',
}

// §5.5 step 5: tier → the alias §4.5's env vars resolve to a tier group
const TIER_ALIAS: Record<Tier, string> = { fast: 'haiku', balanced: 'sonnet', performance: 'opus' }

// SP13's one switch: the turn's model is the routing group, "[1m]" or not
const isRouted = (model: string): boolean => splitSuffix(model).base === ROUTING_GROUP

// §5.8: a pinned agent's tier → its tier group (router init's §4.4 ids)
const TIER_GROUP: Record<Tier, string> = { fast: 'group/mb-fast', balanced: 'group/mb-balanced', performance: 'group/mb-perf' }
const tierGroup = (tier: Tier): string => TIER_GROUP[tier]

// "group/mbridge[1m]" → { base: "group/mbridge", suffix: "[1m]" }
const splitSuffix = (model: string): { base: string; suffix: string } => {
  const m = /^(.*?)(\[[^\]]*\])$/.exec(model)
  return m ? { base: m[1], suffix: m[2] } : { base: model, suffix: '' }
}

/** The turn's decision, asked at the first main turn.step of an on-turn
 *  (SP13). Reports the tool stats since the last decision, as turn.start
 *  did before. */
async function decideMain($: any, gateway: string, text: string, turnId: string): Promise<void> {
  const session = await $.session.id()
  const stats = await read($, stToolStats)
  const planMode = await read($, stPlanMode)
  const cwd = await read($, stCwd)
  const lastAnswer = await read($, stLastAnswer)
  // a derived session looks its parent up once (§5.8)
  let parentSession: string | undefined
  const derived = await read($, stDerived)
  if (derived.is && !derived.checked) {
    await update($, stDerived, (d) => ({ ...d, checked: true }))
    const hash = await firstUserHash($)
    if (hash !== null) parentSession = await parentFromStore($, hash, session)
  }
  const { budget, reachable } = await turnBudget($, gateway)
  const decided = await decideTurn($, gateway, budget, {
    harness: 'claude-code',
    session,
    prompt: text,
    agent: 'main',
    plan_mode: planMode,
    ...(cwd !== null ? { cwd } : {}),
    ...(parentSession !== undefined ? { parent_session: parentSession } : {}),
    tool_calls: stats.calls,
    tool_failures: stats.failures,
    store_hint: false,
    // the turn's own id, so this decision and turn.complete's review are the
    // same turn in mbridge's log (it invents "gw-…" per call otherwise)
    ...(turnId !== '' ? { turn_id: turnId } : {}),
    // SP11: the reply before this prompt
    ...(lastAnswer !== null ? { previous_answer: lastAnswer } : {}),
  })
  if (decided !== null && !('failed' in decided)) {
    await update($, stTurn, () => ({ turnId, tier: decided.tier, group: decided.group }))
    await update($, stMainTier, () => decided.tier)
    try {
      await $.ui.status(`mbridge: ${decided.tier} · ${decided.reason}`)
    } catch {
      // status is cosmetic
    }
  } else {
    await update($, stTurn, () => null)
    // SP14: mbridge did not answer in time, or is not reachable at all;
    // the user is on a magpie model — say which one it is
    const why = decided !== null && decided.failed === 'timeout' && reachable ? 'timeout' : decided !== null ? decided.failed : 'unreachable'
    try {
      await $.ui.status(MBRIDGE_STATUS[why])
    } catch {
      // ui.status refused; nothing more to do
    }
  }
  // reported (or failed reporting): start the next turn from zero
  await update($, stToolStats, () => ({ calls: 0, failures: 0 }))
}

export const register: Register = (on, options) => {
  const gateway = String(options.gateway_url ?? 'http://127.0.0.1:3426').replace(/\/$/, '')

  on('session.start', async ($, e, next) => {
    if (typeof e.cwd === 'string' && e.cwd !== '') await update($, stCwd, () => e.cwd)
    // When BASE_URL is not magpie gateway, stay quiet: do not probe or show status
    if (!(await isMagpieGateway($))) return next(e)
    // one reachability probe, which also learns the turn budget (SP10);
    // being down changes nothing else
    if ((await learnBudget($, gateway)) === null) {
      try {
        await $.ui.status('mbridge: 未运行')
      } catch {
        // ui.status refused; nothing more to do
      }
    }
    return next(e)
  })

  // /fork and /branch both report source "fork" (S11); /clear, /resume and
  // /branch reset $.state and this refires, so re-mark on every event
  on('classic.SessionStart', async ($, e, next) => {
    if (!(await isMagpieGateway($))) return next(e)
    await update($, stDerived, () => ({ is: e.source === 'fork', checked: false }))
    return next(e)
  })

  // plan detection (S1's proven read); empty-text turns keep the last value
  on('classic.UserPromptSubmit', async ($, e, next) => {
    if (!(await isMagpieGateway($))) return next(e)
    await update($, stPlanMode, () => e.permission_mode === 'plan')
    return next(e)
  })

  // SP13: turn.start knows the words but not the model. It keeps them, clears
  // what the last turn decided, and leaves the asking to the first main
  // turn.step, where the model is known.
  on('turn.start', async ($, e, next) => {
    if (!(await isMagpieGateway($))) return next(e)
    await update($, stUserTurnId, () => e.turnId)
    if (e.text !== '') {
      await update($, stPrompt, () => e.text)
      await update($, stPending, () => ({ turnId: e.turnId, text: e.text }))
      await update($, stTurn, () => null)
    }
    return next(e)
  })

  on('tool.call', async ($, e, next) => {
    const r = await next(e)
    if (!(await isMagpieGateway($))) return r
    // SP13: stats and PR links go to mbridge only on a turn it routes
    if (e.agentId === undefined && (await read($, stMode)) === 'on') {
      // the engine hands a failed call's flags over at the top level in a
      // session; the test kit hands the wrapped { result: … } verbatim —
      // read both (probed 2026-10-05)
      const inner = (r as { isError?: boolean; text?: string; result?: { isError?: boolean; text?: string } }) ?? {}
      const view = inner.result ?? inner
      const failed = inner.isError === true || view.isError === true
      const text = typeof view.text === 'string' ? view.text : ''
      const stats = await read($, stToolStats)
      await update($, stToolStats, (s) => ({
        calls: s.calls + 1,
        failures: s.failures + (failed ? 1 : 0),
      }))
      if (e.tool === 'Bash') {
        const m = /https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/pull\/\d+/.exec(text)
        if (m !== null) {
          await post($, gateway, '/v1/bridge/feedback', { session: await sessionOf($), kind: 'pr_created', value: m[0] })
        }
      }
    }
    return r
  })

  on('classic.PostModelSwitch', async ($, e, next) => {
    if (!(await isMagpieGateway($))) return next(e)
    // SP13: only leaving group/mbridge is a manual switch worth reporting
    if ((e.source === 'command' || e.source === 'picker') && isRouted(String(e.from_model ?? ''))) {
      await post($, gateway, '/v1/bridge/feedback', {
        session: await sessionOf($),
        kind: 'manual_model_switch',
        value: `${e.from_model}→${e.to_model}`,
      })
    }
    return next(e)
  })

  on('agent.spawn', async ($, e, next) => {
    if (!(await isMagpieGateway($))) {
      if (typeof e.model === 'string' && (splitSuffix(e.model).base === ROUTING_GROUP || splitSuffix(e.model).base.startsWith('group/'))) {
        return next({ ...e, model: 'default' + splitSuffix(e.model).suffix })
      }
      return next(e)
    }
    // 1. fork: dead branch on CC 2.1.288+ — no fork subagent type exists
    //    (S3); kept for the day one does. Forks inherit the parent model.
    // 2. a model Claude already chose is respected.
    if (e.fork || e.model !== undefined) return next(e)
    // SP13: off, or no main turn yet: the client's own aliases decide
    if ((await read($, stMode)) !== 'on') return next(e)
    // 3. R1: the type settles it
    const fixed = FIXED_AGENT[e.subagentType]
    if (fixed !== undefined) return next({ ...e, model: TIER_ALIAS[fixed] })
    // 4. ask the gateway; failure leaves the spawn unchanged
    const session = await $.session.id()
    const { budget } = await turnBudget($, gateway)
    const decided = await decideTurn($, gateway, budget, {
      harness: 'claude-code',
      session,
      prompt: e.prompt,
      agent: e.subagentType,
      store_hint: false,
    })
    if (decided === null || 'failed' in decided) return next(e)
    // 5. spawn with the tier's alias; §4.5's env resolves it to the group
    return next({ ...e, model: TIER_ALIAS[decided.tier] })
  })

  on('turn.complete', async ($, e, next) => {
    if (!(await isMagpieGateway($))) return next(e)
    // SP11: keep the main session's final answer for the next /turn. A main
    // turn that ends without one (interrupted, refused, an API error) clears
    // it: the answer before is not what the user now points at.
    if (e.agentId === undefined) {
      const answer =
        e.reason === 'answer' && !e.isAborted && typeof e.answer === 'string' && e.answer !== ''
          ? clientCut(e.answer)
          : null
      await update($, stLastAnswer, () => answer)
    }
    // SP7 §3.5: the review goes out after a routed main turn that did not
    // end on performance. Fire and forget: the answer is already delivered,
    // and a review that never arrives just means no R3-review next turn.
    if (e.agentId === undefined && !e.isAborted) {
      const turn = await read($, stTurn)
      const prompt = await read($, stPrompt)
      if (turn !== null && turn.tier !== 'performance' && prompt !== null) {
        const stats = await read($, stToolStats)
        void post($, gateway, '/v1/bridge/review', {
          session: await sessionOf($),
          harness: 'claude-code',
          turn_id: e.turnId,
          prompt,
          answer: e.answer,
          tool_calls: stats.calls,
          tool_failures: stats.failures,
        })
      }
    }
    if (e.agentId === undefined) {
      const derived = await read($, stDerived)
      const stored = await read($, stStored)
      if (!derived.is && !stored) {
        await update($, stStored, () => true)
        try {
          const hash = await firstUserHash($)
          if (hash !== null) {
            const session = await sessionOf($)
            const at = await $.clock.now()
            // prune the index to the last 24h, then add this entry ($.store
            // has no enumeration, so the index key is the whole list)
            const idx = ((await $.store.get('qq:first-index')) as Record<string, { session: string; at: number }> | undefined) ?? {}
            const fresh: Record<string, { session: string; at: number }> = {}
            for (const [h, v] of Object.entries(idx)) {
              if (at - v.at < 24 * 3600 * 1000) fresh[h] = v
            }
            fresh[hash] = { session, at }
            await $.store.set('qq:first-index', fresh)
            await $.store.set('qq:first:' + hash, { session, at })
          }
        } catch {
          // storing lineage is best-effort
        }
      }
    }
    return next(e)
  })

  on('turn.step', async function* ($, e, next) {
    if (!(await isMagpieGateway($))) {
      if (e.agentId === undefined) {
        await update($, stMode, () => 'off')
      }
      const { base, suffix } = splitSuffix(e.model)
      if (base === ROUTING_GROUP || base.startsWith('group/')) {
        // When BASE_URL is not magpie gateway, do not forward to mbridge,
        // and default model is not set to mbridge model group (fallback to default)
        return yield* next({ ...e, model: 'default' + suffix })
      }
      return yield* next(e)
    }

    // magpie names the group "group/mbridge[1m]" for a 1M window: compare
    // without the "[…]" suffix and keep it on the rewrite (the engine drops
    // it from the request and sends the 1M beta — checked on CC 2.1.296)
    const { base, suffix } = splitSuffix(e.model)
    if (e.agentId === undefined) {
      // SP13: the first main step of a turn knows the model, so it decides
      // whether this turn is routed, and asks mbridge if it is
      const pending = await read($, stPending)
      if (pending !== null) {
        await update($, stPending, () => null)
        const routed = isRouted(e.model)
        await update($, stMode, () => (routed ? 'on' : 'off'))
        if (routed) await decideMain($, gateway, pending.text, pending.turnId)
      } else if ((await read($, stMode)) === null) {
        await update($, stMode, () => (isRouted(e.model) ? 'on' : 'off'))
      }
    }
    if (base !== ROUTING_GROUP) return yield* next(e)
    if (e.agentId === undefined) {
      // Compaction: Claude Code's auto-compact summarization request is an
      // internal turn — it skips turn.start and goes straight to turn.step
      // with a fresh turnId. It is heavy comprehension work, so it runs on
      // balanced whatever the last user turn used.
      const pending = await read($, stPending)
      const turn = await read($, stTurn)
      const userTurnId = await read($, stUserTurnId)
      if (pending === null && turn !== null && userTurnId !== e.turnId && (await read($, stMode)) === 'on') {
        return yield* next({ ...e, model: tierGroup('balanced') + suffix })
      }
    }
    if (e.agentId !== undefined) {
      // an agent that inherited the main model pins to the main tier at
      // first sight and never follows the main session's later moves
      const pinned = (await read($, stAgentTier))[e.agentId]
      if (pinned !== undefined) return yield* next({ ...e, model: tierGroup(pinned) + suffix })
      const main = await read($, stMainTier)
      if (main === null) return yield* next(e) // nothing to pin to yet
      const id = e.agentId
      await update($, stAgentTier, (t) => ({ ...t, [id]: main }))
      return yield* next({ ...e, model: tierGroup(main) + suffix })
    }
    const turn = await read($, stTurn)
    if (turn === null) return yield* next(e) // gateway fallback mode
    return yield* next({ ...e, model: turn.group + suffix })
  })
}

/** The session id, or "" when even that fails. */
async function sessionOf($: any): Promise<string> {
  try {
    return await $.session.id()
  } catch {
    return ''
  }
}

/** fire-and-forget POST to the gateway; swallows every error. */
async function post($: any, gateway: string, path: string, body: unknown): Promise<void> {
  try {
    await $.http.fetch(gateway + path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
  } catch {
    // feedback is best-effort
  }
}

/** The /turn call raced against budgetMs; null on failure/timeout. */
async function decideTurn(
  $: any,
  gateway: string,
  budgetMs: number,
  body: Record<string, unknown>,
): Promise<{ tier: Tier; group: string; reason: string } | { failed: keyof typeof MBRIDGE_STATUS } | null> {
  try {
    const res = await Promise.race([
      $.http.fetch(gateway + '/v1/bridge/turn', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      }),
      $.clock.sleep(budgetMs).then(() => 'timeout' as const),
    ])
    if (res === 'timeout') return { failed: 'timeout' }
    if (!res.ok) return { failed: 'error' }
    const parsed = JSON.parse(res.text) as { tier?: string; group?: string; reason?: string }
    if (typeof parsed.tier !== 'string' || typeof parsed.group !== 'string') return { failed: 'error' }
    return {
      tier: parsed.tier as Tier,
      group: parsed.group,
      reason: typeof parsed.reason === 'string' ? parsed.reason : '',
    }
  } catch {
    return { failed: 'unreachable' }
  }
}

/** GET /v1/bridge/router (SP10): stores and returns the turn budget — 1500
 *  from an mbridge that names none — or null when mbridge did not answer
 *  within 500 ms (nothing stored, so the next turn asks again). */
async function learnBudget($: any, gateway: string): Promise<number | null> {
  try {
    const res = await Promise.race([
      $.http.fetch(gateway + '/v1/bridge/router', { method: 'GET' }),
      $.clock.sleep(PROBE_MS).then(() => 'timeout' as const),
    ])
    if (res === 'timeout' || !res.ok) return null
    let budget: number | null = null
    try {
      budget = clampBudget((JSON.parse(res.text) as { turn_budget_ms?: unknown }).turn_budget_ms)
    } catch {
      budget = null
    }
    const b = budget ?? TURN_BUDGET_MS
    await update($, stTurnBudget, () => b)
    return b
  } catch {
    return null
  }
}

/** SP10: the budget this turn may wait. Learned at session.start; when that
 *  probe failed, or /clear and the like reset $.state, ask again here.
 * reachable says whether mbridge ever answered: a turn that times out while
 * mbridge has answered before is a slow classifier, not a dead gateway. */
async function turnBudget($: any, gateway: string): Promise<{ budget: number; reachable: boolean }> {
  const stored = await read($, stTurnBudget)
  if (stored !== null) return { budget: stored, reachable: true }
  const learned = await learnBudget($, gateway)
  if (learned !== null) return { budget: learned, reachable: true }
  return { budget: TURN_BUDGET_MS, reachable: false }
}

/** SP11: at most 4000 characters of a previous answer, the first 1000 and
 *  the last 3000; mbridge cuts further. */
function clientCut(s: string): string {
  const cs = Array.from(s)
  return cs.length > 4000 ? cs.slice(0, 1000).join('') + '\n…\n' + cs.slice(-3000).join('') : s
}
