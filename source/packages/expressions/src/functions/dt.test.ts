import { describe, expect, it } from 'vitest'
import { isInstantText } from './dt.js'

describe('isInstantText', () => {
  it('accepts an instant whose fields are all at their upper bound', () => {
    expect(isInstantText('2026-03-01T23:59:59+23:59')).toBe(true)
    expect(isInstantText('2026-03-01T00:00:00Z')).toBe(true)
  })

  it.each([
    ['hour 24', '2026-03-01T24:00:00Z'],
    ['minute 60', '2026-03-01T10:60:00Z'],
    ['second 60', '2026-03-01T10:30:60Z'],
    ['offset hour 24', '2026-03-01T10:30:00+24:00'],
    ['offset minute 60', '2026-03-01T10:30:00+01:60'],
  ])('refuses %s', (_name, text) => {
    expect(isInstantText(text)).toBe(false)
  })
})
