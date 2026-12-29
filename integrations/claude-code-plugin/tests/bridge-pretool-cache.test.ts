import { describe, expect, test } from 'claude-code/testing'
import {
  createPreToolCache,
  markToolCompleted,
  recordPreTool,
  takePreTool,
} from '../hooks/bridge'

describe('PreToolCache bounded ambiguity tracking', () => {
  test('bounds cache.ambiguous keys and per-key id sets to CACHE_MOST instead of leaking indefinitely', () => {
    const cache = createPreToolCache()

    // 1. Over 128 distinct ambiguous keys must evict oldest entries rather than growing unboundedly.
    for (let i = 0; i < 200; i++) {
      recordPreTool(cache, { tool: 'Bash', tool_use_id: `a-${i}-1`, command: `cmd-${i}` })
      recordPreTool(cache, { tool: 'Bash', tool_use_id: `a-${i}-2`, command: `cmd-${i}` })
    }
    expect(cache.ambiguous.size).toBeLessThanOrEqual(128)

    // 2. Repeated overlapping calls under one ambiguous key must bound its id set as well.
    for (let j = 0; j < 200; j++) {
      recordPreTool(cache, { tool: 'Bash', tool_use_id: `same-${j}`, command: 'git status' })
    }
    const sameSet = [...cache.ambiguous.values()].at(-1)
    expect(sameSet).toBeDefined()
    expect(sameSet!.size).toBeLessThanOrEqual(128)
  })

  test('prunes already-completed ids from cache.ambiguous so a fresh call is not permanently poisoned', () => {
    const cache = createPreToolCache()

    // Mark two ids completed first, then simulate an ambiguous entry whose ids are all completed
    // (e.g., via takePreTool(..., hasActiveSameKey=true) or out-of-order completion).
    recordPreTool(cache, { tool: 'Bash', tool_use_id: 't1', command: 'ls' })
    expect(takePreTool(cache, 'Bash', { command: 'ls' }, '', true)).toEqual({ id: '', ambiguous: true })
    // Even if a stale completed id remained in the ambiguous set, recording a new call after t1 completed
    // must recover to clean single-call pairing instead of staying ambiguous forever.
    cache.completed.add('t1')
    recordPreTool(cache, { tool: 'Bash', tool_use_id: 't2', command: 'ls' })
    expect(takePreTool(cache, 'Bash', { command: 'ls' })).toEqual({ id: 't2', ambiguous: false })
  })

  test('takePreTool with hasActiveSameKey also bounds cache.ambiguous size', () => {
    const cache = createPreToolCache()
    for (let i = 0; i < 200; i++) {
      recordPreTool(cache, { tool: 'Read', tool_use_id: `r-${i}`, file_path: `/f/${i}` })
      expect(takePreTool(cache, 'Read', { file_path: `/f/${i}` }, '', true)).toEqual({ id: '', ambiguous: true })
    }
    expect(cache.ambiguous.size).toBeLessThanOrEqual(128)
    markToolCompleted(cache, 'r-199')
  })
})
