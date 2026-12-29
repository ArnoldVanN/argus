import { Code, ConnectError } from "@connectrpc/connect"
import { beforeEach, expect, it, vi } from "vitest"
import { editorError } from "./editor"

vi.mock("server-only", () => ({}))
vi.mock("next/cache", () => ({}))
vi.mock("./api", () => ({}))
vi.mock("./session", () => ({}))

beforeEach(() => {
  vi.spyOn(console, "error").mockImplementation(() => {})
})

it.each([
  ["a timeout", new ConnectError("the operation timed out", Code.DeadlineExceeded)],
  ["a dropped connection", new ConnectError("socket hang up", Code.Unavailable)],
])("says the change may be saved after %s", (_, err) => {
  expect(editorError(err)).toMatch(/may already be saved/)
})

it.each([
  ["a refused change", new ConnectError("title is required", Code.InvalidArgument), "title is required"],
  [
    "a failed proposal",
    new ConnectError("gitops: no access", Code.Unavailable),
    "Couldn't propose the change: no access",
  ],
  ["a server error", new ConnectError("boom", Code.Internal), "Argus's API couldn't save the change. Try again."],
])("reports %s", (_, err, message) => {
  expect(editorError(err)).toBe(message)
})
