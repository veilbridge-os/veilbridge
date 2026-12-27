import assert from 'node:assert/strict'
import { test } from 'node:test'
import { dismissRollback, lastDismissed, showResult } from '../src/lib/applyNotice.ts'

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
