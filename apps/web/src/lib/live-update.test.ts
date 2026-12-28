import { expect, test } from "vitest"
import { applyUpdate } from "./live-update"
import type { Bucket, DashboardView, Round } from "./types"

const bucket = (checks: number, successes: number): Bucket => ({
  start: "2026-12-28T00:00:00.000Z",
  checks,
  successes,
  maintenance: 0,
  avgMs: successes ? 100 : 0,
  minMs: successes ? 100 : 0,
  maxMs: successes ? 100 : 0,
})

const passed = (slot: string): Round => ({ slot, checks: 1, successes: 1, maintenance: 0 })
const failed = (slot: string): Round => ({ slot, checks: 1, successes: 0, maintenance: 0 })
const undecided = (slot: string): Round => ({ slot, checks: 0, successes: 0, maintenance: 0 })
const maintenance = (slot: string): Round => ({ slot, checks: 0, successes: 0, maintenance: 1 })

function dashboard(history: Bucket[]): DashboardView {
  const endpoint = (key: string) => ({
    key,
    name: key,
    description: "",
    links: [],
    status: "up" as const,
    lastCheckedAt: null,
    lastResponseTimeMs: 0,
    uptime: 1,
    history,
  })
  return {
    key: "main",
    title: "Main",
    visibility: "public",
    description: "",
    range: "24h",
    sections: [{ title: "", endpoints: [endpoint("api"), endpoint("web")] }],
    customCss: "",
    maintenance: [],
    incidents: [],
  }
}

function apply(history: Bucket[], rounds: Round[], responseTimeMs = 100) {
  const updated = rounds.reduce(
    (d, round) => applyUpdate(d, "api", { status: "up", round, checkedAt: null, responseTimeMs }),
    dashboard(history),
  )
  const [api, web] = updated.sections[0].endpoints
  return { api, web, newest: api.history[api.history.length - 1] }
}

test("counts a check into the newest bar of its endpoint only", () => {
  const { api, web, newest } = apply([bucket(5, 5), bucket(4, 4)], [failed("1")])
  expect([newest.checks, newest.successes]).toEqual([5, 4])
  expect(api.history[0]).toEqual(bucket(5, 5))
  expect(api.uptime).toBe(0.9)
  expect(web.history).toEqual([bucket(5, 5), bucket(4, 4)])
  expect(web.uptime).toBe(1)
})

test("counts several regions' results in one round once", () => {
  const { newest } = apply([bucket(4, 4)], [passed("1"), passed("1"), passed("1")])
  expect([newest.checks, newest.successes]).toEqual([5, 5])
})

test("replaces a round that another region's result makes fail", () => {
  const { newest } = apply([bucket(4, 4)], [passed("1"), failed("1")])
  expect([newest.checks, newest.successes]).toEqual([5, 4])
})

test("replaces an earlier round when a slow region reports late", () => {
  const { newest } = apply([bucket(0, 0)], [passed("5"), passed("6"), failed("5"), passed("6")])
  expect([newest.checks, newest.successes]).toEqual([2, 1])
})

test("handles a failed round whose earlier result isn't in the page", () => {
  const { api, newest } = apply([bucket(0, 0)], [failed("1"), passed("2")])
  expect([newest.checks, newest.successes, newest.avgMs]).toEqual([2, 1, 100])
  expect(api.uptime).toBe(0.5)
})

test("adds only successful checks to the response times", () => {
  const { newest: afterPass } = apply([bucket(1, 1)], [passed("1")], 300)
  expect([afterPass.avgMs, afterPass.minMs, afterPass.maxMs]).toEqual([200, 100, 300])
  const { newest: afterFailure } = apply([bucket(1, 1)], [failed("1")], 300)
  expect([afterFailure.avgMs, afterFailure.minMs, afterFailure.maxMs]).toEqual([100, 100, 100])
})

test("leaves undecided and maintenance rounds out of uptime", () => {
  const { api, newest } = apply([bucket(4, 3)], [undecided("1"), maintenance("2")])
  expect([newest.checks, newest.successes, newest.maintenance]).toEqual([4, 3, 1])
  expect(api.uptime).toBe(0.75)
})

test("reports no uptime as 0 without checks", () => {
  expect(apply([bucket(0, 0)], [undecided("1")]).api.uptime).toBe(0)
})
