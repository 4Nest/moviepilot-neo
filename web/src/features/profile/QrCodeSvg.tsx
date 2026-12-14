import { useMemo } from 'react'

/**
 * 纯 TypeScript 实现的标准 ISO/IEC 18004 QR Code 编码器（Version 1~10，Byte 模式）。
 * 用于将 otpauth://totp/... 等 URI 渲染为手机验证器真实可扫描的高精度矢量 SVG 二维码。
 */

type EcLevel = 'M' | 'L'

interface VersionEcSpec {
  version: number
  ecLevel: EcLevel
  ecCodewordsPerBlock: number
  g1Blocks: number
  g1DataCodewords: number
  g2Blocks: number
  g2DataCodewords: number
}

// ISO/IEC 18004 Table 9：Version 1~10 Level M（15% 纠错）及 Version 10 Level L（超长兜底）
const VERSION_SPECS: VersionEcSpec[] = [
  { version: 1, ecLevel: 'M', ecCodewordsPerBlock: 10, g1Blocks: 1, g1DataCodewords: 16, g2Blocks: 0, g2DataCodewords: 0 },
  { version: 2, ecLevel: 'M', ecCodewordsPerBlock: 16, g1Blocks: 1, g1DataCodewords: 28, g2Blocks: 0, g2DataCodewords: 0 },
  { version: 3, ecLevel: 'M', ecCodewordsPerBlock: 26, g1Blocks: 1, g1DataCodewords: 44, g2Blocks: 0, g2DataCodewords: 0 },
  { version: 4, ecLevel: 'M', ecCodewordsPerBlock: 18, g1Blocks: 2, g1DataCodewords: 32, g2Blocks: 0, g2DataCodewords: 0 },
  { version: 5, ecLevel: 'M', ecCodewordsPerBlock: 24, g1Blocks: 2, g1DataCodewords: 43, g2Blocks: 0, g2DataCodewords: 0 },
  { version: 6, ecLevel: 'M', ecCodewordsPerBlock: 16, g1Blocks: 4, g1DataCodewords: 27, g2Blocks: 0, g2DataCodewords: 0 },
  { version: 7, ecLevel: 'M', ecCodewordsPerBlock: 18, g1Blocks: 4, g1DataCodewords: 31, g2Blocks: 0, g2DataCodewords: 0 },
  { version: 8, ecLevel: 'M', ecCodewordsPerBlock: 22, g1Blocks: 2, g1DataCodewords: 38, g2Blocks: 2, g2DataCodewords: 39 },
  { version: 9, ecLevel: 'M', ecCodewordsPerBlock: 22, g1Blocks: 3, g1DataCodewords: 36, g2Blocks: 2, g2DataCodewords: 37 },
  { version: 10, ecLevel: 'M', ecCodewordsPerBlock: 26, g1Blocks: 4, g1DataCodewords: 43, g2Blocks: 1, g2DataCodewords: 44 },
  // 兜底：若 URI 超过 213 字节，回退到 V10-L（最多 271 字节）
  { version: 10, ecLevel: 'L', ecCodewordsPerBlock: 18, g1Blocks: 2, g1DataCodewords: 68, g2Blocks: 2, g2DataCodewords: 69 },
]

// ISO/IEC 18004 Annex E Table E.1：Alignment Pattern 中心坐标
const ALIGNMENT_CENTERS: Record<number, number[]> = {
  1: [],
  2: [6, 18],
  3: [6, 22],
  4: [6, 26],
  5: [6, 30],
  6: [6, 34],
  7: [6, 22, 38],
  8: [6, 24, 42],
  9: [6, 26, 46],
  10: [6, 28, 50],
}

// 预计算 GF(256) 对数表与反对数表（本原多项式 x^8 + x^4 + x^3 + x^2 + 1 = 0x11d）
const GF_EXP = new Uint8Array(512)
const GF_LOG = new Uint8Array(256)
;(function initGaloisTables() {
  let x = 1
  for (let i = 0; i < 255; i++) {
    GF_EXP[i] = x
    GF_LOG[x] = i
    x <<= 1
    if (x & 0x100) x ^= 0x11d
  }
  for (let i = 255; i < 512; i++) {
    GF_EXP[i] = GF_EXP[i - 255]
  }
})()

function gfMul(a: number, b: number): number {
  if (a === 0 || b === 0) return 0
  return GF_EXP[GF_LOG[a] + GF_LOG[b]]
}

