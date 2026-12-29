"use client"

import { useState } from "react"
import type { KeyOption } from "@/components/config-form"
import { CreateDialog } from "@/components/create-dialog"
import { Button } from "@/components/ui/button"
import type { RegionFields } from "@/lib/region-form"
import { RegionForm } from "./RegionForm"

export function EditAlertsButton({ region, targets }: { region: RegionFields; targets: KeyOption[] }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button variant="outline" size="sm" onClick={() => setOpen(true)}>
        Edit alerts
      </Button>
      <CreateDialog
        open={open}
        onOpenChange={setOpen}
        title={`Alerts for ${region.key}`}
        description="Without an alert target, no alert is sent when the region is down or degraded."
      >
        <RegionForm region={region} targets={targets} onDone={() => setOpen(false)} />
      </CreateDialog>
    </>
  )
}
