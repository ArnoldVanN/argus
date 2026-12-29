// @vitest-environment jsdom
import { cleanup, render } from "@testing-library/react"
import { afterEach, expect, it } from "vitest"
import { RegionAlerts } from "./RegionAlerts"

afterEach(cleanup)

const targets = ["ops", "oncall"].map((key) => ({ key, label: key }))
const limits = "when no agent is connected for 2 minutes, or its agents can't check an endpoint for 5 minutes."

it.each([
  ["no targets", [], ["No alert target, so no alert is sent when the region is down or degraded."]],
  ["existing targets", ["ops", "oncall"], [`Alerts ops, oncall ${limits}`]],
  [
    "one removed target",
    ["ops", "gone"],
    [`Alerts ops ${limits}`, "No alert is sent to gone, because this alert target no longer exists."],
  ],
  [
    "only removed targets",
    ["gone", "old"],
    ["No alert is sent to gone, old, because these alert targets no longer exist."],
  ],
])("a region with %s", (_, alertTargets, want) => {
  const { container } = render(<RegionAlerts alertTargets={alertTargets} targets={targets} />)
  expect([...container.querySelectorAll("p")].map((p) => p.textContent)).toEqual(want)
})
