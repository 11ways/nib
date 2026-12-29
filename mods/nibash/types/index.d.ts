/** A nibash call still running in its request, as nib's nibash_status reports it; times are Unix milliseconds. */
export type Command = { agent: string; command: string; description?: string; started: number; tail?: string[] }

/** A nibash job, running or ended; exit and ended are set once it ended. */
export type Job = { id: number; agent: string; command: string; started: number; ended?: number; running: boolean; exit?: number; log: string; tail?: string[] }

/** A decision or summary model nib is asking now, as nibash_status reports it; started is Unix milliseconds. */
export type ModelCall = { kind: string; model: string; started: number }

/** A tool call of a hosted provider (zemble_search) running, as nibash_status reports it; started is Unix milliseconds. */
export type ProviderCall = { agent: string; tool: string; started: number }

/** Something wrong with nib that the user can put right; id stays the same while it is the same trouble. */
export type Alert = { id: string; text: string }

/** One nibash_status answer, with when it was asked. */
export type Status = { commands: Command[]; jobs: Job[]; models?: ModelCall[]; summaries?: boolean; calls?: ProviderCall[]; alerts?: Alert[]; at: number }

/** A path nib moved to the trash that is still there; path is absolute and what a restore takes. */
export type TrashEntry = { path: string; shown: string; when: number; dir?: boolean }

/** The named directories of each agent, as nib lists them; source is server, defined, automatic, inherited or message. */
export type NameList = { agent: string; names: { name: string; directory: string; source: string; uses: number }[] }[]

/** The lines nib counts each agent as having seen of its files: inclusive 1-based ranges; anywhere says nib has no record, so edits may anchor on any line. */
export type SeenList = {
  agent: string
  files: { path: string; tag: string; lines: number; anywhere?: boolean; seen: [number, number][]; moreRanges?: number; known?: number }[]
  more?: number
}[]

/** What nib's tools returned in this session, in characters of text: by agent and tool, and the largest results. */
export type Tokens = {
  chars: number
  calls: number
  agents: { agent: string; calls: number; chars: number; tools: { tool: string; calls: number; chars: number }[] }[]
  largest: { agent: string; tool: string; chars: number; call: string }[]
}

/** The lists the view panes draw, each as nib last gave it; note is nib's answer to the last restore. */
export type Views = { trash?: TrashEntry[]; tokens?: Tokens; names?: NameList; seen?: SeenList; note?: string }

declare module 'claude-code' {
  interface PluginState {
    /**
     * mine is the uuid of the conversation's row at the user's last message, null until the mod saw one; copied is that of the newest answer
     * /copy-reply copied, null before the first; turn is the id of the main agent's running turn, null between turns.
     */
    nibash: { status: Status | null; server: string; views: Views; mine: string | null; copied: string | null; turn: string | null }
  }
}
