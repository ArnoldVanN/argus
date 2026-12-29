import { Role } from "@argus/protos/common"

export { Role }

export const canEditConfig = (role: Role) => role === Role.EDITOR || role === Role.ADMIN

export const canManageUsers = (role: Role) => role === Role.ADMIN

export const canCreateRegionTokens = (role: Role) => role === Role.ADMIN

export const ROLE_OPTIONS = [
  { value: Role.NONE, label: "None", description: "Sees private dashboards their groups allow" },
  { value: Role.EDITOR, label: "Editor", description: "Uses the config editor" },
  { value: Role.ADMIN, label: "Admin", description: "Uses the config editor, manages users and creates region tokens" },
]

export const roleLabel = (role: Role) => ROLE_OPTIONS.find((o) => o.value === role)?.label ?? "None"
