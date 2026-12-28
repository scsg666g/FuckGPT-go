import type { CSSProperties } from 'react'

// Leave space for scrolling even when the trigger is close to the viewport edge.
export function viewportMenuStyle({ top, left, maxHeight }: {
  top: number
  left: number
  maxHeight?: number
}): CSSProperties {
  const anchor = `clamp(8px, ${top}px, 100dvh - 168px)`
  const available = `calc(100dvh - ${anchor} - 8px)`
  return { top: anchor, left, maxHeight: maxHeight ? `min(${maxHeight}px, ${available})` : available }
}
