import { Code, ConnectError } from "@connectrpc/connect"
import { expect, it, vi } from "vitest"
import { setUserBlocked } from "./actions"

vi.mock("server-only", () => ({}))
vi.mock("@/lib/session", () => ({ viewerWith: async () => ({ sid: "s" }) }))
vi.mock("@/lib/api", () => ({
  userClient: () => ({ setUserBlocked: () => Promise.reject(new ConnectError("sign-out failed", Code.Aborted)) }),
}))

it("reloads the user when they're blocked but still signed in", async () => {
  const form = new FormData()
  form.set("subject", "oidc:bob")
  form.set("blocked", "true")
  await expect(setUserBlocked({}, form)).rejects.toMatchObject({
    digest: expect.stringContaining(";/internal/users/oidc%3Abob;"),
  })
})
