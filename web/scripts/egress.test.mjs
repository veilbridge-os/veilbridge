// The dashboard's claims, one row per situation (src/lib/egress.ts). Run by
// `npm run lint`; needs Node 22.18+, like check-i18n-keys.mjs.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { devicesSaid, exitSaid, probeSaid, tunnelState } from '../src/lib/egress.ts'

const node = (status) => ({ node: { id: 'a', name: 'amsterdam' }, status })
const running = { active: true, handshakeAgeSec: 5, rxBytes: 0, txBytes: 0, nodeId: 'a' }
const status = (over = {}, conn = {}) => ({
  connection: { state: 'up', name: 'amsterdam', handshakeAgeSec: 5, networks: ['0.0.0.0/0'], ...conn },
  rules: [],
  unapplied: false,
  ...over,
})
const rule = (value, target, state, paths) => ({ id: value, kind: 'subnet', value, target, state, paths })
const through = (state = 'active') => rule('10.1.0.0/16', 'tunnel', state)
const whole = (state = 'active', paths) => rule('0.0.0.0/0', 'tunnel', state, paths)
const work = { networks: ['10.20.0.0/16'] }
/** "Everything except 10.0.0.0/8, 172.16.0.0/12 and 192.168.0.0/16", as the
 * clients' own calculators write it (shortened). */
const wide = {
  networks: ['0.0.0.0/5', '8.0.0.0/7', '11.0.0.0/8', '12.0.0.0/6', '16.0.0.0/4', '32.0.0.0/3', '64.0.0.0/2', '128.0.0.0/3'],
}
/** A split list of public services. */
const split = { networks: ['104.16.0.0/12', '142.250.0.0/15', '149.154.160.0/20'] }
const idle = { ...running, handshakeAgeSec: 1500 }

const base = { nodes: [node(running)], nodesFailed: false, rules: status(), rulesLoaded: true }
const off = [node({ ...running, active: false })]

for (const [name, over, want] of [
  ['the list of nodes has not come', { nodes: null }, 'loading'],
  ['the list of nodes could not be read', { nodes: null, nodesFailed: true }, 'unknown'],
  ['no nodes', { nodes: [] }, 'none'],
  ['none is on, the rules have not come', { nodes: off, rules: null, rulesLoaded: false }, 'loading'],
  ['none is chosen', { nodes: off, rules: status({}, { state: 'none' }) }, 'off'],
  ['one is chosen and not running', { nodes: off, rules: status({}, { state: 'down' }) }, 'down'],
  ['none is on, the rules could not be read', { nodes: off, rules: null }, 'down'],
  ['the exit differs', { tunnelUp: true, egressCheck: 'measured' }, 'up'],
  ['the exit is the direct address', { egressCheck: 'measured' }, 'past'],
  ['the exit is being asked for', { egressCheck: 'pending' }, 'checking'],
  ['the router says nothing about the exit', {}, 'checking'],
  ['no exit, the server answered lately', { egressCheck: 'failed' }, 'blind'],
  [
    'no exit, three minutes of silence',
    { egressCheck: 'failed', nodes: [node({ ...running, handshakeAgeSec: 181 })] },
    'silent',
  ],
  [
    'no exit, never answered',
    { egressCheck: 'failed', nodes: [node({ ...running, handshakeAgeSec: -1 })] },
    'silent',
  ],
  [
    'no exit, the state could not be read',
    { egressCheck: 'failed', nodes: [node({ ...running, handshakeAgeSec: -1, lastError: 'denied' })] },
    'unread',
  ],
  [
    'no exit, its networks have not come',
    { egressCheck: 'failed', rules: null, rulesLoaded: false },
    'loading',
  ],
  ['no exit, where it leads is not known', { egressCheck: 'failed', nodes: [node(idle)], rules: null }, 'blind'],
  ['no exit, the engine routes nothing', { egressCheck: 'failed', nodes: [node(idle)], rules: status({}, { networks: null }) }, 'blind'],
  [
    'a list of public networks, silent: nobody may have asked',
    { egressCheck: 'failed', nodes: [node(idle)], rules: status({}, split) },
    'blind',
  ],
  [
    'private and public networks together',
    {
      egressCheck: 'failed',
      nodes: [node(idle)],
      rules: status({}, { networks: ['10.20.0.0/16', '142.250.0.0/15'] }),
    },
    'blind',
  ],
  ...['172.31.0.0/16', '192.168.5.0/24', '100.64.0.0/10', 'fd00:1::/64', '10.0.0.5/32'].map((x) => [
    `private: ${x}`,
    { egressCheck: 'failed', nodes: [node(idle)], rules: status({}, { networks: [x] }) },
    'nets',
  ]),
  ...['172.32.0.0/16', '192.169.0.0/16', '100.128.0.0/16', '2001:db8::/32', '10.0.0.0/7'].map((x) => [
    `not private: ${x}`,
    { egressCheck: 'failed', nodes: [node(idle)], rules: status({}, { networks: [x] }) },
    'blind',
  ]),
  ['a workplace, idle for long', { egressCheck: 'failed', nodes: [node(idle)], rules: status({}, work) }, 'nets'],
  ['nobody answers without the tunnel either', { egressCheck: 'offline', nodes: [node(idle)] }, 'blind'],
  ['a workplace without the internet', { egressCheck: 'offline', nodes: [node(idle)], rules: status({}, work) }, 'nets'],
  ['a workplace, being asked', { egressCheck: 'pending', rules: status({}, work) }, 'nets'],
  ['a workplace with an exit after all', { tunnelUp: true, egressCheck: 'measured', rules: status({}, work) }, 'up'],
  [
    'everything but home, silent',
    { egressCheck: 'failed', nodes: [node(idle)], rules: status({}, wide) },
    'silent',
  ],
  [
    'IPv6 internet only, silent',
    { egressCheck: 'failed', nodes: [node(idle)], rules: status({}, { networks: ['::/0'] }) },
    'silent',
  ],
])
  test(`tunnel: ${name} -> ${want}`, () => assert.equal(tunnelState({ ...base, ...over }), want))