function buildRsGenerator(degree: number): Uint8Array {
  let poly = new Uint8Array([1])
  for (let i = 0; i < degree; i++) {
    const next = new Uint8Array(poly.length + 1)
    const root = GF_EXP[i]
    for (let j = 0; j < poly.length; j++) {
      next[j] ^= poly[j]
      next[j + 1] ^= gfMul(poly[j], root)
    }
    poly = next
  }
  return poly
}

function computeRsRemainder(data: Uint8Array, ecCount: number): Uint8Array {
  const gen = buildRsGenerator(ecCount)
  const rem = new Uint8Array(ecCount)
  for (let i = 0; i < data.length; i++) {
    const factor = data[i] ^ rem[0]
    rem.copyWithin(0, 1)
    rem[ecCount - 1] = 0
    if (factor !== 0) {
      for (let j = 0; j < ecCount; j++) {
        rem[j] ^= gfMul(gen[j + 1], factor)
      }
    }
  }
  return rem
}

function encodeUtf8Bytes(text: string): Uint8Array {
  if (typeof TextEncoder !== 'undefined') {
    return new TextEncoder().encode(text)
  }
  const encoded = unescape(encodeURIComponent(text))
  const out = new Uint8Array(encoded.length)
  for (let i = 0; i < encoded.length; i++) {
    out[i] = encoded.charCodeAt(i)
  }
  return out
}

function totalDataCodewords(spec: VersionEcSpec): number {
  return spec.g1Blocks * spec.g1DataCodewords + spec.g2Blocks * spec.g2DataCodewords
}

function pickVersionSpec(byteLen: number): VersionEcSpec {
  for (const spec of VERSION_SPECS) {
    const countBits = spec.version <= 9 ? 8 : 16
    const capBits = totalDataCodewords(spec) * 8
    const requiredBits = 4 + countBits + byteLen * 8
    if (requiredBits <= capBits) {
      return spec
    }
  }
  throw new Error(`QR 内容长度 (${byteLen} 字节) 超出 Version 10 容量上限`)
}

function buildDataCodewords(bytes: Uint8Array, spec: VersionEcSpec): Uint8Array {
  const totalData = totalDataCodewords(spec)
  const capBits = totalData * 8
  const bits: number[] = []

  const pushBits = (val: number, len: number) => {
    for (let i = len - 1; i >= 0; i--) {
      bits.push((val >>> i) & 1)
    }
  }

  // 1. Byte Mode 指示符 (0100) + 长度计数位
  pushBits(0b0100, 4)
  pushBits(bytes.length, spec.version <= 9 ? 8 : 16)

  // 2. 数据字节流
  for (let i = 0; i < bytes.length; i++) {
    pushBits(bytes[i], 8)
  }

  // 3. 终止符（最多 4 个 0）
  const terminatorLen = Math.min(4, capBits - bits.length)
  for (let i = 0; i < terminatorLen; i++) bits.push(0)

  // 4. 补齐至字节边界
  while (bits.length % 8 !== 0) bits.push(0)

  // 5. 打包为码字，并以 0xEC / 0x11 交替填充至总数据容量
  const out = new Uint8Array(totalData)
  const filledBytes = bits.length / 8
  for (let i = 0; i < filledBytes; i++) {
    let b = 0
    for (let j = 0; j < 8; j++) {
      b = (b << 1) | bits[i * 8 + j]
    }
    out[i] = b
  }
  const padBytes = [0xec, 0x11]
  for (let i = filledBytes; i < totalData; i++) {
    out[i] = padBytes[(i - filledBytes) % 2]
  }
  return out
}

function interleaveCodewords(data: Uint8Array, spec: VersionEcSpec): Uint8Array {
  const dataBlocks: Uint8Array[] = []
  const ecBlocks: Uint8Array[] = []
  let offset = 0

  for (let i = 0; i < spec.g1Blocks; i++) {
    const blk = data.slice(offset, offset + spec.g1DataCodewords)
    offset += spec.g1DataCodewords
    dataBlocks.push(blk)
    ecBlocks.push(computeRsRemainder(blk, spec.ecCodewordsPerBlock))
  }
  for (let i = 0; i < spec.g2Blocks; i++) {
    const blk = data.slice(offset, offset + spec.g2DataCodewords)
    offset += spec.g2DataCodewords
    dataBlocks.push(blk)
    ecBlocks.push(computeRsRemainder(blk, spec.ecCodewordsPerBlock))
  }

  const maxDataLen = Math.max(spec.g1DataCodewords, spec.g2DataCodewords)
  const totalBlocks = spec.g1Blocks + spec.g2Blocks
  const totalLen = data.length + totalBlocks * spec.ecCodewordsPerBlock
  const out = new Uint8Array(totalLen)
  let pos = 0

  for (let col = 0; col < maxDataLen; col++) {
    for (let b = 0; b < dataBlocks.length; b++) {
      if (col < dataBlocks[b].length) {
        out[pos++] = dataBlocks[b][col]
      }
    }
  }
  for (let col = 0; col < spec.ecCodewordsPerBlock; col++) {
    for (let b = 0; b < ecBlocks.length; b++) {
      out[pos++] = ecBlocks[b][col]
    }
  }
  return out
}

