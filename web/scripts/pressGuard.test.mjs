// When the apply bar takes a press (src/lib/pressGuard.ts). Run by
// `npm run lint`; needs Node 22.18+.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { pressGuard, SETTLE_MS } from '../src/lib/pressGuard.ts'

/** A bar on one state, on screen long enough. */
function bar(state = 'draft v1 ready') {
  let at = 0
  const guard = pressGuard(() => at)
  const to = (next) => {
    if (guard.change(next)) guard.shown()
  }
  const wait = (ms) => {
    at += ms
  }
  const tap = () => {
    guard.press()
    return guard.click()
  }
  to(state)
  wait(5000)
  return { guard, to, wait, tap }
}

test('a tap on a state that has been there counts', () => {
  assert.equal(bar().tap(), true)
})

test('the second half of a double tap never reaches the next state', () => {
  for (const answer of [0, 60, 300, 1500]) {
    for (const gap of [1, 120, 300, 500, SETTLE_MS - 1]) {
      const b = bar()
      assert.equal(b.tap(), true)
      b.to('applying')
      b.wait(answer)
      b.to('awaiting_confirm s1 ask')
      b.wait(gap)
      assert.equal(b.tap(), false, `answer ${answer}, second tap ${gap} after it`)
    }
  }
})

test('impatient tapping confirms nothing until it stops for a second', () => {
  for (const answer of [0, 300, 1500]) {
    const b = bar()
    const sent = []
    let state = 'draft v1 ready'
    // What the button under the finger does in each state.
    const tap = () => {
      if (!b.tap()) return
      if (state === 'draft v1 ready') {
        sent.push('POST /apply')
        state = 'applying'
      } else if (state === 'awaiting_confirm s1 ask') sent.push('POST /apply/confirm')
      b.to(state)
    }
    for (let at = 0; at <= 4000; at += 100) {
      if (at === answer + 100) {
        state = 'awaiting_confirm s1 ask'
        b.to(state)
      }
      if (at % 200 === 0) tap()
      b.wait(100)
    }
    assert.deepEqual(sent, ['POST /apply'], `answer ${answer}`)
    b.wait(SETTLE_MS - 101)
    assert.equal(b.guard.ready(), false)
    b.wait(1)
    tap()
    assert.deepEqual(sent, ['POST /apply', 'POST /apply/confirm'], `answer ${answer}`)
  }
})

test('each change starts the second again, back to an earlier state included', () => {
  const b = bar()
  b.to('applying')
  b.to('draft v1 ready')
  b.wait(SETTLE_MS - 1)
  assert.equal(b.guard.ready(), false)
  b.wait(1)
  assert.equal(b.tap(), true)
})

test('the same state said again is not a change', () => {
  const b = bar()
  b.to('draft v1 ready')
  assert.equal(b.tap(), true)
})

test('another version of the draft is another state: only one that was seen is applied', () => {
  const b = bar('draft v2 changed')
  assert.equal(b.tap(), true)
  b.to('draft v2 ready')
  b.wait(400)
  assert.equal(b.tap(), false)
  b.wait(SETTLE_MS)
  b.to('draft v3 ready')
  assert.equal(b.tap(), false)
})

test('a press begun on one state does not end on another, however long it is held', () => {
  const b = bar()
  b.guard.press()
  b.to('awaiting_confirm s1 ask')
  b.wait(SETTLE_MS * 3)
  assert.equal(b.guard.click(), false)
  b.wait(SETTLE_MS)
  assert.equal(b.tap(), true)
})

test('a press begun too early does not count when released late', () => {
  const b = bar()
  b.to('awaiting_confirm s1 ask')
  b.wait(500)
  b.guard.press()
  b.wait(SETTLE_MS)
  assert.equal(b.guard.click(), false)
})

test('Enter held down is one press', () => {
  const b = bar()
  assert.equal(b.tap(), true)
  b.to('awaiting_confirm s1 ask')
  for (let i = 0; i < 100; i++) {
    b.wait(33)
    b.guard.repeat(true)
    assert.equal(b.guard.click(), false)
  }
})

test('Enter pressed beside a button and still down when a button gets the focus is no press', () => {
  const b = bar()
  b.guard.press()
  b.guard.repeat(true)
  assert.equal(b.guard.click(), false)
})

test('Space held down counts by the press that began it', () => {
  const b = bar()
  b.guard.press()
  b.wait(700)
  b.guard.repeat(false)
  assert.equal(b.guard.click(), true)
  // Begun outside the bar: only repeats are heard here.
  b.guard.repeat(false)
  assert.equal(b.guard.click(), false)
})

test('a click without a press, from an assistive program, is judged by the moment', () => {
  const b = bar()
  assert.equal(b.guard.click(), true)
  b.to('awaiting_confirm s1 ask')
  assert.equal(b.guard.click(), false)
  b.wait(SETTLE_MS)
  assert.equal(b.guard.click(), true)
})

test('a press that came to nothing is not held against the next click', () => {
  const b = bar()
  b.to('awaiting_confirm s1 ask')
  b.wait(300)
  // A finger drawn across the bar during the pause: no click follows.
  b.guard.press()
  b.guard.forget()
  b.wait(5000)
  assert.equal(b.guard.click(), true)
})

test('a state nobody has been shown yet settles from the moment it is shown', () => {
  const b = bar()
  b.guard.change('awaiting_confirm s1 ask')
  b.wait(60_000)
  assert.equal(b.tap(), false)
  // Being refused is not being shown.
  b.wait(60_000)
  assert.equal(b.guard.ready(), false)
  b.guard.shown()
  b.wait(SETTLE_MS)
  assert.equal(b.tap(), true)
})
