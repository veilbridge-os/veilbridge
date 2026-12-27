import assert from 'node:assert/strict'
import { test } from 'node:test'
import { dismissRollback, lastDismissed, showResult, watchRollback } from '../src/lib/applyNotice.ts'

test('only an explicitly dismissed successful rollback stays hidden on reopen', () => {
  const values = new Map()
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: key => values.get(key) ?? null,
    setItem: (key, value) => values.set(key, value),
  } })
  assert.equal(showResult('reverted', 'a', lastDismissed()), true)
  dismissRollback('a')
  assert.deepEqual([...values.values()], ['a'])
  assert.equal(showResult('reverted', 'a', lastDismissed()), false)
  assert.equal(showResult('reverted', 'b', lastDismissed()), true)
  assert.equal(showResult('revert_failed', 'a', lastDismissed()), true)
  assert.equal(showResult('revert_failed', undefined, lastDismissed()), true)
})
test('unavailable storage never loses the outcome', () => {
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, get() { throw Error('unavailable') } })
  dismissRollback('a')
  assert.equal(showResult('reverted', 'a', lastDismissed()), true)
})

test('Wi-Fi requires a usable rollback baseline before submitting', () => {
  assert.equal(watchRollback(null), null)
  assert.equal(watchRollback({ phase: 'reverted' }), null)
})
for (const reason of ['apply_failed', 'restart', 'manual']) {
  test(`only fresh reads after reply loss prove rollback: ${reason}`, async () => {
    const prior = {phase: 'reverted', snapshot_id: 'old'}
    const restored = {phase: 'reverted', snapshot_id: 'new', reason}
    const pending = watchRollback(prior)
    let reads = 0
    assert.equal(await pending.check(async () => { reads++; return restored }), false)
    assert.equal(reads, 0)
    pending.lostReply()
    for (const state of [prior, {phase: 'idle'}, {phase: 'confirmed'}, {phase: 'reverted'},
      {phase: 'revert_failed', snapshot_id: 'new'}]) {
      assert.equal(await pending.check(async () => state), false)
    }
    assert.equal(await pending.check(async () => { throw Error('offline') }), false)
    const late = Promise.withResolvers()
    const old = pending.check(() => late.promise)
    assert.equal(await pending.check(async () => ({phase: 'idle'})), false)
    late.resolve(restored)
    assert.equal(await old, false)
    assert.equal(await pending.check(async () => restored), true)
  })
}
