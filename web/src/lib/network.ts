import type { RouteRule } from '../api/client'

export function network(value: string) {
  const [addr, bits, ...extra] = value.trim().split('/')
  const v6 = addr.includes(':')
  const size = v6 ? 128 : 32
  const prefix = bits === undefined ? size : Number(bits)
  if (extra.length || (bits !== undefined && !/^\d+$/.test(bits)) || prefix > size) throw Error()
  let words = addr.split('.')
  if (v6) {
    const [head, tail] = new URL(`http://[${addr}]`).hostname.slice(1, -1).split('::')
    const left = head ? head.split(':') : []
    const right = tail ? tail.split(':') : []
    words = [...left, ...Array(8 - left.length - right.length).fill('0'), ...right]
  } else if (words.length !== 4 || words.some((w) => !/^(0|[1-9]\d?\d?)$/.test(w) || +w > 255)) {
    throw Error()
  }
  const span = 1n << BigInt(size - prefix)
  const n = words.reduce((x, w) => x * (v6 ? 65536n : 256n) + BigInt(parseInt(w, v6 ? 16 : 10)), 0n)
  const start = n - (n % span)
  const key = `${size}/${start}/${prefix}`
  return { start, end: start + span, size, key, value: `${addr}/${prefix}` }
}

export function overlaps(a: string, b: string) {
  const x = network(a),
    y = network(b)
  return x.size === y.size && x.start < y.end && y.start < x.end
}

// Compare the winning route on each interval of the removed prefix.
export function preview(value: string, list: RouteRule[], main = 'tunnel') {
  const { start, end } = network(value)
  const nets = list
    .filter((r) => r.kind !== 'domain' && overlaps(r.value, value))
    .map((r) => ({
      ...network(r.value),
      via: r.target === 'direct' ? 'direct' : r.exitNodeID || main,
    }))
  const points = new Set([start, ...nets.flatMap((n) => [n.start, n.end])])
  const paths = new Set<string>()
  for (const x of points) {
    if (x < start || x >= end) continue
    const hits = nets.filter((n) => n.start <= x && x < n.end)
    const best = hits.sort((a, b) => Number(a.end - a.start - (b.end - b.start)))[0]
    paths.add(hits.some((n) => n.via === 'direct') ? 'direct' : (best?.via ?? 'direct'))
  }
  const direct = paths.delete('direct')
  return { kind: direct ? (paths.size ? 'mixed' : 'direct') : 'tunnel', exits: [...paths] }
}
