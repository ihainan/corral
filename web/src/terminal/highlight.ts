import { createLowlight } from 'lowlight'
import bash from 'highlight.js/lib/languages/bash'
import c from 'highlight.js/lib/languages/c'
import cpp from 'highlight.js/lib/languages/cpp'
import css from 'highlight.js/lib/languages/css'
import diff from 'highlight.js/lib/languages/diff'
import dockerfile from 'highlight.js/lib/languages/dockerfile'
import go from 'highlight.js/lib/languages/go'
import ini from 'highlight.js/lib/languages/ini'
import java from 'highlight.js/lib/languages/java'
import javascript from 'highlight.js/lib/languages/javascript'
import json from 'highlight.js/lib/languages/json'
import makefile from 'highlight.js/lib/languages/makefile'
import markdown from 'highlight.js/lib/languages/markdown'
import python from 'highlight.js/lib/languages/python'
import rust from 'highlight.js/lib/languages/rust'
import sql from 'highlight.js/lib/languages/sql'
import typescript from 'highlight.js/lib/languages/typescript'
import xml from 'highlight.js/lib/languages/xml'
import yaml from 'highlight.js/lib/languages/yaml'
import type { Element, Root, RootContent } from 'hast'

// The grammars code is coloured with (loaded with the conversation view's
// first code, see Code.tsx). Their own aliases count (sh, ts, py, yml,
// html, toml…). lowlight gives a tree of tokens, never HTML: what is in the
// code stays text.
const lowlight = createLowlight({ bash, c, cpp, css, diff, dockerfile, go, ini, java, javascript, json, makefile, markdown, python, rust, sql, typescript, xml, yaml })
lowlight.registerAlias({ bash: ['shell', 'console', 'shellsession'] })

export const DEFAULT_MAX = 20_000 // (characters) default for chat code blocks
export const PREVIEW_MAX = 300_000 // (characters) file preview ceiling (matches MD_DRAWN_MAX)
export const WORKER_FROM = 40_000 // (characters) offload highlighting to a Web Worker above this

export type FlatToken = string | [string, string]

// Compact transferable representation of syntax-highlighted spans indexed by
// character offsets into the original source string (zero string duplication,
// zero-copy Uint32Array transfer across the Web Worker boundary, O(log N) slice).
export type PackedHighlights = {
  classes: string[] // index 0 = '', 1..K = hljs class strings
  lineOffsets: Uint32Array // length = lineCount + 1; char offset where each line starts
  lineTokStart: Uint32Array // length = lineCount + 1; triplet index into `tokens`
  tokens: Uint32Array // length = styledTokenCount * 3: [startChar, endChar, classId]
}

export function tokens(code: string, lang: string, maxChars = DEFAULT_MAX): Root | null {
  const l = lang.toLowerCase()
  if (!l || code.length > maxChars || !lowlight.registered(l)) return null
  try {
    return lowlight.highlight(l, code)
  } catch {
    return null
  }
}

// Flatten a lowlight HAST tree into per-line runs of plain text or [className, text].
export function splitLines(tree: Root): FlatToken[][] {
  const lines: FlatToken[][] = [[]]
  let cur = lines[0]
  const push = (text: string, cls: string | undefined) => {
    if (!text) return
    let from = 0
    for (;;) {
      const nl = text.indexOf('\n', from)
      const part = nl < 0 ? text.slice(from) : text.slice(from, nl)
      if (part) {
        if (cls) cur.push([cls, part])
        else cur.push(part)
      }
      if (nl < 0) break
      cur = []
      lines.push(cur)
      from = nl + 1
    }
  }
  const walk = (nodes: RootContent[], inherited: string | undefined) => {
    for (const n of nodes) {
      if (n.type === 'text') {
        push(n.value, inherited)
      } else if (n.type === 'element') {
        const raw = (n as Element).properties?.className
        const own = Array.isArray(raw) && raw.length > 0 ? raw.join(' ') : undefined
        walk(n.children, own ?? inherited)
      }
    }
  }
  walk(tree.children, undefined)
  return lines
}

export function tokensByLine(code: string, lang: string, maxChars = DEFAULT_MAX): FlatToken[][] | null {
  const tree = tokens(code, lang, maxChars)
  return tree ? splitLines(tree) : null
}

// Pack a lowlight HAST tree into Uint32Array buffers of styled [start, end, classId]
// triplets grouped by line. Plain text gaps are sliced directly from `code`.
export function packLines(tree: Root): PackedHighlights {
  const classes: string[] = ['']
  const classMap = new Map<string, number>()
  const lineOffsets: number[] = [0]
  const lineTokStart: number[] = [0]
  const tokFlat: number[] = []
  let pos = 0

  const idOf = (cls: string): number => {
    let id = classMap.get(cls)
    if (id === undefined) {
      id = classes.length
      classes.push(cls)
      classMap.set(cls, id)
    }
    return id
  }

  const push = (text: string, clsId: number) => {
    if (!text) return
    let from = 0
    for (;;) {
      const nl = text.indexOf('\n', from)
      const partLen = (nl < 0 ? text.length : nl) - from
      if (partLen > 0 && clsId > 0) {
        tokFlat.push(pos, pos + partLen, clsId)
      }
      pos += partLen
      if (nl < 0) break
      pos += 1 // consume '\n'
      lineOffsets.push(pos)
      lineTokStart.push(tokFlat.length / 3)
      from = nl + 1
    }
  }

  const walk = (nodes: RootContent[], inheritedId: number) => {
    for (const n of nodes) {
      if (n.type === 'text') {
        push(n.value, inheritedId)
      } else if (n.type === 'element') {
        const raw = (n as Element).properties?.className
        const ownId = Array.isArray(raw) && raw.length > 0 ? idOf(raw.join(' ')) : inheritedId
        walk(n.children, ownId)
      }
    }
  }

  walk(tree.children, 0)
  lineOffsets.push(pos)
  lineTokStart.push(tokFlat.length / 3)

  return {
    classes,
    lineOffsets: Uint32Array.from(lineOffsets),
    lineTokStart: Uint32Array.from(lineTokStart),
    tokens: Uint32Array.from(tokFlat),
  }
}

export function packTokens(code: string, lang: string, maxChars = DEFAULT_MAX): PackedHighlights | null {
  const tree = tokens(code, lang, maxChars)
  return tree ? packLines(tree) : null
}
