"use client"

import { zodResolver } from "@hookform/resolvers/zod"
import { useRouter } from "next/navigation"
import { useForm } from "react-hook-form"
import { formFields, type KeyOption } from "@/components/config-form"
import { CreateForm } from "@/components/create-dialog"
import { type RegionFields, regionSchema } from "@/lib/region-form"
import { saveRegion } from "./actions"

const { TextField, KeyListField } = formFields<RegionFields>()

export function RegionForm({
  region,
  targets,
  onDone,
}: {
  // Without one, the form creates a region.
  region?: RegionFields
  targets: KeyOption[]
  onDone: () => void
}) {
  const router = useRouter()
  const form = useForm<RegionFields>({
    resolver: zodResolver(regionSchema),
    defaultValues: region ?? { key: "", alertTargets: [] },
    mode: "onTouched",
  })
  return (
    <CreateForm
      form={form}
      save={(fields) => saveRegion(fields, !region)}
      submit={region && { idle: "Save", pending: "Saving…" }}
      onSaved={() => {
        onDone()
        router.refresh()
      }}
    >
      {!region && (
        <TextField
          name="key"
          label="Key"
          wide
          autoComplete="off"
          hint="Endpoints name it in their regions, such as eu-west. It can't be changed later."
        />
      )}
      <KeyListField
        name="alertTargets"
        label="Alert targets"
        noun="alert target"
        placeholder="Search by key"
        options={targets}
        hint="They get an alert when the region is down or degraded. Targets of a site can't be used."
      />
    </CreateForm>
  )
}
