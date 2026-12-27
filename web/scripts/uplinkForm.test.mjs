// The form of the internet screen, event by event (src/lib/uplinkForm.ts).
// Run by `npm run lint`, like uplink.test.mjs.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { requestOf } from '../src/lib/uplink.ts'
import { changedFields, heldInterface, initialState, isTyped, reduce, toSend } from '../src/lib/uplinkForm.ts'

const fixed = { interface: 'wan', proto: 'static', ownDNS: false, address: '203.0.113.24', netmask: '255.255.255.0', gateway: '203.0.113.1' }
const auto = { interface: 'wan', proto: 'dhcp', ownDNS: false }
const read = (answer) => ({ type: 'read', answer })
const run = (s, ...events) => events.reduce((x, e) => (typeof e === 'function' ? e(x) : reduce(x, e)), s)
/** What v-model does: the field changes in place. */
const type = (over) => (s) => {
  Object.assign(s.form, over)
  return s
}
/** What the screen does on Save: sends the form, then reads the settings. */
const save = (after, draft = true) => (s) =>
  run(s, { type: 'saved', fields: toSend(s), draft }, read(after))
const open = (settings = fixed) => run(initialState(), read(settings))
const moved = { ...fixed, address: '203.0.113.30' }
const saved = () => run(open(), type({ address: '203.0.113.30' }), save(moved))
const address = (s) => s.form.address

// --- reading ---

test('read: an untouched form follows the router', () => {
  assert.equal(address(run(open(), read(moved))), '203.0.113.30')
})
test('read: new data from the router while typing changes nothing typed', () => {
  const s = run(open(), type({ address: '203.0.113.77' }), read(moved), read({ ...fixed, gateway: '203.0.113.2' }))
  assert.equal(address(s), '203.0.113.77')
  assert.ok(isTyped(s))
  // It is what Cancel goes back to, though.
  assert.equal(run(s, { type: 'canceled', draft: false }).form.gateway, '203.0.113.2')
})
test('read: a DNS row just added survives', () => {
  const s = open()
  s.form.dns.push('')
  assert.equal(run(s, read(fixed)).form.dns.length, 2)
})
test('read: another connection does not take a form in work', () => {
  const s = run(open(), type({ address: '203.0.113.77' }), read({ ...auto, interface: 'lanwan' }))
  assert.equal(s.settings.interface, 'wan')
  assert.equal(address(s), '203.0.113.77')
  assert.equal(run(open(), read({ ...auto, interface: 'lanwan' })).settings.interface, 'lanwan')
})
test('read: nothing to set up', () => {
  assert.equal(run(initialState(), read(null)).status, 'missing')
})
test('readFailed: said, the form stays, and the next reading is followed', () => {
  assert.equal(run(initialState(), { type: 'readFailed' }).status, 'failed')
  const s = run(saved(), { type: 'canceled', draft: true }, { type: 'readFailed' })
  assert.equal(s.outdated, true)
  assert.equal(s.status, 'ok')
  const later = run(s, read(fixed))
  assert.equal(later.outdated, false)
  assert.equal(address(later), '203.0.113.24')
})
test('readFailed: what is typed after it is kept by the next reading', () => {
  const s = run(saved(), { type: 'readFailed' }, type({ address: '203.0.113.55' }), read(moved))
  assert.equal(address(s), '203.0.113.55')
})

// --- field by field ---