function computeFormatBits(ecLevel: EcLevel, mask: number): number {
  // ISO/IEC 18004 Table 12: L=01, M=00
  const ecBits = ecLevel === 'L' ? 0b01 : 0b00
  const data = (ecBits << 3) | (mask & 0x7)
  let rem = data << 10
  for (let i = 14; i >= 10; i--) {
    if ((rem >>> i) & 1) {
      rem ^= 0x537 << (i - 10)
    }
  }
  return ((data << 10) | rem) ^ 0x5412
}

function computeVersionBits(version: number): number {
  let rem = version << 12
  for (let i = 17; i >= 12; i--) {
    if ((rem >>> i) & 1) {
      rem ^= 0x1f25 << (i - 12)
    }
  }
  return (version << 12) | rem
}

function maskCondition(mask: number, r: number, c: number): boolean {
  switch (mask) {
    case 0:
      return (r + c) % 2 === 0
    case 1:
      return r % 2 === 0
    case 2:
      return c % 3 === 0
    case 3:
      return (r + c) % 3 === 0
    case 4:
      return (Math.floor(r / 2) + Math.floor(c / 3)) % 2 === 0
    case 5:
      return ((r * c) % 2) + ((r * c) % 3) === 0
    case 6:
      return (((r * c) % 2) + ((r * c) % 3)) % 2 === 0
    default:
      return (((r + c) % 2) + ((r * c) % 3)) % 2 === 0
  }
}

function drawFormatInfo(modules: boolean[][], isFunction: boolean[][], ecLevel: EcLevel, mask: number) {
  const size = modules.length
  const bits = computeFormatBits(ecLevel, mask)

  // 副本 1（左上 Finder 周边，按 MSB->LSB 对应 bit 14 -> bit 0）
  const coords1: Array<[number, number]> = [
    [8, 0], [8, 1], [8, 2], [8, 3], [8, 4], [8, 5], [8, 7], [8, 8],
    [7, 8], [5, 8], [4, 8], [3, 8], [2, 8], [1, 8], [0, 8],
  ]
  // 副本 2（左下纵列 + 右上横行，按 MSB->LSB 对应 bit 14 -> bit 0）
  const coords2: Array<[number, number]> = [
    [size - 1, 8], [size - 2, 8], [size - 3, 8], [size - 4, 8], [size - 5, 8], [size - 6, 8], [size - 7, 8],
    [8, size - 8], [8, size - 7], [8, size - 6], [8, size - 5], [8, size - 4], [8, size - 3], [8, size - 2], [8, size - 1],
  ]

  for (let k = 0; k < 15; k++) {
    const bit = ((bits >>> (14 - k)) & 1) === 1
    const [r1, c1] = coords1[k]
    const [r2, c2] = coords2[k]
    modules[r1][c1] = bit
    isFunction[r1][c1] = true
    modules[r2][c2] = bit
    isFunction[r2][c2] = true
  }
}

