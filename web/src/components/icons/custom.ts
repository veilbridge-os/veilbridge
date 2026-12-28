// The icons Element Plus does not have (M2.9).
//
// Everything else in the panel now uses @element-plus/icons-vue, exactly as
// the accepted artboards do. These have no counterpart there — a globe,
// the Wi-Fi states, a cable, a plug, USB, the "freeze" mark, the IPv6 mark and
// the brand glyph — so they stay ours, drawn to the same optical weight the
// artboards use (a 1.25 stroke on a 20 grid is the 64/1024 of Element Plus's
// own grid) and coloured by the surrounding text.
//
// The path data is copied verbatim from the design artboards, so the product
// and the mockups draw the same shape. It is static markup authored here, not input — hence innerHTML.
import { defineComponent, h } from 'vue'

function strokeIcon(name: string, body: string) {
  return defineComponent({
    name,
    render: () =>
      h('svg', {
        viewBox: '0 0 20 20',
        fill: 'none',
        stroke: 'currentColor',
        'stroke-width': 1.25,
        'stroke-linecap': 'round',
        'stroke-linejoin': 'round',
        'aria-hidden': 'true',
        focusable: 'false',
        innerHTML: body,
      }),
  })
}

export const VbBan = strokeIcon(
  'VbBan',
  '<circle cx="10" cy="10" r="7.5"></circle><path d="M4.7 4.7l10.6 10.6"></path>',
)

export const VbBridge = strokeIcon(
  'VbBridge',
  '<path d="M2.5 15h15M4.6 15v-3.4a5.4 5.4 0 0 1 10.8 0V15M10 15V9.4M7.2 15v-4.4M12.8 15v-4.4"></path>',
)

export const VbCable = strokeIcon(
  'VbCable',
  '<path d="M6.2 2.8v4.2M13.8 2.8v4.2M3.8 7h12.4v2.4a6.2 6.2 0 0 1-12.4 0z"></path><path d="M10 15.6v1.8"></path>',
)

export const VbGlobe = strokeIcon(
  'VbGlobe',
  '<circle cx="10" cy="10" r="7.5"></circle><path d="M2.5 10h15M10 2.5c2 2.4 3 4.9 3 7.5s-1 5.1-3 7.5c-2-2.4-3-4.9-3-7.5s1-5.1 3-7.5z"></path>',
)

export const VbCase = strokeIcon(
  'VbCase',
  '<rect x="3" y="6.5" width="14" height="10" rx="1.8"></rect><path d="M7 6.5V4.8c0-.7.6-1.3 1.3-1.3h3.4c.7 0 1.3.6 1.3 1.3v1.7M3 11h14M10 10v2"></path>',
)

export const VbHalf = strokeIcon(
  'VbHalf',
  '<circle cx="10" cy="10" r="7.5"></circle><path d="M10 2.5a7.5 7.5 0 0 1 0 15z" fill="currentColor"></path>',
)

export const VbPath = strokeIcon(
  'VbPath',
  '<circle cx="5" cy="15" r="2"></circle><circle cx="15" cy="5" r="2"></circle><path d="M7 15h4a3 3 0 0 0 0-6H9a3 3 0 0 1 0-6h4"></path>',
)

export const VbPlug = strokeIcon(
  'VbPlug',
  '<path d="M7 2.8v4.4M13 2.8v4.4M4.6 7.2h10.8v2.6a5.4 5.4 0 0 1-5.4 5.4 5.4 5.4 0 0 1-5.4-5.4z"></path><path d="M10 15.2v2.4"></path>',
)

export const VbDice = strokeIcon(
  'VbDice',
  '<rect x="3.5" y="3.5" width="13" height="13" rx="2.5"></rect><circle cx="7.3" cy="7.3" r=".9" fill="currentColor"></circle><circle cx="12.7" cy="12.7" r=".9" fill="currentColor"></circle><circle cx="10" cy="10" r=".9" fill="currentColor"></circle>',
)

