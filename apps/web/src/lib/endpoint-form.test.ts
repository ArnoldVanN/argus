import { create } from "@bufbuild/protobuf"
import { AlertSchema, EndpointSchema } from "@argus/protos/endpoints"
import { expect, test } from "vitest"
import {
  emptyEndpoint,
  type EndpointFields,
  endpointSchema,
  endpointToFields,
  fieldsToEndpoint,
  templateSchema,
} from "./endpoint-form"

test("saving an endpoint keeps when its alerts are sent", () => {
  const alerts = [
    {},
    { sendOnDegraded: false },
    { sendOnDisrupted: true },
    { sendOnResolved: false, sendOnDegraded: false, sendOnDisrupted: true },
  ].map((a) => create(AlertSchema, { target: "ops", failureThreshold: 3, successThreshold: 2, ...a }))
  const endpoint = create(EndpointSchema, { key: "api", name: "API", type: "http", url: "https://api.test", alerts })

  expect(fieldsToEndpoint(endpointToFields(endpoint)).alerts).toEqual(alerts)
})

test("saving an endpoint keeps its regions and quorum", () => {
  const endpoint = create(EndpointSchema, {
    key: "api",
    name: "API",
    type: "http",
    url: "https://api.test",
    regions: ["home", "eu", "us"],
    quorum: 3,
  })

  expect(fieldsToEndpoint(endpointToFields(endpoint))).toMatchObject({ regions: ["home", "eu", "us"], quorum: 3 })
})

const http = { ...emptyEndpoint, key: "api", name: "API", type: "http", url: "https://api.test" }

test.each<[string, Partial<EndpointFields>, string | undefined, number]>([
  ["the default", { regions: ["home", "eu"], quorum: "" }, undefined, 0],
  ["every region", { regions: ["home", "eu"], quorum: "2" }, undefined, 2],
  ["more than the regions", { regions: ["home", "eu"], quorum: "3" }, "At most the number of regions, 2", 3],
  ["left from before a region was removed", { regions: ["eu"], quorum: "2" }, undefined, 0],
  ["not a number, but hidden", { regions: [], quorum: "x" }, undefined, 0],
  ["of a push endpoint", { type: "push", regions: ["home", "eu"], quorum: "3" }, undefined, 0],
])("a quorum that is %s", (_, fields, error, saved) => {
  const f = { ...http, ...fields }
  expect(endpointSchema.safeParse(f).error?.issues.map((i) => [i.path.join("."), i.message])).toEqual(
    error && [["quorum", error]],
  )
  expect(fieldsToEndpoint(f).quorum).toBe(saved)
})

test("a quorum must be a number", () => {
  const issues = endpointSchema.safeParse({ ...http, regions: ["home", "eu"], quorum: "x" }).error?.issues
  expect(issues?.map((i) => i.path.join("."))).toEqual(["quorum"])
})

const schemas = [
  ["an endpoint", endpointSchema],
  ["a template", templateSchema],
] as const

test.each(schemas)("%s can't have a quorum above its number of regions", (_, schema) => {
  const issues = schema.safeParse({ ...http, regions: ["home", "eu"], quorum: "3" }).error?.issues
  expect(issues?.map((i) => i.path.join("."))).toEqual(["quorum"])
})

test.each(schemas)("%s can only use TLS client files from home", (_, schema) => {
  const invalidFields = (fields: Partial<EndpointFields>) =>
    schema
      .safeParse({ ...http, tlsCertFile: "/c.pem", tlsKeyFile: "/k.pem", ...fields })
      .error?.issues.map((i) => i.path.join("."))

  expect(invalidFields({ regions: [] })).toBeUndefined()
  expect(invalidFields({ regions: ["home"] })).toBeUndefined()
  expect(invalidFields({ regions: ["eu"] })).toEqual(["tlsCertFile", "tlsKeyFile"])
  expect(invalidFields({ regions: ["home", "eu"] })).toEqual(["tlsCertFile", "tlsKeyFile"])
  expect(invalidFields({ regions: ["eu"], type: "push" })).toBeUndefined()
})

test.each(schemas)("%s needs both a client certificate and its key, or neither", (_, schema) => {
  const invalidFields = (tlsCertFile: string, tlsKeyFile: string) =>
    schema.safeParse({ ...http, tlsCertFile, tlsKeyFile }).error?.issues.map((i) => i.path.join("."))

  expect(invalidFields("/c.pem", "/k.pem")).toBeUndefined()
  expect(invalidFields("", "")).toBeUndefined()
  expect(invalidFields("/c.pem", " ")).toEqual(["tlsKeyFile"])
  expect(invalidFields("", "/k.pem")).toEqual(["tlsCertFile"])
})
