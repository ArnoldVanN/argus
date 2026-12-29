// @vitest-environment jsdom
import { cleanup, render } from "@testing-library/react"
import { afterEach, expect, it, vi } from "vitest"
import type { EndpointView, Status } from "@/lib/types"
import { OverallStatus } from "./LiveDashboard"

vi.mock("next/navigation", () => ({ useRouter: vi.fn(), useSearchParams: vi.fn() }))

afterEach(cleanup)

const endpoint = (
  name: string,
  status: Status,
  lastCheckedAt: string | null = "2026-12-28T10:00:00Z",
): EndpointView => ({
  key: name,
  name,
  description: "",
  links: [],
  status,
  lastCheckedAt,
  lastResponseTimeMs: 0,
  uptime: 1,
  history: [],
})

it.each<[string, EndpointView[], string, string]>([
  ["up", [endpoint("Web", "up")], "operational", "All systems operational"],
  ["unknown", [endpoint("Web", "up"), endpoint("API", "unknown")], "unknown", "API is in an unknown state"],
  [
    "several unknown",
    ["A", "B", "C"].map((name) => endpoint(name, "unknown")),
    "unknown",
    "3 services in an unknown state",
  ],
  ["unknown next to down", [endpoint("Web", "down"), endpoint("API", "unknown")], "degraded", "Web is down"],
  [
    "unknown next to maintenance",
    [endpoint("Web", "maintenance"), endpoint("API", "unknown")],
    "unknown",
    "API is in an unknown state",
  ],
  [
    "not checked yet",
    [endpoint("Web", "up"), endpoint("New", "unknown", null)],
    "operational",
    "All systems operational",
  ],
])("the banner for %s", (_, endpoints, state, text) => {
  const { container } = render(<OverallStatus endpoints={endpoints} live onReveal={() => {}} />)
  expect(container.querySelector(".argus-overall")?.getAttribute("data-state")).toBe(state)
  expect(container.querySelector(".argus-overall-text")?.textContent).toBe(text)
})
