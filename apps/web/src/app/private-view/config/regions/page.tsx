import { type Timestamp, timestampDate } from "@bufbuild/protobuf/wkt"
import { Source } from "@argus/protos/items"
import type { Region } from "@argus/protos/regions"
import { Suspense } from "react"
import type { KeyOption } from "@/components/config-form"
import { DashboardSkeleton, EmptyState } from "@/components/DashboardPage"
import { formatInstant } from "@/components/format"
import { Badge } from "@/components/ui/badge"
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { adminClient, regionClient } from "@/lib/api"
import { configBase, regionsHref, requireEditor } from "@/lib/editor"
import { alertOptions, targetOptions } from "@/lib/endpoint-form"
import { canCreateRegionTokens } from "@/lib/roles"
import { ConfigNav } from "../ConfigNav"
import { NotEditor } from "../NotEditor"
import { deleteRegion, revokeRegionToken } from "./actions"
import { ConfirmButton } from "./ConfirmButton"
import { EditAlertsButton } from "./EditAlertsButton"
import { NewRegionButton } from "./NewRegionButton"
import { NewTokenButton } from "./NewTokenButton"
import { RegionAlerts } from "./RegionAlerts"

export default function Page() {
  return (
    <Suspense fallback={<DashboardSkeleton />}>
      <Regions />
    </Suspense>
  )
}

const instant = (t: Timestamp | undefined) => (t ? formatInstant(timestampDate(t).toISOString()) : "Never")

async function Regions() {
  const base = configBase()
  const viewer = await requireEditor(regionsHref(base))
  if (!viewer) return <NotEditor />
  const [{ regions }, { targets: items }] = await Promise.all([
    regionClient(viewer).listRegions({}),
    adminClient(viewer).listAlertTargets({}),
  ])
  const targets = alertOptions(targetOptions(items), "").map((o) => ({ key: o.value, label: o.label }))

  return (
    <div className="argus-config grid gap-6">
      <ConfigNav base={base} active="regions" />
      <div className="flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 className="text-2xl font-semibold">Regions</h1>
          <p className="text-sm text-muted-foreground">
            Places besides home, where Argus itself runs, that endpoints can be checked from. Each needs at least one
            agent, which connects to Argus with a token of its region.
          </p>
        </div>
        <NewRegionButton targets={targets} />
      </div>
      {regions.length === 0 ? (
        <EmptyState>No regions. Every endpoint is checked from home.</EmptyState>
      ) : (
        regions.map((r) => (
          <RegionCard key={r.key} region={r} targets={targets} canCreateTokens={canCreateRegionTokens(viewer.role)} />
        ))
      )}
    </div>
  )
}

function RegionCard({
  region,
  targets,
  canCreateTokens,
}: {
  region: Region
  targets: KeyOption[]
  canCreateTokens: boolean
}) {
  const fromConfig = region.source === Source.CONFIG
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex flex-wrap items-center gap-2">
          <span className="font-mono">{region.key}</span>
          {fromConfig && <Badge variant="outline">Config file</Badge>}
        </CardTitle>
        <CardAction className="flex gap-2">
          {canCreateTokens && <NewTokenButton region={region.key} />}
          {!fromConfig && (
            <>
              <EditAlertsButton region={{ key: region.key, alertTargets: region.alertTargets }} targets={targets} />
              <ConfirmButton
                label="Delete"
                pendingLabel="Deleting…"
                title={`Delete region ${region.key}`}
                description="Its tokens are revoked. Argus refuses while an endpoint or check template uses the region."
                action={deleteRegion.bind(null, region.key)}
              />
            </>
          )}
        </CardAction>
      </CardHeader>
      <CardContent className="grid gap-6">
        <Agents region={region} />
        <RegionAlerts alertTargets={region.alertTargets} targets={targets} />
        <Tokens region={region} canCreate={canCreateTokens} />
      </CardContent>
    </Card>
  )
}

function Agents({ region }: { region: Region }) {
  if (region.agents.length === 0) {
    return (
      <p className="text-sm text-muted-foreground">
        No agent is connected, so nothing checks endpoints from this region.
      </p>
    )
  }
  return (
    <Table className="argus-config-table">
      <TableHeader>
        <TableRow>
          <TableHead>Agent</TableHead>
          <TableHead>Version</TableHead>
          <TableHead>Connected since</TableHead>
          <TableHead>Can&apos;t check</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {region.agents.map((a) => (
          <TableRow key={`${a.hostname} ${a.startedAt?.seconds}.${a.startedAt?.nanos}`} className="align-top">
            <TableCell className="font-mono">{a.hostname}</TableCell>
            <TableCell>{a.version}</TableCell>
            <TableCell className="text-xs tabular-nums">{instant(a.startedAt)}</TableCell>
            <TableCell className="text-xs whitespace-normal">
              {a.unchecked.length === 0 ? (
                <span className="text-muted-foreground">nothing</span>
              ) : (
                <ul>
                  {a.unchecked.map((e) => (
                    <li key={e.endpoint} className="wrap-anywhere">
                      <span className="font-mono">{e.endpoint}</span>: {e.reason}
                    </li>
                  ))}
                </ul>
              )}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

function Tokens({ region, canCreate }: { region: Region; canCreate: boolean }) {
  if (region.tokens.length === 0 && !region.configToken) {
    return (
      <p className="text-sm text-muted-foreground">
        {canCreate
          ? "No tokens. Create one to connect an agent."
          : "No tokens. Ask an admin to create one, which connects an agent."}
      </p>
    )
  }
  return (
    <Table className="argus-config-table">
      <TableHeader>
        <TableRow>
          <TableHead>Token</TableHead>
          <TableHead>Starts with</TableHead>
          <TableHead>Created</TableHead>
          <TableHead>Last used</TableHead>
          <TableHead />
        </TableRow>
      </TableHeader>
      <TableBody>
        {region.configToken && (
          <TableRow>
            <TableCell colSpan={5} className="text-muted-foreground">
              Token from the config file
            </TableCell>
          </TableRow>
        )}
        {region.tokens.map((t) => (
          <TableRow key={String(t.id)}>
            <TableCell className="font-medium wrap-anywhere">{t.name}</TableCell>
            <TableCell className="font-mono text-xs">{t.prefix}</TableCell>
            <TableCell className="text-xs tabular-nums">{instant(t.createdAt)}</TableCell>
            <TableCell className="text-xs tabular-nums">{instant(t.lastUsedAt)}</TableCell>
            <TableCell className="text-right">
              <ConfirmButton
                label="Revoke"
                pendingLabel="Revoking…"
                title={`Revoke ${t.name}`}
                description="Agents that use it stop within 5 seconds. Start them with another token first to keep checking from this region."
                action={revokeRegionToken.bind(null, String(t.id))}
              />
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}
