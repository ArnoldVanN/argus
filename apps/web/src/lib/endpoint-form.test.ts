import { create } from "@bufbuild/protobuf"
import { AlertSchema, EndpointSchema } from "@argus/protos/endpoints"
import { expect, test } from "vitest"
import { endpointToFields, fieldsToEndpoint } from "./endpoint-form"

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
