// Tests of the chat session list filter and the removable set (#568). Run: npm test (node --test).
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { filterSessions, removable } from '../src/chatlist.ts'

const l = [
  { id: 'a' },
  { id: 'b', endedAt: '2026-12-01T00:00:00Z', canRemove: true },
  { id: 'c', endedAt: '2026-12-01T00:00:00Z', canRemove: false },
  { id: 'd', canRemove: true },
]

test('filter live, ended, all', () => {
  assert.deepEqual(filterSessions(l, 'live').map((s) => s.id), ['a', 'd'])
  assert.deepEqual(filterSessions(l, 'ended').map((s) => s.id), ['b', 'c'])
  assert.equal(filterSessions(l, 'all').length, 4)
})

test('only ended sessions the caller may remove', () => {
  assert.deepEqual(removable(l).map((s) => s.id), ['b'])
})
