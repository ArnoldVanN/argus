// @vitest-environment jsdom
import { cleanup, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, it, vi } from "vitest"
import { ALERT_DEFAULTS, emptyEndpoint } from "@/lib/endpoint-form"
import { EndpointForm } from "./EndpointForm"

vi.mock("next/navigation", () => ({ useRouter: vi.fn() }))
vi.mock("./actions", () => ({
  saveEndpoint: async () => ({ fieldErrors: { key: "Another endpoint already has this key" } }),
}))
vi.mock("./sites/actions", () => ({}))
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

afterEach(cleanup)

const alertTo = (target: string) => ({
  target,
  ...ALERT_DEFAULTS,
  sendOnResolved: true,
  sendOnDegraded: true,
  sendOnDisrupted: false,
  description: "",
})

const targets = [
  { key: "ops", site: "", type: "slack" },
  { key: "oncall", site: "shop", type: "slack" },
]

it.each([
  ["a global target", "ops", "shop", false, false],
  ["its site's target", "oncall", "shop", false, false],
  ["another site's target", "oncall", "blog", false, true],
  ["a removed target", "gone", "shop", false, true],
  ["a removed target in a template", "gone", "", true, true],
])("marks an alert's target when it can't be used: %s", (_, target, site, template, marked) => {
  render(
    <EndpointForm
      initial={{ ...emptyEndpoint, site, alerts: [alertTo(target)] }}
      existing
      template={template}
      targets={targets}
      regions={[]}
      sites={["shop", "blog"]}
      cancelHref="/"
    />,
  )
  const picker = screen.getByLabelText("Send to")
  expect(picker.textContent).toBe(target)
  expect(picker.getAttribute("aria-invalid")).toBe(String(marked))
  expect(screen.queryAllByText(/No alert is sent to this target/)).toHaveLength(marked ? 1 : 0)
})

const renderWithRegions = (type: string, regions: string[]) =>
  render(
    <EndpointForm
      initial={{ ...emptyEndpoint, type, regions, alerts: [alertTo("ops")] }}
      existing
      targets={targets}
      regions={["home", "eu"].map((key) => ({ key, label: key }))}
      sites={[]}
      cancelHref="/"
    />,
  )

const shown = () =>
  ["Quorum", "Send when disrupted"].filter((label) => screen.queryByLabelText(label, { exact: false }))

it("only has a quorum and disrupted alerts with several regions", async () => {
  renderWithRegions("http", ["home", "eu"])
  expect(shown()).toEqual(["Quorum", "Send when disrupted"])
  await userEvent.click(screen.getByLabelText("Remove eu"))
  expect(shown()).toEqual([])
})

it("has no regions for a push endpoint", () => {
  renderWithRegions("push", ["home", "eu"])
  expect(shown()).toEqual([])
  expect(screen.queryByText("Regions")).toBeNull()
})

it("marks a region that no longer exists", () => {
  renderWithRegions("http", ["home", "gone"])
  expect(screen.getAllByText("No such region")).toHaveLength(1)
})

it("shows an error only once the click that left the field is over", async () => {
  renderWithRegions("http", ["home", "eu"])
  await userEvent.type(screen.getByLabelText("Quorum", { exact: false }), "3")
  await userEvent.click(screen.getByLabelText("Send when disrupted"))
  expect(screen.queryByText("At most the number of regions, 2")).toBeNull()
  expect(await screen.findByText("At most the number of regions, 2")).toBeTruthy()
})

it("opens a collapsed section with an error on save", async () => {
  render(
    <EndpointForm
      initial={{
        ...emptyEndpoint,
        key: "api",
        name: "API",
        url: "https://api.test",
        regions: ["eu"],
        tlsCaFile: "/ca",
      }}
      existing
      targets={targets}
      regions={[]}
      sites={[]}
      cancelHref="/"
    />,
  )
  const section = screen.getByRole("button", { name: /^Connection options/ })
  await userEvent.click(section)
  expect(section.getAttribute("aria-expanded")).toBe("false")
  await userEvent.click(screen.getByRole("button", { name: "Save" }))
  await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("CA file", { exact: false })))
  expect(section.getAttribute("aria-expanded")).toBe("true")
})

