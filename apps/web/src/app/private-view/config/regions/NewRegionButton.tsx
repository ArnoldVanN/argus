"use client"

import { useState } from "react"
import type { KeyOption } from "@/components/config-form"
import { CreateDialog } from "@/components/create-dialog"
import { Button } from "@/components/ui/button"
import { RegionForm } from "./RegionForm"

export function NewRegionButton({ targets }: { targets: KeyOption[] }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button className="argus-button" onClick={() => setOpen(true)}>
        New region
      </Button>
      <CreateDialog
        open={open}
        onOpenChange={setOpen}
        title="New region"
        description="Create a token for it afterwards, and start an agent with that token."
      >
        <RegionForm targets={targets} onDone={() => setOpen(false)} />
      </CreateDialog>
    </>
  )
}