function evaluatePenalty(modules: boolean[][]): number {
  const size = modules.length
  let penalty = 0

  // Rule 1: 连续同色模块 >= 5
  for (let r = 0; r < size; r++) {
    let runColor = modules[r][0]
    let runLen = 1
    for (let c = 1; c < size; c++) {
      if (modules[r][c] === runColor) {
        runLen++
      } else {
        if (runLen >= 5) penalty += 3 + (runLen - 5)
        runColor = modules[r][c]
        runLen = 1
      }
    }
    if (runLen >= 5) penalty += 3 + (runLen - 5)
  }
  for (let c = 0; c < size; c++) {
    let runColor = modules[0][c]
    let runLen = 1
    for (let r = 1; r < size; r++) {
      if (modules[r][c] === runColor) {
        runLen++
      } else {
        if (runLen >= 5) penalty += 3 + (runLen - 5)
        runColor = modules[r][c]
        runLen = 1
      }
    }
    if (runLen >= 5) penalty += 3 + (runLen - 5)
  }

  // Rule 2: 2x2 同色块
  for (let r = 0; r < size - 1; r++) {
    for (let c = 0; c < size - 1; c++) {
      const color = modules[r][c]
      if (modules[r][c + 1] === color && modules[r + 1][c] === color && modules[r + 1][c + 1] === color) {
        penalty += 3
      }
    }
  }

  // Rule 3: 类似 Finder 的 1:1:3:1:1 比例模式
  const matchFinderLike = (arr: boolean[], idx: number): boolean => {
    // 10111010000 或 00001011101
    const p1 =
      arr[idx] && !arr[idx + 1] && arr[idx + 2] && arr[idx + 3] && arr[idx + 4] && !arr[idx + 5] && arr[idx + 6] &&
      !arr[idx + 7] && !arr[idx + 8] && !arr[idx + 9] && !arr[idx + 10]
    const p2 =
      !arr[idx] && !arr[idx + 1] && !arr[idx + 2] && !arr[idx + 3] && arr[idx + 4] && !arr[idx + 5] &&
      arr[idx + 6] && arr[idx + 7] && arr[idx + 8] && !arr[idx + 9] && arr[idx + 10]
    return p1 || p2
  }
  for (let r = 0; r < size; r++) {
    for (let c = 0; c <= size - 11; c++) {
      if (matchFinderLike(modules[r], c)) penalty += 40
    }
  }
  const colBuf = new Array<boolean>(size)
  for (let c = 0; c < size; c++) {
    for (let r = 0; r < size; r++) colBuf[r] = modules[r][c]
    for (let r = 0; r <= size - 11; r++) {
      if (matchFinderLike(colBuf, r)) penalty += 40
    }
  }

  // Rule 4: 黑白比例偏离 50%
  let dark = 0
  for (let r = 0; r < size; r++) {
    for (let c = 0; c < size; c++) {
      if (modules[r][c]) dark++
    }
  }
  const pct = (dark * 100) / (size * size)
  const deviation = Math.floor(Math.abs(pct - 50) / 5)
  penalty += deviation * 10

  return penalty
}

export interface QrMatrixResult {
  version: number
  ecLevel: EcLevel
  size: number
  mask: number
  modules: boolean[][]
}

/**
 * 将任意 UTF-8 字符串编码为标准 ISO/IEC 18004 QR Code 布尔矩阵（true=深色模块，false=浅色模块）。
 */
export function encodeQrMatrix(text: string): QrMatrixResult {
  const bytes = encodeUtf8Bytes(text)
  const spec = pickVersionSpec(bytes.length)
  const version = spec.version
  const size = version * 4 + 17

  const modules: boolean[][] = Array.from({ length: size }, () => Array<boolean>(size).fill(false))
  const isFunction: boolean[][] = Array.from({ length: size }, () => Array<boolean>(size).fill(false))

  const setFn = (r: number, c: number, dark: boolean) => {
    if (r >= 0 && r < size && c >= 0 && c < size) {
      modules[r][c] = dark
      isFunction[r][c] = true
    }
  }

  // 1. 绘制 3 个 7x7 Finder Patterns 及其 1 格白色分隔区 (Separator)
  const drawFinder = (top: number, left: number) => {
    for (let dr = -1; dr <= 7; dr++) {
      for (let dc = -1; dc <= 7; dc++) {
        const r = top + dr
        const c = left + dc
        if (r < 0 || r >= size || c < 0 || c >= size) continue
        const inOuter = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6
        const onBorder = dr === 0 || dr === 6 || dc === 0 || dc === 6
        const inCenter = dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4
        setFn(r, c, inOuter && (onBorder || inCenter))
      }
    }
  }
  drawFinder(0, 0)
  drawFinder(0, size - 7)
  drawFinder(size - 7, 0)

  // 2. 绘制 Timing Patterns（第 6 行与第 6 列交替黑白）
  for (let i = 8; i < size - 8; i++) {
    const dark = i % 2 === 0
    if (!isFunction[6][i]) setFn(6, i, dark)
    if (!isFunction[i][6]) setFn(i, 6, dark)
  }

  // 3. 绘制 Alignment Patterns（Version >= 2）
  const centers = ALIGNMENT_CENTERS[version] || []
  for (const r of centers) {
    for (const c of centers) {
      const overlapsFinder =
        (r <= 8 && c <= 8) || (r <= 8 && c >= size - 9) || (r >= size - 9 && c <= 8)
      if (overlapsFinder) continue
      for (let dr = -2; dr <= 2; dr++) {
        for (let dc = -2; dc <= 2; dc++) {
          const dist = Math.max(Math.abs(dr), Math.abs(dc))
          setFn(r + dr, c + dc, dist === 2 || dist === 0)
        }
      }
    }
  }

  // 4. 占位 Format Information（稍后按最佳掩码写入）与 Dark Module
  drawFormatInfo(modules, isFunction, spec.ecLevel, 0)
  setFn(4 * version + 9, 8, true)

  // 5. 绘制 Version Information（Version >= 7，18-bit BCH）
  if (version >= 7) {
    const verBits = computeVersionBits(version)
    for (let i = 0; i < 18; i++) {
      const bit = ((verBits >>> i) & 1) === 1
      const a = Math.floor(i / 3)
      const b = size - 11 + (i % 3)
      setFn(a, b, bit)
      setFn(b, a, bit)
    }
  }

  // 6. 生成完整数据 + RS 纠错码字并按 Zig-Zag 顺序写入数据区
  const dataCodewords = buildDataCodewords(bytes, spec)
  const finalCodewords = interleaveCodewords(dataCodewords, spec)
  const totalBits = finalCodewords.length * 8
  let bitIdx = 0

  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5 // 跳过第 6 列垂直 Timing Pattern
    const upward = ((right + 1) & 2) === 0
    for (let vert = 0; vert < size; vert++) {
      const r = upward ? size - 1 - vert : vert
      for (let j = 0; j < 2; j++) {
        const c = right - j
        if (isFunction[r][c]) continue
        let dark = false
        if (bitIdx < totalBits) {
          dark = ((finalCodewords[bitIdx >>> 3] >>> (7 - (bitIdx & 7))) & 1) === 1
          bitIdx++
        }
        modules[r][c] = dark
      }
    }
  }

  // 7. 评估 8 种标准掩码并选择惩罚分最低者
  let bestMask = 0
  let bestPenalty = Number.POSITIVE_INFINITY
  let bestModules: boolean[][] = modules

  for (let mask = 0; mask < 8; mask++) {
    const candidate = modules.map((row, r) =>
      row.map((val, c) => (isFunction[r][c] ? val : maskCondition(mask, r, c) ? !val : val)),
    )
    drawFormatInfo(candidate, isFunction, spec.ecLevel, mask)
    const score = evaluatePenalty(candidate)
    if (score < bestPenalty) {
      bestPenalty = score
      bestMask = mask
      bestModules = candidate
    }
  }

  return {
    version,
    ecLevel: spec.ecLevel,
    size,
    mask: bestMask,
    modules: bestModules,
  }
}

