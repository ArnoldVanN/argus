import { unstable_isUnrecognizedActionError, unstable_rethrow } from "next/navigation"
import { useRef } from "react"
import type { FieldValues } from "react-hook-form"
import { NO_ANSWER } from "./form-fields"

export type Saved = { error?: string; fieldErrors?: Partial<Record<string, string>> }

// Turns a server action's request that got no answer into an error. Rejecting
// inside a transition replaces the form with the error page.
export async function catchLostRequest<T>(request: Promise<T>): Promise<T | { error: string }> {
  try {
    return await request
  } catch (err) {
    unstable_rethrow(err)
    if (unstable_isUnrecognizedActionError(err))
      return {
        error: "Argus was updated after you opened this page. Copy any text you want to keep, then reload the page.",
      }
    return { error: NO_ANSWER }
  }
}

// Returns catchLostRequest for a form's saves. A save that got no answer may
// have created the item, so an error that its key or name is already in use
// says that the item may be the user's own.
export function useCatchLostSave() {
  const unanswered = useRef<FieldValues>(undefined)
  return async <T extends Saved | undefined>(fields: FieldValues, request: Promise<T>): Promise<T | Saved> => {
    const res: T | Saved = await catchLostRequest(request)
    if (res?.error === NO_ANSWER) unanswered.current = fields
    const earlier = unanswered.current
    const id = ["key", "name"].find((f) => res?.fieldErrors?.[f])
    if (!id || !earlier || earlier[id] !== fields[id] || earlier.site !== fields.site) return res
    return {
      ...res,
      fieldErrors: {
        ...res?.fieldErrors,
        [id]: `This ${id} is already in use, possibly because your earlier attempt was saved. Check the existing item before you choose another ${id}.`,
      },
    }
  }
}
