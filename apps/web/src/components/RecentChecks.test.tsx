// @vitest-environment jsdom
import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { afterEach, expect, test } from "vitest"
import type { ResultView } from "@/lib/types"
import { RecentChecks } from "./RecentChecks"

afterEach(cleanup)

const check = (minute: number, result: Partial<ResultView>): ResultView => ({
  checkedAt: `2026-12-28T10:0${minute}:00Z`,
  success: true,
  degraded: false,
  responseTimeMs: 100,
  error: "",
  failedConditions: [],
  maintenance: false,
  ...result,
})

const results = [
  check(4, {}),
  check(3, { degraded: true, failedConditions: ["[RESPONSE_TIME]"] }),
  check(2, { success: false, failedConditions: ["[STATUS]", "[BODY]"] }),
  check(1, { success: false, error: "timeout", failedConditions: ["[STATUS]"] }),
]

// The result and reason of each row, without the header.
const rows = () =>
  screen
    .getAllByRole<HTMLTableRowElement>("row")
    .slice(1)
    .map((r) => [r.cells[1].textContent, r.cells[3].textContent])

const failures = [
  ["Failed", "[STATUS], [BODY]"],
  ["Failed", "timeout"],
]

test("shows why each check failed or was degraded", () => {
  render(<RecentChecks results={results} />)
  expect(rows()).toEqual([["OK", ""], ["Degraded", "[RESPONSE_TIME]"], ...failures])
})

test("degraded checks aren't listed as failures", async () => {
  render(<RecentChecks results={results} />)
  await userEvent.click(screen.getByText("Failures (2)"))
  expect(rows()).toEqual(failures)
})