export interface QrCodeSvgProps {
  value: string
  size?: number
  quietZone?: number
  fgColor?: string
  bgColor?: string
  className?: string
  'aria-label'?: string
}

/**
 * 标准可扫描 QR Code 矢量 SVG 组件（自带 4 模块标准安静区，确保暗色主题下也可被手机验证器秒扫）。
 */
export function QrCodeSvg({
  value,
  size = 184,
  quietZone = 4,
  fgColor = '#111827',
  bgColor = '#ffffff',
  className,
  'aria-label': ariaLabel = '二维码',
}: QrCodeSvgProps) {
  const qr = useMemo(() => {
    if (!value) return null
    try {
      return encodeQrMatrix(value)
    } catch {
      return null
    }
  }, [value])

  if (!qr) {
    return (
      <div
        className={className}
        style={{
          width: size,
          height: size,
          border: '1px dashed var(--border-strong)',
          borderRadius: 8,
          background: 'var(--surface-recessed)',
          color: 'var(--fg-muted)',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          padding: 12,
          textAlign: 'center',
          fontSize: 12,
          lineHeight: 1.5,
        }}
        role="img"
        aria-label="二维码生成失败，请使用下方手动密钥录入"
      >
        <span>二维码生成失败，请使用下方手动密钥录入</span>
      </div>
    )
  }

  const totalSize = qr.size + quietZone * 2

  // 合并每行连续深色模块为更少且清晰的 <rect>，同时确保生成真实非空 <rect> 元素
  const rects: Array<{ x: number; y: number; w: number }> = []
  for (let r = 0; r < qr.size; r++) {
    let c = 0
    while (c < qr.size) {
      if (!qr.modules[r][c]) {
        c++
        continue
      }
      const start = c
      while (c < qr.size && qr.modules[r][c]) c++
      rects.push({ x: start + quietZone, y: r + quietZone, w: c - start })
    }
  }

  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width={size}
      height={size}
      viewBox={`0 0 ${totalSize} ${totalSize}`}
      shapeRendering="crispEdges"
      role="img"
      aria-label={ariaLabel}
      data-qr-version={qr.version}
      data-qr-size={qr.size}
      className={className}
    >
      <rect x={0} y={0} width={totalSize} height={totalSize} fill={bgColor} />
      {rects.map((rc, idx) => (
        <rect key={idx} x={rc.x} y={rc.y} width={rc.w} height={1} fill={fgColor} />
      ))}
    </svg>
  )
}
