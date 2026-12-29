import { NextRequest } from "next/server"
import { afterEach, expect, it, vi } from "vitest"
import { POST } from "./[...path]/route"

vi.mock("server-only", () => ({}))

afterEach(() => vi.unstubAllGlobals())

// Agents reach argus through this route wherever nothing sends /rpc straight to
// the API.
it("forwards an agent's token", async () => {
  const upstream = vi.fn((_url: string, _init: RequestInit) => Promise.resolve(new Response("{}")))
  vi.stubGlobal("fetch", upstream)
  const call = (headers: Record<string, string>) =>
    POST(new NextRequest("http://status.test/rpc/argus.agent.v1.AgentService/Sync", { method: "POST", headers }), {
      params: Promise.resolve({ path: ["argus.agent.v1.AgentService", "Sync"] }),
    })
  await call({ authorization: "Bearer token" })
  await call({ cookie: "session=secret" })

  const sent = upstream.mock.calls.map(([, init]) => new Headers(init.headers))
  expect(upstream.mock.calls[0][0]).toMatch(/\/argus\.agent\.v1\.AgentService\/Sync$/)
  expect(sent.map((h) => h.get("authorization"))).toEqual(["Bearer token", null])
  expect(sent[1].get("cookie")).toBeNull()
})
