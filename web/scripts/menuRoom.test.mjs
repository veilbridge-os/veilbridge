// Where the lists of the menu's foot open (src/lib/menuRoom.ts). Run by
// `npm run lint`; needs Node 22.18+.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { menuRoom } from '../src/lib/menuRoom.ts'

const at = (top, height = 44) => ({ top, bottom: top + height })

test('at the foot of the menu the list opens upwards and stays on screen', () => {
  for (const h of [560, 640, 800]) {
    const r = menuRoom(at(h - 48), h, 0)
    assert.equal(r.placement, 'top')
    assert.ok(r.maxHeight <= h - 48, `${h}: ${r.maxHeight}`)
  }
})

test('over the apply bar: the list never goes below its upper edge', () => {
  // The menu ends where the bar begins, 258 high on a phone.
  for (const h of [560, 640, 800]) {
    const top = h - 258 - 48
    const r = menuRoom(at(top), h, 258)
    assert.equal(r.placement, 'top')
    assert.ok(r.maxHeight <= top)
    assert.ok(r.maxHeight >= 96)
  }
})

test('in the header it opens downwards, down to the bar and no further', () => {
  const r = menuRoom(at(14, 36), 900, 274)
  assert.equal(r.placement, 'bottom')
  assert.ok(50 + r.maxHeight <= 900 - 274)
})

test('the larger side wins when the menu is scrolled', () => {
  assert.equal(menuRoom(at(40), 800, 258).placement, 'bottom')
  assert.equal(menuRoom(at(400), 800, 258).placement, 'top')
})

test('no room at all is still a list of two rows, and it scrolls', () => {
  assert.equal(menuRoom(at(60), 400, 300).maxHeight, 96)
})