for (const [name, tunnel, st, direct, type, key] of [
  ['two addresses that differ', 'up', running, true, 'success', 'egressProof'],
  ['no direct address to compare', 'up', running, false, 'info', 'egressNoDirect'],
  ['past the tunnel', 'past', running, true, 'error', 'pastTunnelHint'],
  ['silent for long', 'silent', idle, true, 'warning', 'lastHandshake'],
  ['never answered', 'silent', { ...running, handshakeAgeSec: -1 }, true, 'warning', 'handshakeNever'],
  ['no exit', 'blind', running, true, 'warning', 'noExitHint'],
  ['no exit and no answer ever', 'blind', { ...running, handshakeAgeSec: -1 }, true, 'warning', 'noExitNever'],
  ['a workplace, idle', 'nets', idle, true, 'info', 'netsLast'],
  ['a workplace, not used yet', 'nets', { ...running, handshakeAgeSec: -1 }, true, 'info', 'netsNever'],
  [
    'not read is not "never"',
    'nets',
    { ...running, handshakeAgeSec: -1, lastError: 'denied' },
    true,
    'warning',
    'statusUnread',
  ],
  ['not read', 'blind', { ...running, handshakeAgeSec: -1, lastError: 'denied' }, true, 'warning', 'statusUnread'],
])
  test(`exit: ${name}`, () => {
    const said = exitSaid(tunnel, st, direct)
    assert.deepEqual([said.type, said.key], [type, `tiles.${key}`])
  })

test('exit: nobody answers without the tunnel either', () =>
  assert.deepEqual(exitSaid('blind', idle, true, 'offline'), { type: 'warning', key: 'tiles.noExitOffline' }))

for (const [via, asked, type, key] of [
  ['tunnel', 'up', 'success', 'probeViaTunnel'],
  ['tunnel', 'blind', 'success', 'probeViaTunnel'],
  ['direct', 'up', 'error', 'probeNotViaTunnel'],
  ['direct', 'past', 'error', 'probeNotViaTunnel'],
  ['direct', 'silent', 'error', 'probeNotViaTunnel'],
  ['direct', 'blind', 'warning', 'probeUnproven'],
  ['direct', 'checking', 'warning', 'probeUnproven'],
  ['direct', 'unknown', 'warning', 'probeUnproven'],
  ['direct', 'loading', 'warning', 'probeUnproven'],
  ['direct', 'nets', 'info', 'probeNets'],
  ['direct', 'none', 'info', 'probeNoTunnel'],
  ['direct', 'off', 'info', 'probeNoTunnel'],
  ['direct', 'down', 'info', 'probeNoTunnel'],
])
  test(`check: "${via}" while "${asked}"`, () =>
    assert.deepEqual(probeSaid(via, asked), { type, key: `tiles.${key}` }))

for (const tunnel of ['loading', 'unknown', 'none', 'off', 'down', 'checking'])
  test(`exit: nothing to say while "${tunnel}"`, () => assert.equal(exitSaid(tunnel, running, true), null))

const byRule = [
  { address: '1.1.1.1', via: 'connection' },
  { address: '10.0.0.1', via: 'direct', rule: { id: 'd' } },
]
const leak = [
  { address: '1.1.1.1', via: 'connection' },
  { address: '8.8.8.8', via: 'direct' },
]
const direct = (state) => rule('10.0.0.0/8', 'direct', state)

