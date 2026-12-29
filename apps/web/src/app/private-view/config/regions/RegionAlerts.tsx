import type { KeyOption } from "@/components/config-form"

export function RegionAlerts({ alertTargets, targets }: { alertTargets: string[]; targets: KeyOption[] }) {
  const existing = alertTargets.filter((key) => targets.some((t) => t.key === key))
  const missing = alertTargets.filter((key) => !existing.includes(key))
  return (
    <div className="grid gap-1 text-sm text-muted-foreground">
      {existing.length > 0 && (
        <p>
          Alerts <span className="font-mono text-foreground">{existing.join(", ")}</span> when no agent is connected for
          2 minutes, or its agents can&apos;t check an endpoint for 5 minutes.
        </p>
      )}
      {missing.length > 0 && (
        <p className="text-destructive">
          No alert is sent to <span className="font-mono">{missing.join(", ")}</span>, because{" "}
          {missing.length === 1 ? "this alert target no longer exists." : "these alert targets no longer exist."}
        </p>
      )}
      {alertTargets.length === 0 && <p>No alert target, so no alert is sent when the region is down or degraded.</p>}
    </div>
  )
}
