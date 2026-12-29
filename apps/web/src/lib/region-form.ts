import type { Region } from "@argus/protos/regions"
import type { KeyOption } from "@/components/config-form"
import { z } from "zod"
import { keyField, REQUIRED } from "./form-fields"

export const HOME = "home"

export const regionSchema = z.object({
  key: keyField.refine((k) => k !== HOME, "home is the region of Argus's own workers"),
  alertTargets: z.array(z.string()),
})

export type RegionFields = z.infer<typeof regionSchema>

export function regionOptions(regions: Region[]): KeyOption[] {
  return [
    { key: HOME, label: HOME, detail: "Argus's own workers" },
    ...regions.map((r) => ({
      key: r.key,
      label: r.key,
      detail: r.agents.length === 0 ? "no agent connected" : undefined,
    })),
  ]
}

export const regionTokenSchema = z.object({
  name: z.string().trim().min(1, REQUIRED).max(80, "At most 80 characters"),
})

export type RegionTokenFields = z.infer<typeof regionTokenSchema>
