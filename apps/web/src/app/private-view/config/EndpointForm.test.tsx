// @vitest-environment jsdom
import { cleanup, render, screen } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import { ALERT_DEFAULTS, emptyEndpoint } from "@/lib/endpoint-form"
import { EndpointForm } from "./EndpointForm"

vi.mock("next/navigation", () => ({ useRouter: vi.fn() }))
vi.mock("./actions", () => ({}))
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
  const alert = {
    target,
    ...ALERT_DEFAULTS,
    sendOnResolved: true,
    sendOnDegraded: true,
    sendOnDisrupted: false,
    description: "",
  }
  render(
    <EndpointForm
      initial={{ ...emptyEndpoint, site, alerts: [alert] }}
      existing
      template={template}
      targets={targets}
      sites={["shop", "blog"]}
      cancelHref="/"
    />,
  )
  const picker = screen.getByLabelText("Send to")
  expect(picker.textContent).toBe(target)
  expect(picker.getAttribute("aria-invalid")).toBe(String(marked))
  expect(screen.queryAllByText(/No alert is sent to this target/)).toHaveLength(marked ? 1 : 0)
})