it("focuses a select with an error on save", async () => {
  render(
    <EndpointForm
      initial={{ ...emptyEndpoint, key: "web", name: "Web" }}
      template
      targets={targets}
      regions={[]}
      sites={[]}
      cancelHref="/"
    />,
  )
  await userEvent.click(screen.getByRole("button", { name: "Save" }))
  await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Type")))
})

it("checks the quorum and TLS files again when the regions change", async () => {
  renderWithRegions("http", ["home", "eu"])
  await userEvent.click(screen.getByRole("button", { name: /^Connection options/ }))
  await userEvent.type(screen.getByLabelText("CA file", { exact: false }), "/ca")
  await userEvent.tab()
  expect(await screen.findByText(/^Needs home as the only region/)).toBeTruthy()
  await userEvent.click(screen.getByLabelText("Remove eu"))
  await waitFor(() => expect(screen.queryByText(/^Needs home as the only region/)).toBeNull())
})

it("focuses the field of an error from the API", async () => {
  render(
    <EndpointForm
      initial={{ ...emptyEndpoint, key: "api", name: "API", url: "https://api.test" }}
      targets={targets}
      regions={[]}
      sites={[]}
      cancelHref="/"
    />,
  )
  await userEvent.click(screen.getByRole("button", { name: "Save" }))
  expect(await screen.findByText("Another endpoint already has this key")).toBeTruthy()
  await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText("Key")))
})

it("no longer needs a client key once its certificate is removed", async () => {
  renderWithRegions("http", [])
  await userEvent.click(screen.getByRole("button", { name: /^Connection options/ }))
  const certificate = screen.getByLabelText("Client certificate file", { exact: false })
  await userEvent.type(certificate, "/c.pem")
  await userEvent.click(screen.getByLabelText("Client key file", { exact: false }))
  await userEvent.tab()
  expect(await screen.findByText("Required with a client certificate file")).toBeTruthy()
  await userEvent.clear(certificate)
  await waitFor(() => expect(screen.queryByText("Required with a client certificate file")).toBeNull())
})

it("doesn't move a removed alert's error to the next alert", async () => {
  render(
    <EndpointForm
      initial={{ ...emptyEndpoint, alerts: [alertTo("ops"), alertTo("ops")] }}
      existing
      targets={targets}
      regions={[]}
      sites={[]}
      cancelHref="/"
    />,
  )
  // The endpoint's own threshold comes before the alerts'.
  const threshold = screen.getAllByLabelText("Failure threshold")[1]
  await userEvent.clear(threshold)
  await userEvent.type(threshold, "0")
  await userEvent.tab()
  await new Promise((resolve) => setTimeout(resolve, 50))
  await userEvent.click(screen.getAllByRole("button", { name: "Remove alert" })[0])
  await new Promise((resolve) => setTimeout(resolve, 400))
  expect(screen.getAllByRole("button", { name: "Remove alert" })).toHaveLength(1)
  expect(screen.queryAllByRole("alert")).toHaveLength(0)
})

it("keeps a section with an error collapsed until the form is saved", async () => {
  render(
    <EndpointForm
      initial={{ ...emptyEndpoint, key: "api", name: "API", url: "https://api.test" }}
      existing
      targets={targets}
      regions={[]}
      sites={[]}
      cancelHref="/"
    />,
  )
  await userEvent.type(screen.getByLabelText("Failure threshold"), "x")
  const section = screen.getByRole("button", { name: /^Conditions/ })
  await userEvent.click(section)
  await userEvent.clear(screen.getByLabelText("Name"))
  await userEvent.tab()
  await new Promise((resolve) => setTimeout(resolve, 400))
  expect(section.getAttribute("aria-expanded")).toBe("false")
  await userEvent.click(screen.getByRole("button", { name: "Save" }))
  await waitFor(() => expect(section.getAttribute("aria-expanded")).toBe("true"))
})

it("doesn't need a client key when its certificate is removed right after leaving the key", async () => {
  renderWithRegions("http", [])
  await userEvent.click(screen.getByRole("button", { name: /^Connection options/ }))
  const certificate = screen.getByLabelText("Client certificate file", { exact: false })
  await userEvent.type(certificate, "/c.pem")
  await userEvent.tab()
  await userEvent.clear(certificate)
  await new Promise((resolve) => setTimeout(resolve, 400))
  expect(screen.queryByText("Required with a client certificate file")).toBeNull()
})
