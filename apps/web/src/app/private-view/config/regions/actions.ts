"use server"

import { Code, ConnectError } from "@connectrpc/connect"
import { regionClient } from "@/lib/api"
import { editorError, invalidateAfterEdit, NO_EDIT_ACCESS } from "@/lib/editor"
import { type RegionFields, regionSchema, type RegionTokenFields, regionTokenSchema } from "@/lib/region-form"
import { canCreateRegionTokens, canEditConfig } from "@/lib/roles"
import { viewerWith } from "@/lib/session"

type Result = { error?: string }

async function change(
  run: (regions: ReturnType<typeof regionClient>) => Promise<unknown>,
  allowed = canEditConfig,
  noAccess = NO_EDIT_ACCESS,
): Promise<Result> {
  const viewer = await viewerWith(allowed)
  if (!viewer) return { error: noAccess }
  try {
    await run(regionClient(viewer))
  } catch (err) {
    return { error: editorError(err, noAccess) }
  }
  invalidateAfterEdit()
  return {}
}

export async function saveRegion(
  fields: RegionFields,
  createOnly: boolean,
): Promise<Result & { fieldErrors?: { key: string } }> {
  const parsed = regionSchema.safeParse(fields)
  if (!parsed.success) return { fieldErrors: { key: parsed.error.issues[0].message } }
  let taken = false
  const res = await change((regions) =>
    regions.putRegion({ ...parsed.data, createOnly }).catch((err) => {
      taken =
        createOnly &&
        err instanceof ConnectError &&
        (err.code === Code.AlreadyExists || err.code === Code.FailedPrecondition)
      throw err
    }),
  )
  return taken ? { fieldErrors: { key: "Another region already has this key" } } : res
}

export async function deleteRegion(key: string): Promise<Result> {
  return change((regions) => regions.deleteRegion({ key }))
}

export async function createRegionToken(
  region: string,
  fields: RegionTokenFields,
): Promise<Result & { fieldErrors?: { name: string }; secret?: string }> {
  const parsed = regionTokenSchema.safeParse(fields)
  if (!parsed.success) return { fieldErrors: { name: parsed.error.issues[0].message } }
  let secret = ""
  const res = await change(
    async (regions) => {
      secret = (await regions.createRegionToken({ region, name: parsed.data.name })).secret
    },
    canCreateRegionTokens,
    "You're signed out, or your account can't create region tokens.",
  )
  return res.error ? res : { secret }
}

export async function revokeRegionToken(id: string): Promise<Result> {
  return change((regions) => regions.deleteRegionToken({ id: BigInt(id) }))
}
