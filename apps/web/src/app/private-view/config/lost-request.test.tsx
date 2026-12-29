// @vitest-environment jsdom
import { cleanup, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { redirect } from "next/navigation"
import { UnrecognizedActionError } from "next/dist/client/components/unrecognized-action-error"
import { afterEach, expect, it, vi } from "vitest"
import { emptyDashboard } from "@/lib/dashboard-form"
import { emptyEndpoint } from "@/lib/endpoint-form"
import { NO_ANSWER } from "@/lib/form-fields"
import { catchLostRequest, type Saved } from "@/lib/lost-request"
import { emptyMaintenance } from "@/lib/maintenance-form"
import { emptySite } from "@/lib/site-form"
import { emptyTarget } from "@/lib/target-form"
import { DashboardForm } from "./dashboards/DashboardForm"
import { EndpointForm } from "./EndpointForm"
import { DetailsForm } from "./incidents/DetailsForm"
import { Timeline } from "./incidents/Timeline"
import { MaintenanceForm } from "./maintenance/MaintenanceForm"
import { ConfirmButton } from "./regions/ConfirmButton"
import { NewTokenButton } from "./regions/NewTokenButton"
import { SecretDialog } from "./secrets/SecretDialog"
import { SecretTable } from "./secrets/SecretTable"
import { NewSiteDialog } from "./sites/NewSiteDialog"
import { SiteForm } from "./sites/SiteForm"
import { TargetForm } from "./targets/TargetForm"

const lost = vi.hoisted(() => vi.fn((): Promise<Saved> => Promise.reject(new TypeError("Failed to fetch"))))

vi.mock("next/navigation", async (original) => ({ ...(await original<object>()), useRouter: vi.fn() }))
vi.mock("./actions", () => ({ saveEndpoint: lost }))
vi.mock("./dashboards/actions", () => ({ saveDashboard: lost }))
vi.mock("./incidents/actions", () => ({ editIncident: lost, deleteUpdate: lost }))
vi.mock("./maintenance/actions", () => ({ saveWindow: lost }))
vi.mock("./regions/actions", () => ({ createRegionToken: lost }))
vi.mock("./secrets/actions", () => ({ deleteSecret: lost, saveSecret: lost }))
vi.mock("./sites/actions", () => ({ saveSite: lost }))
vi.mock("./targets/actions", () => ({ saveTarget: lost }))
vi.mock("./templates/actions", () => ({}))

// Radix's checkbox needs it, and jsdom has none.
vi.stubGlobal(
  "ResizeObserver",
  class {
    observe() {}
    unobserve() {}
    disconnect() {}
  },
)

// Radix's select calls it on the open options, and jsdom has none.
Element.prototype.scrollIntoView = () => {}

afterEach(() => {
  cleanup()
  lost.mockReset()
})

it.each([
  [
    "endpoint",
    <EndpointForm
      key="form"
      initial={{ ...emptyEndpoint, key: "web", name: "Web", url: "https://acme.com" }}
      existing
      targets={[]}
      regions={[]}
      sites={[]}
      cancelHref="/"
    />,
    "Description",
    "Save",
  ],
  [
    "site",
    <SiteForm
      key="form"
      initial={{ ...emptySite, key: "main", hosts: "acme.com", dashboards: ["main"] }}
      existing
      dashboards={[{ key: "main", label: "Main" }]}
      takenHosts={{}}
      cancelHref="/"
    />,
    "Title",
    "Save",
  ],
  [
    "dashboard",
    <DashboardForm
      key="form"
      initial={{ ...emptyDashboard, key: "main", title: "Main", sections: [{ title: "", endpoints: ["web"] }] }}
      existing
      endpoints={[{ key: "web", label: "Web" }]}
      sites={[]}
      templates={[]}
      cancelHref="/"
    />,
    "Description",
    "Save",
  ],
  [
    "alert target",
    <TargetForm
      key="form"
      initial={{ ...emptyTarget, key: "ops", type: "webhook", url: "https://acme.com/" }}
      existing
      sites={[]}
      cancelHref="/"
    />,
    "Webhook URL",
    "Save",
  ],
  [
    "maintenance window",
    <MaintenanceForm
      key="form"
      initial={{ ...emptyMaintenance, key: "move", title: "Move", endpoints: ["web"], start: "2027-01-05T10:00" }}
      existing
      endpoints={[{ key: "web", label: "Web" }]}
      sites={[]}
      templates={[]}
      cancelHref="/"
    />,
    "Description",
    "Save",
  ],
  [
    "incident",
    <DetailsForm
      key="form"
      id="1"
      initial={{ kind: "incident", title: "Down", endpoints: [], timezone: "UTC", start: "", end: "" }}
      endpoints={[]}
    />,
    "Title",
    "Save details",
  ],
])("a lost connection keeps what was typed in the %s form", async (_, form, label, save) => {
  render(form)
  if (!screen.queryByRole("button", { name: save }))
    await userEvent.click(screen.getByRole("button", { name: "Details" }))
  const field = () => screen.getByLabelText<HTMLInputElement>(new RegExp(`^${label}`))
  await userEvent.type(field(), "typed")
  await userEvent.click(screen.getByRole("button", { name: save }))
  expect(await screen.findByText(NO_ANSWER)).toBeDefined()
  expect(field().value).toMatch(/typed$/)
})

const update = (id: string) => ({
  id,
  status: "investigating" as const,
  message: "Looking",
  postedAt: "2026-12-29T10:00:00Z",
})

it.each([
  [
    "deletes an incident's update",
    <Timeline
      key="button"
      incident={{
        id: "1",
        kind: "incident",
        title: "Down",
        status: "investigating",
        startedAt: "2026-12-29T10:00:00Z",
        resolvedAt: null,
        endsAt: null,
        endpoints: [],
        updates: [update("1"), update("2")],
      }}
    />,
    ["Delete"],
  ],
  [
    "deletes a region",
    <ConfirmButton
      key="button"
      label="Delete"
      pendingLabel="Deleting…"
      title="Delete region eu"
      description="Its tokens are revoked."
      action={lost}
    />,
    ["Delete", "Delete"],
  ],
  [
    "deletes a secret",
    <SecretTable key="button" rows={[{ name: "TOKEN", site: "", updated: "", usedBy: [] }]} />,
    ["Delete", "Delete secret"],
  ],
])("a lost connection is reported by the button that %s", async (_, button, presses) => {
  render(button)
  for (const name of presses) await userEvent.click(screen.getAllByRole("button", { name })[0])
  expect(await screen.findByText(NO_ANSWER)).toBeDefined()
})

it("a lost connection keeps what was typed in a dialog", async () => {
  render(<NewSiteDialog name="" open onOpenChange={() => {}} onCreated={() => {}} />)
  await userEvent.type(screen.getByLabelText(/^Key/), "shop")
  await userEvent.type(screen.getByLabelText(/^Hosts/), "shop.test")
  await userEvent.click(screen.getByRole("button", { name: "Create" }))
  expect(await screen.findByText(NO_ANSWER)).toBeDefined()
  expect(screen.getByLabelText<HTMLInputElement>(/^Key/).value).toBe("shop")
})

async function loseSave(button: string) {
  const save = screen.getByRole<HTMLButtonElement>("button", { name: button })
  await userEvent.click(save)
  expect(await screen.findByText(NO_ANSWER)).toBeDefined()
  await waitFor(() => expect(save.disabled).toBe(false))
  return save
}

const EARLIER_ATTEMPT = /already in use, possibly because your earlier attempt was saved/

it.each([
  [
    "endpoint",
    <EndpointForm
      key="form"
      initial={{ ...emptyEndpoint, key: "web", name: "Web", url: "https://acme.com" }}
      targets={[]}
      regions={[]}
      sites={[]}
      cancelHref="/"
    />,
  ],
  [
    "site",
    <SiteForm
      key="form"
      initial={{ ...emptySite, key: "main", hosts: "acme.com", dashboards: ["main"] }}
      dashboards={[{ key: "main", label: "Main" }]}
      takenHosts={{}}
      cancelHref="/"
    />,
  ],
  [
    "dashboard",
    <DashboardForm
      key="form"
      initial={{ ...emptyDashboard, key: "main", title: "Main", sections: [{ title: "", endpoints: ["web"] }] }}
      endpoints={[{ key: "web", label: "Web" }]}
      sites={[]}
      templates={[]}
      cancelHref="/"
    />,
  ],
  [
    "alert target",
    <TargetForm
      key="form"
      initial={{ ...emptyTarget, key: "ops", type: "webhook", url: "https://acme.com/" }}
      sites={[]}
      cancelHref="/"
    />,
  ],
  [
    "maintenance window",
    <MaintenanceForm
      key="form"
      initial={{ ...emptyMaintenance, key: "move", title: "Move", endpoints: ["web"], start: "2027-01-05T10:00" }}
      endpoints={[{ key: "web", label: "Web" }]}
      sites={[]}
      templates={[]}
      cancelHref="/"
    />,
  ],
])("creating the %s again after a lost connection says the first attempt may be saved", async (_, form) => {
  render(form)
  const save = await loseSave("Save")
  lost.mockResolvedValueOnce({ fieldErrors: { key: "Already has this key" } })
  await userEvent.click(save)
  expect(await screen.findByText(EARLIER_ATTEMPT)).toBeDefined()
})

it("creating a secret again after a lost connection says the first attempt may be saved", async () => {
  render(<SecretDialog open onOpenChange={() => {}} sites={[]} />)
  await userEvent.type(screen.getByLabelText(/^Name/), "TOKEN")
  await userEvent.type(screen.getByLabelText(/^Value/), "x")
  const save = await loseSave("Create")
  lost.mockResolvedValueOnce({ fieldErrors: { name: "Already has this name" } })
  await userEvent.click(save)
  expect(await screen.findByText(EARLIER_ATTEMPT)).toBeDefined()
})

it("a key the lost request didn't use is reported as another item's", async () => {
  render(<NewSiteDialog name="shop" open onOpenChange={() => {}} onCreated={() => {}} />)
  await userEvent.type(screen.getByLabelText(/^Hosts/), "shop.test")
  const save = await loseSave("Create")
  await userEvent.type(screen.getByLabelText(/^Key/), "-2")
  lost.mockResolvedValueOnce({ fieldErrors: { key: "Already has this key" } })
  await userEvent.click(save)
  expect(await screen.findByText("Already has this key")).toBeDefined()
  expect(screen.queryByText(EARLIER_ATTEMPT)).toBeNull()
})

it("a key the lost request used on another site is reported as another item's", async () => {
  render(<SecretDialog open onOpenChange={() => {}} sites={["shop"]} />)
  await userEvent.type(screen.getByLabelText(/^Name/), "TOKEN")
  await userEvent.type(screen.getByLabelText(/^Value/), "x")
  const save = await loseSave("Create")
  await userEvent.click(screen.getByLabelText(/^Site/))
  await userEvent.click(await screen.findByRole("option", { name: "shop" }))
  lost.mockResolvedValueOnce({ fieldErrors: { name: "Already has this name" } })
  await userEvent.click(save)
  expect(await screen.findByText("Already has this name")).toBeDefined()
  expect(screen.queryByText(EARLIER_ATTEMPT)).toBeNull()
})

it.each([
  ["a lost connection", () => Promise.reject(new TypeError("Failed to fetch"))],
  ["an API that didn't answer", () => Promise.resolve({ error: NO_ANSWER })],
])("creating a region token after %s asks to revoke the new token", async (_, answer) => {
  lost.mockImplementationOnce(answer)
  render(<NewTokenButton region="eu" />)
  await userEvent.click(screen.getByRole("button", { name: "New token" }))
  await userEvent.type(screen.getByLabelText(/^Name/), "agent")
  await userEvent.click(screen.getByRole("button", { name: "Create" }))
  expect(await screen.findByText(/If the new token is listed, revoke it/)).toBeDefined()
  expect(screen.queryByText(NO_ANSWER)).toBeNull()
})

it("a page from before an update asks for a reload, since trying again can't work", async () => {
  const outdated = new UnrecognizedActionError('Server Action "x" was not found on the server.')
  expect(await catchLostRequest(Promise.reject(outdated))).toEqual({
    error: expect.stringContaining("reload the page"),
  })
})

it("still follows an action's redirect", async () => {
  await expect(catchLostRequest((async () => redirect("/config"))())).rejects.toThrow("NEXT_REDIRECT")
})
