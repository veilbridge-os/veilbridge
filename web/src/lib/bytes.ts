// Byte counts in one spelling for the whole panel (#56), with the units in the
// panel's language: whole units above ten, one decimal below, KB under a
// megabyte — "0 MB" for a device that fetched a few pages would read as
// "nothing", which is untrue.
import { useI18n } from 'vue-i18n'

const MB = 1024 * 1024
const GB = 1024 * MB

/** One decimal below the limit, whole above it. */
const round = (v: number, limit: number) => (v < limit ? Math.round(v * 10) / 10 : Math.round(v))

export function useBytes() {
  const { t, n } = useI18n()

  function fmtTraffic(bytes?: number | null): string {
    const b = bytes ?? 0
    if (b < MB) return `${n(Math.round(Math.max(0, b) / 1024))} ${t('units.kb')}`
    if (b < GB) return `${n(round(b / MB, 10))} ${t('units.mb')}`
    return `${n(round(b / GB, 10))} ${t('units.gb')}`
  }

  /** "182 / 245" and its unit apart: the pair shares one unit, the larger
   * number's, and is rounded the same way. */
  function fmtPair(used = 0, total = 0): { value: string; unit: string } {
    const big = total >= GB
    const per = big ? GB : MB
    const limit = total / per < 100 ? Number.POSITIVE_INFINITY : 0
    return {
      value: `${n(round(used / per, limit))} / ${n(round(total / per, limit))}`,
      unit: t(big ? 'units.gb' : 'units.mb'),
    }
  }

  return { fmtTraffic, fmtPair }
}
