"use client"

import { zodResolver } from "@hookform/resolvers/zod"
import { useContext, useId, useState, useTransition } from "react"
import { FormProvider, useFieldArray, useForm, useFormContext, useWatch } from "react-hook-form"
import { formFields, type KeyOption, ReadOnly, Section, useFieldErrors } from "@/components/config-form"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import {
  ALERT_DEFAULTS,
  type AlertFields,
  alertOptions,
  AUTO_TYPE,
  ENDPOINT_TYPES,
  type EndpointFields,
  endpointSchema,
  hasSeveralRegions,
  keyFromName,
  type TargetOption,
  templateSchema,
} from "@/lib/endpoint-form"
import { secretHint } from "@/lib/form-fields"
import { useCatchLostSave } from "@/lib/lost-request"
import { applyTemplate, type TemplateOption, urlExample } from "@/lib/template-form"
import { NewSiteDialog } from "./sites/NewSiteDialog"
import { saveEndpoint, type SaveState } from "./actions"
import { saveTemplate } from "./templates/actions"
import { ProposeHint, useProposesNew } from "./git-mode"

const { TextField, SelectField, CheckField, KeyListField, SiteField } = formFields<EndpointFields>()

const REQUEST_TYPES = new Set([AUTO_TYPE, "http", "websocket"])
const TLS_TYPES = new Set([AUTO_TYPE, "http", "tls", "starttls", "websocket", "grpc"])
const DURATION_HINT = "e.g. 30s, 1m or 1h30m."
// A template has no URL to infer the type from.
const TEMPLATE_TYPES = ENDPOINT_TYPES.filter((t) => t.value !== AUTO_TYPE)

type Props = {
  initial: EndpointFields
  // Editing an existing endpoint: its key can't change.
  existing?: boolean
  // Defined in the config file, so shown but not editable.
  readOnly?: boolean
  // An existing item from a repository. A new one is proposed when its site,
  // or else the deployment, has a repository.
  propose?: boolean
  // The repository an existing item is defined in.
  repo?: string
  // Argus has a secrets store.
  secrets?: boolean
  // Every alert target. The alerts offer those the endpoint's site may use.
  targets: TargetOption[]
  regions: KeyOption[]
  // Keys of every site.
  sites: string[]
  // Edits a check template instead: the settings without the fields each
  // endpoint sets itself.
  template?: boolean
  // Templates a new endpoint can start from.
  templates?: TemplateOption[]
  cancelHref: string
}

