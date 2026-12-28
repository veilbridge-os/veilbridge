// Where a refusal is shown (src/lib/refusal.ts). Run by `npm run lint`; needs
// Node 22.18+.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { placeRefusal } from '../src/lib/refusal.ts'

const KNOWN = ['name', 'ports', 'family', 'before', 'id']
const GONE = 'openwrt: no rule "cfg05" on this device'

test('a field on screen gets its refusal', () => {
  assert.deepEqual(placeRefusal({ ports: 'bad' }, KNOWN, ['name', 'ports']), {
    key: 'ports',
    at: 'ports',
    said: 'bad',
  })
})

test('the entry itself is gone: the window says it, no field does', () => {
  assert.deepEqual(placeRefusal({ id: GONE }, KNOWN, ['name', 'ports', 'family']), {
    key: 'id',
    at: null,
    said: GONE,
  })
})

test('a folded field is not a place: the window says it', () => {
  assert.deepEqual(placeRefusal({ family: 'bad' }, KNOWN, ['name', 'ports']), {
    key: 'family',
    at: null,
    said: 'bad',
  })
  assert.equal(placeRefusal({ family: 'bad' }, KNOWN, ['name', 'family']).at, 'family')
})

test('several at once: what can be corrected here first, then the entry', () => {
  assert.equal(placeRefusal({ id: GONE, ports: 'bad' }, KNOWN, ['ports']).at, 'ports')
  assert.equal(placeRefusal({ family: 'bad', id: GONE }, KNOWN, ['ports']).key, 'id')
})

test('nothing named that the panel knows: the caller shows the message as it came', () => {
  assert.equal(placeRefusal({}, KNOWN, ['name']), null)
  assert.equal(placeRefusal({ somethingNew: 'bad' }, KNOWN, ['name']), null)
})
