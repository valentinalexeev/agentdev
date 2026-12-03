// Runtime configuration, served by nginx as /config.json (rendered from the pod's environment), so one image
// works on kind and on GKE.
export interface Config {
  oidcIssuer: string // the URL users reach authentik through, e.g. https://localhost:9443/application/o/agentdev/
  oidcClientId: string
  oidcScopes?: string // space-separated (#323); default 'openid profile email forge'
  // forge web URLs per kind (#413): only issue and PR links on these hosts are rendered as links (links.ts)
  forgeUrls?: { gitea?: string; github?: string }
}

export async function loadConfig(): Promise<Config> {
  const r = await fetch('/config.json', { cache: 'no-store' })
  if (!r.ok) throw new Error(`config.json: ${r.status}`)
  return r.json()
}
