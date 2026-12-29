"use client"

import { zodResolver } from "@hookform/resolvers/zod"
import { useRouter } from "next/navigation"
import { useState } from "react"
import { useForm } from "react-hook-form"
import { formFields } from "@/components/config-form"
import { CreateDialog, CreateForm } from "@/components/create-dialog"
import { Button } from "@/components/ui/button"
import { DialogClose, DialogFooter } from "@/components/ui/dialog"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Textarea } from "@/components/ui/textarea"
import { NO_ANSWER } from "@/lib/form-fields"
import { catchLostRequest } from "@/lib/lost-request"
import { type RegionTokenFields, regionTokenSchema } from "@/lib/region-form"
import { createRegionToken } from "./actions"

const { TextField } = formFields<RegionTokenFields>()

const TOKEN_MAY_EXIST =
  "Argus didn't answer, and the token may already be created. Reload the page. If the new token is listed, revoke it and create another token, because Argus can't show it again."

export function NewTokenButton({ region }: { region: string }) {
  const [open, setOpen] = useState(false)
  const [secret, setSecret] = useState<string>()
  const onOpenChange = (o: boolean) => {
    setOpen(o)
    setSecret(undefined)
  }
  return (
    <>
      <Button variant="outline" size="sm" onClick={() => onOpenChange(true)}>
        New token
      </Button>
      <CreateDialog
        open={open}
        onOpenChange={onOpenChange}
        title={secret ? "Token created" : `New token for ${region}`}
        description={
          secret
            ? "Copy it now. Argus only stores its hash, so it can't be shown again."
            : "Agents authenticate with it. Anyone who has it can read the secrets of the endpoints checked from this region."
        }
      >
        {secret ? <CreatedToken secret={secret} /> : <TokenForm region={region} onCreated={setSecret} />}
      </CreateDialog>
    </>
  )
}

function TokenForm({ region, onCreated }: { region: string; onCreated: (secret: string) => void }) {
  const router = useRouter()
  const form = useForm<RegionTokenFields>({
    resolver: zodResolver(regionTokenSchema),
    defaultValues: { name: "" },
    mode: "onTouched",
  })
  return (
    <CreateForm
      form={form}
      save={async (fields) => {
        const res: Awaited<ReturnType<typeof createRegionToken>> = await catchLostRequest(
          createRegionToken(region, fields),
        )
        if (res.error === NO_ANSWER) return { error: TOKEN_MAY_EXIST }
        if (res.secret) onCreated(res.secret)
        return res
      }}
      onSaved={() => router.refresh()}
    >
      <TextField name="name" label="Name" autoComplete="off" hint="Tells the region's tokens apart." />
    </CreateForm>
  )
}

function CreatedToken({ secret }: { secret: string }) {
  const command = `docker run -d \\
  -e ARGUS_AGENT_URL=${window.location.origin}/rpc \\
  -e ARGUS_AGENT_TOKEN=${secret} \\
  ghcr.io/arnoldvann/argus-server agent`
  return (
    <>
      <Field>
        <FieldLabel htmlFor="region-token">Token</FieldLabel>
        <Textarea
          id="region-token"
          readOnly
          rows={2}
          value={secret}
          onFocus={(e) => e.target.select()}
          className="font-mono text-xs break-all"
        />
      </Field>
      <Field>
        <FieldLabel htmlFor="agent-command">Start an agent</FieldLabel>
        <Textarea
          id="agent-command"
          readOnly
          rows={6}
          value={command}
          onFocus={(e) => e.target.select()}
          className="font-mono text-xs break-all"
        />
        <FieldDescription>Use the image tag of the Argus version you run.</FieldDescription>
      </Field>
      <DialogFooter>
        <DialogClose asChild>
          <Button className="argus-button">Done</Button>
        </DialogClose>
      </DialogFooter>
    </>
  )
}
