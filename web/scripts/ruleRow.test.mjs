// The words of a saved rule that is not in place, one row per reason
// (src/lib/ruleRow.ts). Run by `npm run lint`; needs Node 22.18+.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { waitingRow } from '../src/lib/ruleRow.ts'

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
