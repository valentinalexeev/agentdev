// Chat session list helpers (#568): the filter of the session list. Pure, tested in test/chatlist.test.ts.
export const SESSION_FILTERS = ['all', 'live', 'ended'] as const
export type SessionFilter = typeof SESSION_FILTERS[number]

export function filterSessions<T extends { endedAt?: string }>(list: T[], f: SessionFilter): T[] {
  if (f === 'live') return list.filter((s) => !s.endedAt)
  if (f === 'ended') return list.filter((s) => !!s.endedAt)
  return list
}

// removable: the ended sessions the caller may remove (the API sets canRemove: starter or admin)
export function removable<T extends { endedAt?: string; canRemove?: boolean }>(list: T[]): T[] {
  return list.filter((s) => !!s.endedAt && !!s.canRemove)
}
