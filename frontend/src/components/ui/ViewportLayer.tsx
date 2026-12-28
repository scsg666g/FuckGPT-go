import type { ComponentPropsWithoutRef } from 'react'
import { createPortal } from 'react-dom'

// Keep fixed overlays outside scrolling tables, transformed cards and page animations.
export function ViewportLayer(props: ComponentPropsWithoutRef<'div'>) {
  const layer = <div {...props} />
  return typeof document === 'undefined' ? layer : createPortal(layer, document.body)
}
