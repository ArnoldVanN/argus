// @vitest-environment jsdom
import { Code, ConnectError, createClient, createRouterTransport } from "@connectrpc/connect"
import { IncidentService } from "@argus/protos/incidents"
import { cleanup, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { emptyIncident } from "@/lib/incident-form"
import { createIncident, postUpdate } from "./actions"
import { NewIncidentForm } from "./NewIncidentForm"
import { UpdateForm } from "./UpdateForm"

vi.mock("./actions", { spy: true })
vi.mock("@/lib/editor", () => ({
  currentEditor: async () => ({ sid: "s" }),
  editorError: () => "Argus's API couldn't save the change. Try again.",
  invalidateAfterEdit: () => {},
}))

const api = vi.fn<(r: { requestId: string; message: string }) => object>()
const transport = createRouterTransport(({ service }) => {
  service(IncidentService, { createIncident: (r) => api(r), postStatusUpdate: (r) => api(r) })
})
vi.mock("@/lib/api", () => ({ incidentClient: () => createClient(IncidentService, transport) }))

// Radix's checkbox needs it, and jsdom has none.
vi.stubGlobal(
  "ResizeObserver",
  class {
    observe() {}
    unobserve() {}
    disconnect() {}
  },
)

const timeout = () => {
  throw new ConnectError("timed out", Code.DeadlineExceeded)
}

beforeEach(() => {
  api.mockReset().mockImplementation(timeout)
})
afterEach(cleanup)

const newIncident = () => (
  <NewIncidentForm initial={{ ...emptyIncident("main"), title: "Down" }} sites={[]} endpoints={[]} cancelHref="/" />
)
const newUpdate = () => (
  <UpdateForm
    kind="incident"
    incidentId="1"
    initial={{ status: "investigating", message: "", timezone: "UTC", postedAt: "", notify: true }}
  />
)
const forms = [
  ["incident", newIncident, "First update", "Post incident", createIncident],
  ["update", newUpdate, "Message", "Post update", postUpdate],
] as const

const field = (label: string) => screen.getByLabelText<HTMLTextAreaElement>(label)
const submit = async (name: string, times: number) => {
  await userEvent.click(await screen.findByRole("button", { name }))
  await waitFor(() => expect(api).toHaveBeenCalledTimes(times))
}
const sentIds = () => api.mock.calls.map(([r]) => r.requestId)

it.each(forms)("repeats an %s with the same ID, until it's edited", async (_, form, label, button) => {
  render(form())
  await userEvent.type(field(label), "Looking")
  await submit(button, 1)
  await screen.findByText(/Try again/)
  await submit(button, 2)
  await screen.findByRole("button", { name: button })
  await userEvent.type(field(label), " into it")
  await submit(button, 3)
  const [first, repeated, edited] = sentIds()
  expect(first).toMatch(/^\w{10,100}$/)
  expect(repeated).toBe(first)
  expect(edited).not.toBe(first)
})

it.each(forms)(
  "keeps the text and the ID of an %s when the connection is lost",
  async (_, form, label, button, action) => {
    render(form())
    await userEvent.type(field(label), "Looking")
    await submit(button, 1)
    vi.mocked(action).mockRejectedValueOnce(new TypeError("Failed to fetch"))
    await userEvent.click(await screen.findByRole("button", { name: button }))
    await screen.findByText(/Argus didn't answer/)
    expect(field(label).value).toBe("Looking")
    await submit(button, 2)
    expect(sentIds()[1]).toBe(sentIds()[0])
  },
)

it("posts a second update with the same text as a new one", async () => {
  api.mockReturnValue({})
  render(newUpdate())
  for (const times of [1, 2]) {
    await userEvent.type(field("Message"), "Still looking")
    await submit("Post update", times)
    await waitFor(() => expect(field("Message").value).toBe(""))
  }
  expect(sentIds()[1]).not.toBe(sentIds()[0])
})
