"use client"

import { useActionState } from "react"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { deleteTarget, type DeleteState } from "./actions"

export function DeleteTarget({
  site,
  targetKey,
  propose = false,
}: {
  site: string
  targetKey: string
  propose?: boolean
}) {
  const [state, action, pending] = useActionState<DeleteState, FormData>(deleteTarget, {})
  return (
    <form action={action} className="argus-config-delete grid gap-3 rounded-lg border border-destructive/30 p-4">
      <h2 className="text-lg font-semibold">Delete</h2>
      <input type="hidden" name="site" value={site} />
      <input type="hidden" name="key" value={targetKey} />
      {propose && <input type="hidden" name="propose" value="true" />}
      <p className="text-sm text-muted-foreground">
        Argus refuses while an endpoint, check template or region sends alerts to this target. Alerts already queued for
        it are dropped.
      </p>
      {propose && (
        <p className="text-sm text-muted-foreground">
          The deletion is proposed in the pull request and applies once it&apos;s merged.
        </p>
      )}
      {state.error && (
        <Alert variant="destructive">
          <AlertDescription>{state.error}</AlertDescription>
        </Alert>
      )}
      <div>
        <Button type="submit" variant="destructive" disabled={pending}>
          {pending ? (propose ? "Proposing…" : "Deleting…") : propose ? "Propose deletion" : "Delete target"}
        </Button>
      </div>
    </form>
  )
}
