// Raster image MIME allowlist for same-origin blob: object URLs.
// Kept free of DOM/browser globals so unit tests in web/scripts/ can run it directly.
//
// Only explicit raster bitmap types may be wrapped in a same-origin blob: URL
// for <img> display. Document-capable or unknown types (image/svg+xml,
// text/html, application/xhtml+xml, empty/unknown) are refused so opening an
// image in a new tab can never execute scripts under the gateway origin.

export const SAFE_RASTER_IMAGE_TYPES: ReadonlySet<string> = new Set([
  'image/png',
  'image/jpeg',
  'image/gif',
  'image/webp',
  'image/avif',
  'image/bmp',
  'image/x-icon',
  'image/vnd.microsoft.icon',
])

export function normalizeMimeType(type: string | null | undefined): string {
  if (!type) return ''
  return type.split(';', 1)[0].trim().toLowerCase()
}

export function isSafeRasterImageType(type: string | null | undefined): boolean {
  return SAFE_RASTER_IMAGE_TYPES.has(normalizeMimeType(type))
}

export function isSafeImageBlob(blob: Blob | null | undefined): blob is Blob {
  return !!blob && isSafeRasterImageType(blob.type)
}

// Returns a Blob whose type is guaranteed to be an exact canonical safe raster
// MIME type, or null if the blob (or fallback header type when blob.type is
// empty) is not an allowed raster image. A non-empty unsafe blob.type is never
// overridden by fallbackType.
export function toSafeImageBlob(blob: Blob | null | undefined, fallbackType?: string): Blob | null {
  if (!blob) return null
  const own = normalizeMimeType(blob.type)
  if (own) {
    if (!SAFE_RASTER_IMAGE_TYPES.has(own)) return null
    return blob.type === own ? blob : new Blob([blob], { type: own })
  }
  const fb = normalizeMimeType(fallbackType)
  if (!SAFE_RASTER_IMAGE_TYPES.has(fb)) return null
  return new Blob([blob], { type: fb })
}
