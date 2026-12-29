// The words of a saved rule that is not in place, one row per reason
// (src/lib/ruleRow.ts). Run by `npm run lint`; needs Node 22.18+.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { defaultPair, waitingRow } from '../src/lib/ruleRow.ts'

const NFT = 'nft: Could not process rule: No buffer space available'

test('closed access: no set of rules is in place, and the row says so', () => {
  for (const reason of ['routing-protection-active', 'flow-offloading', NFT, '']) {
    assert.deepEqual(waitingRow(reason, true, ''), {
      word: 'routes.stateInactive',
      why: 'routes.whyProtection',
      tech: '',
      apply: false,
    })
  }
})

test("the panel's service words never reach the row", () => {
  for (const reason of ['flow-offloading', 'routing-protection-active']) {
    const row = waitingRow(reason, false, '')
    assert.equal(row.tech, '')
    assert.equal(row.why, 'routes.whyUnappliedFailed')
    assert.equal(row.apply, true)
  }
})

test("the router's own words stay, unless the banner already carries them", () => {
  assert.equal(waitingRow(NFT, false, '').tech, NFT)
  assert.equal(waitingRow(NFT, false, NFT).tech, '')
  assert.equal(waitingRow(NFT, false, NFT).why, 'routes.whyUnappliedFailed')
})

test('no reason: saved, the previous set still acts', () => {
  assert.deepEqual(waitingRow('', false, ''), {
    word: 'routes.stateUnapplied',
    why: 'routes.whyUnapplied',
    tech: '',
    apply: true,
  })
})

// The two words are the backend's; a new spelling there must fail here.
test('the service words are the ones the backend sends', () => {
  const read = (p) => readFileSync(new URL(`../../${p}`, import.meta.url), 'utf8')
  assert.match(read('internal/core/rules.go'), /"flow-offloading"/)
  assert.match(read('internal/adapters/openwrt/boot.go'), /"routing-protection-active"/)
})

test('only two unambiguous tunnel defaults can be removed together', () => {
  const v4 = { id: 'a', kind: 'subnet', value: '192.0.2.1/0', target: 'tunnel' }
  const v6 = { ...v4, id: 'b', value: ' 2001:db8::1/0 ' }
  const exception = { ...v6, id: 'c', value: '2001:db8::/32', target: 'direct' }
  for (const extra of [v4, v6]) {
    for (const target of ['direct', 'tunnel']) {
      const row = { ...extra, id: 'd', target }
      const rules = [v6, row, exception, v4]
      assert.deepEqual(defaultPair(rules), [])
      const remaining = rules.filter((r) => r.id !== row.id)
      const pair = defaultPair(remaining)
      assert.deepEqual(pair, ['b', 'a'])
      assert.deepEqual(remaining.filter((r) => !pair.includes(r.id)), [exception])
    }
    assert.deepEqual(defaultPair([extra, exception]), [])
    assert.deepEqual(defaultPair([extra, { ...extra, id: 'x' }]), [])
  }
  assert.deepEqual(defaultPair([v4, { ...v6, target: 'direct' }]), [])
  assert.deepEqual(defaultPair([v4, v6, { ...v4, kind: 'domain' }]), ['a', 'b'])
})
