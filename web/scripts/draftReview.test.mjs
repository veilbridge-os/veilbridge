import assert from 'node:assert/strict'
import { test } from 'node:test'
import { acknowledge, draftReader, emptyReview, stageRecorder, reviewedVersion, updateReview } from '../src/lib/draftReview.ts'

const draft = (letter, to = '••••') => ({changes: [{to}], draft_version: letter.repeat(64)})
const first = draft('a')
const second = draft('b')

test('a different hidden value behind identical text needs a new review', () => {
  const initial = updateReview(emptyReview(), first)
  assert.equal(reviewedVersion(initial, first.draft_version), first.draft_version)
  const next = updateReview(initial, second)
  assert.deepEqual(next.rows, initial.rows)
  assert.equal(next.changed, true)
  assert.equal(reviewedVersion(next, first.draft_version), null)
  assert.equal(reviewedVersion(updateReview(next, second), second.draft_version), null)
  Object.assign(next, acknowledge(next, next.version))
  assert.equal(reviewedVersion(next, first.draft_version), null)
  assert.equal(reviewedVersion(next, second.draft_version), second.draft_version)
})

test('old servers, failed reads, and malformed versions cannot authorize apply', () => {
  const initial = updateReview(emptyReview(), first)
  for (const bad of [undefined, {}, {changes: []}, draft(''), draft('z'), {...first, changes: null}]) {
    const next = updateReview(initial, bad)
    assert.equal(next.failed, true)
    assert.deepEqual(next.rows, initial.rows)
    assert.equal(reviewedVersion(next, first.draft_version), null)
  }
})

test('two tabs, lost connectivity, late responses, clear and sign-out', async () => {
  let serving = first
  function tab() {
    let current = emptyReview()
    const reader = draftReader(async () => serving, data => {
      current = updateReview(current, data)
      return !current.failed
    })
    return {...reader, view: () => current}
  }
  const a = tab()
  const b = tab()
  await Promise.all([a.refresh(), b.refresh()])
  const delayed = Promise.withResolvers()
  serving = delayed.promise
  const late = a.refresh()
  await Promise.resolve()
  serving = draft('c', 'new')
  await b.refresh()
  await a.refresh()
  delayed.resolve(first)
  await late
  assert.equal(a.view().rows[0].to, 'new')
  assert.deepEqual(a.view(), b.view())
  serving = Promise.reject(Error('offline'))
  assert.equal(await a.refresh(), false)
  assert.equal(a.view().rows[0].to, 'new')
  serving = {...second, changes: []}
  await a.refresh()
  assert.equal(a.view().failed, false)
  assert.deepEqual(a.view().rows, [])
  serving = first
  const stale = a.refresh()
  a.invalidate()
  assert.equal(await stale, false)
  assert.deepEqual(a.view().rows, [])
})

test('clearing after apply, discard or rollback requires no extra dismissal', () => {
  const initial = updateReview(emptyReview(), first)
  for (const old of [initial, updateReview(initial, second)]) {
    const empty = updateReview(old, {...draft('c'), changes: []})
    assert.equal(empty.changed, false)
    assert.equal(reviewedVersion(empty, empty.version), null)
  }
  const conflict = updateReview({...initial, conflict: true}, {...second, changes: []})
  assert.equal(conflict.changed, false)
})

for (const gap of [0, 3]) {
  for (const to of ['••••', 'new']) {
    test(`replacing a draft after ${gap} empty reads requires review, display ${to}`, () => {
      const blank = {...draft('c'), changes: []}
      const original = updateReview(emptyReview(), first)
      let current = original
      for (let i = 0; i < gap; i++) {
        current = updateReview(current, blank)
        assert.equal(current.changed, false)
        assert.equal(acknowledge(current, current.version), current)
        current = updateReview(current, undefined)
      }
      const replacement = draft('b', to)
      current = updateReview(current, replacement)
      current = updateReview(current, replacement)
      assert.equal(current.changed, true)
      assert.equal(acknowledge(current, original.version), current)
      assert.equal(reviewedVersion(current, current.version), null)
      current = updateReview(updateReview(current, blank), replacement)
      assert.equal(reviewedVersion(current, current.version), null)
      const accepted = acknowledge(current, current.version)
      assert.equal(reviewedVersion(accepted, accepted.version), replacement.draft_version)
      assert.equal(updateReview(updateReview(accepted, blank), first).changed, true)
      assert.equal(updateReview(updateReview(accepted, blank), replacement).changed, false)
    })
  }
}

const blank = {...draft('0'), changes: []}
const receipt = (from, to) => ({
  previous_empty: from === blank,
  previous_version: from.draft_version,
  saved_version: to.draft_version,
})
function session() {
  const review = {value: emptyReview()}
  const recorder = stageRecorder(review)
  return {
    ...recorder,
    show(data) { review.value = updateReview(review.value, data) },
    allowed() { return !!reviewedVersion(review.value, review.value.version) },
    current() { return review.value },
  }
}

for (const early of [false, true]) {
  test(`own draft after apply or discard, stream first=${early}`, async () => {
    const tab = session()
    tab.show(first)
    tab.show(blank)
    const result = Promise.withResolvers()
    const save = tab.save(() => result.promise)
    if (early) {
      tab.show(second)
      assert.equal(tab.allowed(), false)
      assert.equal(tab.current().saving, true)
    }
    result.resolve(receipt(blank,second))
    await save
    tab.show(second)
    assert.equal(tab.allowed(), true)
    const third = draft('c')
    await tab.save(async () => receipt(second,third))
    tab.show(third)
    assert.equal(tab.allowed(), true)
  })
}

test('overlapping LAN saves chain in reverse reply order, never across a masked edit', async () => {
  for (const foreign of [false,true]) {
    const tab = session()
    tab.show(blank)
    const result = Promise.withResolvers()
    const save = tab.save(() => result.promise)
    await tab.save(async () => receipt(foreign ? draft('e') : first, second))
    tab.show(second)
    assert.equal(tab.allowed(),false)
    result.resolve(receipt(blank,first))
    await save
    assert.equal(tab.allowed(),!foreign)
  }
})

test('an unrelated replacement before or after a save is never accepted', async () => {
  const tab = session()
  tab.show(first)
  await tab.save(async () => receipt(draft('e'),second))
  tab.show(second)
  assert.equal(tab.allowed(),false)
  tab.show(blank)
  const result = Promise.withResolvers()
  const save = tab.save(() => result.promise)
  tab.show(draft('d'))
  result.resolve(receipt(blank,second))
  await save
  assert.equal(tab.allowed(),false)
  tab.show(second)
  assert.equal(tab.allowed(),true)
})

test('lost and partial receipts cannot seed the initial review or a later session', async () => {
  for (const bad of [null, {}, {...receipt(blank,first), previous_version:''},
    {...receipt(blank,first),saved_version:undefined}, {...receipt(blank,first),previous_empty:undefined}]) {
    const tab = session()
    tab.show(blank)
    await tab.save(async () => {
      tab.show(first)
      if (!bad) throw Error('offline')
      return bad
    }).catch(()=>{})
    tab.show(first)
    assert.equal(tab.allowed(),false)
  }
  const tab = session()
  tab.show(first)
  const result = Promise.withResolvers()
  const save = tab.save(() => result.promise)
  tab.reset()
  tab.show(second)
  result.resolve(receipt(first,second))
  await save
  assert.equal(tab.allowed(),false)
})
