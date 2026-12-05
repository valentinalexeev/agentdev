// Tests of the forge link check (#413): only http(s) links on the configured forge host of the agent's forge kind
// become links. Run: npm test (node --test).
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { forgeHref, setForgeUrls } from '../src/links.ts'

const urls = { gitea: 'https://gitea.example.com', github: 'https://github.com' }

test('a link on the configured forge host is kept', () => {
  assert.equal(forgeHref('https://gitea.example.com/acme/app/issues/7', 'gitea', urls), 'https://gitea.example.com/acme/app/issues/7')
  assert.equal(forgeHref('https://github.com/acme/app/pull/9', 'github', urls), 'https://github.com/acme/app/pull/9')
  // no forge kind: gitea, as in the API
  assert.equal(forgeHref('https://gitea.example.com/a/b/issues/1', undefined, urls), 'https://gitea.example.com/a/b/issues/1')
})

test('http works for a plain http forge (kind)', () => {
  assert.equal(forgeHref('http://localhost:3000/owner/playground/issues/1', 'gitea', { gitea: 'http://localhost:3000' }),
    'http://localhost:3000/owner/playground/issues/1')
})

test('other schemes render as text', () => {
  for (const u of ['javascript:alert(1)', 'JaVaScRiPt:alert(1)', ' javascript:alert(1)', 'data:text/html,<script>alert(1)</script>',
    'vbscript:x', 'ftp://gitea.example.com/x', 'file:///etc/passwd', 'blob:https://gitea.example.com/x']) {
    assert.equal(forgeHref(u, 'gitea', urls), '', u)
  }
})

test('other hosts, ports and forge kinds render as text', () => {
  for (const [u, f] of [
    ['https://evil.example/acme/app/issues/1', 'gitea'],
    ['https://gitea.example.com.evil.example/a', 'gitea'],
    ['https://gitea.example.com:8443/a', 'gitea'],
    ['http://gitea.example.com/a', 'gitea'], // scheme differs from the configured https
    ['https://github.com/acme/app/pull/1', 'gitea'], // a GitHub link on a Gitea agent
    ['https://gitea.example.com/a', 'github'],
  ] as const) {
    assert.equal(forgeHref(u, f, urls), '', u)
  }
})

test('protocol-relative and malformed URLs render as text', () => {
  for (const u of ['//gitea.example.com/a', '///gitea.example.com/a', 'https:/gitea.example.com/a', 'https:\\\\evil.example/a',
    'https:/\\evil.example', '/acme/app/issues/1', 'gitea.example.com/a', 'https://', '']) {
    assert.equal(forgeHref(u, 'gitea', urls), '', u)
  }
  assert.equal(forgeHref(undefined, 'gitea', urls), '')
})

test('credentials in the URL render as text', () => {
  for (const u of ['https://user:pw@gitea.example.com/a', 'https://user@gitea.example.com/a', 'https://evil.example@gitea.example.com/a',
    'https://gitea.example.com@evil.example/a']) {
    assert.equal(forgeHref(u, 'gitea', urls), '', u)
  }
})

test('no configured forge host: no links', () => {
  assert.equal(forgeHref('https://gitea.example.com/a', 'gitea', {}), '')
  assert.equal(forgeHref('https://gitea.example.com/a', 'gitea', { gitea: 'javascript:alert(1)' }), '')
  assert.equal(forgeHref('https://gitea.example.com/a', 'gitea', { gitea: 'https://u:p@gitea.example.com' }), '')
})

test('the configured hosts come from setForgeUrls (/config.json)', () => {
  setForgeUrls({ gitea: 'https://gitea.example.com/' })
  assert.equal(forgeHref('https://gitea.example.com/a', 'gitea'), 'https://gitea.example.com/a')
  setForgeUrls(undefined)
  assert.equal(forgeHref('https://gitea.example.com/a', 'gitea'), '')
})
