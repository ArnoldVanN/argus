import { create } from "@bufbuild/protobuf"
import { RegionSchema } from "@argus/protos/regions"
import { expect, test } from "vitest"
import { regionOptions } from "./region-form"

test("offers home first, then every region with whether an agent is connected", () => {
  const regions = [create(RegionSchema, { key: "eu", agents: [{}] }), create(RegionSchema, { key: "us" })]

  expect(regionOptions(regions)).toEqual([
    { key: "home", label: "home", detail: "Argus's own workers" },
    { key: "eu", label: "eu", detail: undefined },
    { key: "us", label: "us", detail: "no agent connected" },
  ])
})