const dns = { ...fixed, dns: ['203.0.113.53'] }
const sent = (s) => requestOf(s.form, 'wan', toSend(s))
test('A: another tab changed the gateway while DNS is typed here', () => {
  const s = run(open(dns), type({ dns: ['198.51.100.9'] }), read({ ...dns, gateway: '203.0.113.2' }))
  assert.equal(s.form.gateway, '203.0.113.2')
  assert.deepEqual(s.form.dns, ['198.51.100.9'])
  assert.deepEqual(sent(s), { interface: 'wan', only: ['dns'], dns: ['198.51.100.9'] })
  assert.deepEqual(s.moved, [])
})
test('B: a gateway saved, DNS typed, applied and rolled back', () => {
  const s = run(open(dns), type({ gateway: '203.0.113.99' }), save({ ...dns, gateway: '203.0.113.99' }), type({ dns: ['198.51.100.9'] }), { type: 'draftOver' }, read(dns))
  assert.equal(s.form.gateway, '203.0.113.1')
  assert.deepEqual(sent(s), { interface: 'wan', only: ['dns'], dns: ['198.51.100.9'] })
})
test('moved: a typed field changed on the router keeps the typing and is told of', () => {
  const s = run(open(), type({ gateway: '203.0.113.77' }), read({ ...fixed, gateway: '203.0.113.2' }))
  assert.equal(s.form.gateway, '203.0.113.77')
  assert.equal(s.base.gateway, '203.0.113.2')
  assert.deepEqual(s.moved, ['gateway'])
  // Still so after another reading, over once the values agree.
  assert.deepEqual(run(s, read({ ...fixed, gateway: '203.0.113.2' })).moved, ['gateway'])
  const agreed = run(s, read({ ...fixed, gateway: '203.0.113.77' }))
  assert.deepEqual(agreed.moved, [])
  assert.ok(!isTyped(agreed))
})
test('moved: gone with a save and with Cancel', () => {
  const s = () => run(open(), type({ gateway: '203.0.113.77' }), read({ ...fixed, gateway: '203.0.113.2' }))
  assert.deepEqual(run(s(), save({ ...fixed, gateway: '203.0.113.77' })).moved, [])
  assert.deepEqual(run(s(), { type: 'canceled', draft: false }).moved, [])
  assert.deepEqual(run(s(), { type: 'canceled', draft: true }).moved, [])
})
test('moved: the type changed elsewhere hides what was typed, and is told of', () => {
  const s = run(open(), type({ address: '203.0.113.77' }), read(auto))
  assert.equal(s.form.proto, 'dhcp')
  assert.equal(address(s), '203.0.113.77')
  assert.deepEqual(toSend(s), [])
  assert.deepEqual(changedFields(s), ['address'])
  assert.deepEqual(s.moved, ['proto', 'address'])
  assert.deepEqual(run(open(), read(auto)).moved, [])
})
test('to send: a field hidden by the type is not', () => {
  const s = run(open(auto), type({ proto: 'pppoe', username: 'u' }), type({ proto: 'dhcp' }))
  assert.deepEqual(toSend(s), [])
  assert.deepEqual(toSend(run(s, type({ proto: 'pppoe' }))), ['proto', 'username'])
})
test('saved: what was typed for another type is not lost with it', () => {
  const s = run(open(auto), type({ username: 'u', ownResolvers: true, dns: ['198.51.100.9'] }), save({ ...auto, ownDNS: true, dns: ['198.51.100.9'] }))
  assert.equal(s.form.username, 'u')
  assert.deepEqual(toSend(s), [])
  assert.equal(s.note, 'wan.saved')
})

// --- saving ---

test('saved: the password is gone at once, whether or not a reading follows', () => {
  const s = run(open(auto), type({ proto: 'pppoe', username: 'u', password: 'secret' }), (x) => reduce(x, { type: 'saved', fields: toSend(x), draft: true }), { type: 'readFailed' })
  assert.equal(s.form.password, '')
  assert.equal(s.form.username, 'u')
  assert.ok(!isTyped(s))
})

test('saved: the password leaves the form and is not taken for typing', () => {
  const s = run(open(auto), type({ proto: 'pppoe', username: 'u', password: 'secret' }), save({ ...auto, proto: 'pppoe', username: 'u' }))
  assert.equal(s.form.password, '')
  assert.ok(!isTyped(s))
  assert.equal(s.note, 'wan.saved')
})
test('saved: nothing changed', () => {
  assert.equal(run(open(), save(fixed, false)).note, 'wan.nothingChanged')
})
test('canceled: with no draft the form goes back at once', () => {
  assert.equal(address(run(open(), type({ address: 'x' }), { type: 'canceled', draft: false })), '203.0.113.24')
})
test('canceled: with a draft the form follows the reading, unless typed in meanwhile', () => {
  const s = run(saved(), type({ address: 'x' }), { type: 'canceled', draft: true })
  assert.equal(address(run(s, read(fixed))), '203.0.113.24')
  const again = run(saved(), { type: 'canceled', draft: true }, type({ address: 'y' }), read(fixed))
  assert.equal(address(again), 'y')
})

// --- the end of a draft ---

test('draftOver: the note goes, what was typed after saving stays', () => {
  const s = run(saved(), type({ address: 'later' }), { type: 'draftOver' }, read(fixed))
  assert.equal(s.note, '')
  assert.equal(address(s), 'later')
})
for (const [name, after, want] of [
  ['rolled back, by the timer or by hand', fixed, '203.0.113.24'],
  ['confirmed', moved, '203.0.113.30'],
])
  test(`a change ${name}: an untouched form follows the router`, () => {
    const s = run(saved(), { type: 'draftOver' }, read(after))
    assert.equal(address(s), want)
    assert.ok(!isTyped(s))
    assert.equal(s.note, '')
  })
test('a rollback: what is typed before the settings are read again stays', () => {
  const s = run(saved(), { type: 'draftOver' }, type({ address: 'after' }), read(fixed), read(fixed))
  assert.equal(address(s), 'after')
})
test('typed, then hidden by another type: kept through a reading', () => {
  const s = run(open(auto), type({ proto: 'pppoe', username: 'u', password: 'secret' }), type({ proto: 'dhcp' }), read(auto))
  assert.equal(s.form.username, 'u')
  assert.equal(s.form.password, 'secret')
})
test('a new page starts from the router', () => {
  assert.equal(address(run(initialState(), { type: 'draftOver' }, read(fixed))), '203.0.113.24')
})
test('the connection asked about stays while there is work', () => {
  assert.equal(heldInterface(open(), false), '')
  assert.equal(heldInterface(open(), true), 'wan')
  assert.equal(heldInterface(run(open(), type({ address: 'x' })), false), 'wan')
  assert.equal(heldInterface(initialState(), true), '')
})
