import type { DashboardView, Round, Status } from "./types"

// A slow region's result can arrive after the next rounds have started.
const ROUNDS_KEPT = 5

export function applyUpdate(
  d: DashboardView,
  key: string,
  u: {
    status: Status
    round: Round
    checkedAt: string | null
    responseTimeMs: number
  },
): DashboardView {
  return {
    ...d,
    sections: d.sections.map((s) => ({
      ...s,
      endpoints: s.endpoints.map((e) => {
        if (e.key !== key) return e
        // Count the check into the newest bar so it moves without a reload.
        // Another region's result replaces what its round counted as before.
        const rounds = e.liveRounds ?? []
        const counted = rounds.find((r) => r.slot === u.round.slot) ?? { checks: 0, successes: 0, maintenance: 0 }
        const history = e.history.slice()
        const last = history[history.length - 1]
        if (last) {
          const rt =
            u.round.successes > counted.successes
              ? {
                  avgMs: (last.avgMs * last.successes + u.responseTimeMs) / (last.successes + 1),
                  minMs: last.successes ? Math.min(last.minMs, u.responseTimeMs) : u.responseTimeMs,
                  maxMs: Math.max(last.maxMs, u.responseTimeMs),
                }
              : {}
          // Response times only count successful checks, like the rollups.
          history[history.length - 1] = {
            ...last,
            checks: last.checks + u.round.checks - counted.checks,
            successes: last.successes + u.round.successes - counted.successes,
            maintenance: last.maintenance + u.round.maintenance - counted.maintenance,
            ...rt,
          }
        }
        const checks = history.reduce((n, b) => n + b.checks, 0)
        const successes = history.reduce((n, b) => n + b.successes, 0)
        return {
          ...e,
          status: u.status,
          uptime: checks > 0 ? successes / checks : 0,
          lastCheckedAt: u.checkedAt,
          lastResponseTimeMs: u.responseTimeMs,
          history,
          liveRounds: [u.round, ...rounds.filter((r) => r.slot !== u.round.slot)].slice(0, ROUNDS_KEPT),
        }
      }),
    })),
  }
}