for (const [name, tunnel, st, type, key] of [
  ['the state could not be read', 'up', null, 'warning', 'devicesUnknown'],
  ['no rules', 'up', status(), 'warning', 'devicesDirect'],
  ['only a "directly" rule', 'up', status({ rules: [direct('active')] }), 'warning', 'devicesDirect'],
  [
    'a domain rule does nothing yet',
    'up',
    status({ rules: [{ ...through('pending'), kind: 'domain' }] }),
    'warning',
    'devicesDirect',
  ],
  ['a workplace without rules', 'nets', status({}, work), 'info', 'devicesOwnNets'],
  ['a workplace with a rule', 'nets', status({ rules: [through()] }, work), 'info', 'devicesSome'],
  ['everything but home, without rules', 'up', status({}, wide), 'success', 'devicesWide'],
  ['everything but home, with a rule', 'up', status({ rules: [through()] }, wide), 'success', 'devicesWide'],
  ['everything but home, exit not known', 'blind', status({}, wide), 'info', 'devicesWide'],
  ['everything but home, silent', 'silent', status({}, wide), 'error', 'devicesSilent'],
  ['everything and a workplace', 'up', status({}, { networks: ['0.0.0.0/0', '10.20.0.0/16'] }), 'info', 'devicesOwnNets'],
  ['a workplace not running', 'down', status({}, { ...work, state: 'down' }), 'warning', 'devicesDirect'],
  ['the router cannot route: a workplace', 'up', status({ refusal: 'x' }, work), 'error', 'devicesRefused'],
  [
    'the router cannot route, before "not applied"',
    'up',
    status({ refusal: 'x', unapplied: true, rules: [through('blocked')] }),
    'error',
    'devicesRefused',
  ],
  ['the router cannot route, and nothing asks', 'up', status({ refusal: 'x' }), 'warning', 'devicesDirect'],
  ['the marking is gone', 'up', status({ error: 'x', rules: [through('overridden')] }), 'error', 'devicesBroken'],
  ['a deleted rule still acts', 'up', status({ unapplied: true }), 'warning', 'devicesUnapplied'],
  ['the last apply failed', 'up', status({ applyError: 'x', rules: [through()] }), 'warning', 'devicesUnapplied'],
  ['blocked', 'down', status({ rules: [through('blocked')] }), 'error', 'devicesBlocked'],
  ['blocked with no nodes at all', 'none', status({ rules: [whole('blocked')] }), 'error', 'devicesBlocked'],
  ['some networks', 'up', status({ rules: [through()] }), 'info', 'devicesSome'],
  ['some networks, silent server', 'silent', status({ rules: [through()] }), 'error', 'devicesSilent'],
  ['the whole internet', 'up', status({ rules: [whole()] }), 'success', 'devicesAll'],
  ['the whole internet, silent server', 'silent', status({ rules: [whole()] }), 'error', 'devicesSilent'],
  ['the whole internet is no success past the tunnel', 'past', status({ rules: [whole()] }), 'info', 'devicesAll'],
  ['the whole internet, exit not known', 'blind', status({ rules: [whole()] }), 'info', 'devicesAll'],
  [
    'an exception in place',
    'up',
    status({ rules: [whole('partly', byRule), direct('active')] }),
    'success',
    'devicesAllExcept',
  ],
  [
    'an exception partly in place',
    'up',
    status({ rules: [whole('partly', byRule), direct('partly')] }),
    'success',
    'devicesAllExcept',
  ],
  [
    'the whole internet in both families',
    'up',
    status({ rules: [whole(), rule('::/0', 'tunnel', 'active')] }),
    'success',
    'devicesAllBoth',
  ],
  [
    'both families with an exception',
    'up',
    status({ rules: [whole('partly', byRule), rule('::/0', 'tunnel', 'active'), direct('active')] }),
    'success',
    'devicesAllBothExcept',
  ],
  [
    'the IPv6 half does not work',
    'up',
    status({ rules: [whole(), rule('::/0', 'tunnel', 'refused')] }),
    'warning',
    'devicesPartly',
  ],
  [
    'a network inside the whole internet decides nothing',
    'up',
    status({ rules: [whole(), through('overridden')] }),
    'success',
    'devicesAll',
  ],
  [
    'a quarter listed twice is a quarter',
    'up',
    status({}, { networks: ['64.0.0.0/2', '64.0.0.0/2', '64.0.0.0/3'] }),
    'info',
    'devicesOwnNets',
  ],
  ['a half is not most of it', 'up', status({}, { networks: ['128.0.0.0/1'] }), 'info', 'devicesOwnNets'],
  ['public networks without rules', 'blind', status({}, split), 'info', 'devicesOwnNets'],
  ['an exception not in place yet', 'up', status({ rules: [whole(), direct('applying')] }), 'success', 'devicesAll'],
  ['a leak is not an exception', 'up', status({ rules: [whole('partly', leak)] }), 'warning', 'devicesPartly'],
  ['one works, one does not', 'up', status({ rules: [through(), whole('refused')] }), 'warning', 'devicesPartly'],
])
  test(`devices: ${name}`, () => {
    const said = devicesSaid(st, tunnel)
    assert.deepEqual([said.type, said.key], [type, `tiles.${key}`])
  })

