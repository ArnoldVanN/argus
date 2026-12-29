import { z } from "zod"
import { keyField, REQUIRED } from "./form-fields"

export const regionSchema = z.object({
  key: keyField.refine((k) => k !== "home", "home is the region of Argus's own workers"),
  alertTargets: z.array(z.string()),
})

export type RegionFields = z.infer<typeof regionSchema>

export const regionTokenSchema = z.object({
  name: z.string().trim().min(1, REQUIRED).max(80, "At most 80 characters"),
})

export type RegionTokenFields = z.infer<typeof regionTokenSchema>