export const VbQR = strokeIcon(
  'VbQR',
  '<rect x="3" y="3" width="5" height="5" rx=".6"></rect><rect x="12" y="3" width="5" height="5" rx=".6"></rect><rect x="3" y="12" width="5" height="5" rx=".6"></rect><path d="M12 12h2v2M16 12v1M12 16h1M15 15h2v2h-2z"></path>',
)

export const VbShield = strokeIcon(
  'VbShield',
  '<path d="M10 2.8l6 2.3v4.6c0 3.8-2.6 6.5-6 7.5-3.4-1-6-3.7-6-7.5V5.1z"></path>',
)

export const VbSnow = strokeIcon('VbSnow', '<path d="M10 3v14M4 6.5l12 7M16 6.5l-12 7"></path>')

export const VbUsb = strokeIcon(
  'VbUsb',
  '<path d="M10 17.5V4.5"></path><path d="M7.2 7.3L10 4.5l2.8 2.8"></path><path d="M10 12.4l3.6-2.2v-2M10 14.2L6.4 12v-1.6"></path><circle cx="13.6" cy="7.6" r="1.2"></circle><rect x="5.2" y="9" width="2.4" height="2.4" rx=".4"></rect>',
)

export const VbForward = strokeIcon(
  'VbForward',
  '<path d="M3 10h9M9 6.5L12.5 10 9 13.5"></path><rect x="13.5" y="5" width="3.5" height="10" rx="1"></rect>',
)

export const VbGrip = strokeIcon(
  'VbGrip',
  [5, 10, 15]
    .flatMap((y) =>
      [7.5, 12.5].map(
        (x) => `<circle cx="${x}" cy="${y}" r="1.1" fill="currentColor" stroke="none"></circle>`,
      ),
    )
    .join(''),
)

export const VbInfo = strokeIcon(
  'VbInfo',
  '<circle cx="10" cy="10" r="7.5"></circle><path d="M10 9v5"></path><circle cx="10" cy="6.3" r=".6" fill="currentColor"></circle>',
)

export const VbIPv6 = strokeIcon(
  'VbIPv6',
  '<path d="M2.8 6.5h14.4M2.8 13.5h14.4"></path><path d="M7.6 3.5L5.4 16.5M14.6 3.5l-2.2 13"></path>',
)

export const VbWiFi = strokeIcon(
  'VbWiFi',
  '<path d="M2.6 8.2a11 11 0 0 1 14.8 0M5.6 11.4a6.6 6.6 0 0 1 8.8 0"></path><circle cx="10" cy="15.2" r="1.2"></circle>',
)

// The strength of the signal: the arcs it does not reach are pale.
export const VbWiFiMedium = strokeIcon(
  'VbWiFiMedium',
  '<path d="M5.5 10.8a6.3 6.3 0 0 1 9 0M8 13.5a2.8 2.8 0 0 1 4 0"></path><circle cx="10" cy="15.8" r=".7" fill="currentColor"></circle><path d="M3 8a10 10 0 0 1 14 0" opacity=".3"></path>',
)

export const VbWiFiWeak = strokeIcon(
  'VbWiFiWeak',
  '<path d="M8 13.5a2.8 2.8 0 0 1 4 0"></path><circle cx="10" cy="15.8" r=".7" fill="currentColor"></circle><path d="M3 8a10 10 0 0 1 14 0M5.5 10.8a6.3 6.3 0 0 1 9 0" opacity=".3"></path>',
)

export const VbWiFiOff = strokeIcon(
  'VbWiFiOff',
  '<path d="M2.6 8.2a11 11 0 0 1 6.2-3M17.4 8.2a11 11 0 0 0-3.1-2.1M5.6 11.4a6.6 6.6 0 0 1 2.2-1.4"></path><circle cx="10" cy="15.2" r="1.2"></circle><path d="M3 3l14 14"></path>',
)
