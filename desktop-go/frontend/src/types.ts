export interface DesktopInfo {
  appName: string
  version: string
  runtime: string
  frontend: string
  agentSource: string
}

export interface AgentStatus {
  running: boolean
  pid?: number
  shared: boolean
  message: string
}