export function EndpointForm({
  initial,
  existing = false,
  readOnly = false,
  propose: proposeExisting = false,
  repo,
  secrets = false,
  targets,
  regions,
  sites,
  template = false,
  templates = [],
  cancelHref,
}: Props) {
  const form = useForm<EndpointFields>({
    resolver: zodResolver(template ? templateSchema : endpointSchema),
    defaultValues: initial,
    mode: "onTouched",
  })
  const [pending, startTransition] = useTransition()
  const showFieldErrors = useFieldErrors(form, pending)
  const catchLostSave = useCatchLostSave()
  const [error, setError] = useState<string>()
  // A new endpoint's key follows its name until the key is edited by hand.
  const [keyFollowsName, setKeyFollowsName] = useState(!existing)
  const [type, site, pickedRegions] = useWatch({ control: form.control, name: ["type", "site", "regions"] })
  const proposesNew = useProposesNew(site)
  const propose = !template && (existing ? proposeExisting : proposesNew)
  // Counts template picks. The sections that start collapsed remount on each
  // pick, so they open when the template fills them in.
  const [picks, setPicks] = useState(0)
  const push = type === "push"
  // Validates a field again after a change to another field it depends on.
  const recheck = (name: "tlsCertFile" | "tlsKeyFile") => {
    const { invalid, isTouched } = form.getFieldState(name)
    if (invalid || isTouched) form.trigger(name)
  }

  const submit = form.handleSubmit((fields) =>
    startTransition(async () => {
      setError(undefined)
      const res: SaveState | undefined = await catchLostSave(
        fields,
        (template ? saveTemplate : saveEndpoint)(fields, { create: !existing, propose }),
      )
      if (res?.error) setError(res.error)
      showFieldErrors(res?.fieldErrors)
    }),
  )

  return (
    <ReadOnly.Provider value={readOnly || pending}>
      <FormProvider {...form}>
        <form onSubmit={submit} noValidate className="argus-form argus-config-form grid gap-4">
          <Section title={template ? "Template" : "Endpoint"}>
            <TextField
              name="name"
              label="Name"
              hint={template ? "Shown in the template pickers." : "Shown on dashboards."}
              onValueChange={(name) => {
                if (keyFollowsName)
                  form.setValue("key", keyFromName(name), { shouldValidate: form.formState.isSubmitted })
              }}
            />
            <TextField
              name="key"
              label="Key"
              hint={
                existing
                  ? "Can't change once created."
                  : `Generated from the name.${template ? "" : " Used in URLs and badges."}`
              }
              readOnly={existing}
              onValueChange={(key) => setKeyFollowsName(key === "")}
            />
            {template ? (
              <TextField
                name="description"
                label="Description"
                optional
                wide
                hint="Shown when picking the template. Say what it checks and which URL it expects."
              />
            ) : (
              <>
                <SiteField
                  name="site"
                  label="Site"
                  sites={sites}
                  hint={`Its alert titles and metrics name the site.${existing ? " Can't change once created." : ""}`}
                  disabled={existing}
                  create={(p) => <NewSiteDialog {...p} />}
                />
                <TextField name="description" label="Description" optional wide />
                <TextField
                  name="links"
                  label="Links"
                  optional
                  wide
                  multiline
                  placeholder="Runbook https://wiki.example.com/api"
                  hint="Extra links on the endpoint's page, like a runbook. One per line: name, then URL."
                />
              </>
            )}
          </Section>

          <Section title="Check">
            {!existing && !template && templates.length > 0 && (
              <TemplatePicker
                templates={templates}
                onPick={(t) => {
                  form.reset(applyTemplate(form.getValues(), t), { keepDefaultValues: true })
                  setPicks((n) => n + 1)
                }}
              />
            )}
            <SelectField name="type" label="Type" options={template ? TEMPLATE_TYPES : ENDPOINT_TYPES} />
            {!push && !template && (
              <TextField
                name="url"
                label="URL"
                placeholder={type === AUTO_TYPE ? undefined : urlExample(type)}
                hint="e.g. https://…, tcp://host:port or icmp://host"
              />
            )}
            <TextField
              name="interval"
              label="Interval"
              hint={`${push ? "How often a ping is expected" : "How often it's checked"}, ${DURATION_HINT}`}
            />
            {!push && <TextField name="timeout" label="Timeout" hint={DURATION_HINT} />}
            {!template && (
              <>
                <CheckField name="paused" label="Paused" hint="Stops checks. Stays on dashboards as paused." />
                <CheckField name="disabled" label="Disabled" hint="Stops checks and hides it. History is kept." />
              </>
            )}
          </Section>

          {push && (
            <Section title="Push">
              {!template && (
                <TextField
                  name="token"
                  label="Token"
                  optional
                  autoComplete="off"
                  hint={[
                    existing ? "Empty keeps the current token." : "Empty generates one.",
                    secretHint("token", secrets, propose),
                  ]
                    .filter(Boolean)
                    .join(" ")}
                />
              )}
              <TextField
                name="grace"
                label="Grace"
                optional
                hint={`How late a ping may be. Empty is half the interval, at most 5m. ${DURATION_HINT}`}
              />
            </Section>
          )}

          {REQUEST_TYPES.has(type) && (
            <Section title="Request">
              {type !== "websocket" && <TextField name="method" label="Method" />}
              <TextField
                name="headers"
                label="Headers"
                optional
                wide
                multiline
                mono
                hint={[
                  "One per line: Name: value.",
                  !template &&
                    propose &&
                    "Credential headers, such as Authorization, are stored as secrets, and the repository references them.",
                  !template &&
                    !propose &&
                    secrets &&
                    "Credential headers, such as Authorization, are stored as encrypted secrets.",
                ]
                  .filter(Boolean)
                  .join(" ")}
              />
              <TextField
                name="body"
                label={type === "websocket" ? "Message" : "Body"}
                optional
                wide
                multiline
                mono
                hint={type === "websocket" ? "Sent once connected. The reply is [BODY]." : undefined}
              />
            </Section>
          )}

          {type === "dns" && (
            <Section title="DNS query">
              {!template && <TextField name="dnsName" label="Name" placeholder="example.com" />}
              <TextField name="dnsType" label="Record type" optional placeholder="A" />
            </Section>
          )}

          {!push && (
            <Section title="Conditions">
              <TextField
                name="conditions"
                label="Conditions"
                wide
                multiline
                mono
                hint="One per line, all must hold, e.g. [STATUS] == 200 or [RESPONSE_TIME] < 500."
              />
              <TextField
                name="failureThreshold"
                label="Failure threshold"
                inputMode="numeric"
                hint="Failed checks in a row before it's down, or degraded ones before it's degraded."
              />
              <TextField
                name="successThreshold"
                label="Success threshold"
                inputMode="numeric"
                hint="Passing checks in a row before it's up."
              />
              {TLS_TYPES.has(type) && (
                <CheckField name="insecure" label="Skip TLS verification" hint="For self-signed internal services." />
              )}
            </Section>
          )}

          {!push && (
            <Section key={`regions-${picks}`} title="Regions" defaultOpen={form.getValues("regions").length > 0}>
              <KeyListField
                name="regions"
                label="Checked from"
                noun="region"
                placeholder="Search by key"
                options={regions}
                onValueChange={() => form.trigger(["quorum", "tlsCertFile", "tlsKeyFile", "tlsCaFile"])}
                hint="Empty is home, where Argus itself runs. When you pick another region, add home too to keep checking from there."
              />
              {hasSeveralRegions({ type, regions: pickedRegions }) && (
                <TextField
                  name="quorum"
                  label="Quorum"
                  optional
                  inputMode="numeric"
                  placeholder="2"
                  hint="How many regions have to be down before the endpoint is, 2 by default. While fewer are, it's disrupted."
                />
              )}
            </Section>
          )}

          {!push && (
            <Section
              key={`client-${picks}`}
              title="Connection options"
              defaultOpen={hasClientOptions(form.getValues())}
            >
              <TextField name="proxy" label="Proxy" optional hint="http(s) or socks5 URL. HTTP and WebSocket only." />
              <TextField
                name="dnsResolver"
                label="DNS resolver"
                optional
                hint='A nameserver, e.g. "1.1.1.1" or "tcp://1.1.1.1:53".'
              />
              <TextField
                name="tlsCertFile"
                label="Client certificate file"
                optional
                hint="PEM on Argus's disk, for mutual TLS."
                onValueChange={() => recheck("tlsKeyFile")}
              />
              <TextField
                name="tlsKeyFile"
                label="Client key file"
                optional
                onValueChange={() => recheck("tlsCertFile")}
              />
              <TextField
                name="tlsCaFile"
                label="CA file"
                optional
                hint="Verify the server with this CA instead of the system's."
              />
              <TextField
                name="sshHostKeys"
                label="SSH host keys"
                optional
                wide
                multiline
                mono
                hint="SSH only. One per line, authorized_keys format."
              />
            </Section>
          )}

          <Alerts key={`alerts-${picks}`} targets={targets} />

          {error && (
            <Alert variant="destructive">
              <AlertDescription className="whitespace-pre-line">{error}</AlertDescription>
            </Alert>
          )}
          {!readOnly && (
            <div className="flex gap-3">
              <Button type="submit" className="argus-button" disabled={pending}>
                {pending ? (propose ? "Proposing…" : "Saving…") : propose ? "Propose change" : "Save"}
              </Button>
              <Button asChild variant="outline">
                <a href={cancelHref}>Cancel</a>
              </Button>
              {propose && <ProposeHint site={site} repo={existing ? repo : undefined} />}
            </div>
          )}
        </form>
      </FormProvider>
    </ReadOnly.Provider>
  )
}

