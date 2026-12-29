import { NextRequest } from "next/server"
import { expect, it, vi } from "vitest"
import { proxy } from "./proxy"

vi.mock("./lib/site-lookup", () => ({ siteAccess: async () => null }))

const send = (init: { method: string; headers?: Record<string, string> }) =>
  proxy(new NextRequest("https://status.test/internal/config", init))

it("redirects a signed-out visitor to the login page", async () => {
  const res = await send({ method: "GET" })
  expect(res.headers.get("location")).toBe("https://status.test/auth/login?next=%2Finternal%2Fconfig")
})

it("lets a signed-out viewer's action run, so it can say why it's refused", async () => {
  const res = await send({ method: "POST", headers: { "next-action": "a" } })
  expect(res.headers.get("location")).toBeNull()
  expect(res.headers.get("x-middleware-rewrite")).toBe("https://status.test/private-view/config")
})
