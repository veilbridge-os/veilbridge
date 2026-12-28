// The forms of the local network screen (src/lib/lanForm.ts). Run by
// `npm run lint`; needs Node 22.18+.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { addressOf, follow, handoutOf, sameForm } from '../src/lib/lanForm.ts'

const EMPTY = { enabled: true, first: '', last: '', leaseSeconds: 43200 }
const POOL = { enabled: true, first: '192.0.2.100', last: '192.0.2.199', leaseSeconds: 7200 }
const NOW = { address: '192.0.2.1', netmask: '255.255.255.0' }
const change = (labelKey, from, to) => ({ label: labelKey, labelKey, from, to, dangerous: true })

/** The screen's own order: the form as it opens, then one reading. */
const opened = (next) => follow(EMPTY, EMPTY, next)

test('opened over a draft, the form shows the draft and not empty fields', () => {
  const { form, filled } = opened(handoutOf(POOL))
  assert.deepEqual(form, POOL)
  assert.ok(sameForm(form, filled))
})

test('a handout switched off reads as switched off', () => {
  // The device answers with nothing but "off".
  const { form } = opened(handoutOf({ enabled: false }))
  assert.equal(form.enabled, false)
})

test('saved again without an edit, nothing changes: a time the device did not name stays 0', () => {
  // 0 is "leave it alone" to the device; 12 hours would replace an endless lease.
  const held = handoutOf({ enabled: true, first: '192.0.2.100', last: '192.0.2.199' })
  assert.equal(held.leaseSeconds, 0)
  assert.ok(sameForm(opened(held).form, held))
})

test("the router's address: the draft's, and what the draft does not touch as it is", () => {
  assert.deepEqual(addressOf(NOW, []), NOW)
  assert.deepEqual(addressOf(NOW, [change('network.lan.ipaddr', '192.0.2.1', '198.51.100.1')]), {
    address: '198.51.100.1',
    netmask: '255.255.255.0',
  })
  assert.deepEqual(addressOf(NOW, [change('network.lan.netmask', '255.255.255.0', '255.255.0.0')]), {
    address: '192.0.2.1',
    netmask: '255.255.0.0',
  })
  // The uplink's address is another network's.
  assert.deepEqual(addressOf(NOW, [change('network.uplink.ipaddr', '', '203.0.113.2')]), NOW)
})

test('typing is never overwritten by a reading', () => {
  const typed = { ...POOL, first: '192.0.2.50' }
  const got = follow(typed, POOL, { ...POOL, leaseSeconds: 3600 })
  assert.deepEqual(got, { form: typed, filled: POOL })
})

test('an untouched form follows the device: another tab, a discard, a rollback', () => {
  const other = { ...POOL, last: '192.0.2.150' }
  assert.deepEqual(follow(POOL, POOL, other), { form: other, filled: other })
})

test('once the device holds what was typed, the form follows it again', () => {
  const typed = { ...POOL, first: '192.0.2.50' }
  const saved = follow(typed, POOL, typed)
  assert.deepEqual(saved.filled, typed)
  assert.deepEqual(follow(saved.form, saved.filled, POOL).form, POOL)
})