// Picks the template whose settings replace the form's. The fields each
// endpoint sets itself, such as the name and URL, keep their values.
function TemplatePicker({ templates, onPick }: { templates: TemplateOption[]; onPick: (t: TemplateOption) => void }) {
  const [picked, setPicked] = useState<TemplateOption>()
  const id = useId()
  return (
    <Field className="sm:col-span-2">
      <FieldLabel htmlFor={id}>
        Start from template<span className="font-normal text-muted-foreground">(optional)</span>
      </FieldLabel>
      <Select
        value={picked?.key ?? ""}
        onValueChange={(key) => {
          const t = templates.find((t) => t.key === key)
          if (!t) return
          setPicked(t)
          onPick(t)
        }}
      >
        <SelectTrigger id={id} className="w-full">
          <SelectValue placeholder="Pick a template">{picked?.name}</SelectValue>
        </SelectTrigger>
        <SelectContent>
          {templates.map((t) => (
            <SelectItem key={t.key} value={t.key}>
              <div className="grid">
                <span>{t.name}</span>
                {t.description && <span className="text-xs text-muted-foreground">{t.description}</span>}
              </div>
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <FieldDescription>
        Fills in the settings below: the check, request, conditions, regions, connection options and alerts. The name,
        URL and site keep their values.
      </FieldDescription>
    </Field>
  )
}

function hasClientOptions(f: EndpointFields) {
  return Boolean(f.proxy || f.dnsResolver || f.tlsCertFile || f.tlsKeyFile || f.tlsCaFile || f.sshHostKeys)
}

function Alerts({ targets }: { targets: TargetOption[] }) {
  const { control } = useFormContext<EndpointFields>()
  const { fields, append, remove } = useFieldArray({ control, name: "alerts" })
  const [site, type, regions] = useWatch({ control, name: ["site", "type", "regions"] })
  const readOnly = useContext(ReadOnly)
  const options = alertOptions(targets, site)
  const newAlert: AlertFields = {
    target: options[0]?.value ?? "",
    ...ALERT_DEFAULTS,
    sendOnResolved: true,
    sendOnDegraded: true,
    sendOnDisrupted: false,
    description: "",
  }
  return (
    <Section title="Alerts" defaultOpen={fields.length > 0}>
      <p className="text-sm text-muted-foreground sm:col-span-2">
        {options.length
          ? "Alerts are sent to alert targets: the global ones, and the endpoint's site's own. They're managed on the config editor's Alert targets page and in the config file."
          : "No alert target is available to this endpoint. Create a global target, or one for its site, on the config editor's Alert targets page."}
      </p>
      {fields.map((f, i) => (
        <div key={f.id} className="grid gap-4 rounded-lg border p-4 sm:col-span-2 sm:grid-cols-2">
          <SelectField
            name={`alerts.${i}.target`}
            label="Send to"
            options={options}
            missing="No alert is sent to this target. It was removed, or belongs to another site."
          />
          <TextField name={`alerts.${i}.description`} label="Description" optional />
          <TextField
            name={`alerts.${i}.failureThreshold`}
            label="Failure threshold"
            inputMode="numeric"
            hint="Failed or degraded checks in a row before it alerts."
          />
          <TextField
            name={`alerts.${i}.successThreshold`}
            label="Success threshold"
            inputMode="numeric"
            hint="Passing checks in a row before it resolves."
          />
          <CheckField name={`alerts.${i}.sendOnResolved`} label="Send on resolve" />
          {type !== "push" && (
            <CheckField
              name={`alerts.${i}.sendOnDegraded`}
              label="Send when degraded"
              hint="When only response time or certificate expiration conditions fail."
            />
          )}
          {hasSeveralRegions({ type, regions }) && (
            <CheckField
              name={`alerts.${i}.sendOnDisrupted`}
              label="Send when disrupted"
              hint="When a region is down, but too few are for the endpoint to be down."
            />
          )}
          <div className="flex items-end justify-end sm:col-start-2">
            <Button type="button" variant="outline" size="sm" disabled={readOnly} onClick={() => remove(i)}>
              Remove alert
            </Button>
          </div>
        </div>
      ))}
      <div className="sm:col-span-2">
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={readOnly || !options.length}
          onClick={() => append(newAlert)}
        >
          Add alert
        </Button>
      </div>
    </Section>
  )
}
