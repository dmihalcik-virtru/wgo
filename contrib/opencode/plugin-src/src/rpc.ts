import { Rpc } from "@opencode/plugin/rpc"

export interface WgoCIStatus {
  state: string // "success" | "failure" | "pending" | "none"
  passed: number
  failed: number
  pending: number
  total: number
  url?: string
}

export interface WgoPRRef {
  number: number
  title: string
  state: string
  url: string
  review_decision?: string
  is_draft?: boolean
  checks: WgoCIStatus
  requested_reviewers?: string[]
}

export interface WgoSpecRef {
  path: string
  status: string
  updated: string
}

export interface WgoTaskRef {
  bullet: string
  text: string
}

export interface WgoGroupWorkspace {
  name: string
  path: string
  repo_url?: string
  branch?: string
  branch_url?: string
  prs?: WgoPRRef[]
}

export interface WgoContext {
  schema_version: number
  repo: string
  repo_url: string
  branch: string
  status: string
  dirty: boolean
  ahead: number
  behind: number
  branch_url: string
  ticket?: string
  ticket_url?: string
  jira_status?: string
  jira_assignee?: string
  spec?: WgoSpecRef
  spec_missing?: boolean
  tasks?: WgoTaskRef[]
  prs?: WgoPRRef[]
  rig?: {
    name: string
    path: string
    pin?: string
  }
  group?: {
    name: string
    path: string
    workspaces: WgoGroupWorkspace[]
    overflow?: number
  }
}

export interface WgoAgentEntry {
  id: string
  tool: string
  status: string
  liveness: string
  workspace: string
  repo?: string
  bookmark?: string
  focus?: string
  conflicts?: string[]
}

export interface JJChangeSummary {
  changeId: string
  empty: boolean
  description: string
  changedLines: number
  changedFiles: number
  isMainClone: boolean
  strandedOnMain: boolean
}

export interface WgoStatusResult {
  inWorkspace: boolean
  directory: string
  workspaceRoot: string
  line: string
  context: WgoContext | null
  jj: JJChangeSummary | null
  agents: WgoAgentEntry[]
}

export const WgoRpc = Rpc.define({
  id: "wgo",
  methods: {
    status: {
      input: {
        type: "object",
        properties: {
          directory: { type: "string" },
          refresh: { type: "boolean" },
        },
        additionalProperties: false,
      },
      output: {
        type: "object",
        properties: {
          inWorkspace: { type: "boolean" },
          directory: { type: "string" },
          workspaceRoot: { type: "string" },
          line: { type: "string" },
          context: { type: ["object", "null"] },
          jj: { type: ["object", "null"] },
          agents: { type: "array" },
        },
        required: ["inWorkspace", "directory", "workspaceRoot", "line", "context", "jj", "agents"],
      },
    },
  },
  events: {
    updated: {
      schema: {
        type: "object",
        properties: {
          directory: { type: "string" },
          sessionID: { type: "string" },
        },
        required: ["directory"],
      },
    },
  },
})
