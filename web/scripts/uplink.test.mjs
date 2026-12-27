// The internet screen's claims and its form, one row per situation
// (src/lib/uplink.ts). Run by `npm run lint`, like egress.test.mjs.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  deviceForm,
  headline,
  pathSaid,
  requestOf,
  sameField,
  shownFields,
  uplinkRows,
} from '../src/lib/uplink.ts'

const dhcp = { name: 'wan', up: true, proto: 'dhcp', ipv4: ['203.0.113.24/24'], gateway: '203.0.113.1', dns: ['203.0.113.1'] }
const empty = { proto: '', address: '', netmask: '', gateway: '', ownResolvers: false, dns: [''], username: '', password: '' }
const auto = { ...empty, proto: 'dhcp' }

for (const [name, settings, want] of [
  ['not read yet', null, empty],
  ['DHCP', { interface: 'wan', proto: 'dhcp', ownDNS: false }, auto],
  ['own servers', { interface: 'wan', proto: 'dhcp', ownDNS: true, dns: ['198.51.100.9'] }, { ...auto, ownResolvers: true, dns: ['198.51.100.9'] }],
  ['static', { interface: 'wan', proto: 'static', ownDNS: false, address: '203.0.113.24', netmask: '255.255.255.0', gateway: '203.0.113.1' }, { ...empty, proto: 'static', address: '203.0.113.24', netmask: '255.255.255.0', gateway: '203.0.113.1' }],
  ['PPPoE', { interface: 'wan', proto: 'pppoe', ownDNS: false, username: 'u' }, { ...empty, proto: 'pppoe', username: 'u' }],
  ['a type the form cannot set is not called DHCP', { interface: 'wan', proto: 'wwan', ownDNS: false }, empty],
])
  test(`form: ${name}`, () => assert.deepEqual(deviceForm(settings), want))

test('rows of the draft are told by the connection', () => {
  const rows = ['network.wan.proto', '-network.wan.gateway', 'network.lan.ipaddr', 'network.wan2.proto', undefined].map((detail) => ({ label: 'x', from: '', to: '', dangerous: true, detail }))
  assert.equal(uplinkRows(rows, 'wan').length, 2)
  assert.equal(uplinkRows(rows, 'lan').length, 1)
})

test('a field is compared by itself', () => {
  assert.ok(sameField(auto, { ...auto, address: 'x' }, 'netmask'))
  assert.ok(!sameField(auto, { ...auto, address: 'x' }, 'address'))
  assert.ok(sameField(auto, { ...auto, dns: [''] }, 'dns'))
  assert.ok(!sameField(auto, { ...auto, dns: ['', ''] }, 'dns'))
})
for (const [name, form, want] of [
  ['static', { ...empty, proto: 'static' }, ['proto', 'address', 'netmask', 'gateway', 'dns']],
  ['DHCP', auto, ['proto', 'ownResolvers']],
  ['DHCP, own servers', { ...auto, ownResolvers: true }, ['proto', 'ownResolvers', 'dns']],
  ['PPPoE', { ...empty, proto: 'pppoe' }, ['proto', 'username', 'password', 'ownResolvers']],
])
  test(`shown: ${name}`, () => assert.deepEqual(shownFields(form), want))

const full = { proto: 'static', address: ' 203.0.113.24', netmask: '255.255.255.0', gateway: '', ownResolvers: true, dns: [' 203.0.113.1 ', ''], username: 'u ', password: ' p ' }
for (const [name, changed, want] of [
  ['one field and nothing about the others', ['address'], { only: ['address'], address: '203.0.113.24' }],
  ['an emptied field is named', ['gateway'], { only: ['gateway'], gateway: '' }],
  ['the servers, without the empty row', ['dns'], { only: ['dns'], dns: ['203.0.113.1'] }],
  ['the switch of the servers', ['ownResolvers'], { only: ['ownDNS'], ownDNS: true }],
  ['a password is sent as typed', ['username', 'password'], { only: ['username', 'password'], username: 'u', password: ' p ' }],
])
  test(`request: ${name}`, () => assert.deepEqual(requestOf(full, 'wan', changed), { interface: 'wan', ...want }))

const probe = (over) => ({ target: 'x', expectedVia: 'direct', actualVia: 'direct', ok: true, ...over })
for (const [name, p, iface, n, want] of [
  ['the address of the connection', { directIP: '203.0.113.24' }, dhcp, 1, ['success', 'wan.probeOwn']],
  ['another address: a router or a shared one in front', { directIP: '198.51.100.7' }, dhcp, 1, ['success', 'wan.probeShared']],
  ['another address and two ways out', { directIP: '198.51.100.7' }, dhcp, 2, ['success', 'wan.probeAnyWay']],
  ['its own address, two ways out', { directIP: '203.0.113.24' }, dhcp, 2, ['success', 'wan.probeOwn']],
  ['nobody answered, though "ok"', { detail: 'no active tunnel; egress=' }, dhcp, 1, ['warning', 'wan.probeSilent']],
  ['a working tunnel is no fault of the uplink', { directIP: '203.0.113.24', ok: false, actualVia: 'tunnel' }, dhcp, 1, ['success', 'wan.probeOwn']],
  ['IPv6', { directIP: '2001:db8::24' }, { ...dhcp, ipv6: ['2001:db8::24/64'] }, 1, ['success', 'wan.probeOwn']],
  ['the connection is not known', { directIP: '203.0.113.24' }, undefined, 0, ['success', 'wan.probeShared']],
])
  test(`check: ${name}`, () => {
    const s = pathSaid(probe(p), iface, n)
    assert.deepEqual([s.type, s.key, s.addr], [...want, p.directIP ?? ''])
  })

const ok = { stale: false, hasRoute: true, ambiguous: false, silent: false }
for (const [name, over, want] of [
  ['works', {}, 'wan.haveInternet'],
  ['two ways out', { ambiguous: true }, 'wan.ambiguous'],
  ['the check got no answer', { silent: true }, 'wan.noAnswer'],
  ['the check got no answer, two ways out', { silent: true, ambiguous: true }, 'wan.noAnswer'],
  ['no gateway', { hasRoute: false, silent: true }, 'wan.noGateway'],
  ['no link to the router', { stale: true, hasRoute: false, silent: true, ambiguous: true }, 'wan.staleTitle'],
])
  test(`headline: ${name}`, () => assert.equal(headline({ ...ok, ...over }).key, want))
