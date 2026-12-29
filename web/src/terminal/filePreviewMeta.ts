// Lightweight pure file-preview metadata helpers.
// Kept React- and UI-free so callers can classify image/SVG/HTML paths without
// pulling heavy preview viewers (TextPreview, PictureDialog, highlighters)
// into the main entry chunk.

export const IMAGE_EXT = /\.(png|jpe?g|gif|webp)$/i
export const HTML_EXT = /\.html?$/i
export const SVG_EXT = /\.svg$/i

// (What is surely no text: offered for download, not for a look.)
const NOT_TEXT = /\.(zip|gz|tgz|tar|bz2|xz|7z|rar|zst|jar|war|whl|deb|rpm|dmg|iso|img|exe|dll|so|dylib|a|o|class|pyc|wasm|bin|dat|db|sqlite3?|pdf|docx?|xlsx?|pptx?|odt|ods|key|numbers|pages|ico|bmp|tiff?|psd|heic|avif|mp[34]|m4a|wav|flac|ogg|mov|avi|mkv|webm|ttf|otf|woff2?|eot|pt|pth|safetensors|onnx|gguf|parquet|npy|npz|pkl)$/i

const baseName = (p: string) => p.slice(p.lastIndexOf('/') + 1)

// Whether a file of this name is looked at in the page: a picture, or what
// may be text (the host says for sure).
export const previewable = (path: string) => IMAGE_EXT.test(path) || !NOT_TEXT.test(baseName(path))

export function isRasterImagePath(path: string): boolean {
  return IMAGE_EXT.test(path)
}

export function isSvgPath(path: string): boolean {
  return SVG_EXT.test(path)
}

export function isHtmlPath(path: string): boolean {
  return HTML_EXT.test(path)
}

export function isDockImagePath(path: string): boolean {
  return IMAGE_EXT.test(path) || SVG_EXT.test(path)
}

export function suggestUntitledFolderName(existingNames: Iterable<string>, base = 'untitled-folder'): string {
  const taken = new Set<string>()
  for (const n of existingNames) taken.add(n.toLowerCase())
  if (!taken.has(base.toLowerCase())) return base
  for (let i = 2; i < 10_000; i++) {
    const candidate = `${base}-${i}`
    if (!taken.has(candidate.toLowerCase())) return candidate
  }
  return `${base}-${Date.now()}`
}