test('devices: the numbers and the words of the router', () => {
  const said = (over, conn, tunnel = 'up') => devicesSaid(status(over, conn), tunnel)
  const blocked = said({ rules: [through('blocked'), rule('10.2.0.0/16', 'tunnel', 'blocked'), through()] })
  assert.deepEqual([blocked.params.n, blocked.count], [2, 2])
  const partly = said({ rules: [through(), rule('10.2.0.0/16', 'tunnel', 'active'), rule('10.3.0.0/16', 'tunnel', 'refused')] })
  assert.deepEqual(partly.params, { ok: 2, total: 3 })
  const some = said({ rules: [through(), rule('10.2.0.0/16', 'tunnel', 'active')] }, { networks: ['0.0.0.0/0', '10.9.0.0/16'] })
  assert.deepEqual([some.params, some.count, some.also], [{ n: 2, name: 'amsterdam' }, 2, '10.9.0.0/16'])
  assert.equal(said({ refusal: 'no lan zone' }, work).tech, 'no lan zone')
  assert.equal(said({ error: 'no table', rules: [through()] }).tech, 'no table')
  assert.equal(said({ applyError: 'nft: busy' }).tech, 'nft: busy')
  const many = { networks: ['10.1.0.0/16', '10.2.0.0/16', '10.3.0.0/16', '10.4.0.0/16'] }
  assert.equal(said({}, many).params.nets, '10.1.0.0/16, 10.2.0.0/16, 10.3.0.0/16…')
  assert.equal(exitSaid('nets', { ...running, handshakeAgeSec: -1, lastError: 'denied' }, true).tech, 'denied')
})

test('tunnel: silence is counted from three minutes', () => {
  const at = (age) =>
    tunnelState({ ...base, egressCheck: 'failed', nodes: [node({ ...running, handshakeAgeSec: age })] })
  assert.deepEqual([at(0), at(180), at(181)], ['blind', 'blind', 'silent'])
})

test('confirmed emergency protection overrides tunnel success and pending edits', () => {
  const damaged = status({ protection: true, unapplied: true, applyError: 'routing-protection-active', rules: [whole()] })
  assert.deepEqual(devicesSaid(damaged, 'up'), { type: 'error', key: 'tiles.devicesProtected' })
  const unverified = status({ error: 'verification failed', rules: [whole()] })
  assert.equal(devicesSaid(unverified, 'up').key, 'tiles.devicesBroken')
  assert.equal(devicesSaid(status({ rules: [whole()] }), 'up').type, 'success')
})

test('unread statistics override an earlier exit and preserve protection', () => {
  const failed = { ...running, handshakeAgeSec: -1, lastError: 'cannot read tunnel statistics' }
  for (const tunnelUp of [true, false]) {
    const state = tunnelState({ ...base, nodes: [node(failed)], tunnelUp, egressCheck: 'measured' })
    assert.equal(state, 'unread')
    assert.equal(devicesSaid(status({ protection: true }), state).key, 'tiles.devicesProtected')
    assert.equal(devicesSaid(status({ rules: [through('blocked')] }), state).key, 'tiles.devicesBlocked')
  }
})

test('offloading warns about bypass without exposing a service code', () => {
  const flow = { rules: [whole()], offloading: true }
  for (const over of [flow, { ...flow, unapplied: true, applyError: 'flow-offloading' }, { applyError: 'flow-offloading' }]) {
    assert.deepEqual(devicesSaid(status(over), 'up'), { type: 'warning', key: 'routes.offloadTitle' })
  }
  for (const [extra, key] of [
    [{ protection: true }, 'devicesProtected'],
    [{ refusal: 'no interface' }, 'devicesRefused'],
    [{ error: 'unknown' }, 'devicesBroken'],
    [{ applyError: 'another error' }, 'devicesUnapplied'],
    [{ rules: [through('blocked')] }, 'devicesBlocked'],
    [{ rules: [through('refused')] }, 'devicesPartly'],
  ]) assert.equal(devicesSaid(status({ ...flow, ...extra }), 'up').key, 'tiles.' + key)
  assert.equal(devicesSaid(status(flow), 'silent').key, 'tiles.devicesSilent')
  assert.equal(devicesSaid(null, 'unknown').key, 'tiles.devicesUnknown')
})
