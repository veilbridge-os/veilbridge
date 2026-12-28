// What starts the pause of the apply bar (src/lib/barStage.ts together with
// pressGuard.ts). Run by `npm run lint`; needs Node 22.18+.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { barStage } from '../src/lib/barStage.ts'
import { pressGuard, SETTLE_MS } from '../src/lib/pressGuard.ts'

const draft = { version: 'v1', failed: false, changed: false }
const DRAFT = { visible: true, draft, applying: false, phase: 'idle', id: '', expired: false }
const APPLYING = { ...DRAFT, draft: null, applying: true }
// `unreachable` and `confirmFailed` are the component's own; they are passed to
// show that they change nothing.
const ASK = { ...DRAFT, draft: null, phase: 'awaiting_confirm', id: 's1', unreachable: false }

/** The bar with a clock of its own, showing one view after another. */
function bar(first) {
  let at = 0
  const guard = pressGuard(() => at)
  const show = (view) => {
    if (guard.change(barStage(view))) guard.shown()
  }
  show(first)
  return {
    show,
    ready: () => guard.ready(),
    wait: (ms) => {
      at += ms
    },
    tap: () => {
      guard.press()
      return guard.click()
    },
  }
}

test('the link came back near the end: tapping every 700 ms confirms', () => {
  for (const left of [3000, 1500]) {
    const b = bar(ASK)
    b.wait(75_000)
    b.show({ ...ASK, unreachable: true })
    b.wait(12_000)
    b.show(ASK)
    const taken = []
    for (let at = 0; at < left; at += 700) {
      if (b.tap()) taken.push(at)
      b.wait(700)
    }
    assert.equal(taken[0], 0, `${left} ms left`)
    assert.equal(taken.length, Math.ceil(left / 700))
  }
})

test('a confirmation that did not arrive can be repeated at once', () => {
  const b = bar(ASK)
  b.wait(5000)
  assert.equal(b.tap(), true)
  b.show({ ...ASK, confirmFailed: true })
  assert.equal(b.tap(), true)
})

test('a double tap on "Apply" still confirms nothing', () => {
  for (const answer of [0, 300, 1500]) {
    for (const gap of [120, 300, 500, 900]) {
      const b = bar(DRAFT)
      b.wait(5000)
      assert.equal(b.tap(), true)
      b.show(APPLYING)
      b.wait(answer)
      b.show(ASK)
      b.wait(gap)
      assert.equal(b.tap(), false, `answer ${answer}, second tap ${gap} after it`)
    }
  }
})

test('the link lost and found again does not shorten the pause either', () => {
  const b = bar(APPLYING)
  b.wait(5000)
  b.show({ ...ASK, unreachable: true })
  b.wait(300)
  b.show(ASK)
  b.wait(SETTLE_MS - 301)
  assert.equal(b.ready(), false)
  b.wait(1)
  assert.equal(b.tap(), true)
})

test('what does change the buttons is a new stage each time', () => {
  const stages = [
    DRAFT,
    { ...DRAFT, draft: { ...draft, version: 'v2' } },
    { ...DRAFT, draft: { ...draft, changed: true } },
    { ...DRAFT, draft: { ...draft, failed: true } },
    APPLYING,
    ASK,
    { ...ASK, id: 's2' },
    { ...ASK, expired: true },
    { ...ASK, phase: 'reverted' },
    { ...ASK, phase: 'revert_failed' },
    { ...DRAFT, visible: false },
  ].map(barStage)
  assert.equal(new Set(stages).size, stages.length)
})
