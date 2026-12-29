import { Suspense } from "react"
import { DashboardSkeleton } from "@/components/DashboardPage"
import { adminClient, regionClient } from "@/lib/api"
import { configBase, freshFormKey, newTemplateHref, requireEditor, templatesHref } from "@/lib/editor"
import { emptyTemplate } from "@/lib/template-form"
import { targetOptions } from "@/lib/endpoint-form"
import { regionOptions } from "@/lib/region-form"
import { EndpointForm } from "../../EndpointForm"
import { NotEditor } from "../../NotEditor"

export default function Page() {
  return (
    <Suspense fallback={<DashboardSkeleton />}>
      <NewTemplate />
    </Suspense>
  )
}

async function NewTemplate() {
  const base = configBase()
  const viewer = await requireEditor(newTemplateHref(base))
  if (!viewer) return <NotEditor />
  const [{ targets }, { regions }] = await Promise.all([
    adminClient(viewer).listAlertTargets({}),
    regionClient(viewer).listRegions({}),
  ])
  return (
    <div className="argus-config grid max-w-3xl gap-6">
      <h1 className="text-2xl font-semibold">New check template</h1>
      <EndpointForm
        key={freshFormKey()}
        initial={emptyTemplate}
        template
        targets={targetOptions(targets)}
        regions={regionOptions(regions)}
        sites={[]}
        cancelHref={templatesHref(base)}
      />
    </div>
  )
}
