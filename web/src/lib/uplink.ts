// What the internet screen may say about the uplink, and what its form starts
// from. Decided here, apart from the screen, so that every case has a row in
// scripts/uplink.test.mjs. Message keys are returned, never text.
import type {
  ConfigChange,
  NetworkInterface,
  PathProbe,
  WANConfig,
  WANSettings,
} from '@/api/client'

export type Proto = 'dhcp' | 'static' | 'pppoe'

export interface UplinkForm {
  /** Empty: the device has a type this form cannot set. */
  proto: Proto | ''
  address: string
  netmask: string
  gateway: string
  ownResolvers: boolean
  dns: string[]
  username: string
  password: string
}

/** The rows of the draft that belong to this connection: it may hold others.
 * Told by the key and not by the label: an uplink called `lan` is labelled as
 * the local network. */
export function uplinkRows(staged: readonly ConfigChange[], iface: string): ConfigChange[] {
  return staged.filter((c) => c.detail?.replace(/^-/, '').startsWith(`network.${iface}.`))
}

/** The form as the settings on the device have it, the draft included. They
 * are not what the connection got: the provider's servers are no setting. */
export function deviceForm(s: WANSettings | null): UplinkForm {
  const known = s?.proto === 'dhcp' || s?.proto === 'static' || s?.proto === 'pppoe'
  return {
    proto: known ? (s.proto as Proto) : '',
    address: s?.address ?? '',
    netmask: s?.netmask ?? '',
    gateway: s?.gateway ?? '',
    ownResolvers: s?.ownDNS ?? false,
    dns: s?.dns?.length ? [...s.dns] : [''],
    username: s?.username ?? '',
    password: '',
  }
}

export type Field = keyof UplinkForm

export function sameField(a: UplinkForm, b: UplinkForm, f: Field): boolean {
  if (f !== 'dns') return a[f] === b[f]
  return a.dns.length === b.dns.length && a.dns.every((d, i) => d === b.dns[i])
}

/** The fields the form shows for its type. */
export function shownFields(form: UplinkForm): Field[] {
  if (form.proto === 'static') return ['proto', 'address', 'netmask', 'gateway', 'dns']
  const own: Field[] = form.ownResolvers ? ['ownResolvers', 'dns'] : ['ownResolvers']
  return form.proto === 'pppoe' ? ['proto', 'username', 'password', ...own] : ['proto', ...own]
}

/** What is sent to the device: the fields the person changed and no others.
 * The device adds the rest from its own settings, which may be newer than the
 * form. The connection is named: the settings were read from it, and with no
 * way out the device could not tell which one is meant. */
export function requestOf(form: UplinkForm, iface: string, changed: readonly Field[]): WANConfig {
  const cfg: WANConfig = {
    interface: iface,
    only: changed.map((f) => (f === 'ownResolvers' ? 'ownDNS' : f)),
  }
  for (const f of changed) {
    if (f === 'ownResolvers') cfg.ownDNS = form.ownResolvers
    else if (f === 'dns') cfg.dns = form.dns.map((d) => d.trim()).filter(Boolean)
    // A password is sent as typed: a space may be part of it.
    else if (f === 'password') cfg.password = form.password
    else cfg[f] = form[f].trim()
  }
  return cfg
}

export interface ProbeSaid {
  type: 'success' | 'warning'
  key: string
  addr: string
}

/** The proof is the address the request came back from. `ok` and `actualVia`
 * are about the tunnel: with none up they say "direct" even when nobody
 * answered, and with a working one "tunnel" while the uplink is fine. */
export function pathSaid(
  probe: PathProbe,
  iface: NetworkInterface | undefined,
  candidates: number,
): ProbeSaid {
  const addr = probe.directIP ?? ''
  if (!addr) return { type: 'warning', key: 'wan.probeSilent', addr }
  const own = [...(iface?.ipv4 ?? []), ...(iface?.ipv6 ?? [])].map((a) => a.split('/')[0])
  if (own.includes(addr)) return { type: 'success', key: 'wan.probeOwn', addr }
  // With two ways out the request may have taken the other one.
  if (candidates > 1) return { type: 'success', key: 'wan.probeAnyWay', addr }
  return { type: 'success', key: 'wan.probeShared', addr }
}

export interface Headline {
  key: string
  icon: string
  tone: 'ok' | 'warn' | 'muted'
}

export function headline(s: {
  stale: boolean
  hasRoute: boolean
  ambiguous: boolean
  silent: boolean
}): Headline {
  if (s.stale) return { key: 'wan.staleTitle', icon: 'snow', tone: 'muted' }
  if (!s.hasRoute) return { key: 'wan.noGateway', icon: 'plug', tone: 'warn' }
  if (s.silent) return { key: 'wan.noAnswer', icon: 'alert', tone: 'warn' }
  if (s.ambiguous) return { key: 'wan.ambiguous', icon: 'fork', tone: 'warn' }
  return { key: 'wan.haveInternet', icon: 'check', tone: 'ok' }
}
