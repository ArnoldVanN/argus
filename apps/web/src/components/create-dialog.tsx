"use client"

import { useState, useTransition } from "react"
import { type FieldValues, FormProvider, type UseFormReturn } from "react-hook-form"
import { useFieldErrors } from "@/components/config-form"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"

type Saved = { error?: string; fieldErrors?: Partial<Record<string, string>> }

// A dialog that creates an item for a picker in another form. The content
// unmounts on close, so each opening starts a fresh form.
export function CreateDialog({
  open,
  onOpenChange,
  title,
  description,
  children,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="argus-create-dialog sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        {children}
      </DialogContent>
    </Dialog>
  )
}

// The form inside a CreateDialog. API errors for fields the form omits are
// shown with the form's error.
export function CreateForm<T extends FieldValues>({
  form,
  save,
  onSaved,
  submit: labels = { idle: "Create", pending: "Creating…" },
  children,
}: {
  form: UseFormReturn<T>
  save: (fields: T) => Promise<Saved>
  onSaved: (fields: T) => void
  submit?: { idle: string; pending: string }
  children: React.ReactNode
}) {
  const [pending, startTransition] = useTransition()
  const showFieldErrors = useFieldErrors(form, pending)
  const [error, setError] = useState<string>()

  const submit = (e: React.SubmitEvent<HTMLFormElement>) => {
    // The dialog renders in a portal, but React still bubbles the submit
    // event to the form that opened it.
    e.stopPropagation()
    return form.handleSubmit((fields) =>
      startTransition(async () => {
        setError(undefined)
        let res: Saved
        try {
          res = await save(fields)
        } catch (err) {
          // Shown here instead of the error boundary, which would replace the
          // form behind the dialog and its unsaved changes.
          console.error("create dialog:", err)
          setError("Argus couldn't save it. Try again.")
          return
        }
        const shown = Object.keys(form.getValues())
        const other: string[] = res.error ? [res.error] : []
        const own: typeof res.fieldErrors = {}
        for (const [name, message] of Object.entries(res.fieldErrors ?? {})) {
          if (!message) continue
          if (shown.includes(name)) own[name] = message
          else other.push(`${name}: ${message}`)
        }
        showFieldErrors(own)
        if (other.length) setError(other.join("\n"))
        if (!res.error && !Object.keys(res.fieldErrors ?? {}).length) onSaved(fields)
      }),
    )(e)
  }

  return (
    <FormProvider {...form}>
      <form onSubmit={submit} noValidate className="grid gap-4">
        <fieldset disabled={pending} className="grid gap-4">
          {children}
        </fieldset>
        {error && (
          <Alert variant="destructive">
            <AlertDescription className="whitespace-pre-line">{error}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <DialogClose asChild>
            <Button type="button" variant="outline">
              Cancel
            </Button>
          </DialogClose>
          <Button type="submit" className="argus-button" disabled={pending}>
            {pending ? labels.pending : labels.idle}
          </Button>
        </DialogFooter>
      </form>
    </FormProvider>
  )
}
