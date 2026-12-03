// Forge links (#413): the API passes issue and pull request URLs from the forge (`url`, `prUrl`). The UI renders one
// as a link only when it is a plain http(s) URL on the configured forge host of that forge kind; anything else
// (javascript:, data:, protocol-relative //, credentials in the URL, another host) is shown as text.
// The forge hosts come from /config.json (forgeUrls, from the pod's FORGE_GITEA_URL and FORGE_GITHUB_URL).
export type ForgeUrls = Partial<Record<'gitea' | 'github', string>>

let configured: ForgeUrls = {}

export function setForgeUrls(u: ForgeUrls | undefined) {
  configured = u ?? {}
}

// origin of a configured forge URL; '' when it is not a plain http(s) URL
function originOf(base: string | undefined): string {
  if (!base || !/^https?:\/\/[^/\\@]/i.test(base)) return ''
  try {
    const u = new URL(base)
    if (u.username || u.password) return ''
    return u.origin
  } catch {
    return ''
  }
}

// forgeHref: the URL to put in href, or '' (render as text). forge: the agent's forge kind ('gitea' default, as in
// the API). urls: the configured forge URLs (tests); default: the ones from /config.json.
export function forgeHref(raw: string | undefined, forge: string | undefined, urls: ForgeUrls = configured): string {
  if (!raw || raw.length > 2048) return ''
  const want = originOf(forge === 'github' ? urls.github : urls.gitea)
  if (!want) return ''
  // the raw text must start with the scheme and a host: no //host, no https:/\host, no leading spaces or controls
  if (!/^https?:\/\/[^/\\@\s]/i.test(raw)) return ''
  let u: URL
  try {
    u = new URL(raw)
  } catch {
    return ''
  }
  if (u.protocol !== 'https:' && u.protocol !== 'http:') return ''
  if (u.username || u.password) return ''
  if (u.origin !== want) return ''
  return u.href
}
